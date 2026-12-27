// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package sysalert

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/cluster"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/store"
)

var errSysFault = errors.New("injected fault")

// faultState fails the reads whose name is set in broken. The names are
// "nodes", "alerts", "probeAlerts", "incs" and "cas".
type faultState struct {
	*fakeState
	broken map[string]bool
}

func (s *faultState) ListNodes(ctx context.Context) ([]store.Node, error) {
	if s.broken["nodes"] {
		return nil, errSysFault
	}
	return s.fakeState.ListNodes(ctx)
}

func (s *faultState) ListSystemAlerts(ctx context.Context, activeOnly bool) ([]store.SystemAlert, error) {
	if s.broken["alerts"] {
		return nil, errSysFault
	}
	return s.fakeState.ListSystemAlerts(ctx, activeOnly)
}

func (s *faultState) ListAllProbeAlerts(ctx context.Context, activeOnly bool) ([]store.ProbeAlert, error) {
	if s.broken["probeAlerts"] {
		return nil, errSysFault
	}
	return s.fakeState.ListAllProbeAlerts(ctx, activeOnly)
}

func (s *faultState) ListNodeIncarnations(ctx context.Context) ([]store.NodeIncarnation, error) {
	if s.broken["incs"] {
		return nil, errSysFault
	}
	return s.fakeState.ListNodeIncarnations(ctx)
}

func (s *faultState) ListClusterCAs(ctx context.Context) ([]store.ClusterCA, error) {
	if s.broken["cas"] {
		return nil, errSysFault
	}
	return s.fakeState.ListClusterCAs(ctx)
}

// faultApplier counts the proposals and fails those that fail returns an error for.
type faultApplier struct {
	inner    *fakeApplier
	attempts int
	fail     func(cmd *pb.Command) error
}

func (a *faultApplier) Apply(ctx context.Context, cmd *pb.Command) (cluster.ApplyResult, error) {
	a.attempts++
	if a.fail != nil {
		if err := a.fail(cmd); err != nil {
			return cluster.ApplyResult{}, err
		}
	}
	return a.inner.Apply(ctx, cmd)
}

// withFaults puts the failing state and applier in front of the world's collector.
func withFaults(w *world) (*faultState, *faultApplier) {
	fs := &faultState{fakeState: w.state, broken: map[string]bool{}}
	fa := &faultApplier{inner: w.applier}
	w.col.opts.State = fs
	w.col.opts.Cluster = fa
	return fs, fa
}

// TestNewAppliesDefaults checks the defaults of the collector and its thresholds.
func TestNewAppliesDefaults(t *testing.T) {
	c := New(Options{})
	if c.opts.Interval != DefaultInterval || c.opts.Now == nil || c.opts.Logger == nil {
		t.Errorf("options: interval %v, clock nil %v, logger nil %v", c.opts.Interval, c.opts.Now == nil, c.opts.Logger == nil)
	}
	want := Thresholds{
		ReplicationLag: DefaultReplicationLag, ClockSkew: DefaultClockSkew, DiskFree: DefaultDiskFree,
		WALSize: DefaultWALSize, ProbeOffline: DefaultProbeOffline,
	}
	if c.th != want {
		t.Errorf("thresholds = %+v, want the defaults %+v", c.th, want)
	}
}

