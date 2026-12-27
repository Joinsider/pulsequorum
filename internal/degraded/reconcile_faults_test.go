// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package degraded

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/aggregator"
	"github.com/joinsider/pulsequorum/internal/alert"
	"github.com/joinsider/pulsequorum/internal/cluster"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/replication"
	"github.com/joinsider/pulsequorum/internal/store"
)

var errRjFault = errors.New("injected fault")

// rjFaultState fails the reads whose error field is set.
type rjFaultState struct {
	*rjState
	tenantsErr, monitorsErr, monitorErr, historyErr, outboxErr, lastIssuedErr, openErr error
}

func (f *rjFaultState) ListTenants(ctx context.Context) ([]store.Tenant, error) {
	if f.tenantsErr != nil {
		return nil, f.tenantsErr
	}
	return f.rjState.ListTenants(ctx)
}

func (f *rjFaultState) ListMonitors(ctx context.Context, tenant string, q store.MonitorQuery) (store.MonitorPage, error) {
	if f.monitorsErr != nil {
		return store.MonitorPage{}, f.monitorsErr
	}
	return f.rjState.ListMonitors(ctx, tenant, q)
}

func (f *rjFaultState) GetMonitor(ctx context.Context, tenant, id string) (store.Monitor, error) {
	if f.monitorErr != nil {
		return store.Monitor{}, f.monitorErr
	}
	return f.rjState.GetMonitor(ctx, tenant, id)
}

func (f *rjFaultState) StatusHistory(ctx context.Context, tenant, id string, from, to int64) ([]store.StatusChange, error) {
	if f.historyErr != nil {
		return nil, f.historyErr
	}
	return f.rjState.StatusHistory(ctx, tenant, id, from, to)
}

func (f *rjFaultState) GetAlert(ctx context.Context, key, channel string) (store.AlertDelivery, error) {
	if f.outboxErr != nil {
		return store.AlertDelivery{}, f.outboxErr
	}
	return f.rjState.GetAlert(ctx, key, channel)
}

func (f *rjFaultState) LastIssuedAt(ctx context.Context) (int64, error) {
	if f.lastIssuedErr != nil {
		return 0, f.lastIssuedErr
	}
	return f.rjState.LastIssuedAt(ctx)
}

func (f *rjFaultState) ListOpenUnconfirmedAlerts(ctx context.Context, limit int) ([]store.UnconfirmedAlert, error) {
	if f.openErr != nil {
		return nil, f.openErr
	}
	return f.rjState.ListOpenUnconfirmedAlerts(ctx, limit)
}

// rjFaultMetrics fails the node-local log operations whose error field is set
// and calls onPrune after each prune.
type rjFaultMetrics struct {
	*rjMetrics
	pruneErr, listErr, markErr error
	// pruneCount, if set, is the number of rows a prune reports deleted.
	pruneCount int64
	onPrune    func()
}

func (m *rjFaultMetrics) PruneDegradedAlerts(ctx context.Context, beforeMs int64) (int64, error) {
	n, err := m.rjMetrics.PruneDegradedAlerts(ctx, beforeMs)
	if m.onPrune != nil {
		m.onPrune()
	}
	if m.pruneErr != nil {
		return 0, m.pruneErr
	}
	if m.pruneCount > 0 {
		return m.pruneCount, nil
	}
	return n, err
}

func (m *rjFaultMetrics) ListUnreportedDegradedAlerts(ctx context.Context, limit int) ([]store.DegradedAlert, error) {
	if m.listErr != nil {
		return nil, m.listErr
	}
	return m.rjMetrics.ListUnreportedDegradedAlerts(ctx, limit)
}

func (m *rjFaultMetrics) MarkDegradedAlertsReported(ctx context.Context, ids []int64) error {
	if m.markErr != nil {
		return m.markErr
	}
	return m.rjMetrics.MarkDegradedAlertsReported(ctx, ids)
}

// rjCommandsOf counts the commands for which has reports true.
func rjCommandsOf(cmds []*pb.Command, has func(*pb.Command) bool) int {
	n := 0
	for _, c := range cmds {
		if has(c) {
			n++
		}
	}
	return n
}

func isSetSystemAlert(c *pb.Command) bool  { return c.GetSetSystemAlert() != nil }
func isSetMonitorState(c *pb.Command) bool { return c.GetSetMonitorState() != nil }
func isRecordHistory(c *pb.Command) bool   { return c.GetRecordMonitorHistory() != nil }
func isResolveAlerts(c *pb.Command) bool   { return c.GetResolveUnconfirmedAlerts() != nil }
func isReportAlerts(c *pb.Command) bool    { return c.GetReportDegradedAlerts() != nil }

