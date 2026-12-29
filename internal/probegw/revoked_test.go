// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package probegw

import (
	"context"
	"slices"
	"testing"

	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/store"
)

type captureStream struct {
	pb.ProbeService_SubscribeServer
	got []*pb.SubscribeResponse
}

func (*captureStream) Context() context.Context { return context.Background() }

func (c *captureStream) Send(r *pb.SubscribeResponse) error {
	c.got = append(c.got, r)
	return nil
}

// TestRevokedVotersSentToProbes covers audit #59 on the voter: who learns about
// which removed node, and that the list is sent only when it changed.
func TestRevokedVotersSentToProbes(t *testing.T) {
	for _, tt := range []struct {
		tenantID string
		want     []string
	}{
		{"", []string{"unknown-1", "voter-1"}},
		{"t1", []string{"voter-1"}},
	} {
		env := newGapEnv(t, nil)
		ctx := t.Context()
		put := func(id, role string, at int64) {
			t.Helper()
			if err := env.state.Update(ctx, func(tx store.StateTx) error {
				return tx.PutRevokedNode(ctx, store.RevokedNode{NodeID: id, Role: role, RevokedMs: at})
			}); err != nil {
				t.Fatal(err)
			}
		}
		put("voter-1", store.NodeRoleVoter, 100)
		put("probe-1", store.NodeRoleProbe, 200)
		put("unknown-1", "", 300)
		out := &captureStream{}
		s := &revocationStream{ProbeService_SubscribeServer: out, srv: env.srv, caller: gapProbe("p", tt.tenantID)}
		for range 2 {
			if err := s.Send(&pb.SubscribeResponse{}); err != nil {
				t.Fatal(err)
			}
		}
		var ids []string
		for _, v := range out.got[0].GetRevokedVoters() {
			ids = append(ids, v.GetNodeId())
		}
		if !slices.Equal(ids, tt.want) {
			t.Errorf("tenant %q got %v, want %v", tt.tenantID, ids, tt.want)
		}
		if len(out.got[1].GetRevokedVoters()) != 0 {
			t.Error("an unchanged list was sent again")
		}
		put("voter-2", store.NodeRoleVoter, 400)
		if err := s.Send(&pb.SubscribeResponse{}); err != nil {
			t.Fatal(err)
		}
		if n := len(out.got[2].GetRevokedVoters()); n != len(tt.want)+1 {
			t.Errorf("changed list has %d entries", n)
		}
	}
}
