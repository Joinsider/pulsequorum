// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package probegw

import (
	"cmp"
	"context"
	"slices"

	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/pki"
	"github.com/joinsider/pulsequorum/internal/store"
)

// maxRevokedVoters bounds the list sent to a probe, newest first.
const maxRevokedVoters = 256

// revocationStream adds the removed voters to the next response whenever the
// list has changed (ADR 0049).
type revocationStream struct {
	pb.ProbeService_SubscribeServer
	srv    *Server
	caller pki.Identity
	sent   []store.RevokedNode
}

// Send is only called from the goroutine of the subscription.
func (r *revocationStream) Send(resp *pb.SubscribeResponse) error {
	revoked := r.srv.revokedVoters(r.Context(), r.caller)
	if len(revoked) > 0 && !slices.Equal(revoked, r.sent) {
		for _, n := range revoked {
			resp.RevokedVoters = append(resp.RevokedVoters, &pb.RevokedVoter{NodeId: n.NodeID, RevokedMs: n.RevokedMs})
		}
		r.sent = revoked
	}
	return r.ProbeService_SubscribeServer.Send(resp)
}

// revokedVoters returns the removed voters. Revocations from before command
// level 17 do not tell the role. They could be private probes of a tenant, so
// only probes of the operator learn those IDs.
func (s *Server) revokedVoters(ctx context.Context, caller pki.Identity) []store.RevokedNode {
	nodes, err := s.opts.State.ListRevokedNodes(ctx)
	if err != nil {
		s.log.Warn("reading removed voters failed", "err", err)
		return nil
	}
	nodes = slices.DeleteFunc(nodes, func(n store.RevokedNode) bool {
		return n.Role != store.NodeRoleVoter && (n.Role != "" || caller.TenantID != "")
	})
	slices.SortFunc(nodes, func(a, b store.RevokedNode) int {
		return cmp.Or(cmp.Compare(b.RevokedMs, a.RevokedMs), cmp.Compare(a.NodeID, b.NodeID))
	})
	return nodes[:min(len(nodes), maxRevokedVoters)]
}
