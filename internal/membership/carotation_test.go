// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package membership

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/cluster"
	"github.com/joinsider/pulsequorum/internal/clusterpki"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/pki"
	"github.com/joinsider/pulsequorum/internal/store"
)

// caTestClusterID is the cluster of every fake CA.
const caTestClusterID = "00000000-0000-4000-8000-000000000001"

// caFixture is a cluster of three voters (v1 is the leader) with a fake Raft
// log, a fake state and a fake clock. The fake FSM applies the three CA
// commands with the transitions of store.ClusterCA; everything else the
// rotator reads is set by the tests.
type caFixture struct {
	t       *testing.T
	now     time.Time
	leader  bool
	members []cluster.Member
	revoked []store.RevokedNode
	// answers maps a Raft address to the status it answers; nil is no answer.
	answers  map[string]*pb.GetStatusResponse
	nodes    []store.Node
	sessions map[string]ProbeSessionInfo
	level    uint32
	cas      []store.ClusterCA
	issued   map[string]store.IssuedCert
	applied  []*pb.Command
	auth     *clusterpki.Authority
	rot      *CARotator
	oldFP    string
}

const caSelf = "v1"

func caAddr(id string) string { return "addr-" + id }

func newCAFixture(t *testing.T) *caFixture {
	t.Helper()
	f := &caFixture{
		t:        t,
		now:      time.Unix(1_800_000_000, 0).UTC(),
		leader:   true,
		answers:  map[string]*pb.GetStatusResponse{},
		sessions: map[string]ProbeSessionInfo{},
		level:    cluster.CommandVersion,
		issued:   map[string]store.IssuedCert{},
	}
	for _, id := range []string{caSelf, "v2", "v3"} {
		f.members = append(f.members, cluster.Member{ID: id, Address: caAddr(id), Voter: true})
		f.nodes = append(f.nodes, store.Node{ID: id, Name: "node-" + id, Role: store.NodeRoleVoter})
	}
	old := caTestCA(t, f.now)
	f.cas = []store.ClusterCA{old}
	f.oldFP = old.Fingerprint
	for _, id := range []string{caSelf, "v2", "v3"} {
		f.setStatus(id, f.oldFP, f.oldFP)
		serial := "serial-" + id
		f.issued[serial] = store.IssuedCert{Serial: serial, NodeID: id, CAFingerprint: f.oldFP, CertFingerprint: "leaf-" + id}
	}
	f.auth = &clusterpki.Authority{State: caTestState{f: f}, Cluster: caTestRaft{f}, Keyring: caTestKeys{}, Now: f.clock}
	f.rot = &CARotator{
		Raft: caTestRaft{f}, State: caTestState{f: f}, Authority: f.auth,
		Status: f.status, Self: f.self, Sessions: f.sessionsCopy, Log: slog.New(slog.DiscardHandler),
		Now: f.clock, Dwell: caDwell, RetireWait: caRetireWait,
	}
	return f
}

// caTestCA returns an active CA created at now, with a real certificate.
func caTestCA(t *testing.T, now time.Time) store.ClusterCA {
	t.Helper()
	ca, err := pki.NewCA(caTestClusterID, pki.DefaultAlgorithm, now)
	if err != nil {
		t.Fatal(err)
	}
	return store.ClusterCA{
		Fingerprint: pki.Fingerprint(ca.Cert), ClusterID: caTestClusterID, CertDER: ca.Cert.Raw,
		KeyEnc: "sealed", CreatedMs: now.UnixMilli(), State: store.CAStateActive,
	}
}

func (f *caFixture) clock() time.Time { return f.now }

func (f *caFixture) advance(d time.Duration) { f.now = f.now.Add(d) }

// setStatus makes voter id answer with the given issuer and trust bundle.
func (f *caFixture) setStatus(id, issuer string, trust ...string) {
	f.answers[caAddr(id)] = &pb.GetStatusResponse{
		NodeId: id, CertIssuerFingerprint: issuer, TrustBundleFingerprints: trust, CertSerial: "serial-" + id,
	}
}

func (f *caFixture) setUnreachable(id string) { f.answers[caAddr(id)] = nil }

func (f *caFixture) status(_ context.Context, address string) (*pb.GetStatusResponse, error) {
	st := f.answers[address]
	if st == nil {
		return nil, errors.New("unreachable")
	}
	return st, nil
}

func (f *caFixture) self(ctx context.Context) (*pb.GetStatusResponse, error) {
	return f.status(ctx, caAddr(caSelf))
}

func (f *caFixture) sessionsCopy() map[string]ProbeSessionInfo {
	out := make(map[string]ProbeSessionInfo, len(f.sessions))
	for k, v := range f.sessions {
		out[k] = v
	}
	return out
}

// addProbe registers a probe in the node registry.
func (f *caFixture) addProbe(id string, healthy bool) {
	f.nodes = append(f.nodes, store.Node{ID: id, Name: "probe-" + id, Role: store.NodeRoleProbe, Healthy: healthy})
}

