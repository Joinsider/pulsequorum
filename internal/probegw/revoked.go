// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package probegw

import (
	"cmp"
	"context"
	"slices"
	"time"

	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/pki"
	"github.com/joinsider/pulsequorum/internal/store"
)

const (
	// maxRevokedVoters bounds the removed-voter list sent to a probe, newest first.
	maxRevokedVoters = 4096
	// maxRevokedCerts bounds the revoked-serial list sent to a probe.
	maxRevokedCerts = 4096
	// revokedExpiryGrace keeps expired revocations briefly for clock skew.
	revokedExpiryGrace = 24 * time.Hour
)

// revocationStream adds removed voters and revoked certificate serials to the
// next response whenever either list has changed (ADR 0049).
type revocationStream struct {
	pb.ProbeService_SubscribeServer
	srv       *Server
	caller    pki.Identity
	sent      []store.RevokedNode
	sentCerts []store.RevokedCert
}

// Send is only called from the goroutine of the subscription.
func (r *revocationStream) Send(resp *pb.SubscribeResponse) error {
	revoked := r.srv.revokedVoters(r.Context(), r.caller)
	if len(revoked) > 0 && !slices.Equal(revoked, r.sent) {
		for _, n := range revoked {
			resp.RevokedVoters = append(resp.RevokedVoters, &pb.RevokedVoter{
				NodeId: n.NodeID, RevokedMs: n.RevokedMs, NotAfterMs: n.NotAfterMs,
			})
		}
		r.sent = revoked
	}
	certs := r.srv.revokedCerts(r.Context())
	if len(certs) > 0 && !slices.Equal(certs, r.sentCerts) {
		for _, c := range certs {
			resp.RevokedCerts = append(resp.RevokedCerts, &pb.RevokedCert{
				Serial: c.Serial, NotAfterMs: c.NotAfterMs,
			})
		}
		r.sentCerts = certs
	}
	return r.ProbeService_SubscribeServer.Send(resp)
}

func (s *Server) revokedCutoffMs() int64 {
	if s.opts.Clock == nil {
		return time.Now().UnixMilli() - revokedExpiryGrace.Milliseconds()
	}
	return s.opts.Clock().UnixMilli() - revokedExpiryGrace.Milliseconds()
}

// revokedVoters returns the non-expired removed voters. Revocations from before
// command level 17 do not tell the role. They could be private probes of a
// tenant, so only probes of the operator learn those IDs.
func (s *Server) revokedVoters(ctx context.Context, caller pki.Identity) []store.RevokedNode {
	nodes, err := s.opts.State.ListRevokedNodes(ctx)
	if err != nil {
		s.log.Warn("reading removed voters failed", "err", err)
		return nil
	}
	cutoff := s.revokedCutoffMs()
	nodes = slices.DeleteFunc(nodes, func(n store.RevokedNode) bool {
		if n.NotAfterMs > 0 && n.NotAfterMs <= cutoff {
			return true
		}
		return n.Role != store.NodeRoleVoter && (n.Role != "" || caller.TenantID != "")
	})
	slices.SortFunc(nodes, func(a, b store.RevokedNode) int {
		return cmp.Or(cmp.Compare(b.RevokedMs, a.RevokedMs), cmp.Compare(a.NodeID, b.NodeID))
	})
	return nodes[:min(len(nodes), maxRevokedVoters)]
}

// revokedCerts returns non-expired revoked certificate serials without owning
// node IDs so probes can reject revoked voter certificates without leaking
// private probe identities (ADR 0049, X-28deef2a8e).
func (s *Server) revokedCerts(ctx context.Context) []store.RevokedCert {
	certs, err := s.opts.State.ListRevokedCerts(ctx)
	if err != nil {
		s.log.Warn("reading revoked certificates failed", "err", err)
		return nil
	}
	cutoff := s.revokedCutoffMs()
	certs = slices.DeleteFunc(certs, func(c store.RevokedCert) bool {
		return c.NotAfterMs > 0 && c.NotAfterMs <= cutoff
	})
	slices.SortFunc(certs, func(a, b store.RevokedCert) int {
		return cmp.Or(cmp.Compare(b.NotAfterMs, a.NotAfterMs), cmp.Compare(a.Serial, b.Serial))
	})
	return certs[:min(len(certs), maxRevokedCerts)]
}