// ---------------------------------------------------------------- Run loops

func TestReporterRunReportsUntilCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	metrics := &rjFaultMetrics{
		rjMetrics: &rjMetrics{unreported: []store.DegradedAlert{{ID: 1, MonitorID: "m1", ChannelID: "ch", Status: "UP"}}},
		onPrune:   cancel, // the first tick prunes, then the run stops
	}
	prop := &rjProposer{}
	r := NewReporter(ReporterOptions{
		NodeID: testNode, Detector: func() State { return State{} }, LeaderID: func() string { return "node-b" },
		CaughtUp: func() bool { return true }, CommandLevel: rjCmdLevel(cluster.DegradedCommandLevel),
		Proposer: prop, Metrics: metrics, Interval: time.Millisecond, Now: func() time.Time { return rjBase }, Logger: rjLogger(),
	})
	r.Run(ctx)

	if len(metrics.pruned) != 1 {
		t.Errorf("pruned %d times, want once on the first tick", len(metrics.pruned))
	}
	if got := rjCommandsOf(prop.all(), isReportAlerts); got != 1 {
		t.Errorf("%d report commands, want 1", got)
	}
	if len(metrics.marked) != 1 {
		t.Errorf("marked %v, want the one alert", metrics.marked)
	}
}

func TestJudgeRunStopsWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	st := &rjState{}
	prop := &rjProposer{}
	j := NewJudge(JudgeOptions{
		State: st, Proposer: prop,
		// The first judged tick cancels the run; nothing is open, so nothing is proposed.
		IsLeader:     func() bool { cancel(); return true },
		CommandLevel: rjCmdLevel(cluster.DegradedCommandLevel), GapDone: func() bool { return true },
		Interval: time.Millisecond, Now: func() time.Time { return rjBase }, Logger: rjLogger(),
	})
	j.Run(ctx)
	if n := len(prop.all()); n != 0 {
		t.Errorf("%d commands, want none without open alerts", n)
	}
}

func TestGapJobRunStopsWhenCancelled(t *testing.T) {
	rig := newRjGapRig(t, rjMonitor("m1", store.StatusUp, rjBase.Add(-10*time.Hour)))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	rig.job.Run(ctx)
	if rig.job.Done() {
		t.Error("Done() = true after a cancelled run as non-leader, want false")
	}
	if len(rig.reeval.requests) != 0 || len(rig.prop.all()) != 0 {
		t.Errorf("gap work done without leadership: requests %d, commands %d", len(rig.reeval.requests), len(rig.prop.all()))
	}
}

// ---------------------------------------------------------------- Reporter faults

func TestReporterFaults(t *testing.T) {
	cases := []struct {
		name         string
		metrics      rjFaultMetrics
		level        uint32
		levelErr     bool
		wantCommands int
		wantMarked   int
	}{
		{name: "prune error still reports", metrics: rjFaultMetrics{pruneErr: errRjFault}, level: 5, wantCommands: 1, wantMarked: 1},
		{name: "list error sends nothing", metrics: rjFaultMetrics{listErr: errRjFault}, level: 5},
		{name: "mark error stops after the batch", metrics: rjFaultMetrics{markErr: errRjFault}, level: 5, wantCommands: 1},
		{name: "command level error sends nothing", metrics: rjFaultMetrics{}, levelErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			metrics := tc.metrics
			metrics.rjMetrics = &rjMetrics{unreported: []store.DegradedAlert{{ID: 1, MonitorID: "m1", ChannelID: "ch", Status: "UP"}}}
			prop := &rjProposer{}
			level := rjCmdLevel(tc.level)
			if tc.levelErr {
				level = func(context.Context) (uint32, error) { return 0, errRjFault }
			}
			r := NewReporter(ReporterOptions{
				NodeID: testNode, Detector: func() State { return State{} }, LeaderID: func() string { return "node-b" },
				CaughtUp: func() bool { return true }, CommandLevel: level,
				Proposer: prop, Metrics: &metrics, Now: func() time.Time { return rjBase }, Logger: rjLogger(),
			})
			r.tick(t.Context())
			if got := len(prop.all()); got != tc.wantCommands {
				t.Errorf("%d commands, want %d", got, tc.wantCommands)
			}
			if got := len(metrics.marked); got != tc.wantMarked {
				t.Errorf("marked %d alerts, want %d", got, tc.wantMarked)
			}
		})
	}
}

// ---------------------------------------------------------------- Judge faults

