// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package aggregator

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/cluster"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/store"
)

func TestWatchAddStripsDetailsAndCollapsesSlot(t *testing.T) {
	t.Parallel()
	w := &watch{}
	w.configure(store.Monitor{TenantID: "t1", ID: "m1", IntervalSeconds: 60, TimeoutSeconds: 10, Retries: 1, RecoveryThreshold: 1, Revision: 1}, time.Second, defaultReportDelay)
	w.hbs = map[slotKey]store.Heartbeat{}
	w.ready = true
	w.next = 10

	base := w.start(10)
	for i := range 1000 {
		w.add(store.Heartbeat{
			NodeID: "n1", Incarnation: "i1", Seq: uint64(i + 1),
			TsMs: base + int64(i%50), Status: store.CheckUp,
			Details: json.RawMessage(`{"huge":"payload"}`),
		})
	}
	if len(w.hbs) != 1 {
		t.Fatalf("len(w.hbs) = %d, want 1 collapsed entry per (node, slot)", len(w.hbs))
	}
	for _, hb := range w.hbs {
		if hb.Details != nil {
			t.Fatalf("expected Details stripped, got %q", hb.Details)
		}
		if hb.Seq != 1000 {
			t.Fatalf("expected newest seq kept, got %d", hb.Seq)
		}
	}
	// Future slot far past lookback is ignored when ready.
	w.add(store.Heartbeat{NodeID: "n1", Incarnation: "i1", Seq: 9999, TsMs: w.start(100), Status: store.CheckUp})
	if len(w.hbs) != 1 {
		t.Fatalf("far future slot buffered: len=%d", len(w.hbs))
	}
}

func TestObserveOverflowMarksMonitorForRebuild(t *testing.T) {
	t.Parallel()
	r := newRig(t, doc(0, 1, false))
	for range observeQueueSize {
		r.a.Observe([]store.Heartbeat{{TenantID: "t1", MonitorID: "filler"}})
	}
	r.a.Observe([]store.Heartbeat{{TenantID: cluster.DefaultTenantID, MonitorID: "m1"}})

	r.a.dropMu.Lock()
	dropped := r.a.droppedMonitors[monitorKey{cluster.DefaultTenantID, "m1"}]
	r.a.dropMu.Unlock()
	if !dropped {
		t.Fatal("expected dropped monitor recorded on queue overflow")
	}
}

type lockCheckApplier struct {
	a        *Aggregator
	unlocked bool
	calls    int
}

func (l *lockCheckApplier) Apply(context.Context, *pb.Command) (cluster.ApplyResult, error) {
	l.calls++
	if l.a.mu.TryLock() {
		l.unlocked = true
		l.a.mu.Unlock()
	}
	return cluster.ApplyResult{}, nil
}

func TestStepAppliesOutsideLockAndCapsPerTenant(t *testing.T) {
	t.Parallel()
	r := newRig(t, doc(0, 1, false))
	r.registry = r.nodes("n1")
	lc := &lockCheckApplier{a: r.a}
	r.rec.inner = lc

	var monitors []store.Monitor
	for i := range 25 {
		id := fmt.Sprintf("m-%02d", i)
		m := store.Monitor{
			TenantID: "default", ID: id, Name: id, Type: "http",
			IntervalSeconds: 10, TimeoutSeconds: 5, Retries: 0, RecoveryThreshold: 1,
			ConsensusPolicy: "majority", Assignment: store.Assignment{Mode: "all"}, Revision: 1,
		}
		if err := r.f.state.Update(r.f.ctx, func(tx store.StateTx) error {
			return tx.PutMonitor(r.f.ctx, m, 0)
		}); err != nil {
			t.Fatal(err)
		}
		monitors = append(monitors, m)
	}
	r.a.Sync(monitors)
	base := r.now.UnixMilli()
	r.now = time.UnixMilli(base + 20_000)
	for i, m := range monitors {
		w := r.a.watches[monitorKey{m.TenantID, m.ID}]
		k := w.slotOf(base)
		if _, err := r.f.metrics.InsertHeartbeats(r.f.ctx, []store.Heartbeat{
			{NodeID: "n1", Incarnation: "i1", Seq: uint64(i + 1), TenantID: "default", MonitorID: m.ID, TsMs: w.start(k) + 10, Status: store.CheckUp, Details: []byte("{}")},
		}); err != nil {
			t.Fatal(err)
		}
	}
	r.a.step(r.f.ctx)
	if !lc.unlocked {
		t.Fatal("Cluster.Apply ran while Aggregator.mu was held")
	}
	if lc.calls != maxProposalsPerTenantPerStep {
		t.Fatalf("Apply calls = %d, want capped at %d", lc.calls, maxProposalsPerTenantPerStep)
	}
}

func TestReevaluateGapCollapsesSlotsAndStripsDetails(t *testing.T) {
	t.Parallel()
	r := newRig(t, doc(0, 1, false))
	r.registry = r.nodes("n1")
	m := store.Monitor{
		TenantID: "default", ID: "m-gap", Name: "m-gap", Type: "http",
		IntervalSeconds: 10, TimeoutSeconds: 5, Retries: 0, RecoveryThreshold: 1,
		ConsensusPolicy: "majority", Assignment: store.Assignment{Mode: "all"}, Revision: 1,
	}
	w := &watch{}
	w.configure(m, time.Second, defaultReportDelay)
	slot0 := w.start(0)
	// Two redundant heartbeats in slot 0 (older UP, newer DOWN) with large details.
	// Newer DOWN must win, yielding a single DOWN change.
	if _, err := r.f.metrics.InsertHeartbeats(r.f.ctx, []store.Heartbeat{
		{NodeID: "n1", Incarnation: "i1", Seq: 1, TenantID: "default", MonitorID: m.ID, TsMs: slot0 + 10, Status: store.CheckUp, Details: json.RawMessage(`{"pad":"old"}`)},
		{NodeID: "n1", Incarnation: "i1", Seq: 2, TenantID: "default", MonitorID: m.ID, TsMs: slot0 + 20, Status: store.CheckDown, Message: "boom", Details: json.RawMessage(`{"pad":"new"}`)},
	}); err != nil {
		t.Fatal(err)
	}
	loaded, err := r.a.loadHeartbeats(r.f.ctx, m.TenantID, m.ID, slot0-10_000, slot0+20_000)
	if err != nil {
		t.Fatalf("loadHeartbeats: %v", err)
	}
	for _, hb := range loaded {
		if hb.Details != nil {
			t.Fatalf("loadHeartbeats kept Details: %q", hb.Details)
		}
	}
	changes, err := r.a.ReevaluateGap(r.f.ctx, m, store.StatusUp, slot0, slot0+10_000)
	if err != nil {
		t.Fatalf("ReevaluateGap: %v", err)
	}
	if len(changes) != 1 || changes[0].Status != store.StatusDown {
		t.Fatalf("ReevaluateGap changes = %+v, want single DOWN change", changes)
	}
}
