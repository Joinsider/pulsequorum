// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package clusterpki

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"errors"
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/pki"
	"github.com/joinsider/pulsequorum/internal/store"
)

type stubPKIState struct {
	store.State
	cas   []store.ClusterCA
	jt    store.JoinToken
	jtErr error
}

func (s stubPKIState) ListClusterCAs(context.Context) ([]store.ClusterCA, error) {
	return s.cas, nil
}

func (s stubPKIState) GetJoinToken(context.Context, string) (store.JoinToken, error) {
	if s.jtErr != nil {
		return store.JoinToken{}, s.jtErr
	}
	return s.jt, nil
}

func TestValidateJoinTokenAndRevocationsCoverage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Now()
	ca, err := pki.NewCA("c1", pki.ECDSAP256, now)
	if err != nil {
		t.Fatal(err)
	}
	fp := pki.Fingerprint(ca.Cert)
	tok, err := pki.NewJoinToken(fp)
	if err != nil {
		t.Fatal(err)
	}
	caRow := store.ClusterCA{Fingerprint: fp, ClusterID: "c1", CertDER: ca.Cert.Raw, State: store.CAStateActive}
	validJT := store.JoinToken{
		ID: tok.ID, SecretHash: pki.HashSecret(tok.Secret), Role: store.NodeRoleProbe,
		ExpiresMs: now.Add(time.Hour).UnixMilli(),
	}

	a := &Authority{State: stubPKIState{cas: []store.ClusterCA{caRow}, jt: validJT}, Now: func() time.Time { return now }}
	if role, err := a.ValidateJoinToken(ctx, tok.String()); err != nil || role != pki.RoleProbe {
		t.Fatalf("valid token = %q %v", role, err)
	}
	if _, err := a.ValidateJoinToken(ctx, "invalid-token"); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("bad format = %v", err)
	}
	// Wrong CA fingerprint.
	otherCA, err := pki.NewCA("c2", pki.ECDSAP256, now)
	if err != nil {
		t.Fatal(err)
	}
	otherTok, err := pki.NewJoinToken(pki.Fingerprint(otherCA.Cert))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.ValidateJoinToken(ctx, otherTok.String()); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("unpinned CA = %v", err)
	}
	// Missing join token.
	a.State = stubPKIState{cas: []store.ClusterCA{caRow}, jtErr: store.ErrNotFound}
	if _, err := a.ValidateJoinToken(ctx, tok.String()); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("missing token = %v", err)
	}
	// Used token.
	usedJT := validJT
	usedJT.UsedMs = now.UnixMilli()
	a.State = stubPKIState{cas: []store.ClusterCA{caRow}, jt: usedJT}
	if _, err := a.ValidateJoinToken(ctx, tok.String()); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("used token = %v", err)
	}
	// Expired token.
	expJT := validJT
	expJT.ExpiresMs = now.Add(-time.Second).UnixMilli()
	a.State = stubPKIState{cas: []store.ClusterCA{caRow}, jt: expJT}
	if _, err := a.ValidateJoinToken(ctx, tok.String()); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("expired token = %v", err)
	}
	// Wrong secret.
	wrongTok, err := pki.NewJoinToken(fp)
	if err != nil {
		t.Fatal(err)
	}
	badSecret := pki.JoinToken{ID: tok.ID, Fingerprint: fp, Secret: wrongTok.Secret}
	a.State = stubPKIState{cas: []store.ClusterCA{caRow}, jt: validJT}
	if _, err := a.ValidateJoinToken(ctx, badSecret.String()); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("wrong secret = %v", err)
	}

	// Revocations.IsLeafRevoked branches.
	var rNil *Revocations
	if rNil.IsLeafRevoked(nil) {
		t.Fatal("nil Revocations should return false")
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	csrDER, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, leafKey)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := ca.Issue(csrDER, pki.Identity{ClusterID: "c1", NodeID: "n1", Role: pki.RoleProbe}, now)
	if err != nil {
		t.Fatal(err)
	}
	r := &Revocations{}
	if r.IsLeafRevoked(leaf) {
		t.Fatal("empty revocations should return false")
	}
	r.list.Store(&revocationList{nodes: map[string]time.Time{"n1": now.Add(time.Hour)}})
	if !r.IsLeafRevoked(leaf) {
		t.Fatal("revoked node should revoke leaf")
	}
	r.list.Store(&revocationList{serials: map[string]struct{}{pki.SerialString(leaf): {}}})
	if !r.IsLeafRevoked(leaf) {
		t.Fatal("revoked serial should revoke leaf")
	}
}