func TestJudgeGatesHoldVerdicts(t *testing.T) {
	cases := []struct {
		name    string
		gapDone func() bool
		level   func(context.Context) (uint32, error)
	}{
		{name: "gap job not done", gapDone: func() bool { return false }, level: rjCmdLevel(5)},
		{name: "level below degraded commands", gapDone: func() bool { return true }, level: rjCmdLevel(4)},
		{name: "level read fails", gapDone: func() bool { return true }, level: func(context.Context) (uint32, error) { return 0, errRjFault }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			since := rjBase.Add(-time.Hour)
			st := &rjState{
				monitors: []store.Monitor{rjMonitor("m1", store.StatusUp, rjBase.Add(-2*time.Hour))},
				open:     []store.UnconfirmedAlert{rjAlert("node-a", 1, "m1", "DOWN", since, alert.LocalOutcomeSent)},
			}
			prop := &rjProposer{}
			j := NewJudge(JudgeOptions{
				State: st, Proposer: prop, IsLeader: func() bool { return true },
				CommandLevel: tc.level, GapDone: tc.gapDone, Now: func() time.Time { return rjBase }, Logger: rjLogger(),
			})
			j.tick(t.Context())
			if n := len(prop.all()); n != 0 {
				t.Errorf("%d commands, want none while the gate holds", n)
			}
		})
	}
}

func TestJudgeListErrorProposesNothing(t *testing.T) {
	st := &rjFaultState{rjState: &rjState{}, openErr: errRjFault}
	prop := &rjProposer{}
	j := NewJudge(JudgeOptions{
		State: st, Proposer: prop, IsLeader: func() bool { return true },
		CommandLevel: rjCmdLevel(5), Now: func() time.Time { return rjBase }, Logger: rjLogger(),
	})
	j.tick(t.Context())
	if n := len(prop.all()); n != 0 {
		t.Errorf("%d commands after a list error, want none", n)
	}
}

func TestJudgeNotLeaderForgetsEpisodes(t *testing.T) {
	prop := &rjProposer{}
	leader := true
	j := NewJudge(JudgeOptions{
		State: &rjState{}, Proposer: prop, IsLeader: func() bool { return leader },
		CommandLevel: rjCmdLevel(5), Now: func() time.Time { return rjBase }, Logger: rjLogger(),
	})
	key := episodeKey{nodeID: "node-a", channelID: "ch", tenantID: testTenant, monitorID: "m1"}
	j.falseDown[key] = true
	leader = false
	j.tick(t.Context())
	if len(j.falseDown) != 0 {
		t.Errorf("episode memory %v kept after losing leadership, want none", j.falseDown)
	}
}

func TestJudgeResolveErrorKeepsEpisodeMemory(t *testing.T) {
	since := rjBase.Add(-time.Hour)
	st := &rjState{
		monitors: []store.Monitor{rjMonitor("m1", store.StatusUp, rjBase.Add(-2*time.Hour))},
		open:     []store.UnconfirmedAlert{rjAlert("node-a", 1, "m1", "DOWN", since, alert.LocalOutcomeSent)},
	}
	prop := &rjProposer{fail: func(*pb.Command) error { return errRjFault }}
	j := rjJudge(st, prop, rjBase, 0)
	j.tick(t.Context())
	if got := rjCommandsOf(prop.all(), isResolveAlerts); got != 1 {
		t.Fatalf("%d resolve commands attempted, want 1", got)
	}
	if len(j.falseDown) != 0 {
		t.Errorf("episode memory %v changed although the verdicts were not applied", j.falseDown)
	}
}

func TestJudgeDecideFaults(t *testing.T) {
	since := rjBase.Add(-time.Hour)
	cases := []struct {
		name        string
		monitor     store.Monitor
		monitorErr  error
		historyErr  error
		outboxErr   error
		confirmed   bool
		wantCommand bool
		wantVerdict string
	}{
		{name: "monitor read fails, alert stays open", monitor: rjMonitor("m1", store.StatusUp, since), monitorErr: errRjFault},
		{name: "status history fails, alert stays open", monitor: rjMonitor("m1", store.StatusUp, since), historyErr: errRjFault},
		{name: "outbox read fails, alert stays open", monitor: rjMonitor("m1", store.StatusUp, since), outboxErr: errRjFault, confirmed: true},
		{name: "zero interval is unverifiable", monitor: func() store.Monitor {
			m := rjMonitor("m1", store.StatusUp, since)
			m.IntervalSeconds = 0
			return m
		}(), wantCommand: true, wantVerdict: store.VerdictUnverifiable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := &rjFaultState{
				rjState: &rjState{
					monitors: []store.Monitor{tc.monitor},
					open:     []store.UnconfirmedAlert{rjAlert("node-a", 1, "m1", "DOWN", since, alert.LocalOutcomeSent)},
					// A confirmed DOWN reaches the outbox lookup of notify.
					history: map[string][]store.StatusChange{rjKey(testTenant, "m1"): {{SinceMs: rjMs(since), Status: store.StatusDown}}},
				},
				monitorErr: tc.monitorErr, historyErr: tc.historyErr, outboxErr: tc.outboxErr,
			}
			prop := &rjProposer{}
			rjJudgeWith(st, prop).tick(t.Context())
			cmds := prop.all()
			if !tc.wantCommand {
				if len(cmds) != 0 {
					t.Errorf("%d commands, want none: the alert must be judged later", len(cmds))
				}
				return
			}
			if len(cmds) != 1 {
				t.Fatalf("%d commands, want 1", len(cmds))
			}
			v := resolvedVerdicts(t, cmds[0])
			if len(v) != 1 || v[0].GetVerdict() != tc.wantVerdict {
				t.Errorf("verdicts %v, want one %s", v, tc.wantVerdict)
			}
		})
	}
}

