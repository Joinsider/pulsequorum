// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package aggregator

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/cluster"
	"github.com/joinsider/pulsequorum/internal/store"
)

func TestAggregatorOutcomeAndHelperCoverage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// worseTenant tie-breaker branches.
	if !worseTenant("a", deviationTenantCount{down: 2, slots: 4}, "b", deviationTenantCount{down: 1, slots: 4}, 0.25) {
		t.Fatal("higher ratio should win")
	}
	if !worseTenant("a", deviationTenantCount{down: 2, slots: 4}, "b", deviationTenantCount{down: 1, slots: 2}, 0.5) {
		t.Fatal("more down should win on equal ratio")
	}
	if !worseTenant("a", deviationTenantCount{down: 2, slots: 4}, "b", deviationTenantCount{down: 2, slots: 4}, 0.5) {
		t.Fatal("smaller tenantID should win on tie")
	}

	// prepareLeaderLocked: leader loss drops all, leader grace period waits, dropAll/dropped branches.
	a := New(Options{
		Logger:      slog.New(slog.DiscardHandler),
		LeaderGrace: 10 * time.Second,
		IsLeader:    func() bool { return false },
	})
	now := time.Unix(1000, 0)
	a.leaderSince = now.Add(-time.Minute)
	if a.prepareLeaderLocked(now, false, nil) {
		t.Fatal("non-leader should return false")
	}
	a.opts.IsLeader = func() bool { return true }
	if a.prepareLeaderLocked(now, false, nil) {
		t.Fatal("inside grace period should return false")
	}
	key := monitorKey{tenantID: "t1", monitorID: "m1"}
	w := &watch{ready: true, next: 5, m: store.Monitor{TenantID: "t1", ID: "m1", Revision: 1}}
	a.watches[key] = w
	if !a.prepareLeaderLocked(now.Add(20*time.Second), false, map[monitorKey]bool{key: true}) {
		t.Fatal("after grace should return true")
	}
	if !a.prepareLeaderLocked(now.Add(21*time.Second), true, nil) {
		t.Fatal("dropAll should return true")
	}

	// applyOneOutcomeLocked branches: stale watch skipped, EncodeCommand, Conflict/NotApplied, ctx canceled, default error.
	w = &watch{ready: true, next: 5, m: store.Monitor{TenantID: "t1", ID: "m1", Revision: 1}}
	a.watches[key] = w
	prop := pendingProposal{key: key, rev: 1, k: 5, from: store.StatusUp, to: store.StatusDown}
	if !a.applyOneOutcomeLocked(ctx, propOutcome{prop: pendingProposal{key: key, rev: 99, k: 5}}) {
		t.Fatal("stale rev should continue")
	}
	if !a.applyOneOutcomeLocked(ctx, propOutcome{prop: prop, err: cluster.ErrEncodeCommand}) || w.next != 6 {
		t.Fatalf("encode err should skip round, next=%d", w.next)
	}
	prop.k = 6
	if !a.applyOneOutcomeLocked(ctx, propOutcome{prop: prop, err: errors.New("transient")}) || w.next != 7 {
		t.Fatalf("default err should advance round, next=%d", w.next)
	}
	prop.k = 7
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if a.applyOneOutcomeLocked(cctx, propOutcome{prop: prop, err: errors.New("ctx")}) {
		t.Fatal("canceled ctx should stop applying outcomes")
	}
	if !a.applyOneOutcomeLocked(ctx, propOutcome{prop: prop, err: store.ErrConflict}) || w.ready {
		t.Fatal("conflict should drop watch")
	}
	// applyProposals with canceled ctx returns empty.
	if out := a.applyProposals(cctx, []pendingProposal{prop}); len(out) != 0 {
		t.Fatalf("expected 0 outcomes on canceled ctx, got %d", len(out))
	}

	// Reevaluate non-positive interval / empty range.
	if got := Reevaluate(store.Monitor{IntervalSeconds: 0}, store.StatusUp, 0, 1000, nil, nil, nil); len(got) != 0 {
		t.Fatalf("expected empty reevaluate, got %v", got)
	}

	// skipStalledRounds, skipMaintenanceSlot, and stepWatchLocked maintenance/paused drop branches.
	wMaint := &watch{ready: true, next: 0, intervalMs: 1000, m: store.Monitor{TenantID: "t1", ID: "m1", IntervalSeconds: 1}, t: &tracker{status: store.StatusUp}}
	skipStalledRounds(wMaint, 100_000, false)
	if wMaint.next == 0 {
		t.Fatal("expected stalled round skipped forward")
	}
	aMaint := New(Options{
		Logger:      slog.New(slog.DiscardHandler),
		Maintenance: func(store.Monitor, time.Time) bool { return true },
	})
	if !aMaint.skipMaintenanceSlot(wMaint, wMaint.next, false) || wMaint.t.status != store.StatusMaintenance {
		t.Fatalf("expected maintenance skip, status=%s", wMaint.t.status)
	}
	if _, done, _ := aMaint.stepWatchLocked(ctx, key, wMaint, 200_000, nil, false); done {
		t.Log("stepWatchLocked completed round")
	}
	wPaused := &watch{ready: true, next: 1, intervalMs: 1000, m: store.Monitor{TenantID: "t1", ID: "m2", IntervalSeconds: 1}, t: &tracker{status: store.StatusPaused}}
	aNoMaint := New(Options{Logger: slog.New(slog.DiscardHandler)})
	if _, done, _ := aNoMaint.stepWatchLocked(ctx, monitorKey{tenantID: "t1", monitorID: "m2"}, wPaused, 20_000, nil, false); !done || wPaused.ready {
		t.Fatal("paused watch should be dropped")
	}
}