// setProbeSession makes probe id connected with the given CAs.
func (f *caFixture) setProbeSession(id, issuer string, trust ...string) {
	f.sessions[id] = ProbeSessionInfo{NodeID: id, IssuerFingerprint: issuer, BundleFingerprints: trust}
}

// newFP is the fingerprint of the CA that the rotation introduced. The
// order of cas changes with the activation, so the old CA is looked up.
func (f *caFixture) newFP() string {
	for _, c := range f.cas {
		if c.Fingerprint != f.oldFP {
			return c.Fingerprint
		}
	}
	f.t.Fatal("no rotation in progress")
	return ""
}

// followTrust: every voter trusts both CAs and still has the old certificate.
func (f *caFixture) followTrust() {
	for _, id := range []string{caSelf, "v2", "v3"} {
		f.setStatus(id, f.oldFP, f.oldFP, f.newFP())
	}
}

// followIssue: every voter has a certificate of the new CA.
func (f *caFixture) followIssue() {
	for _, id := range []string{caSelf, "v2", "v3"} {
		f.setStatus(id, f.newFP(), f.oldFP, f.newFP())
	}
}

// followOld: every voter has a certificate of the old CA again.
func (f *caFixture) followOld() {
	for _, id := range []string{caSelf, "v2", "v3"} {
		f.setStatus(id, f.oldFP, f.oldFP, f.newFP())
	}
}

func (f *caFixture) rotate(t *testing.T, req *pb.RotateCARequest) (*pb.RotateCAResponse, error) {
	t.Helper()
	return f.rot.Do(context.Background(), req, &pb.Actor{Kind: pb.Actor_KIND_SYSTEM, Id: "test"})
}

func (f *caFixture) mustDo(t *testing.T, req *pb.RotateCARequest) *pb.RotateCAResponse {
	t.Helper()
	st, err := f.rotate(t, req)
	if err != nil {
		t.Fatalf("%s: %v", req.GetAction(), err)
	}
	return st
}

// startRotation runs ROTATE with the given flags.
func (f *caFixture) startRotation(t *testing.T, emergency, manual bool) {
	t.Helper()
	f.mustDo(t, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_ROTATE, Emergency: emergency, Manual: manual})
}

// activateForced runs ACTIVATE past its preconditions.
func (f *caFixture) activateForced(t *testing.T) {
	t.Helper()
	f.mustDo(t, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_ACTIVATE, Force: true})
}

func (f *caFixture) phase() pb.RotateCAResponse_Phase {
	r, err := rotationOf(f.cas)
	if err != nil {
		f.t.Fatal(err)
	}
	return r.phase
}

// peerBlockers returns the blockers without the timers of the rotation.
func peerBlockers(st *pb.RotateCAResponse) []string {
	var out []string
	for _, b := range st.GetBlockers() {
		if !strings.Contains(b, " until ") {
			out = append(out, b)
		}
	}
	return out
}

// tick runs one round of the loop on the leader.
func (f *caFixture) tick() { f.rot.tick(context.Background()) }

// caTestRaft is the Raft side of the fake cluster.
type caTestRaft struct{ f *caFixture }

func (r caTestRaft) IsLeader() bool { return r.f.leader }
func (r caTestRaft) ID() string     { return caSelf }
func (r caTestRaft) Status() cluster.Status {
	return cluster.Status{NodeID: caSelf}
}
func (r caTestRaft) Members() ([]cluster.Member, uint64, error) {
	return slices.Clone(r.f.members), 1, nil
}
func (r caTestRaft) AddNonvoter(string, string, uint64, time.Duration) (uint64, error) {
	return 0, errors.New("not used")
}
func (r caTestRaft) AddVoter(string, string, uint64, time.Duration) (uint64, error) {
	return 0, errors.New("not used")
}
func (r caTestRaft) RemoveServer(string, uint64, time.Duration) (uint64, error) {
	return 0, errors.New("not used")
}
func (r caTestRaft) Leader() (string, string) { return "", "" }

// Apply records the command and applies the CA transitions of the FSM
// (cluster/carotation.go) to the fake state.
func (r caTestRaft) Apply(_ context.Context, cmd *pb.Command) (cluster.ApplyResult, error) {
	f := r.f
	f.applied = append(f.applied, cmd)
	return cluster.ApplyResult{Err: f.fsm(cmd)}, nil
}