// rjJudgeWith builds a leader judge over st with the gates open at rjBase.
func rjJudgeWith(st store.State, prop Proposer) *Judge {
	return NewJudge(JudgeOptions{
		State: st, Proposer: prop, IsLeader: func() bool { return true },
		CommandLevel: rjCmdLevel(cluster.DegradedCommandLevel), GapDone: func() bool { return true },
		Now: func() time.Time { return rjBase }, Logger: rjLogger(),
	})
}

// ---------------------------------------------------------------- GapJob faults

func TestGapJobSampleErrorKeepsLastSeen(t *testing.T) {
	rig := newRjGapRig(t, rjMonitor("m1", store.StatusUp, rjBase.Add(-10*time.Hour)))
	// The last command time is 10 h old; the store then fails to report the new one.
	rig.st.lastIssued = rjMs(rjBase.Add(-10 * time.Hour))
	rig.job.sample(t.Context())
	rig.job.opts.State = &rjFaultState{rjState: rig.st, lastIssuedErr: errRjFault}
	rig.st.lastIssued = rjMs(rjBase.Add(-time.Minute))
	rig.job.sample(t.Context())

	rig.lead(t)
	if len(rig.reeval.requests) != 1 {
		t.Fatalf("%d gap requests, want 1 from the 10 h old sample", len(rig.reeval.requests))
	}
	if got, want := rig.reeval.requests[0].fromMs, rjMs(rjBase.Add(-10*time.Hour)); got != want {
		t.Errorf("gap starts at %d, want the sample from before the error (%d)", got, want)
	}
}

func TestGapJobRetriesAfterFailingReads(t *testing.T) {
	cases := []struct {
		name  string
		setup func(rig *rjGapRig, fail *bool)
	}{
		{name: "command level read fails", setup: func(rig *rjGapRig, fail *bool) {
			rig.job.opts.CommandLevel = func(context.Context) (uint32, error) {
				if *fail {
					return 0, errRjFault
				}
				return cluster.DegradedCommandLevel, nil
			}
		}},
		{name: "tenant list fails", setup: func(rig *rjGapRig, fail *bool) {
			rig.job.opts.State = &faultyListState{rjFaultState: rjFaultState{rjState: rig.st}, fail: fail, tenants: true}
		}},
		{name: "monitor list fails", setup: func(rig *rjGapRig, fail *bool) {
			rig.job.opts.State = &faultyListState{rjFaultState: rjFaultState{rjState: rig.st}, fail: fail}
		}},
		{name: "re-evaluation fails", setup: func(rig *rjGapRig, fail *bool) {
			rig.job.opts.Reevaluator = &flakyReeval{rjReeval: rig.reeval, fail: fail}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rig := newRjGapRig(t, rjMonitor("m1", store.StatusUp, rjBase.Add(-10*time.Hour)))
			fail := true
			tc.setup(rig, &fail)
			*rig.leader = true
			rig.job.tick(t.Context())
			if rig.job.Done() {
				t.Fatal("Done() = true while the read or re-evaluation fails, want false")
			}
			fail = false
			rig.job.tick(t.Context())
			if !rig.job.Done() {
				t.Error("Done() = false after the failure cleared, want true")
			}
		})
	}
}

// faultyListState fails ListTenants or ListMonitors while *fail is set.
type faultyListState struct {
	rjFaultState
	fail    *bool
	tenants bool
}

func (f *faultyListState) ListTenants(ctx context.Context) ([]store.Tenant, error) {
	if f.tenants && *f.fail {
		return nil, errRjFault
	}
	return f.rjFaultState.ListTenants(ctx)
}