// TestRunStopsWhenCancelled: a leader that loses leadership on the first
// evaluation keeps evaluating on the ticker; the run ends with its context.
func TestRunStopsWhenCancelled(t *testing.T) {
	w := newWorld(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	w.col.opts.Interval = time.Millisecond
	w.col.opts.IsLeader = func() bool {
		calls++
		if calls == 2 {
			cancel()
		}
		return false
	}
	w.col.Run(ctx)
	if calls != 2 {
		t.Errorf("evaluations = %d, want 2: one at start and one on the ticker", calls)
	}
	if len(w.applier.cmds) != 0 {
		t.Errorf("%d commands from a non-leader, want none", len(w.applier.cmds))
	}
}

// TestStateReadFailuresHoldEvaluation: while a read the evaluation needs
// fails, nothing is proposed and the stored state stays as it is; once the
// read works, the evaluation resumes and the alert is written.
func TestStateReadFailuresHoldEvaluation(t *testing.T) {
	cases := []struct {
		name   string
		broken string
		level  uint32
	}{
		{name: "command level", broken: "level", level: cluster.SystemAlertCommandLevel},
		{name: "node registry", broken: "nodes", level: cluster.SystemAlertCommandLevel},
		{name: "system alerts", broken: "alerts", level: cluster.SystemAlertCommandLevel},
		{name: "incarnations", broken: "incs", level: cluster.SystemAlertCommandLevel},
		{name: "probe alerts", broken: "probeAlerts", level: cluster.ProbeCommandLevel},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			w.level = tc.level
			fs, _ := withFaults(w)
			w.col.opts.CommandLevel = func(context.Context) (uint32, error) {
				if fs.broken["level"] {
					return 0, errSysFault
				}
				return tc.level, nil
			}
			w.state.nodes[1].Healthy = false // n2 is offline
			w.lead()

			fs.broken[tc.broken] = true
			w.steps(1)
			if len(w.applier.cmds) != 0 {
				t.Fatalf("%d commands while %s is unreadable, want none", len(w.applier.cmds), tc.name)
			}
			w.expectAlert(KindVoterOffline, "n2", false, 0)

			fs.broken[tc.broken] = false
			w.steps(1)
			w.expectAlert(KindVoterOffline, "n2", true, 0)
		})
	}
}

// TestClusterCAReadFailureKeepsOtherAlerts: without the CA list the voter
// alerts are still evaluated and written.
func TestClusterCAReadFailureKeepsOtherAlerts(t *testing.T) {
	w := newWorld(t)
	fs, _ := withFaults(w)
	fs.broken["cas"] = true
	w.state.nodes[1].Healthy = false
	w.lead()
	w.steps(1)
	w.expectAlert(KindVoterOffline, "n2", true, 0)
}

// TestRecordFailureIsRetriedNextEvaluation: a rejected alert is not recorded,
// and the next evaluation proposes it again.
func TestRecordFailureIsRetriedNextEvaluation(t *testing.T) {
	w := newWorld(t)
	_, fa := withFaults(w)
	failing := true
	attempts := 0
	fa.fail = func(cmd *pb.Command) error {
		if s := cmd.GetSetSystemAlert(); s != nil && s.GetKind() == KindVoterOffline {
			attempts++
			if failing {
				return errSysFault
			}
		}
		return nil
	}
	w.state.nodes[1].Healthy = false
	w.lead()

	w.steps(1)
	w.expectAlert(KindVoterOffline, "n2", false, 0)
	if attempts != 1 {
		t.Fatalf("voter_offline proposals = %d after the rejection, want 1", attempts)
	}

	failing = false
	w.steps(1)
	w.expectAlert(KindVoterOffline, "n2", true, 0)
	if attempts != 2 {
		t.Errorf("voter_offline proposals = %d, want 2: the retry is proposed at once", attempts)
	}
}

// TestStepDownRestartsRoundWait: a former leader that leads again waits a full
// interval before its first evaluation, like any new leadership.
func TestStepDownRestartsRoundWait(t *testing.T) {
	w := newWorld(t)
	w.state.nodes[1].Healthy = false
	w.lead()
	w.steps(1)
	w.expectAlert(KindVoterOffline, "n2", true, 0)

	w.leader = false
	w.col.Tick(context.Background())
	w.state.nodes[1].Healthy = true
	w.leader = true
	w.col.Tick(context.Background())
	w.expectAlert(KindVoterOffline, "n2", true, 0)
	w.steps(2)
	w.expectAlert(KindVoterOffline, "n2", false, 0)
}

// TestStalePeerSignalsAreNotEvaluated: a voter whose signals are older than two
// intervals gets only voter_offline; its signal alerts wait for fresh answers.
func TestStalePeerSignalsAreNotEvaluated(t *testing.T) {
	cases := []struct {
		name      string
		answeredN int // intervals before the clock at which the peer last answered
		wantAlert bool
	}{
		{name: "fresh answer", answeredN: 1, wantAlert: true},
		{name: "answer older than two intervals", answeredN: 3, wantAlert: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			w.state.nodes[1].ConnectivityImpaired = true
			w.col.opts.Peers = func() map[string]Signals {
				out := map[string]Signals{}
				for id, s := range w.peers {
					s.AnsweredAt = w.now.Add(-time.Duration(tc.answeredN) * testInterval)
					out[id] = s
				}
				return out
			}
			w.lead()
			w.steps(1)
			w.expectAlert(KindNodeImpaired, "n2", tc.wantAlert, 0)
		})
	}
}