func (f *caFixture) fsm(cmd *pb.Command) error {
	switch p := cmd.GetPayload().(type) {
	case *pb.Command_AddClusterCa:
		if len(f.cas) > 1 {
			return &cluster.CommandError{Code: cluster.CodeConflict, Message: "a CA rotation is already in progress"}
		}
		add := p.AddClusterCa
		f.cas = append(f.cas, store.ClusterCA{
			Fingerprint: add.GetFingerprint(), ClusterID: f.cas[0].ClusterID, CertDER: add.GetCertDer(),
			KeyEnc: add.GetKeyEnc(), CreatedMs: f.now.UnixMilli(), State: store.CAStateNext,
			Emergency: add.GetEmergency(), Manual: add.GetManual(),
		})
	case *pb.Command_ActivateClusterCa:
		if len(f.cas) != 2 {
			return &cluster.CommandError{Code: cluster.CodeConflict, Message: "no rotation"}
		}
		target, other := f.cas[1], f.cas[0]
		if target.Fingerprint != p.ActivateClusterCa.GetFingerprint() {
			target, other = other, target
		}
		// Activating the new CA makes the old one previous; rolling back makes
		// the new one a next CA that was active once.
		if target.State == store.CAStateNext {
			target.State, other.State = store.CAStateActive, store.CAStatePrevious
			target.ActivatedMs = f.now.UnixMilli()
		} else {
			target.State, other.State = store.CAStateActive, store.CAStateNext
		}
		f.cas = []store.ClusterCA{target, other}
	case *pb.Command_RemoveClusterCa:
		f.cas = slices.DeleteFunc(f.cas, func(c store.ClusterCA) bool {
			return c.Fingerprint == p.RemoveClusterCa.GetFingerprint()
		})
	default:
		return &cluster.CommandError{Code: cluster.CodeUnsupported, Message: fmt.Sprintf("%T", p)}
	}
	return nil
}

// caTestState is the replicated state of the fake cluster.
type caTestState struct {
	// store.State is not implemented: the methods the rotator uses are below.
	store.State
	f *caFixture
}

func (s caTestState) ListClusterCAs(context.Context) ([]store.ClusterCA, error) {
	return slices.Clone(s.f.cas), nil
}

func (s caTestState) ListNodes(context.Context) ([]store.Node, error) {
	return slices.Clone(s.f.nodes), nil
}

func (s caTestState) GetIssuedCert(_ context.Context, serial string) (store.IssuedCert, error) {
	rec, ok := s.f.issued[serial]
	if !ok {
		return store.IssuedCert{}, store.ErrNotFound
	}
	return rec, nil
}

func (s caTestState) ListRevokedNodes(context.Context) ([]store.RevokedNode, error) {
	return slices.Clone(s.f.revoked), nil
}

func (s caTestState) CommandLevel(context.Context) (uint32, error) { return s.f.level, nil }

// caTestKeys stands in for the keyring: the key is not used by the tests.
type caTestKeys struct{}

func (caTestKeys) Encrypt(_ []byte, aad string) (string, error) { return "sealed:" + aad, nil }
func (caTestKeys) Decrypt(context.Context, string, string) ([]byte, error) {
	return nil, errors.New("not used")
}

// TestRotationOf covers the derivation of the phase from the CA rows.
func TestRotationOf(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_800_000_000, 0).UTC()
	a := caTestCA(t, now)
	b := caTestCA(t, now.Add(time.Hour))
	tests := []struct {
		name      string
		cas       []store.ClusterCA
		phase     pb.RotateCAResponse_Phase
		target    string
		sinceMs   int64
		emergency bool
		manual    bool
	}{
		{
			name:   "one CA: no rotation",
			cas:    []store.ClusterCA{a},
			phase:  caPhaseNone,
			target: a.Fingerprint,
		},
		{
			name:    "next CA never activated: trust phase",
			cas:     []store.ClusterCA{a, withState(b, store.CAStateNext, 0)},
			phase:   caPhaseTrust,
			target:  b.Fingerprint,
			sinceMs: b.CreatedMs,
		},
		{
			name:      "emergency trust phase takes the flags of the new CA",
			cas:       []store.ClusterCA{a, withFlags(withState(b, store.CAStateNext, 0), true, true)},
			phase:     caPhaseTrust,
			target:    b.Fingerprint,
			sinceMs:   b.CreatedMs,
			emergency: true,
			manual:    true,
		},
		{
			name:    "previous old CA: issue phase, new CA is the target",
			cas:     []store.ClusterCA{withState(b, store.CAStateActive, now.Add(2*time.Hour).UnixMilli()), withState(a, store.CAStatePrevious, now.UnixMilli())},
			phase:   caPhaseIssue,
			target:  b.Fingerprint,
			sinceMs: now.Add(2 * time.Hour).UnixMilli(),
		},
		{
			name:    "rolled back CA: abort phase, old CA is the target",
			cas:     []store.ClusterCA{withState(a, store.CAStateActive, now.UnixMilli()), withState(b, store.CAStateNext, now.Add(time.Hour).UnixMilli())},
			phase:   caPhaseAbort,
			target:  a.Fingerprint,
			sinceMs: now.UnixMilli(),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r, err := rotationOf(tt.cas)
			if err != nil {
				t.Fatal(err)
			}
			if r.phase != tt.phase {
				t.Errorf("phase = %v, want %v", r.phase, tt.phase)
			}
			if got := r.target(); got != tt.target {
				t.Errorf("target = %s, want %s", got, tt.target)
			}
			if r.sinceMs != tt.sinceMs {
				t.Errorf("sinceMs = %d, want %d", r.sinceMs, tt.sinceMs)
			}
			if r.emergency != tt.emergency || r.manual != tt.manual {
				t.Errorf("emergency=%v manual=%v, want %v %v", r.emergency, r.manual, tt.emergency, tt.manual)
			}
		})
	}
	if _, err := rotationOf(nil); !errors.Is(err, clusterpki.ErrNoCA) {
		t.Errorf("no CA: %v, want ErrNoCA", err)
	}
}

