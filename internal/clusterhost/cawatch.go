// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package clusterhost

import (
	"context"
	"crypto/x509"
	"errors"
	"math/rand/v2"
	"slices"
	"time"

	"github.com/joinsider/pulsequorum/internal/cluster"
	"github.com/joinsider/pulsequorum/internal/clusterpki"
	"github.com/joinsider/pulsequorum/internal/pki"
	"github.com/joinsider/pulsequorum/internal/store"
)

// Timings of following a CA rotation, as multiples of the revocation reload
// (10 s): the followers spread their renewals over 30 s, and a node does not
// renew again within a minute, in which its own state catches up (ADR 0039, 3).
const (
	reissueJitterReloads   = 3
	reissueCooldownReloads = 6
	// caChangeThrottle bounds how often state changes trigger the check.
	caChangeThrottle = time.Second
)

// caWatch is the state of watchCA between two rounds.
type caWatch struct {
	// reissueAt is when a stale certificate is replaced; zero if it is not.
	reissueAt time.Time
	// quietUntil blocks renewals after a successful one.
	quietUntil time.Time
}

// watchCA makes this node follow the CA rotation (ADR 0039, 3): it closes
// connections that lost their trust, keeps the trust bundle on disk and
// replaces its own certificate when the active CA changed. It uses the system
// clock for its timers, not the node clock.
func (h *Host) watchCA(ctx context.Context) {
	changes, unsubscribe := h.Node.FSM().SubscribeChanges()
	defer unsubscribe()
	ticker := time.NewTicker(h.revocationReload)
	defer ticker.Stop()
	throttle := min(caChangeThrottle, h.revocationReload)
	var w caWatch
	for {
		h.followCA(ctx, &w)
		var due <-chan time.Time
		if !w.reissueAt.IsZero() {
			due = time.After(time.Until(w.reissueAt))
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-due:
		case <-changes:
			select {
			case <-ctx.Done():
				return
			case <-time.After(throttle):
			}
		}
	}
}

func (h *Host) followCA(ctx context.Context, w *caWatch) {
	if err := h.Revocations.Reload(ctx, h.state); err != nil && ctx.Err() == nil {
		h.log.Warn("reloading the certificate revocation list failed", "err", err)
	}
	bundle, _, err := h.Authority.Bundle(ctx)
	if err != nil {
		if ctx.Err() == nil && !errors.Is(err, clusterpki.ErrNoCA) {
			h.log.Warn("reading the cluster CAs failed", "err", err)
		}
		return
	}
	if n := h.sec.Conns.CloseUntrusted(func(leaf *x509.Certificate) bool { return h.stillTrusted(ctx, bundle, leaf) }); n > 0 {
		h.log.Info("closed connections with certificates that are no longer trusted", "count", n)
	}
	if err := h.Cert.StoreBundle(bundle); err != nil {
		h.log.Warn("storing the CA bundle failed", "err", err)
	}
	h.followActiveCA(ctx, w)
}

// stillTrusted reports whether a connection may stay open. An error while
// reading the state closes nothing: the handshake checks again anyway.
func (h *Host) stillTrusted(ctx context.Context, bundle []*x509.Certificate, leaf *x509.Certificate) bool {
	if pki.IssuerOf(leaf, bundle) == nil {
		return false
	}
	if h.Revocations.IsLeafRevoked(leaf) {
		return false
	}
	return !errors.Is(h.Authority.AcceptLeaf(ctx, leaf), clusterpki.ErrUntrustedLeaf)
}

// followActiveCA replaces a stale certificate, the leader at once and the
// followers after a random delay.
func (h *Host) followActiveCA(ctx context.Context, w *caWatch) {
	stale, err := h.certStale(ctx)
	if err != nil {
		if ctx.Err() == nil {
			h.log.Warn("comparing the node certificate with the active CA failed", "err", err)
		}
		return
	}
	now := time.Now()
	if !stale {
		w.reissueAt = time.Time{}
		return
	}
	if now.Before(w.quietUntil) {
		w.reissueAt = w.quietUntil
		return
	}
	if !h.Node.IsLeader() {
		if w.reissueAt.IsZero() {
			w.reissueAt = now.Add(rand.N(reissueJitterReloads * h.revocationReload)) //nolint:gosec // G404: spreads load, no secret
		}
		if now.Before(w.reissueAt) {
			return
		}
	}
	callCtx, cancel := context.WithTimeout(ctx, reissueTimeout)
	defer cancel()
	if err := h.Cert.Reissue(callCtx, h.Authority.Algorithm, h.issuer()); err != nil {
		if ctx.Err() == nil {
			h.log.Warn("renewing the node certificate for the active CA failed, retrying", "err", err)
		}
		w.reissueAt = time.Now().Add(h.revocationReload)
		return
	}
	w.reissueAt = time.Time{}
	w.quietUntil = time.Now().Add(reissueCooldownReloads * h.revocationReload)
	h.log.Info("node certificate renewed for the active CA", "serial", pki.SerialString(h.Cert.Leaf()))
}

// certStale reports whether the node certificate does not come from the active
// CA, or was issued before the cluster recorded certificates or their
// fingerprints. The latter is replaced once, so that an emergency rotation,
// which accepts only recorded certificates, does not lock this node out
// (ADR 0039, 7, ADR 0049).
func (h *Host) certStale(ctx context.Context) (bool, error) {
	leaf := h.Cert.Leaf()
	if leaf == nil {
		return false, nil
	}
	cas, err := h.state.ListClusterCAs(ctx)
	if err != nil || len(cas) == 0 {
		return false, err
	}
	issuer := h.Cert.IssuerFingerprint()
	if issuer != cas[0].Fingerprint {
		i := slices.IndexFunc(cas, func(c store.ClusterCA) bool { return c.Fingerprint == issuer })
		// A "next" CA that never signed cannot have issued it: this node has
		// not applied the activation yet.
		lagging := i >= 0 && cas[i].State == store.CAStateNext && cas[i].ActivatedMs == 0
		return !lagging, nil
	}
	level, err := h.state.CommandLevel(ctx)
	if err != nil || level < cluster.CARotationCommandLevel {
		return false, err
	}
	rec, err := h.state.GetIssuedCert(ctx, pki.SerialString(leaf))
	if errors.Is(err, store.ErrNotFound) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return level >= cluster.HardeningCommandLevel && rec.CertFingerprint == "", nil
}