// TestNegativeClockOffsetRaisesSkew: a peer behind the clock is as skewed as
// one ahead of it.
func TestNegativeClockOffsetRaisesSkew(t *testing.T) {
	w := newWorld(t)
	w.offsets["n2"] = -(DefaultClockSkew + time.Second).Milliseconds()
	w.lead()
	w.steps(2)
	w.expectAlert(KindClockSkew, "n2", true, 0)
}

// TestUnparsableClusterCAIsSkipped: a CA row that does not parse raises no
// expiry alert for the CA, and the evaluation goes on.
func TestUnparsableClusterCAIsSkipped(t *testing.T) {
	w := newWorld(t)
	w.state.cas = []store.ClusterCA{{CertDER: []byte("not a certificate"), CreatedMs: 1}}
	w.state.nodes[1].Healthy = false
	w.lead()
	w.steps(1)
	w.expectAlert(KindCertExpiry, SubjectCA, false, 0)
	w.expectAlert(KindVoterOffline, "n2", true, 0)
	if !strings.Contains(w.logs.String(), "parse cluster CA") {
		t.Errorf("parse failure not logged: %s", w.logs.String())
	}
}

// TestPrivateProbeWithoutHealthTimeIsIgnored: a private probe that has no
// time of its last health change is not evaluated, and a healthy private
// probe raises nothing.
func TestPrivateProbeWithoutHealthTimeIsIgnored(t *testing.T) {
	w := newWorld(t)
	w.level = cluster.ProbeCommandLevel
	w.state.nodes[3] = store.Node{ID: "p1", Role: store.NodeRoleProbe, OwnerTenantID: "t-alpha", Healthy: false}
	w.lead()
	w.steps(3)
	if _, ok := w.state.probeAlerts["p1"]; ok {
		t.Fatal("probe alert proposed for a probe without a health change time")
	}
	if n := probeCommands(w); n != 0 {
		t.Fatalf("%d probe commands for a probe without a health change time, want none", n)
	}

	w.state.nodes[3] = store.Node{ID: "p1", Role: store.NodeRoleProbe, OwnerTenantID: "t-alpha", Healthy: true, HealthChangedMs: w.now.UnixMilli()}
	w.steps(3)
	if n := probeCommands(w); n != 0 {
		t.Errorf("%d probe commands for a healthy private probe, want none", n)
	}
}

// probeCommands counts the probe alert commands and the system alert commands
// for probe_offline the applier has seen.
func probeCommands(w *world) int {
	n := 0
	for _, cmd := range w.applier.cmds {
		if cmd.GetSetProbeAlert() != nil || cmd.GetSetSystemAlert().GetKind() == KindProbeOffline {
			n++
		}
	}
	return n
}

// TestPrivateProbeAlertRetriedAfterRejection: a rejected probe alert is
// proposed again by the next evaluation.
func TestPrivateProbeAlertRetriedAfterRejection(t *testing.T) {
	w := newWorld(t)
	w.level = cluster.ProbeCommandLevel
	_, fa := withFaults(w)
	failing := true
	fa.fail = func(cmd *pb.Command) error {
		if failing && cmd.GetSetProbeAlert() != nil {
			return errSysFault
		}
		return nil
	}
	w.state.nodes[3] = store.Node{
		ID: "p1", Role: store.NodeRoleProbe, OwnerTenantID: "t-alpha", Healthy: false,
		HealthChangedMs: w.now.Add(-6 * time.Minute).UnixMilli(),
	}
	w.lead()
	w.steps(1)
	if _, ok := w.state.probeAlerts["p1"]; ok {
		t.Fatal("probe alert recorded although the proposal was rejected")
	}
	failing = false
	w.steps(1)
	if pa := w.state.probeAlerts["p1"]; !pa.Active || pa.TenantID != "t-alpha" {
		t.Fatalf("probe alert = %+v, want active for t-alpha after the retry", pa)
	}
}