func withState(c store.ClusterCA, s store.CAState, activatedMs int64) store.ClusterCA {
	c.State, c.ActivatedMs = s, activatedMs
	return c
}

func withFlags(c store.ClusterCA, emergency, manual bool) store.ClusterCA {
	c.Emergency, c.Manual = emergency, manual
	return c
}

// TestRotationBlockers covers what holds each phase back, per node kind.
func TestRotationBlockers(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		phase string // none, trust, issue or abort
		setup func(f *caFixture)
		want  string // substring of a blocker; empty means none
	}{
		{name: "no rotation: unreachable voter does not block", phase: "none",
			setup: func(f *caFixture) { f.setUnreachable("v2") }},
		{name: "trust: converged", phase: "trust"},
		{name: "trust: voter unreachable", phase: "trust",
			setup: func(f *caFixture) { f.setUnreachable("v2") }, want: "voter v2 is not reachable"},
		{name: "trust: answer from another node ID counts as unreachable", phase: "trust",
			setup: func(f *caFixture) {
				f.answers[caAddr("v2")] = &pb.GetStatusResponse{NodeId: "imposter", CertIssuerFingerprint: f.oldFP, TrustBundleFingerprints: []string{f.oldFP, f.newFP()}}
			}, want: "voter v2 is not reachable"},
		{name: "trust: voter does not trust the new CA", phase: "trust",
			setup: func(f *caFixture) { f.setStatus("v2", f.oldFP, f.oldFP) }, want: "voter v2 does not trust the new CA yet"},
		{name: "trust: probe connected without trust", phase: "trust",
			setup: func(f *caFixture) {
				f.addProbe("p1", true)
				f.setProbeSession("p1", f.oldFP, f.oldFP)
			}, want: "probe p1 does not trust the new CA yet"},
		{name: "trust: probe unhealthy and offline does not block", phase: "trust",
			setup: func(f *caFixture) { f.addProbe("p1", false) }},
		{name: "trust: probe healthy without session blocks", phase: "trust",
			setup: func(f *caFixture) { f.addProbe("p1", true) }, want: "probe p1 has no session at the moment"},
		{name: "trust: probe trusting the new CA does not block", phase: "trust",
			setup: func(f *caFixture) {
				f.addProbe("p1", true)
				f.setProbeSession("p1", f.oldFP, f.oldFP, f.newFP())
			}},
		{name: "issue: converged", phase: "issue"},
		{name: "issue: voter still has a certificate of the old CA", phase: "issue",
			setup: func(f *caFixture) { f.setStatus("v2", f.oldFP, f.oldFP, f.newFP()) },
			want:  "voter v2 has no certificate of the active CA yet"},
		{name: "issue: voter unreachable", phase: "issue",
			setup: func(f *caFixture) { f.setUnreachable("v3") }, want: "voter v3 is not reachable"},
		{name: "issue: probe with a certificate of the old CA", phase: "issue",
			setup: func(f *caFixture) {
				f.addProbe("p1", true)
				f.setProbeSession("p1", f.oldFP, f.oldFP, f.newFP())
			}, want: "probe p1 has no certificate of the active CA yet"},
		{name: "abort: voters still on the new CA", phase: "abort",
			want: "voter v2 has no certificate of the active CA yet"},
		{name: "abort: voters back on the old CA", phase: "abort",
			setup: func(f *caFixture) { f.followOld() }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newCAFixture(t)
			switch tt.phase {
			case "trust":
				f.startRotation(t, false, false)
				f.followTrust()
			case "issue":
				f.startRotation(t, false, false)
				f.followTrust()
				f.activateForced(t)
				f.followIssue()
			case "abort":
				f.startRotation(t, false, false)
				f.followTrust()
				f.activateForced(t)
				f.followIssue()
				f.mustDo(t, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_ABORT})
			}
			if tt.setup != nil {
				tt.setup(f)
			}
			st, _, err := f.rot.evaluate(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			got := peerBlockers(st)
			switch {
			case tt.want == "" && len(got) > 0:
				t.Errorf("blockers = %q, want none", got)
			case tt.want != "" && !slices.ContainsFunc(got, func(b string) bool { return strings.Contains(b, tt.want) }):
				t.Errorf("blockers = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestDwellTime: the new CA is only trusted until the dwell time has passed.
func TestDwellTime(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		afterDwell time.Duration // time after the rotation started
		trusted    bool          // whether every voter trusts the new CA
		wantPhase  pb.RotateCAResponse_Phase
	}{
		{"before the dwell time", caDwell - time.Second, true, caPhaseTrust},
		{"after the dwell time", caDwell, true, caPhaseIssue},
		{"after the dwell time, a voter does not trust yet", caDwell + time.Minute, false, caPhaseTrust},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newCAFixture(t)
			f.startRotation(t, false, false)
			if tt.trusted {
				f.followTrust()
			} else {
				f.followTrust()
				f.setStatus("v3", f.oldFP, f.oldFP)
			}
			f.advance(tt.afterDwell)
			f.tick()
			if got := f.phase(); got != tt.wantPhase {
				t.Errorf("phase = %v, want %v", got, tt.wantPhase)
			}
		})
	}
}

// TestRetireWait: the old CA stays trusted for the retire wait after every
// node has a certificate of the new CA, and the wait starts again when a node
// falls back.
func TestRetireWait(t *testing.T) {
	t.Parallel()
	f := newCAFixture(t)
	f.startRotation(t, false, false)
	f.followTrust()
	f.advance(caDwell)
	f.tick() // activates
	if f.phase() != caPhaseIssue {
		t.Fatalf("phase = %v, want issue", f.phase())
	}
	f.followIssue()
	start := f.now
	f.tick()
	if f.phase() != caPhaseIssue || f.rot.followed != f.newFP() || !f.rot.followedSince.Equal(start) {
		t.Fatalf("followed %q since %v, phase %v: want the wait to start now", f.rot.followed, f.rot.followedSince, f.phase())
	}

	f.advance(caRetireWait - time.Second)
	f.tick()
	if f.phase() != caPhaseIssue {
		t.Fatal("old CA removed before the retire wait ended")
	}

	// A node falls back: the wait is reset and starts again when it is back.
	f.advance(time.Second)
	f.setStatus("v2", f.oldFP, f.oldFP, f.newFP())
	f.tick()
	if f.rot.followed != "" {
		t.Errorf("followed = %q after a fallback, want reset", f.rot.followed)
	}
	f.advance(time.Minute)
	f.followIssue()
	restored := f.now
	f.tick()
	f.advance(caRetireWait - time.Second)
	f.tick()
	if f.phase() != caPhaseIssue {
		t.Fatal("old CA removed although the wait restarted after the fallback")
	}
	if !f.rot.followedSince.Equal(restored) {
		t.Errorf("followedSince = %v, want %v", f.rot.followedSince, restored)
	}
	f.advance(time.Second)
	f.tick()
	if f.phase() != caPhaseNone || len(f.cas) != 1 {
		t.Errorf("phase = %v with %d CAs, want the rotation finished", f.phase(), len(f.cas))
	}
}

// TestRetireWaitResetOnNonLeader: losing leadership resets the wait.
func TestRetireWaitResetOnNonLeader(t *testing.T) {
	t.Parallel()
	f := newCAFixture(t)
	f.startRotation(t, false, false)
	f.followTrust()
	f.advance(caDwell)
	f.tick()
	f.followIssue()
	f.tick()
	if f.rot.followed == "" {
		t.Fatal("the wait did not start")
	}
	f.leader = false
	f.tick()
	if f.rot.followed != "" {
		t.Errorf("followed = %q after losing leadership, want reset", f.rot.followed)
	}
	f.leader = true
	f.advance(caRetireWait)
	f.tick()
	if f.phase() != caPhaseIssue {
		t.Error("the wait of the old leader carried over to the new term")
	}
}

// TestEmergencyIgnoresWaits: an emergency rotation neither waits for probes,
// the dwell time nor the retire wait, but still for voters.
func TestEmergencyIgnoresWaits(t *testing.T) {
	t.Parallel()
	f := newCAFixture(t)
	f.addProbe("p1", true) // healthy, never connected: would block a normal rotation
	f.startRotation(t, true, false)
	if len(f.applied) == 0 {
		t.Fatal("expected AddClusterCA command")
	}
	wantKeep := []string{"serial-v1", "serial-v2", "serial-v3"}
	if got := f.applied[0].GetAddClusterCa().GetKeepIssuedSerials(); !slices.Equal(got, wantKeep) {
		t.Errorf("KeepIssuedSerials = %v, want %v", got, wantKeep)
	}
	if f.rot.wait(context.Background()) != caEmergencyInterval {
		t.Errorf("wait during an emergency = %v, want %v", f.rot.wait(context.Background()), caEmergencyInterval)
	}

	f.followTrust()
	f.tick() // no dwell: the trust phase ends at once
	if f.phase() != caPhaseIssue {
		t.Fatalf("phase = %v, want issue without dwell time", f.phase())
	}
	f.followIssue()
	f.tick() // no retire wait either
	if f.phase() != caPhaseNone {
		t.Fatalf("phase = %v, want the emergency rotation finished at once", f.phase())
	}
	if f.rot.wait(context.Background()) != caRotationInterval {
		t.Errorf("wait without rotation = %v, want %v", f.rot.wait(context.Background()), caRotationInterval)
	}
}

// TestEmergencyStillWaitsForVoters: an unreachable voter holds an emergency
// rotation, probes do not.
func TestEmergencyStillWaitsForVoters(t *testing.T) {
	t.Parallel()
	f := newCAFixture(t)
	f.startRotation(t, true, false)
	f.setUnreachable("v2")
	f.followTrust()
	f.setUnreachable("v2")
	f.tick()
	if f.phase() != caPhaseTrust {
		t.Errorf("phase = %v with an unreachable voter, want trust", f.phase())
	}
}

// TestManualRotation: a manual rotation never advances by itself, except the
// abort, which still ends once every voter is back on the old CA.
func TestManualRotation(t *testing.T) {
	t.Parallel()
	f := newCAFixture(t)
	f.startRotation(t, false, true)
	f.followTrust()
	f.advance(caDwell + time.Hour)
	f.tick()
	if f.phase() != caPhaseTrust {
		t.Fatalf("manual rotation advanced to %v by itself", f.phase())
	}

	f.mustDo(t, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_ACTIVATE})
	if f.phase() != caPhaseIssue {
		t.Fatalf("phase after ACTIVATE = %v, want issue", f.phase())
	}
	f.followIssue()
	f.advance(caRetireWait + time.Hour)
	f.tick()
	if f.phase() != caPhaseIssue {
		t.Fatalf("manual rotation removed the old CA by itself: phase %v", f.phase())
	}

	f.mustDo(t, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_ABORT})
	f.tick()
	if f.phase() != caPhaseAbort {
		t.Fatalf("phase after ABORT = %v, want abort", f.phase())
	}
	f.tick()
	if f.phase() != caPhaseAbort {
		t.Fatal("the abort ended while voters still had the new CA")
	}
	f.followOld()
	f.tick()
	if f.phase() != caPhaseNone {
		t.Errorf("abort phase = %v after the voters went back, want the rotation ended", f.phase())
	}
}

