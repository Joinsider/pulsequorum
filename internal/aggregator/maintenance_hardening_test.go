// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package aggregator

import (
	"context"
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/store"
)

func TestUnreadyWatchSkipsEpochMaintenanceInstantly(t *testing.T) {
	t.Parallel()
	r := newRig(t, doc(0, 1, false))
	r.registry = r.nodes("n1")
	r.now = time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	calls := 0
	r.a.opts.Maintenance = func(_ store.Monitor, _ time.Time) bool {
		calls++
		return true
	}
	start := time.Now()
	r.a.step(r.f.ctx)
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("step with 1970..2100 maintenance took %v", elapsed)
	}
	if calls > 100 {
		t.Fatalf("Maintenance called %d times on unready watch, want <= 100", calls)
	}
}

func TestReevaluateDropsDuplicateStatusAcrossMaintenanceAndHonorsCancel(t *testing.T) {
	t.Parallel()
	m := store.Monitor{TenantID: "t1", ID: "m1", IntervalSeconds: 10, TimeoutSeconds: 5, Retries: 0, RecoveryThreshold: 1, ConsensusPolicy: "majority"}
	base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC).UnixMilli()
	maintStart := base + 20_000
	maintEnd := base + 40_000

	hbs := make([]store.Heartbeat, 0, 10)
	for i := range 10 {
		hbs = append(hbs, store.Heartbeat{
			NodeID: "n1", Incarnation: "i1", Seq: uint64(i + 1),
			TenantID: "t1", MonitorID: "m1", TsMs: base + int64(i)*10_000 + 100, Status: store.CheckUp,
		})
	}
	changes := Reevaluate(m, store.StatusUp, base, base+100_000, hbs, []string{"n1"}, func(at time.Time) bool {
		ms := at.UnixMilli()
		return ms >= maintStart && ms < maintEnd
	})
	if len(changes) != 0 {
		t.Fatalf("expected no duplicate UP transition after maintenance, got %+v", changes)
	}

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	w := &watch{}
	w.configure(m, time.Second, defaultReportDelay)
	got := reevaluateWatch(canceledCtx, reevaluateInput{
		w: w, m: m, from: store.StatusPending, fromMs: base, toMs: base + 100_000, hbs: hbs, responsible: []string{"n1"},
	})(nil)
	if len(got) != 0 {
		t.Fatalf("expected canceled reevaluateWatch to return empty, got %+v", got)
	}
}
