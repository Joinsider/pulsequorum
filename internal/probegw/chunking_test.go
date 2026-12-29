// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package probegw

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
)

func TestSendSnapshotAndDeltasChunkByByteSize(t *testing.T) {
	t.Parallel()
	s := New(Options{
		NodeID: "v1",
		Clock:  func() time.Time { return time.Unix(100, 0) },
		Log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	})

	bigCfg := []byte(`{"x":"` + strings.Repeat("a", 1<<20) + `"}`)
	oversizedCfg := []byte(`{"x":"` + strings.Repeat("b", maxWireChunkBytes) + `"}`)
	upserts := []*pb.ProbeMonitor{
		{Id: "m1", TenantId: "t1", Type: "http", ConfigJson: bigCfg},
		{Id: "m2", TenantId: "t1", Type: "http", ConfigJson: bigCfg},
		{Id: "m-huge", TenantId: "t1", Type: "http", ConfigJson: oversizedCfg},
		{Id: "m3", TenantId: "t1", Type: "http", ConfigJson: bigCfg},
		{Id: "m4", TenantId: "t1", Type: "http", ConfigJson: bigCfg},
	}

	stream := &gapSubStream{}
	voters := []*pb.NodeInfo{{Id: "v1", AdvertiseAddr: "127.0.0.1:9000", Role: pb.NodeInfo_ROLE_VOTER}}
	if err := s.sendSnapshot(context.Background(), "p1", "inc-1", 42, upserts, voters, stream); err != nil {
		t.Fatalf("sendSnapshot: %v", err)
	}
	if len(stream.sent) < 2 {
		t.Fatalf("expected >= 2 snapshot chunks, got %d", len(stream.sent))
	}
	var gotIDs []string
	for i, msg := range stream.sent {
		if proto.Size(msg) > maxWireChunkBytes {
			t.Fatalf("snapshot chunk %d size %d exceeds %d", i, proto.Size(msg), maxWireChunkBytes)
		}
		if i == 0 && (!msg.GetFullSnapshot() || len(msg.GetVoters()) != 1) {
			t.Fatalf("first snapshot chunk missing metadata: %+v", msg)
		}
		if i > 0 && (msg.GetFullSnapshot() || len(msg.GetVoters()) != 0 || msg.GetServerTimeMs() != 0) {
			t.Fatalf("continuation chunk %d repeated metadata", i)
		}
		for _, m := range msg.GetUpserts() {
			gotIDs = append(gotIDs, m.GetId())
		}
	}
	if strings.Join(gotIDs, ",") != "m1,m2,m3,m4" {
		t.Fatalf("snapshot IDs = %v, want m1,m2,m3,m4 (m-huge skipped)", gotIDs)
	}

	// Delta chunking: > maxRemovedChunk removed IDs plus oversized & normal upserts.
	removed := make([]string, maxRemovedChunk+5)
	for i := range removed {
		removed[i] = "del-" + strings.Repeat("0", 10)
	}
	dStream := &gapSubStream{}
	if err := s.sendDeltas(context.Background(), 43, upserts, removed, voters, dStream); err != nil {
		t.Fatalf("sendDeltas: %v", err)
	}
	if len(dStream.sent) < 3 {
		t.Fatalf("expected >= 3 delta chunks, got %d", len(dStream.sent))
	}
	totalRemoved := 0
	var deltaIDs []string
	for i, msg := range dStream.sent {
		if proto.Size(msg) > maxWireChunkBytes {
			t.Fatalf("delta chunk %d size %d exceeds %d", i, proto.Size(msg), maxWireChunkBytes)
		}
		if i == 0 && (len(msg.GetVoters()) != 1 || msg.GetServerTimeMs() == 0) {
			t.Fatalf("first delta chunk missing metadata")
		}
		if i > 0 && (len(msg.GetVoters()) != 0 || msg.GetServerTimeMs() != 0) {
			t.Fatalf("delta continuation chunk %d repeated metadata", i)
		}
		if len(msg.GetRemovedMonitorIds()) > maxRemovedChunk {
			t.Fatalf("delta chunk %d has %d removed IDs > %d", i, len(msg.GetRemovedMonitorIds()), maxRemovedChunk)
		}
		totalRemoved += len(msg.GetRemovedMonitorIds())
		for _, m := range msg.GetUpserts() {
			deltaIDs = append(deltaIDs, m.GetId())
		}
	}
	if totalRemoved != len(removed) {
		t.Fatalf("total removed = %d, want %d", totalRemoved, len(removed))
	}
	if strings.Join(deltaIDs, ",") != "m1,m2,m3,m4" {
		t.Fatalf("delta IDs = %v, want m1,m2,m3,m4", deltaIDs)
	}
}
