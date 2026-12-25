// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package clusterhost

import (
	"context"
	"sync"
	"time"

	"github.com/joinsider/pulsequorum/internal/membership"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/pki"
	"github.com/joinsider/pulsequorum/internal/store"
	"github.com/joinsider/pulsequorum/internal/store/sqlite"
	"github.com/joinsider/pulsequorum/internal/sysalert"
)

// ownSignals returns the GetStatus signals of this node (ADR 0025, section 2).
// The disk and WAL functions come from the caller, which owns the data
// directory and the databases.
func (h *Host) ownSignals(opts Options) membership.OwnSignals {
	own := membership.OwnSignals{
		DiskFreeRatio: opts.DiskFreeRatio,
		WALBytes:      opts.WALBytes,
		CertNotAfter: func() time.Time {
			if leaf := h.Cert.Leaf(); leaf != nil {
				return leaf.NotAfter
			}
			return time.Time{}
		},
		ClusterTrust:     h.clusterTrust,
		ReplicationLagMs: h.replicationLagMs,
		Checkpoint: func() (uint64, string) {
			return h.Node.LastCheckpoint()
		},
	}
	if own.DiskFreeRatio == nil {
		// A zero would read as a full disk; negative is no signal.
		own.DiskFreeRatio = func() float64 { return -1 }
	}
	if opts.Metrics != nil {
		own.Incarnation = opts.Metrics.Incarnation
	}
	if opts.State != nil {
		own.MetricsImportPending = func(ctx context.Context) bool {
			return metricsImportPending(ctx, opts.State, opts.Metrics)
		}
	}
	return own
}

// clusterTrust returns what this node reports about the CA rotation: the CA and
// serial of its certificate and the CAs its handshakes trust (ADR 0039, 4).
func (h *Host) clusterTrust() membership.ClusterTrust {
	t := membership.ClusterTrust{Issuer: h.Cert.IssuerFingerprint()}
	if leaf := h.Cert.Leaf(); leaf != nil {
		t.Serial = pki.SerialString(leaf)
	}
	for _, ca := range h.roots() {
		t.Bundle = append(t.Bundle, pki.Fingerprint(ca))
	}
	return t
}

// metricsImportPending reports that the cluster was restored from a backup
// with metrics and this node's metrics.db does not hold their import (ADR 0038,
// point 5). A read error is no signal, so it reports false.
func metricsImportPending(ctx context.Context, state *sqlite.StateStore, metrics store.Metrics) bool {
	backupID, withMetrics, err := state.RestoreMarker(ctx)
	if err != nil || !withMetrics || backupID == "" {
		return false
	}
	m, ok := metrics.(interface {
		RestoredMetricsFrom(context.Context) (string, error)
	})
	if !ok {
		return false
	}
	imported, err := m.RestoredMetricsFrom(ctx)
	if err != nil {
		return false
	}
	return imported != backupID
}

// MetricsImportPendingByNode reports, by node ID, whether each node has not
// imported the metrics of the backup the cluster was restored from (ADR 0038,
// point 5). A peer appears only with a GetStatus answer within clockMaxAge.
func (h *Host) MetricsImportPendingByNode() map[string]bool {
	out := make(map[string]bool)
	for id, s := range h.signals.snapshot(h.clock()) {
		out[id] = s.MetricsImportPending
	}
	out[h.Node.ID()] = h.SelfSignals().MetricsImportPending
	return out
}

// replicationLagMs is the largest lag to a connected peer in milliseconds, 0
// without connected peers, and -1 if a connected peer never caught up.
func (h *Host) replicationLagMs() int64 {
	now := h.clock()
	var lag int64
	for _, p := range h.Replication.Status() {
		if !p.Connected {
			continue
		}
		l, ok := p.Lag(now)
		if !ok {
			return -1
		}
		lag = max(lag, l.Milliseconds())
	}
	return lag
}

// PeerSignals returns the signals of each peer voter from its last GetStatus
// answer, by node ID (ADR 0025). Only answers within clockMaxAge appear.
func (h *Host) PeerSignals() map[string]sysalert.Signals {
	return h.signals.snapshot(h.clock())
}

// SelfSignals returns the signals of this node, as its own GetStatus answer
// reports them (ADR 0025).
func (h *Host) SelfSignals() sysalert.Signals {
	st, err := h.service.GetStatus(context.Background(), &pb.GetStatusRequest{})
	if err != nil {
		return sysalert.Signals{NodeID: h.Node.ID()}
	}
	return sysalert.FromStatus(h.Node.ID(), st, h.clock())
}

// signalTracker keeps the last GetStatus signals per peer.
type signalTracker struct {
	mu      sync.Mutex
	signals map[string]sysalert.Signals
}

func (t *signalTracker) record(peerID string, s sysalert.Signals) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.signals == nil {
		t.signals = map[string]sysalert.Signals{}
	}
	t.signals[peerID] = s
}

// snapshot returns a copy of the signals answered within clockMaxAge of now.
func (t *signalTracker) snapshot(now time.Time) map[string]sysalert.Signals {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make(map[string]sysalert.Signals, len(t.signals))
	for id, s := range t.signals {
		if now.Sub(s.AnsweredAt) > clockMaxAge {
			delete(t.signals, id)
			continue
		}
		out[id] = s
	}
	return out
}