func (f *faultyListState) ListMonitors(ctx context.Context, tenant string, q store.MonitorQuery) (store.MonitorPage, error) {
	if !f.tenants && *f.fail {
		return store.MonitorPage{}, errRjFault
	}
	return f.rjFaultState.ListMonitors(ctx, tenant, q)
}

// flakyReeval fails ReevaluateGap while *fail is set.
type flakyReeval struct {
	*rjReeval
	fail *bool
}

func (r *flakyReeval) ReevaluateGap(ctx context.Context, m store.Monitor, from store.MonitorStatus, fromMs, toMs int64) ([]aggregator.Change, error) {
	if *r.fail {
		return nil, errRjFault
	}
	return r.rjReeval.ReevaluateGap(ctx, m, from, fromMs, toMs)
}

func TestGapJobWriteFailuresKeepJobOpen(t *testing.T) {
	cases := []struct {
		name     string
		failCmd  func(*pb.Command) bool
		wantSets int
	}{
		{name: "history write fails, current state not written", failCmd: isRecordHistory, wantSets: 0},
		{name: "state write fails", failCmd: isSetMonitorState, wantSets: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rig := newRjGapRig(t, rjMonitor("m1", store.StatusUp, rjBase.Add(-10*time.Hour)))
			down := rjBase.Add(-100 * time.Minute)
			up := rjBase.Add(-50 * time.Minute)
			rig.reeval.changes["m1"] = []aggregator.Change{
				{SinceMs: rjMs(down), Status: store.StatusDown},
				{SinceMs: rjMs(up), Status: store.StatusUp},
			}
			rig.prop.fail = func(cmd *pb.Command) error {
				if tc.failCmd(cmd) {
					return errRjFault
				}
				return nil
			}
			rig.lead(t)
			if rig.job.Done() {
				t.Error("Done() = true after a failed write, want false: the next tick retries")
			}
			if got := rjCommandsOf(rig.prop.all(), isSetMonitorState); got != tc.wantSets {
				t.Errorf("%d state writes attempted, want %d", got, tc.wantSets)
			}
		})
	}
}

func TestGapJobSkipsMonitorsThatAreNotEvaluated(t *testing.T) {
	paused := rjMonitor("paused", store.StatusUp, rjBase.Add(-10*time.Hour))
	paused.Paused = true
	maint := rjMonitor("maint", store.StatusMaintenance, rjBase.Add(-10*time.Hour))
	noInterval := rjMonitor("noint", store.StatusUp, rjBase.Add(-10*time.Hour))
	noInterval.IntervalSeconds = 0
	rig := newRjGapRig(t, paused, maint, noInterval)
	rig.lead(t)
	if !rig.job.Done() {
		t.Error("Done() = false, want true: nothing to re-evaluate")
	}
	if len(rig.reeval.requests) != 0 || len(rig.reeval.rjHandovers()) != 0 || len(rig.prop.all()) != 0 {
		t.Errorf("work done for skipped monitors: requests %d, handovers %d, commands %d",
			len(rig.reeval.requests), len(rig.reeval.rjHandovers()), len(rig.prop.all()))
	}
}

func TestGapJobCancelledContextLeavesJobOpen(t *testing.T) {
	rig := newRjGapRig(t, rjMonitor("m1", store.StatusUp, rjBase.Add(-10*time.Hour)))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	*rig.leader = true
	rig.job.tick(ctx)
	if rig.job.Done() {
		t.Error("Done() = true after a cancelled context, want false")
	}
	if len(rig.reeval.requests) != 0 {
		t.Errorf("%d gap requests after cancellation, want none", len(rig.reeval.requests))
	}
}

func TestGapJobLeadershipLostWhileAwaitingPeers(t *testing.T) {
	rig := newRjGapRig(t, rjMonitor("m1", store.StatusUp, rjBase.Add(-10*time.Hour)))
	rig.setPeers(nil, map[string]PeerView{"node-c": reachable(rjBase)})
	calls := 0
	// The first call starts the leadership; the second, in the catch-up wait, sees it lost.
	rig.job.opts.IsLeader = func() bool {
		calls++
		return calls == 1
	}
	rig.job.opts.CatchUpWait = time.Hour
	rig.job.tick(t.Context())
	if rig.job.Done() {
		t.Error("Done() = true after losing leadership, want false")
	}
	if len(rig.reeval.requests) != 0 || len(rig.prop.all()) != 0 {
		t.Errorf("gap work after losing leadership: requests %d, commands %d", len(rig.reeval.requests), len(rig.prop.all()))
	}
}