// TestManualFinishNeedsForce: FINISH of a manual rotation waits for the retire
// wait unless forced.
func TestManualFinishNeedsForce(t *testing.T) {
	t.Parallel()
	f := newCAFixture(t)
	f.startRotation(t, false, true)
	f.followTrust()
	f.activateForced(t)
	f.followIssue()
	_, err := f.rotate(t, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_FINISH})
	if !errors.Is(err, ErrCARotationBlocked) {
		t.Fatalf("FINISH before the retire wait: %v, want ErrCARotationBlocked", err)
	}
	f.mustDo(t, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_FINISH, Force: true})
	if f.phase() != caPhaseNone {
		t.Errorf("phase = %v after forced FINISH, want none", f.phase())
	}
}

// TestForce: ACTIVATE with unmet preconditions fails unless forced.
func TestForce(t *testing.T) {
	t.Parallel()
	f := newCAFixture(t)
	f.startRotation(t, false, true)
	f.followTrust()
	f.setStatus("v2", f.oldFP, f.oldFP)
	f.advance(caDwell)
	_, err := f.rotate(t, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_ACTIVATE})
	if !errors.Is(err, ErrCARotationBlocked) {
		t.Fatalf("ACTIVATE with a voter not trusting: %v, want ErrCARotationBlocked", err)
	}
	if f.phase() != caPhaseTrust {
		t.Fatalf("phase = %v after a rejected ACTIVATE", f.phase())
	}
	f.mustDo(t, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_ACTIVATE, Force: true})
	if f.phase() != caPhaseIssue {
		t.Errorf("phase = %v after forced ACTIVATE, want issue", f.phase())
	}
}