// TestIncarnationRecordRejectedIsRetried: a node whose new incarnation cannot
// be recorded raises no incarnation alert; the change is recorded and alerted
// once the store takes it.
func TestIncarnationRecordRejectedIsRetried(t *testing.T) {
	w := newWorld(t)
	w.state.incs["n2"] = "inc-n2"
	w.lead()
	w.steps(1)

	_, fa := withFaults(w)
	failing := true
	fa.fail = func(cmd *pb.Command) error {
		if failing && cmd.GetRecordIncarnation() != nil {
			return errSysFault
		}
		return nil
	}
	w.peers["n2"] = withIncarnation(w.peers["n2"], "inc-n2-new")
	w.steps(1)
	if got := w.state.incs["n2"]; got != "inc-n2" {
		t.Fatalf("incarnation = %q after the rejection, want the old one", got)
	}
	if active, _ := w.alert(KindIncarnation, "n2"); active {
		t.Fatal("incarnation alert raised although the change was not recorded")
	}

	failing = false
	w.steps(1)
	if got := w.state.incs["n2"]; got != "inc-n2-new" {
		t.Fatalf("incarnation = %q after the retry, want the new one", got)
	}
	w.expectAlert(KindIncarnation, "n2", true, 1)
}

// TestIncarnationAlertWriteIsRetried: the change is recorded, but the alert
// write fails; the level is kept and written on a later tick.
func TestIncarnationAlertWriteIsRetried(t *testing.T) {
	w := newWorld(t)
	w.state.incs["n2"] = "inc-n2"
	w.lead()
	w.steps(1)

	_, fa := withFaults(w)
	failing := true
	fa.fail = func(cmd *pb.Command) error {
		if failing && cmd.GetSetSystemAlert().GetKind() == KindIncarnation {
			return errSysFault
		}
		return nil
	}
	w.peers["n2"] = withIncarnation(w.peers["n2"], "inc-n2-new")
	w.steps(1)
	if got := w.state.incs["n2"]; got != "inc-n2-new" {
		t.Fatalf("incarnation = %q, want the recorded change", got)
	}
	w.expectAlert(KindIncarnation, "n2", false, 0)

	failing = false
	w.steps(1)
	w.expectAlert(KindIncarnation, "n2", true, 1)
}

// withIncarnation returns s with another incarnation.
func withIncarnation(s Signals, inc string) Signals {
	s.Incarnation = inc
	return s
}

// withFingerprint returns s reporting fingerprint fp at index idx.
func withFingerprint(s Signals, idx uint64, fp string) Signals {
	s.FingerprintIndex, s.Fingerprint = idx, fp
	return s
}

// setFingerprints gives the voters of the world the given FSM fingerprints at index idx.
func setFingerprints(w *world, idx uint64, self string, peers map[string]string) {
	w.self.FingerprintIndex, w.self.Fingerprint = idx, self
	for id, fp := range peers {
		s := w.peers[id]
		s.FingerprintIndex, s.Fingerprint = idx, fp
		w.peers[id] = s
	}
}

// TestFingerprintMismatchWriteIsRetried: an unrecorded mismatch is proposed
// again until the store takes it.
func TestFingerprintMismatchWriteIsRetried(t *testing.T) {
	w := newWorld(t)
	setFingerprints(w, 100, "aa", map[string]string{"n2": "aa", "n3": "bb"})
	_, fa := withFaults(w)
	failing := true
	fa.fail = func(cmd *pb.Command) error {
		if failing && cmd.GetSetSystemAlert().GetKind() == KindFingerprint {
			return errSysFault
		}
		return nil
	}
	w.lead()
	w.steps(1)
	w.expectAlert(KindFingerprint, "100", false, 0)

	failing = false
	w.steps(1)
	w.expectAlert(KindFingerprint, "100", true, 0)
}

// TestFingerprintMismatchOnSeveralIndexes: each checkpoint index with
// disagreeing fingerprints is recorded once.
func TestFingerprintMismatchOnSeveralIndexes(t *testing.T) {
	w := newWorld(t)
	setFingerprints(w, 100, "aa", map[string]string{"n2": "bb"})
	// A node reports one checkpoint, so the second disagreement comes from two more peers.
	w.peers["n4"] = healthySignals("n4")
	w.peers["n4"] = withFingerprint(w.peers["n4"], 200, "cc")
	w.peers["n3"] = withFingerprint(w.peers["n3"], 200, "dd")
	w.lead()
	w.steps(1)
	w.expectAlert(KindFingerprint, "100", true, 0)
	w.expectAlert(KindFingerprint, "200", true, 0)
}