func TestGapJobRestoredAlertFailureKeepsGapDone(t *testing.T) {
	cases := []struct {
		name         string
		fail         bool
		wantAttempts int
	}{
		{name: "both steps written", fail: false, wantAttempts: 2},
		{name: "first step fails, rest skipped", fail: true, wantAttempts: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rig := newRjGapRig(t, rjMonitor("m1", store.StatusUp, rjBase.Add(-10*time.Hour)))
			rig.job.opts.Degraded = func() bool { return true }
			rig.job.opts.CommandLevel = rjCmdLevel(cluster.SystemAlertCommandLevel)
			// The node is degraded while it has no leader; this sample records it.
			rig.job.tick(t.Context())
			rig.reeval.changes["m1"] = []aggregator.Change{{SinceMs: rjMs(rjBase.Add(-30 * time.Minute)), Status: store.StatusUp}}
			if tc.fail {
				rig.prop.fail = func(cmd *pb.Command) error {
					if isSetSystemAlert(cmd) {
						return errRjFault
					}
					return nil
				}
			}
			rig.lead(t)
			if !rig.job.Done() {
				t.Error("Done() = false: a failed quorum alert does not reopen the gap job")
			}
			if got := rjCommandsOf(rig.prop.all(), isSetSystemAlert); got != tc.wantAttempts {
				t.Errorf("%d quorum commands attempted, want %d", got, tc.wantAttempts)
			}
		})
	}
}

func TestGapJobDoesNotAnnounceRestoredBelowSystemAlertLevel(t *testing.T) {
	rig := newRjGapRig(t, rjMonitor("m1", store.StatusUp, rjBase.Add(-10*time.Hour)))
	rig.job.opts.Degraded = func() bool { return true }
	rig.job.tick(t.Context())
	rig.job.opts.CommandLevel = rjCmdLevel(cluster.SystemAlertCommandLevel - 1)
	rig.lead(t)
	if !rig.job.Done() {
		t.Error("Done() = false, want true")
	}
	if got := rjCommandsOf(rig.prop.all(), isSetSystemAlert); got != 0 {
		t.Errorf("%d quorum commands below command level 6, want none", got)
	}
}

// ---------------------------------------------------------------- reachability

func TestGapJobTriggerIsSkippedWithoutPeers(t *testing.T) {
	rig := newRjGapRig(t, rjMonitor("m1", store.StatusUp, rjBase.Add(-10*time.Hour)))
	rig.job.opts.Trigger = func(string) { t.Error("Trigger called without peers") }
	rig.job.opts.Peers = nil
	rig.lead(t)
	if !rig.job.Done() {
		t.Error("Done() = false, want true without peers to wait for")
	}
}

func TestGapJobWaitsOnlyForReachablePeersThatHaveStatus(t *testing.T) {
	rig := newRjGapRig(t, rjMonitor("m1", store.StatusUp, rjBase.Add(-10*time.Hour)))
	// node-b is reachable and has caught up after the leadership start.
	rig.setPeers(
		[]replication.PeerStatus{{ID: "node-b", CaughtUpAt: rjBase.Add(time.Minute)}},
		map[string]PeerView{"node-b": reachable(rjBase)},
	)
	rig.lead(t)
	if !rig.job.Done() {
		t.Error("Done() = false, want true once the reachable peer caught up")
	}
}

func TestReachablePeersIgnoresUnansweredAndStale(t *testing.T) {
	rig := newRjGapRig(t)
	rig.setPeers(nil, map[string]PeerView{
		"fresh":  reachable(rjBase),
		"never":  {},
		"stale":  {AnsweredAt: rjBase.Add(-DefaultReachableWithin - time.Second)},
		"recent": {AnsweredAt: rjBase.Add(-time.Second)},
	})
	got := rig.job.reachablePeers()
	want := []string{"fresh", "recent"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("reachable peers %v, want %v", got, want)
	}
}

// ---------------------------------------------------------------- helpers

func TestHistoryChangeWithoutIncident(t *testing.T) {
	got := historyChange(aggregator.Change{SinceMs: 42, Status: store.StatusUp})
	want := cluster.HistoryChange{SinceMs: 42, Status: store.StatusUp}
	if got != want {
		t.Errorf("historyChange = %+v, want %+v", got, want)
	}
}

func TestJudgeDecideWaitsForSettledWindow(t *testing.T) {
	// An alert whose window is still open must not be judged, whatever its status.
	j := rjJudgeWith(&rjState{
		monitors: []store.Monitor{rjMonitor("m1", store.StatusUp, rjBase.Add(-2*time.Hour))},
	}, &rjProposer{})
	a := rjAlert("node-a", 1, "m1", "UP", rjBase.Add(-time.Minute), alert.LocalOutcomeSent)
	_, ok, err := j.decide(t.Context(), rjBase, a)
	if err != nil || ok {
		t.Errorf("decide() ok=%v err=%v, want not decided and no error", ok, err)
	}
}