// TestTickOnNonLeader: a follower never proposes anything and forgets the
// retire wait.
func TestTickOnNonLeader(t *testing.T) {
	t.Parallel()
	f := newCAFixture(t)
	f.startRotation(t, false, false)
	f.followTrust()
	f.advance(caDwell)
	f.rot.followed = f.oldFP
	f.leader = false
	before := len(f.applied)
	f.tick()
	if len(f.applied) != before {
		t.Errorf("a follower proposed %d commands", len(f.applied)-before)
	}
	if f.phase() != caPhaseTrust || f.rot.followed != "" {
		t.Errorf("phase %v, followed %q: want trust and reset", f.phase(), f.rot.followed)
	}
}

// TestTickAutomaticRotation: without blockers and after the dwell time the
// loop runs the whole rotation by itself.
func TestTickAutomaticRotation(t *testing.T) {
	t.Parallel()
	f := newCAFixture(t)
	f.startRotation(t, false, false)
	f.followTrust()
	f.advance(caDwell)
	f.tick()
	f.followIssue()
	f.tick() // the retire wait starts once every node follows
	f.advance(caRetireWait)
	f.tick()
	if f.phase() != caPhaseNone || len(f.cas) != 1 || f.cas[0].Fingerprint == f.oldFP {
		t.Errorf("rotation not finished by the loop: phase %v, CAs %d", f.phase(), len(f.cas))
	}
}

