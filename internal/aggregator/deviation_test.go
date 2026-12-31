// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package aggregator

import (
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/cluster"
	"github.com/joinsider/pulsequorum/internal/store"
)

// ADR 0022: a slot counts for a node only if it reported and a peer reported
// UP or DEGRADED in the same slot.
func TestDeviationCountsSlotsAgainstPeers(t *testing.T) {
	r := newRig(t, doc(0, 1, false))
	r.registry = r.nodes("n1", "n2", "n3")
	for i := range int64(4) {
		r.deliver(r.slot(i)+100, r.hb("n1", i, 100, store.CheckDown), r.hb("n2", i, 100, store.CheckUp), r.hb("n3", i, 100, store.CheckUp))
	}
	want := map[string]DeviationStats{"n1": {Slots: 4, Down: 4}, "n2": {Slots: 4}, "n3": {Slots: 4}}
	if got := r.a.Deviation(0); !sameStats(got, want) {
		t.Errorf("Deviation = %v, want %v", got, want)
	}
}

// ADR 0022: a slot without any UP or DEGRADED peer is not compared; a node
// that is excluded from the consensus keeps being compared, so that its return
// can be seen.
func TestDeviationSkipsUncomparedSlotsAndKeepsExcludedNodes(t *testing.T) {
	r := newRig(t, doc(0, 1, false))
	r.registry = r.nodes("n1", "n2", "n3")
	r.a.opts.Exclude = func(id string) bool { return id == "n1" }
	// Slot 0: n1 UP, the others DOWN: n1 has no peer to compare with, the
	// others are compared with n1.
	r.deliver(r.slot(0)+100, r.hb("n1", 0, 100, store.CheckUp), r.hb("n2", 0, 100, store.CheckDown), r.hb("n3", 0, 100, store.CheckDown))
	// Slot 1: n1 DOWN, n2 and n3 UP.
	r.deliver(r.slot(1)+100, r.hb("n1", 1, 100, store.CheckDown), r.hb("n2", 1, 100, store.CheckUp), r.hb("n3", 1, 100, store.CheckUp))
	want := map[string]DeviationStats{"n1": {Slots: 1, Down: 1}, "n2": {Slots: 2, Down: 1}, "n3": {Slots: 2, Down: 1}}
	if got := r.a.Deviation(0); !sameStats(got, want) {
		t.Errorf("Deviation = %v, want %v", got, want)
	}
}

// A slot that is evaluated twice (a superseded status change replays it) is
// counted once. Slots older than the window are dropped.
func TestDeviationCountsEachSlotOnceAndExpires(t *testing.T) {
	r := newRig(t, doc(0, 1, false))
	r.registry = r.nodes("n1", "n2")
	w := &watch{m: store.Monitor{TenantID: cluster.DefaultTenantID, ID: "m1"}}
	// n2 is UP next to a DOWN n1: only n1 has a peer to compare with.
	reports := []store.Heartbeat{
		{NodeID: "n1", Status: store.CheckDown},
		{NodeID: "n2", Status: store.CheckUp},
	}
	old := r.slot(-3) // about two minutes before the fake clock
	r.a.mu.Lock()
	r.a.recordDeviation(w, -3, reports, old)
	r.a.recordDeviation(w, -3, reports, old)
	r.a.mu.Unlock()
	want := map[string]DeviationStats{"n1": {Slots: 1, Down: 1}}
	if got := r.a.Deviation(0); !sameStats(got, want) {
		t.Fatalf("Deviation after a replay = %v, want %v", got, want)
	}

	// Six minutes after the old slot, a new slot is recorded: the old one is
	// outside the five-minute window and is dropped.
	r.now = base.Add(6 * time.Minute)
	r.a.mu.Lock()
	r.a.recordDeviation(w, 2, reports, r.slot(2))
	r.a.mu.Unlock()
	if got := r.a.Deviation(0); !sameStats(got, want) {
		t.Errorf("Deviation after expiry = %v, want %v", got, want)
	}
	if len(r.a.deviations) != 1 || len(r.a.deviationSeen) != 1 {
		t.Errorf("kept %d events and %d keys, want 1 each", len(r.a.deviations), len(r.a.deviationSeen))
	}
}

func sameStats(a, b map[string]DeviationStats) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range b {
		if a[k] != v {
			return false
		}
	}
	return true
}

