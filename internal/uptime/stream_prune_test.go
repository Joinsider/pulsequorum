// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package uptime

import (
	"context"
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/store"
	"github.com/joinsider/pulsequorum/internal/store/sqlite"
)

func TestRetainPrunesEmptyStaleStreamPositions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	state, err := sqlite.OpenState(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("OpenState: %v", err)
	}
	t.Cleanup(func() { _ = state.Close() })
	metrics, err := sqlite.OpenMetrics(ctx, t.TempDir(), sqlite.MetricsOptions{})
	if err != nil {
		t.Fatalf("OpenMetrics: %v", err)
	}
	t.Cleanup(func() { _ = metrics.Close() })

	if err := state.Update(ctx, func(tx store.StateTx) error {
		return tx.PutNode(ctx, store.Node{ID: "p-active", Name: "p-active", Role: store.NodeRoleProbe, Incarnation: "cur"})
	}); err != nil {
		t.Fatalf("PutNode: %v", err)
	}
	// Seed: own empty (keep), active current empty (keep), stale empty (prune), stale non-empty (keep).
	for _, p := range []store.StreamPosition{
		{NodeID: "voter-1", Incarnation: metrics.Incarnation(), Seq: 1},
		{NodeID: "p-active", Incarnation: "cur", Seq: 2},
		{NodeID: "p-active", Incarnation: "old-empty", Seq: 3},
		{NodeID: "p-revoked", Incarnation: "rev-empty", Seq: 4},
	} {
		if err := metrics.AdvanceStreamPosition(ctx, p); err != nil {
			t.Fatalf("AdvanceStreamPosition %+v: %v", p, err)
		}
	}
	if _, err := metrics.InsertHeartbeats(ctx, []store.Heartbeat{
		{NodeID: "p-revoked", Incarnation: "rev-data", Seq: 1, TenantID: "t1", MonitorID: "m1", TsMs: time.Now().UnixMilli(), Status: store.CheckUp, Details: []byte("{}")},
	}); err != nil {
		t.Fatalf("InsertHeartbeats: %v", err)
	}

	job := NewJob(JobOptions{NodeID: "voter-1", State: state, Metrics: metrics})
	if err := job.retain(ctx, time.Now()); err != nil {
		t.Fatalf("retain: %v", err)
	}

	check := func(node, inc string, want bool) {
		t.Helper()
		_, found, err := metrics.StreamPosition(ctx, node, inc)
		if err != nil || found != want {
			t.Errorf("StreamPosition(%s, %s) found=%v err=%v, want %v", node, inc, found, err, want)
		}
	}
	check("voter-1", metrics.Incarnation(), true)
	check("p-active", "cur", true)
	check("p-active", "old-empty", false)
	check("p-revoked", "rev-empty", false)
	check("p-revoked", "rev-data", true)
}