// TestDo covers the operator's actions and their rejections.
func TestDo(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		run  func(t *testing.T, f *caFixture) error
		want error
	}{
		{name: "rotate below the command level", run: func(t *testing.T, f *caFixture) error {
			f.level = cluster.CARotationCommandLevel - 1
			_, err := f.rotate(t, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_ROTATE})
			return err
		}, want: ErrCARotationLevel},
		{name: "ML-DSA is the default and needs its command level", run: func(t *testing.T, f *caFixture) error {
			f.level = cluster.MLDSACommandLevel - 1
			_, err := f.rotate(t, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_ROTATE})
			return err
		}, want: ErrMLDSALevel},
		{name: "ECDSA below the command level of ML-DSA", run: func(t *testing.T, f *caFixture) error {
			f.level = cluster.MLDSACommandLevel - 1
			st, err := f.rotate(t, &pb.RotateCARequest{
				Action: pb.RotateCARequest_ACTION_ROTATE, Algorithm: pb.CAAlgorithm_CA_ALGORITHM_ECDSA_P256,
			})
			if err == nil && (len(st.GetCas()) != 2 || st.GetCas()[1].GetAlgorithm() != pb.CAAlgorithm_CA_ALGORITHM_ECDSA_P256) {
				t.Errorf("CAs = %v, want a second one with ECDSA", st.GetCas())
			}
			return err
		}},
		{name: "unknown algorithm", run: func(t *testing.T, f *caFixture) error {
			_, err := f.rotate(t, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_ROTATE, Algorithm: 99})
			return err
		}, want: ErrCARotationInvalid},
		{name: "status below the command level works", run: func(t *testing.T, f *caFixture) error {
			f.level = cluster.CARotationCommandLevel - 1
			_, err := f.rotate(t, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_STATUS})
			return err
		}},
		{name: "second rotation", run: func(t *testing.T, f *caFixture) error {
			f.startRotation(t, false, false)
			_, err := f.rotate(t, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_ROTATE})
			return err
		}, want: ErrCARotationInvalid},
		{name: "manual and emergency together", run: func(t *testing.T, f *caFixture) error {
			_, err := f.rotate(t, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_ROTATE, Manual: true, Emergency: true})
			return err
		}, want: ErrCARotationInvalid},
		{name: "emergency with a voter without recorded certificate", run: func(t *testing.T, f *caFixture) error {
			delete(f.issued, "serial-v2")
			_, err := f.rotate(t, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_ROTATE, Emergency: true})
			return err
		}, want: ErrCARotationBlocked},
		{name: "emergency with a certificate recorded for another node", run: func(t *testing.T, f *caFixture) error {
			f.issued["serial-v2"] = store.IssuedCert{Serial: "serial-v2", NodeID: "v3", CAFingerprint: f.oldFP}
			_, err := f.rotate(t, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_ROTATE, Emergency: true})
			return err
		}, want: ErrCARotationBlocked},
		{name: "emergency with a record from before the update", run: func(t *testing.T, f *caFixture) error {
			f.issued["serial-v2"] = store.IssuedCert{Serial: "serial-v2", NodeID: "v2", CAFingerprint: f.oldFP}
			_, err := f.rotate(t, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_ROTATE, Emergency: true})
			return err
		}, want: ErrCARotationBlocked},
		{name: "emergency with a record without fingerprint below its level", run: func(t *testing.T, f *caFixture) error {
			f.level = cluster.HardeningCommandLevel - 1
			f.issued["serial-v2"] = store.IssuedCert{Serial: "serial-v2", NodeID: "v2", CAFingerprint: f.oldFP}
			_, err := f.rotate(t, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_ROTATE, Emergency: true})
			return err
		}},
		{name: "emergency with an unreachable voter", run: func(t *testing.T, f *caFixture) error {
			f.setUnreachable("v3")
			_, err := f.rotate(t, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_ROTATE, Emergency: true})
			return err
		}, want: ErrCARotationBlocked},
		{name: "emergency with recorded voters starts", run: func(t *testing.T, f *caFixture) error {
			st, err := f.rotate(t, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_ROTATE, Emergency: true})
			if err == nil && (st.GetPhase() != caPhaseTrust || !st.GetEmergency()) {
				return fmt.Errorf("phase %v emergency %v", st.GetPhase(), st.GetEmergency())
			}
			return err
		}},
		{name: "abort during an emergency", run: func(t *testing.T, f *caFixture) error {
			f.startRotation(t, true, false)
			_, err := f.rotate(t, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_ABORT})
			return err
		}, want: ErrCARotationInvalid},
		{name: "activate without rotation", run: func(t *testing.T, f *caFixture) error {
			_, err := f.rotate(t, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_ACTIVATE, Force: true})
			return err
		}, want: ErrCARotationInvalid},
		{name: "finish in the trust phase", run: func(t *testing.T, f *caFixture) error {
			f.startRotation(t, false, false)
			_, err := f.rotate(t, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_FINISH, Force: true})
			return err
		}, want: ErrCARotationInvalid},
		{name: "abort without rotation", run: func(t *testing.T, f *caFixture) error {
			_, err := f.rotate(t, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_ABORT})
			return err
		}, want: ErrCARotationInvalid},
		{name: "unknown action", run: func(t *testing.T, f *caFixture) error {
			_, err := f.rotate(t, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_UNSPECIFIED})
			return err
		}, want: ErrCARotationInvalid},
		{name: "not the leader", run: func(t *testing.T, f *caFixture) error {
			f.leader = false
			_, err := f.rotate(t, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_STATUS})
			return err
		}, want: ErrNotLeader},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newCAFixture(t)
			err := tt.run(t, f)
			if tt.want == nil {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if !errors.Is(err, tt.want) {
				t.Fatalf("error = %v, want %v", err, tt.want)
			}
		})
	}
}