func TestReporterSkipsEmptyLog(t *testing.T) {
	metrics := &rjFaultMetrics{rjMetrics: &rjMetrics{}}
	prop := &rjProposer{}
	r := NewReporter(ReporterOptions{
		NodeID: testNode, Detector: func() State { return State{} }, LeaderID: func() string { return "node-b" },
		CaughtUp: func() bool { return true }, CommandLevel: rjCmdLevel(cluster.DegradedCommandLevel),
		Proposer: prop, Metrics: metrics, Now: func() time.Time { return rjBase }, Logger: rjLogger(),
	})
	r.tick(t.Context())
	if n := len(prop.all()); n != 0 {
		t.Errorf("%d commands for an empty log, want none", n)
	}
}

func TestReporterPrunedRowsDoNotBlockReports(t *testing.T) {
	metrics := &rjFaultMetrics{rjMetrics: &rjMetrics{unreported: []store.DegradedAlert{{ID: 1, MonitorID: "m1", ChannelID: "ch", Status: "UP"}}}}
	metrics.pruneCount = 3
	prop := &rjProposer{}
	r := NewReporter(ReporterOptions{
		NodeID: testNode, Detector: func() State { return State{} }, LeaderID: func() string { return "node-b" },
		CaughtUp: func() bool { return true }, CommandLevel: rjCmdLevel(cluster.DegradedCommandLevel),
		Proposer: prop, Metrics: metrics, Now: func() time.Time { return rjBase }, Logger: rjLogger(),
	})
	r.tick(t.Context())
	if len(metrics.marked) != 1 {
		t.Errorf("marked %v after a prune of 3 rows, want the one alert", metrics.marked)
	}
}

func TestConstructorsApplyDefaults(t *testing.T) {
	r := NewReporter(ReporterOptions{})
	if r.opts.Interval != reportInterval || r.opts.Now == nil || r.opts.Logger == nil {
		t.Errorf("reporter defaults: interval %v, now nil %v, logger nil %v", r.opts.Interval, r.opts.Now == nil, r.opts.Logger == nil)
	}
	j := NewJudge(JudgeOptions{})
	if j.opts.Interval != judgeInterval || j.opts.Settle != judgeSettle || j.opts.Unit != time.Second || j.opts.Now == nil || j.opts.Logger == nil {
		t.Errorf("judge defaults: %+v", j.opts)
	}
	g := NewGapJob(GapOptions{})
	if g.opts.Tick != gapTick || g.opts.CatchUpWait != gapCatchUpWait || g.opts.MinAge != gapMinAge || g.opts.Unit != time.Second || g.opts.Now == nil || g.opts.Logger == nil {
		t.Errorf("gap job defaults: tick %v, catch-up %v, min age %v", g.opts.Tick, g.opts.CatchUpWait, g.opts.MinAge)
	}
}

func TestJudgeOrdersVerdictsByTimeNodeAndLocalID(t *testing.T) {
	t1 := rjBase.Add(-time.Hour)
	t2 := rjBase.Add(-50 * time.Minute)
	st := &rjState{
		monitors: []store.Monitor{rjMonitor("m1", store.StatusUp, rjBase.Add(-2*time.Hour))},
	}
	// Unsorted input; the verdicts must follow since, then node, then local ID.
	open := []store.UnconfirmedAlert{
		rjAlert("node-a", 1, "m1", "DOWN", t2, alert.LocalOutcomeFailed),
		rjAlert("node-b", 2, "m1", "DOWN", t1, alert.LocalOutcomeFailed),
		rjAlert("node-a", 3, "m1", "DOWN", t1, alert.LocalOutcomeFailed),
		rjAlert("node-a", 2, "m1", "DOWN", t1, alert.LocalOutcomeFailed),
	}
	j := rjJudgeWith(st, &rjProposer{})
	verdicts, _ := j.judge(t.Context(), rjBase, open)
	want := []struct {
		node  string
		local int64
	}{{"node-a", 2}, {"node-a", 3}, {"node-b", 2}, {"node-a", 1}}
	if len(verdicts) != len(want) {
		t.Fatalf("%d verdicts, want %d", len(verdicts), len(want))
	}
	for i, w := range want {
		if verdicts[i].NodeID != w.node || verdicts[i].LocalID != w.local {
			t.Errorf("verdict %d is %s/%d, want %s/%d", i, verdicts[i].NodeID, verdicts[i].LocalID, w.node, w.local)
		}
	}
}

