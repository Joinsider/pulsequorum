// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package sqlite

import (
	"context"
	"strings"
	"testing"

	"github.com/joinsider/pulsequorum/internal/store"
)

func TestStreamPositionHelpersAndOpenPrunesOversized(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	m, err := OpenMetrics(ctx, dir, MetricsOptions{})
	if err != nil {
		t.Fatalf("OpenMetrics: %v", err)
	}

	if seq, found, err := m.StreamPosition(ctx, "p1", "inc-1"); err != nil || found || seq != 0 {
		t.Fatalf("missing StreamPosition = (%d, %v, %v), want (0, false, nil)", seq, found, err)
	}
	if has, err := m.StreamHasHeartbeats(ctx, "p1", "inc-1"); err != nil || has {
		t.Fatalf("StreamHasHeartbeats empty = (%v, %v), want (false, nil)", has, err)
	}

	if err := m.AdvanceStreamPosition(ctx, store.StreamPosition{NodeID: "p1", Incarnation: "inc-empty", Seq: 5}); err != nil {
		t.Fatalf("AdvanceStreamPosition empty: %v", err)
	}
	if _, err := m.InsertHeartbeats(ctx, []store.Heartbeat{
		{NodeID: "p1", Incarnation: "inc-1", Seq: 1, TenantID: "t1", MonitorID: "m1", TsMs: 1000, Status: store.CheckUp, Details: []byte("{}")},
		{NodeID: "p1", Incarnation: "inc-1", Seq: 2, TenantID: "t1", MonitorID: "m1", TsMs: 2000, Status: store.CheckUp, Details: []byte("{}")},
		{NodeID: "p1", Incarnation: "inc-1", Seq: 4, TenantID: "t1", MonitorID: "m1", TsMs: 3000, Status: store.CheckUp, Details: []byte("{}")},
	}); err != nil {
		t.Fatalf("InsertHeartbeats: %v", err)
	}

	if seq, found, err := m.StreamPosition(ctx, "p1", "inc-1"); err != nil || !found || seq != 2 {
		t.Fatalf("StreamPosition = (%d, %v, %v), want (2, true, nil)", seq, found, err)
	}
	if has, err := m.StreamHasHeartbeats(ctx, "p1", "inc-1"); err != nil || !has {
		t.Fatalf("StreamHasHeartbeats non-empty = (%v, %v), want (true, nil)", has, err)
	}
	seqs, more, err := m.StreamSeqsAfter(ctx, "p1", "inc-1", 0, 2, 1)
	if err != nil || !more || len(seqs) != 1 || seqs[0] != 1 {
		t.Fatalf("StreamSeqsAfter = (%v, %v, %v), want ([1], true, nil)", seqs, more, err)
	}
	nodePos, err := m.NodeStreamPositions(ctx, "p1")
	if err != nil || len(nodePos) != 2 {
		t.Fatalf("NodeStreamPositions = (%+v, %v), want 2 entries", nodePos, err)
	}
	if err := m.DeleteStreamPosition(ctx, "p1", "inc-empty"); err != nil {
		t.Fatalf("DeleteStreamPosition: %v", err)
	}
	if nodePos, err := m.NodeStreamPositions(ctx, "p1"); err != nil || len(nodePos) != 1 {
		t.Fatalf("after delete NodeStreamPositions = (%+v, %v), want 1 entry", nodePos, err)
	}

	oversized := strings.Repeat("i", maxStreamIncarnationBytes+5)
	if err := m.AdvanceStreamPosition(ctx, store.StreamPosition{NodeID: "p1", Incarnation: oversized, Seq: 9}); err != nil {
		t.Fatalf("AdvanceStreamPosition oversized: %v", err)
	}
	if err := m.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	reopened, err := OpenMetrics(ctx, dir, MetricsOptions{})
	if err != nil {
		t.Fatalf("reopen OpenMetrics: %v", err)
	}
	defer func() { _ = reopened.Close() }()
	if _, found, err := reopened.StreamPosition(ctx, "p1", oversized); err != nil || found {
		t.Fatalf("oversized stream position survived OpenMetrics: found=%v err=%v", found, err)
	}
	if seq, found, err := reopened.StreamPosition(ctx, "p1", "inc-1"); err != nil || !found || seq != 2 {
		t.Fatalf("valid stream position lost: seq=%d found=%v err=%v", seq, found, err)
	}
}