// TestDoRotateRecordsActor: the CA command carries the operator as actor, and
// the answer describes the new phase.
func TestDoRotateRecordsActor(t *testing.T) {
	t.Parallel()
	f := newCAFixture(t)
	actor := &pb.Actor{Kind: pb.Actor_KIND_SYSTEM, Id: "cli:v9"}
	st, err := f.rot.Do(context.Background(), &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_ROTATE, Manual: true}, actor)
	if err != nil {
		t.Fatal(err)
	}
	if st.GetPhase() != caPhaseTrust || !st.GetManual() || len(st.GetCas()) != 2 {
		t.Errorf("answer: phase %v manual %v CAs %d", st.GetPhase(), st.GetManual(), len(st.GetCas()))
	}
	last := f.applied[len(f.applied)-1]
	if last.GetActor().GetId() != "cli:v9" {
		t.Errorf("actor = %q, want cli:v9", last.GetActor().GetId())
	}
	if last.GetAddClusterCa() == nil || last.GetAddClusterCa().GetManual() != true {
		t.Errorf("command = %v, want an AddClusterCA with manual flag", last.GetPayload())
	}
}

// TestStatusReportsNodes: the answer lists every voter and probe with its
// name and blockers, and the status does not change the rotation.
func TestStatusReportsNodes(t *testing.T) {
	t.Parallel()
	f := newCAFixture(t)
	f.addProbe("p1", true)
	f.startRotation(t, false, false)
	f.followTrust()
	f.setUnreachable("v3")
	st := f.mustDo(t, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_STATUS})
	if st.GetPhase() != caPhaseTrust || len(st.GetCas()) != 2 {
		t.Fatalf("phase %v with %d CAs", st.GetPhase(), len(st.GetCas()))
	}
	names := map[string]string{}
	for _, n := range st.GetNodes() {
		names[n.GetNodeId()] = n.GetName()
	}
	if names["v2"] != "node-v2" || names["p1"] != "probe-p1" {
		t.Errorf("names = %v", names)
	}
	joined := strings.Join(st.GetBlockers(), "\n")
	for _, want := range []string{"voter v3 is not reachable", "probe p1 has no session"} {
		if !strings.Contains(joined, want) {
			t.Errorf("blockers %q do not contain %q", joined, want)
		}
	}
	if f.phase() != caPhaseTrust {
		t.Errorf("STATUS changed the phase to %v", f.phase())
	}
}

// TestJoinReady: join tokens wait while a voter still has a certificate of
// the CA that no longer signs.
func TestJoinReady(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		setup   func(t *testing.T, f *caFixture)
		wantErr bool
	}{
		{name: "no rotation", setup: func(*testing.T, *caFixture) {}},
		{name: "trust phase", setup: func(t *testing.T, f *caFixture) {
			f.startRotation(t, false, false)
			f.followTrust()
		}},
		{name: "issue phase, all voters on the new CA", setup: func(t *testing.T, f *caFixture) {
			f.startRotation(t, false, false)
			f.followTrust()
			f.activateForced(t)
			f.followIssue()
		}},
		{name: "issue phase, one voter on the old CA", wantErr: true, setup: func(t *testing.T, f *caFixture) {
			f.startRotation(t, false, false)
			f.followTrust()
			f.activateForced(t)
			f.followIssue()
			f.setStatus("v3", f.oldFP, f.oldFP, f.newFP())
		}},
		{name: "issue phase, one voter unreachable", wantErr: true, setup: func(t *testing.T, f *caFixture) {
			f.startRotation(t, false, false)
			f.followTrust()
			f.activateForced(t)
			f.followIssue()
			f.setUnreachable("v2")
		}},
		{name: "abort phase, voters still on the new CA", wantErr: true, setup: func(t *testing.T, f *caFixture) {
			f.startRotation(t, false, false)
			f.followTrust()
			f.activateForced(t)
			f.followIssue()
			f.mustDo(t, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_ABORT})
		}},
		{name: "abort phase, all voters on the old CA", setup: func(t *testing.T, f *caFixture) {
			f.startRotation(t, false, false)
			f.followTrust()
			f.activateForced(t)
			f.followIssue()
			f.mustDo(t, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_ABORT})
			f.followOld()
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newCAFixture(t)
			tt.setup(t, f)
			err := f.rot.JoinReady(context.Background())
			if tt.wantErr != (err != nil) {
				t.Fatalf("JoinReady = %v, want error %v", err, tt.wantErr)
			}
			if err != nil && !errors.Is(err, clusterpki.ErrRotationInProgress) {
				t.Errorf("error = %v, want ErrRotationInProgress", err)
			}
		})
	}
}