func TestJudgeConfirmsNearestChangeAcrossSides(t *testing.T) {
	since := rjBase.Add(-time.Hour)
	before := since.Add(-10 * time.Second)
	after := since.Add(20 * time.Second)
	cases := []struct {
		name       string
		delivered  int64 // SinceMs of the change already sent to the channel
		wantNotify bool
	}{
		// The change 10 s before the alert is the nearest one: it was sent already.
		{name: "nearest before was sent", delivered: rjMs(before), wantNotify: false},
		// The change 20 s after the alert was not the match, so its send does not count.
		{name: "later change was sent", delivered: rjMs(after), wantNotify: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := &rjState{
				monitors: []store.Monitor{rjMonitor("m1", store.StatusUp, rjBase.Add(-2*time.Hour))},
				history: map[string][]store.StatusChange{rjKey(testTenant, "m1"): {
					{SinceMs: rjMs(before), Status: store.StatusDown},
					{SinceMs: rjMs(after), Status: store.StatusDown},
				}},
				outbox: map[string]bool{"ch|" + alertKey("m1", tc.delivered, store.StatusDown): true},
			}
			j := rjJudgeWith(st, &rjProposer{})
			a := rjAlert("node-a", 1, "m1", "DOWN", since, alert.LocalOutcomeSent)
			verdicts, _ := j.judge(t.Context(), rjBase, []store.UnconfirmedAlert{a})
			if len(verdicts) != 1 || verdicts[0].Verdict != store.VerdictConfirmed {
				t.Fatalf("verdicts %+v, want one confirmed", verdicts)
			}
			if verdicts[0].Notify != tc.wantNotify {
				t.Errorf("notify = %v, want %v", verdicts[0].Notify, tc.wantNotify)
			}
		})
	}
}

func TestGapJobReevaluatesMonitorsOnLaterPages(t *testing.T) {
	// One more monitor than a page holds: the one on the second page must be re-evaluated too.
	monitors := make([]store.Monitor, 0, gapPageSize+1)
	for i := range gapPageSize + 1 {
		monitors = append(monitors, rjMonitor(fmt.Sprintf("m%04d", i), store.StatusUp, rjBase.Add(-10*time.Hour)))
	}
	rig := newRjGapRig(t, monitors...)
	rig.lead(t)
	if !rig.job.Done() {
		t.Fatal("Done() = false, want true")
	}
	if got := len(rig.reeval.requests); got != gapPageSize+1 {
		t.Fatalf("%d gap requests, want one per monitor (%d)", got, gapPageSize+1)
	}
}

func TestGapJobRunTicksWhileNotLeader(t *testing.T) {
	rig := newRjGapRig(t, rjMonitor("m1", store.StatusUp, rjBase.Add(-10*time.Hour)))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	rig.job.opts.Tick = time.Millisecond
	// The first tick of Run samples while not leader and ends the run.
	rig.job.opts.IsLeader = func() bool {
		cancel()
		return false
	}
	rig.job.Run(ctx)
	if rig.job.Done() || len(rig.reeval.requests) != 0 {
		t.Errorf("Done() = %v, requests %d; want not done and no re-evaluation without leadership", rig.job.Done(), len(rig.reeval.requests))
	}
}

func TestGapJobLeadershipLostAfterReevaluationStaysOpen(t *testing.T) {
	rig := newRjGapRig(t, rjMonitor("m1", store.StatusUp, rjBase.Add(-10*time.Hour)))
	calls := 0
	// Calls: the tick starts the leadership, the monitor loop checks it, and the
	// end of the run sees it lost.
	rig.job.opts.IsLeader = func() bool {
		calls++
		return calls <= 2
	}
	rig.job.tick(t.Context())
	if rig.job.Done() {
		t.Error("Done() = true after losing leadership at the end of the run, want false")
	}
	if len(rig.reeval.requests) != 1 {
		t.Errorf("%d gap requests, want the re-evaluation that ran before the loss", len(rig.reeval.requests))
	}
}

func TestGapJobCatchUpStopsOnCancelledContext(t *testing.T) {
	rig := newRjGapRig(t, rjMonitor("m1", store.StatusUp, rjBase.Add(-10*time.Hour)))
	rig.setPeers(nil, map[string]PeerView{"node-c": reachable(rjBase)})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	rig.job.opts.CatchUpWait = time.Hour
	*rig.leader = true
	rig.job.tick(ctx)
	if rig.job.Done() || len(rig.reeval.requests) != 0 {
		t.Errorf("Done() = %v, requests %d; want the job open and nothing re-evaluated", rig.job.Done(), len(rig.reeval.requests))
	}
}
