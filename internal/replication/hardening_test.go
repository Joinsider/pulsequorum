// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package replication

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"

	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/store"
)

func TestGetWatermarksOwnFirstDropsOversizedAndCapsSize(t *testing.T) {
	t.Parallel()
	m := newFakeMetrics("own-inc")
	ctx := context.Background()
	if _, err := m.InsertHeartbeats(ctx, []store.Heartbeat{makeHB("self", "own-inc", 1)}); err != nil {
		t.Fatalf("insert own: %v", err)
	}
	if err := m.AdvanceStreamPosition(ctx, store.StreamPosition{NodeID: "bad", Incarnation: strings.Repeat("x", maxIncarnationBytes+1), Seq: 5}); err != nil {
		t.Fatalf("insert oversized: %v", err)
	}
	// Seed enough valid positions with 120-byte node IDs and 60-byte incarnations to exceed 3 MiB.
	for i := range 20000 {
		node := fmt.Sprintf("n-%05d-%s", i, strings.Repeat("a", 100))
		inc := fmt.Sprintf("i-%05d-%s", i, strings.Repeat("b", 50))
		if err := m.AdvanceStreamPosition(ctx, store.StreamPosition{NodeID: node, Incarnation: inc, Seq: 1}); err != nil {
			t.Fatalf("seed pos: %v", err)
		}
	}
	srv := &Server{NodeID: "self", Metrics: m, identity: fixedIdentity("peer")}
	resp, err := srv.GetWatermarks(ctx, &pb.GetWatermarksRequest{})
	if err != nil {
		t.Fatalf("GetWatermarks: %v", err)
	}
	if len(resp.GetPositions()) == 0 {
		t.Fatal("expected positions")
	}
	if first := resp.GetPositions()[0]; first.GetNodeId() != "self" || first.GetIncarnation() != "own-inc" {
		t.Fatalf("first watermark = %+v, want self/own-inc", first)
	}
	if proto.Size(resp) > maxWatermarksBytes {
		t.Fatalf("watermarks size %d exceeds %d", proto.Size(resp), maxWatermarksBytes)
	}
	for _, p := range resp.GetPositions() {
		if len(p.GetIncarnation()) > maxIncarnationBytes {
			t.Fatalf("oversized incarnation leaked: len=%d", len(p.GetIncarnation()))
		}
	}
}

func TestCatchUpSkipsOversizedIncAndRevokedNodes(t *testing.T) {
	t.Parallel()
	m := newFakeMetrics("inc-a")
	r := New(Options{
		NodeID:        "a",
		Metrics:       m,
		Peers:         func() []Peer { return nil },
		Dial:          func(string) (*grpc.ClientConn, error) { return nil, errors.New("unused") },
		Now:           time.Now,
		IsRevokedNode: func(_ context.Context, nodeID string) bool { return nodeID == "revoked" },
	})
	w := newWorker(r, Peer{ID: "b", Address: "unused"}, func() {})
	client := &stubCatchUpClient{
		wm: &pb.GetWatermarksResponse{Positions: []*pb.StreamPosition{
			{NodeId: "revoked", Incarnation: "inc-1", Seq: 1},
			{NodeId: "wide", Incarnation: strings.Repeat("i", maxIncarnationBytes+1), Seq: 1},
			{NodeId: "ok", Incarnation: "inc-2", Seq: 1},
		}},
	}
	if err := w.catchUp(context.Background(), client); err != nil {
		t.Fatalf("catchUp: %v", err)
	}
	if strings.Join(client.fetched, ",") != "ok" {
		t.Fatalf("fetched = %v, want [ok]", client.fetched)
	}
}

func TestRejectReasonOversizedKeys(t *testing.T) {
	t.Parallel()
	h := makeHB("n1", "inc-1", 1)
	h.NodeID = strings.Repeat("n", maxNodeIDBytes+1)
	if rejectReason(h, "self", "own") == "" {
		t.Fatal("expected oversized NodeID to be rejected")
	}
	h = makeHB("n1", strings.Repeat("i", maxIncarnationBytes+1), 1)
	if rejectReason(h, "self", "own") == "" {
		t.Fatal("expected oversized Incarnation to be rejected")
	}
}