func TestDeviationMultiTenantExcludesWorstTenant(t *testing.T) {
	r := newRig(t, doc(0, 1, false))
	r.registry = r.nodes("n1", "n2", "n3")
	attacker := &watch{m: store.Monitor{TenantID: "attacker", ID: "m-att"}}
	victim := &watch{m: store.Monitor{TenantID: "victim", ID: "m-vic"}}
	downReports := []store.Heartbeat{
		{NodeID: "n1", Status: store.CheckDown},
		{NodeID: "n2", Status: store.CheckUp},
	}
	upReports := []store.Heartbeat{
		{NodeID: "n1", Status: store.CheckUp},
		{NodeID: "n2", Status: store.CheckUp},
	}
	r.a.mu.Lock()
	for i := range int64(10) {
		r.a.recordDeviation(attacker, i, downReports, r.slot(i))
	}
	for i := range int64(6) {
		r.a.recordDeviation(victim, i, upReports, r.slot(i))
	}
	r.a.mu.Unlock()

	got := r.a.Deviation(0)["n1"]
	if !got.MultiTenant || got.Slots != 16 || got.Down != 10 || got.OtherSlots != 6 || got.OtherDown != 0 {
		t.Fatalf("multi-tenant stats = %+v, want MultiTenant=true Slots=16 Down=10 OtherSlots=6 OtherDown=0", got)
	}
}

func TestDeviationSingleReportingTenantInMultiTenantCluster(t *testing.T) {
	t.Parallel()
	r := newRig(t, doc(0, 1, false))
	r.registry = r.nodes("n1", "n2")
	attacker := &watch{m: store.Monitor{TenantID: "attacker", ID: "m-att"}}
	victim := &watch{m: store.Monitor{TenantID: "victim", ID: "m-vic"}}
	r.a.mu.Lock()
	r.a.watches[monitorKey{"attacker", "m-att"}] = attacker
	r.a.watches[monitorKey{"victim", "m-vic"}] = victim
	downReports := []store.Heartbeat{
		{NodeID: "n1", Status: store.CheckDown},
		{NodeID: "n2", Status: store.CheckUp},
	}
	for i := range int64(8) {
		r.a.recordDeviation(attacker, i, downReports, r.slot(i))
	}
	r.a.mu.Unlock()

	got := r.a.Deviation(0)["n1"]
	if !got.MultiTenant || got.Slots != 8 || got.Down != 8 || got.OtherSlots != 0 || got.OtherDown != 0 {
		t.Fatalf("single-reporting multi-tenant stats = %+v, want MultiTenant=true Slots=8 Down=8 OtherSlots=0 OtherDown=0", got)
	}
}

func TestDeviationSaturationThrottlesPruneAndCapsTenant(t *testing.T) {
	t.Parallel()
	r := newRig(t, doc(0, 1, false))
	r.registry = r.nodes("n1", "n2")
	attacker := &watch{m: store.Monitor{TenantID: "attacker", ID: "m-att"}}
	victim := &watch{m: store.Monitor{TenantID: "victim", ID: "m-vic"}}
	downReports := []store.Heartbeat{
		{NodeID: "n1", Status: store.CheckDown},
		{NodeID: "n2", Status: store.CheckUp},
	}
	nowMs := r.now.UnixMilli()
	r.a.mu.Lock()
	r.a.watches[monitorKey{"attacker", "m-att"}] = attacker
	r.a.watches[monitorKey{"victim", "m-vic"}] = victim
	// Pre-fill attacker to maxDeviationEventsPerTenant within window and set recent prune time.
	r.a.lastDeviationPruneMs = nowMs
	for i := range maxDeviationEventsPerTenant {
		k := deviationKey{"attacker", "m-att", "n1", int64(i)}
		r.a.deviationSeen[k] = nowMs
		r.a.deviations = append(r.a.deviations, deviationEvent{startMs: nowMs, tenantID: "attacker", nodeID: "n1", down: true})
		r.a.deviationTenantCounts["attacker"]++
	}
	// Additional attacker report must NOT grow deviationSeen or trigger pruning before 1s elapses.
	r.a.recordDeviation(attacker, int64(maxDeviationEventsPerTenant+1), downReports, nowMs)
	if len(r.a.deviationSeen) != maxDeviationEventsPerTenant || len(r.a.deviations) != maxDeviationEventsPerTenant {
		r.a.mu.Unlock()
		t.Fatalf("attacker exceeded cap: seen=%d events=%d, want %d", len(r.a.deviationSeen), len(r.a.deviations), maxDeviationEventsPerTenant)
	}
	// Victim report still fits because only attacker hit the per-tenant cap.
	r.a.recordDeviation(victim, 1, downReports, nowMs)
	if got := r.a.deviationTenantCounts["victim"]; got != 1 {
		r.a.mu.Unlock()
		t.Fatalf("victim deviation count = %d, want 1", got)
	}
	r.a.mu.Unlock()
}
