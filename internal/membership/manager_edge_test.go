// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package membership

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/joinsider/pulsequorum/internal/cluster"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/store"
)

// fakeRaft is an in-memory voter configuration with scripted failures.
type fakeRaft struct {
	mu         sync.Mutex
	leader     atomic.Bool
	selfID     string
	leaderAddr string
	members    []cluster.Member
	index      uint64
	last       uint64
	// scripted failures
	membersErr, addNonvoterErr, addVoterErr, removeErr, applyErr error
	applied                                                      []*pb.Command
	voterAdded                                                   chan string // announces each AddVoter; may be nil
	nonvoters                                                    int
}

func (f *fakeRaft) IsLeader() bool { return f.leader.Load() }
func (f *fakeRaft) ID() string     { return f.selfID }
func (f *fakeRaft) Status() cluster.Status {
	f.mu.Lock()
	defer f.mu.Unlock()
	return cluster.Status{LastLogIndex: f.last}
}
func (f *fakeRaft) Leader() (string, string) { return f.leaderAddr, "leader" }

func (f *fakeRaft) Members() ([]cluster.Member, uint64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.membersErr != nil {
		return nil, 0, f.membersErr
	}
	return append([]cluster.Member(nil), f.members...), f.index, nil
}

func (f *fakeRaft) AddNonvoter(id, address string, _ uint64, _ time.Duration) (uint64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.addNonvoterErr != nil {
		return 0, f.addNonvoterErr
	}
	f.members = append(f.members, cluster.Member{ID: id, Address: address})
	f.index++
	f.nonvoters++
	return f.index, nil
}

func (f *fakeRaft) AddVoter(id, address string, _ uint64, _ time.Duration) (uint64, error) {
	f.mu.Lock()
	if f.addVoterErr != nil {
		f.mu.Unlock()
		return 0, f.addVoterErr
	}
	found := false
	for i := range f.members {
		if f.members[i].ID == id {
			f.members[i].Voter, f.members[i].Address = true, address
			found = true
		}
	}
	if !found {
		f.members = append(f.members, cluster.Member{ID: id, Address: address, Voter: true})
	}
	f.index++
	idx := f.index
	f.mu.Unlock()
	if f.voterAdded != nil {
		select {
		case f.voterAdded <- id:
		default:
		}
	}
	return idx, nil
}

func (f *fakeRaft) RemoveServer(id string, _ uint64, _ time.Duration) (uint64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.removeErr != nil {
		return 0, f.removeErr
	}
	kept := f.members[:0]
	for _, m := range f.members {
		if m.ID != id {
			kept = append(kept, m)
		}
	}
	f.members = kept
	f.index++
	return f.index, nil
}

func (f *fakeRaft) Apply(_ context.Context, cmd *pb.Command) (cluster.ApplyResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.applied = append(f.applied, cmd)
	return cluster.ApplyResult{}, f.applyErr
}

func (f *fakeRaft) setMembers(m ...cluster.Member) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.members = m
}

// statusOf answers GetStatus for each address: the node ID and applied index.
func statusOf(answers map[string]*pb.GetStatusResponse) StatusFunc {
	return func(_ context.Context, address string) (*pb.GetStatusResponse, error) {
		if r, ok := answers[address]; ok && r != nil {
			return r, nil
		}
		return nil, errors.New("unreachable")
	}
}

func quietLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// newManagerFixture returns a manager over fake, polling fast so that
// promotions finish within a test.
func newManagerFixture(t *testing.T, raft *fakeRaft) *Manager {
	t.Helper()
	m := &Manager{Raft: raft, Log: quietLog(), PromotePoll: time.Millisecond,
		Status: statusOf(nil)}
	// Stop background promotions when the test ends: they stop on leadership loss.
	t.Cleanup(func() { raft.leader.Store(false) })
	return m
}

func TestManagerCheckAddress(t *testing.T) {
	raft := &fakeRaft{members: []cluster.Member{{ID: "a", Address: "10.0.0.1:1"}, {ID: "b", Address: "10.0.0.2:1"}}}
	m := newManagerFixture(t, raft)

	if err := m.CheckAddress("c", "10.0.0.9:1"); err != nil {
		t.Errorf("free address: %v", err)
	}
	if err := m.CheckAddress("a", "10.0.0.1:1"); err != nil {
		t.Errorf("own address: %v", err)
	}
	var inUse *AddressInUseError
	if err := m.CheckAddress("c", "10.0.0.2:1"); !errors.As(err, &inUse) || inUse.NodeID != "b" {
		t.Errorf("address of b: err = %v", err)
	}
	raft.membersErr = errors.New("raft down")
	if err := m.CheckAddress("c", "10.0.0.9:1"); err == nil || !strings.Contains(err.Error(), "raft down") {
		t.Errorf("members error: %v", err)
	}
}

func TestManagerAddVoter(t *testing.T) {
	t.Run("only the leader changes membership", func(t *testing.T) {
		m := newManagerFixture(t, &fakeRaft{})
		if err := m.AddVoter(t.Context(), "n", "addr"); !errors.Is(err, ErrNotLeader) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("members cannot be read", func(t *testing.T) {
		raft := &fakeRaft{membersErr: errors.New("no config")}
		raft.leader.Store(true)
		if err := newManagerFixture(t, raft).AddVoter(t.Context(), "n", "addr"); err == nil || !strings.Contains(err.Error(), "no config") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("address held by another node", func(t *testing.T) {
		raft := &fakeRaft{members: []cluster.Member{{ID: "other", Address: "addr", Voter: true}}}
		raft.leader.Store(true)
		var inUse *AddressInUseError
		if err := newManagerFixture(t, raft).AddVoter(t.Context(), "n", "addr"); !errors.As(err, &inUse) || inUse.NodeID != "other" {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("repeated join of a nonvoter starts its promotion only once", func(t *testing.T) {
		raft := &fakeRaft{members: []cluster.Member{{ID: "n", Address: "addr"}}}
		raft.leader.Store(true)
		m := newManagerFixture(t, raft)
		m.Status = statusOf(nil) // never caught up: the promotion keeps polling
		if err := m.AddVoter(t.Context(), "n", "addr"); err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
		running := m.promoting["n"]
		m.mu.Unlock()
		if !running {
			t.Fatal("promotion of the nonvoter not started")
		}
		if err := m.AddVoter(t.Context(), "n", "addr"); err != nil {
			t.Fatal(err)
		}
		if raft.nonvoters != 0 {
			t.Fatal("repeated join added the node again")
		}
	})

	t.Run("voter changes its address in place", func(t *testing.T) {
		raft := &fakeRaft{members: []cluster.Member{{ID: "n", Address: "old", Voter: true}}}
		raft.leader.Store(true)
		m := newManagerFixture(t, raft)
		if err := m.AddVoter(t.Context(), "n", "new"); err != nil {
			t.Fatal(err)
		}
		if got := raft.members[0]; got.Address != "new" || !got.Voter {
			t.Fatalf("member = %+v, want new address and still voter", got)
		}
	})

	t.Run("voter address change fails", func(t *testing.T) {
		raft := &fakeRaft{members: []cluster.Member{{ID: "n", Address: "old", Voter: true}}, addVoterErr: errors.New("conflict")}
		raft.leader.Store(true)
		if err := newManagerFixture(t, raft).AddVoter(t.Context(), "n", "new"); err == nil || !strings.Contains(err.Error(), "update address") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("new node fails to join as nonvoter", func(t *testing.T) {
		raft := &fakeRaft{addNonvoterErr: errors.New("timeout")}
		raft.leader.Store(true)
		if err := newManagerFixture(t, raft).AddVoter(t.Context(), "n", "addr"); err == nil || !strings.Contains(err.Error(), "add nonvoter") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("new node joins and is promoted once it caught up", func(t *testing.T) {
		voterAdded := make(chan string, 4)
		raft := &fakeRaft{last: 5, voterAdded: voterAdded} // the join lands at index 1
		raft.leader.Store(true)
		m := newManagerFixture(t, raft)
		m.Status = statusOf(map[string]*pb.GetStatusResponse{"addr": {NodeId: "n", AppliedIndex: 5}})
		if err := m.AddVoter(t.Context(), "n", "addr"); err != nil {
			t.Fatal(err)
		}
		if got := <-voterAdded; got != "n" {
			t.Fatalf("promoted %q", got)
		}
		eventually(t, "promotion finished", func() bool {
			m.mu.Lock()
			defer m.mu.Unlock()
			return !m.promoting["n"]
		})
	})
}

// eventually polls cond for a bounded time; it only waits for background
// goroutines that the test cannot observe otherwise.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for !cond() {
		select {
		case <-ctx.Done():
			t.Fatalf("timed out waiting for %s", what)
		case <-tick.C:
		}
	}
}

func TestManagerTryPromote(t *testing.T) {
	const addr = "10.0.0.5:8443"
	member := func(voter bool) []cluster.Member { return []cluster.Member{{ID: "n", Address: addr, Voter: voter}} }
	tests := []struct {
		name    string
		members []cluster.Member
		status  *pb.GetStatusResponse
		statErr bool
		last    uint64
		joinIdx uint64
		raftErr error
		wantErr error
		wantVtr bool // expected voter after the attempt
		noCall  bool // must not reach the membership change
	}{
		{name: "status unreachable", members: member(false), statErr: true, wantErr: nil},
		{name: "answers as another node", members: member(false), status: &pb.GetStatusResponse{NodeId: "x"}, wantErr: errStatusPending, noCall: true},
		{name: "not caught up", members: member(false), status: &pb.GetStatusResponse{NodeId: "n", AppliedIndex: 3}, joinIdx: 4, last: 3, wantErr: errStatusPending, noCall: true},
		{name: "too far behind", members: member(false), status: &pb.GetStatusResponse{NodeId: "n", AppliedIndex: 10}, last: 10 + MaxLag, wantErr: errStatusPending, noCall: true},
		{name: "already a voter", members: member(true), status: &pb.GetStatusResponse{NodeId: "n", AppliedIndex: 10}, last: 10, wantVtr: true, noCall: true},
		{name: "promoted", members: member(false), status: &pb.GetStatusResponse{NodeId: "n", AppliedIndex: 10}, last: 10, wantVtr: true},
		{name: "promotion refused by raft", members: member(false), status: &pb.GetStatusResponse{NodeId: "n", AppliedIndex: 10}, last: 10, raftErr: errors.New("conflict"), wantErr: errors.New("conflict")},
		{name: "node was removed meanwhile", members: nil, status: &pb.GetStatusResponse{NodeId: "n", AppliedIndex: 10}, last: 10, wantErr: ErrUnknownNode, noCall: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			raft := &fakeRaft{members: tc.members, last: tc.last, addVoterErr: tc.raftErr}
			raft.leader.Store(true)
			m := newManagerFixture(t, raft)
			m.Status = func(context.Context, string) (*pb.GetStatusResponse, error) {
				if tc.statErr {
					return nil, errors.New("unreachable")
				}
				return tc.status, nil
			}
			err := m.tryPromote(t.Context(), "n", addr, tc.joinIdx)
			switch {
			case tc.statErr:
				if err == nil {
					t.Fatal("unreachable node accepted")
				}
			case tc.wantErr != nil && errors.Is(tc.wantErr, errStatusPending), errors.Is(tc.wantErr, ErrUnknownNode):
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
			case tc.raftErr != nil:
				if err == nil || !strings.Contains(err.Error(), "conflict") {
					t.Fatalf("err = %v", err)
				}
			default:
				if err != nil {
					t.Fatalf("err = %v", err)
				}
			}
			isVoter := len(raft.members) == 1 && raft.members[0].Voter
			if tc.wantVtr && !isVoter {
				t.Fatal("node is not a voter")
			}
			if tc.noCall && raft.index != 0 {
				t.Fatalf("membership changed although the node is not ready: index %d", raft.index)
			}
		})
	}
}

func TestManagerPromoteEndsWithoutLeadership(t *testing.T) {
	raft := &fakeRaft{members: []cluster.Member{{ID: "n", Address: "a"}}}
	m := newManagerFixture(t, raft) // not leader: promote returns at once
	m.promoting = map[string]bool{"n": true}
	m.promote("n", "a", 1)
	if m.promoting["n"] {
		t.Fatal("promoting flag not cleared")
	}
}

func TestManagerPromoteRetriesUntilCaughtUp(t *testing.T) {
	voterAdded := make(chan string, 1)
	raft := &fakeRaft{members: []cluster.Member{{ID: "n", Address: "a"}}, index: 3, last: 3, voterAdded: voterAdded}
	raft.leader.Store(true)
	m := newManagerFixture(t, raft)
	var polls atomic.Int32
	m.Status = func(context.Context, string) (*pb.GetStatusResponse, error) {
		if polls.Add(1) < 3 {
			return &pb.GetStatusResponse{NodeId: "n", AppliedIndex: 1}, nil // still behind
		}
		return &pb.GetStatusResponse{NodeId: "n", AppliedIndex: 3}, nil
	}
	m.mu.Lock()
	m.promoting = map[string]bool{"n": true}
	m.mu.Unlock()
	m.promote("n", "a", 3) // returns once promoted
	if got := <-voterAdded; got != "n" || polls.Load() < 3 {
		t.Fatalf("promoted %q after %d polls", got, polls.Load())
	}
	if m.promoting["n"] {
		t.Fatal("promoting flag not cleared")
	}
}

func TestManagerResume(t *testing.T) {
	t.Run("a follower resumes nothing", func(t *testing.T) {
		raft := &fakeRaft{members: []cluster.Member{{ID: "n", Address: "a"}}}
		m := newManagerFixture(t, raft)
		m.Resume()
		if m.promoting != nil {
			t.Fatal("follower started promotions")
		}
	})

	t.Run("membership cannot be read", func(t *testing.T) {
		raft := &fakeRaft{membersErr: errors.New("x")}
		raft.leader.Store(true)
		m := newManagerFixture(t, raft)
		m.Resume() // must not panic or start anything
		if len(m.promoting) != 0 {
			t.Fatal("promotions started without configuration")
		}
	})

	t.Run("new leader restarts the promotion of nonvoters only", func(t *testing.T) {
		raft := &fakeRaft{members: []cluster.Member{{ID: "v", Address: "v", Voter: true}, {ID: "n", Address: "n"}}}
		raft.leader.Store(true)
		m := newManagerFixture(t, raft)
		m.Status = statusOf(nil)
		m.Resume()
		m.mu.Lock()
		defer m.mu.Unlock()
		if !m.promoting["n"] || m.promoting["v"] {
			t.Fatalf("promoting = %v", m.promoting)
		}
	})
}

func TestManagerRunResumesOnLeadership(t *testing.T) {
	raft := &fakeRaft{members: []cluster.Member{{ID: "n", Address: "a"}}}
	m := newManagerFixture(t, raft)
	m.Status = statusOf(nil)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		m.Run(ctx, time.Millisecond)
		close(done)
	}()
	raft.leader.Store(true) // becomes leader: Run resumes the nonvoter promotion
	eventually(t, "promotion resumed", func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.promoting["n"]
	})
	cancel()
	<-done
}

func TestManagerRemoveLocalRules(t *testing.T) {
	ctx := t.Context()
	t.Run("the leader cannot remove itself", func(t *testing.T) {
		raft := &fakeRaft{selfID: "n1"}
		raft.leader.Store(true)
		if _, err := newManagerFixture(t, raft).Remove(ctx, "n1", "admin"); !errors.Is(err, ErrRemoveLeader) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("membership cannot be read", func(t *testing.T) {
		raft := &fakeRaft{selfID: "n1", membersErr: errors.New("x")}
		raft.leader.Store(true)
		if _, err := newManagerFixture(t, raft).Remove(ctx, "n2", "admin"); err == nil {
			t.Fatal("removed without configuration")
		}
	})

	t.Run("unknown node without state is not a member", func(t *testing.T) {
		raft := &fakeRaft{selfID: "n1", members: threeVoters()}
		raft.leader.Store(true)
		if _, err := newManagerFixture(t, raft).Remove(ctx, "ghost", "admin"); !errors.Is(err, ErrUnknownNode) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("removing a probe that is registered only in the state", func(t *testing.T) {
		raft := &fakeRaft{selfID: "n1", members: threeVoters()}
		raft.leader.Store(true)
		m := newManagerFixture(t, raft)
		m.State = fakeNodesState{nodes: []store.Node{{ID: "p1", Role: store.NodeRoleProbe}}}
		rem, err := m.Remove(ctx, "p1", "admin")
		if err != nil || rem.VotersLeft != 3 {
			t.Fatalf("rem=%+v err=%v", rem, err)
		}
		if len(raft.applied) != 1 || raft.applied[0].GetRevokeNode() == nil {
			t.Fatalf("expected one revoke command, got %d", len(raft.applied))
		}
	})

	t.Run("probe lookup fails", func(t *testing.T) {
		raft := &fakeRaft{selfID: "n1", members: threeVoters()}
		raft.leader.Store(true)
		m := newManagerFixture(t, raft)
		m.State = fakeNodesState{err: errors.New("db")}
		if _, err := m.Remove(ctx, "p1", "admin"); err == nil || !strings.Contains(err.Error(), "db") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("a voter still in the registry completes revocation on retry", func(t *testing.T) {
		raft := &fakeRaft{selfID: "n1", members: threeVoters()}
		raft.leader.Store(true)
		m := newManagerFixture(t, raft)
		m.State = fakeNodesState{nodes: []store.Node{{ID: "p1", Role: store.NodeRoleVoter}}}
		rem, err := m.Remove(ctx, "p1", "admin")
		if err != nil || rem.VotersLeft != 3 {
			t.Fatalf("rem=%+v err=%v, want retry revocation with 3 voters", rem, err)
		}
		if len(raft.applied) != 1 || raft.applied[0].GetRevokeNode().GetNodeId() != "p1" {
			t.Fatalf("expected one RevokeNode for p1, got %+v", raft.applied)
		}
	})

	t.Run("revoking a probe fails", func(t *testing.T) {
		raft := &fakeRaft{selfID: "n1", members: threeVoters(), applyErr: errors.New("raft")}
		raft.leader.Store(true)
		m := newManagerFixture(t, raft)
		m.State = fakeNodesState{nodes: []store.Node{{ID: "p1", Role: store.NodeRoleProbe}}}
		if _, err := m.Remove(ctx, "p1", "admin"); err == nil || !strings.Contains(err.Error(), "revoking probe") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("last voter cannot be removed", func(t *testing.T) {
		// n1 is the leader; n2 is the only voter besides it and n3 a nonvoter.
		raft := &fakeRaft{selfID: "n1", members: []cluster.Member{{ID: "n1", Address: "a", Voter: false},
			{ID: "n2", Address: "b", Voter: true}, {ID: "n3", Address: "c", Voter: false}}}
		raft.leader.Store(true)
		if _, err := newManagerFixture(t, raft).Remove(ctx, "n2", "admin"); !errors.Is(err, ErrLastVoter) {
			t.Fatalf("last voter: %v", err)
		}
		if len(raft.applied) != 0 {
			t.Fatal("a command was applied for a refused removal")
		}
	})

	t.Run("raft refuses the removal", func(t *testing.T) {
		raft := &fakeRaft{selfID: "n1", members: threeVoters(), removeErr: errors.New("config change in progress")}
		raft.leader.Store(true)
		if _, err := newManagerFixture(t, raft).Remove(ctx, "n3", "admin"); err == nil || !strings.Contains(err.Error(), "remove n3") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("removed but revocation failed", func(t *testing.T) {
		raft := &fakeRaft{selfID: "n1", members: threeVoters(), applyErr: errors.New("raft gone")}
		raft.leader.Store(true)
		if _, err := newManagerFixture(t, raft).Remove(ctx, "n3", "admin"); err == nil || !strings.Contains(err.Error(), "revoking its certificates failed") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("warnings describe the remaining fault tolerance", func(t *testing.T) {
		tests := []struct {
			name     string
			members  []cluster.Member
			remove   string
			wantWarn string
		}{
			{name: "two voters left", members: threeVoters(), remove: "n3", wantWarn: "only 2 voter(s) left"},
			{name: "four voters left is even", members: append(threeVoters(), cluster.Member{ID: "n4", Address: "x", Voter: true},
				cluster.Member{ID: "n5", Address: "y", Voter: true}), remove: "n5", wantWarn: "an even number"},
			{name: "five voters left is clean", members: append(threeVoters(), cluster.Member{ID: "n4", Address: "x", Voter: true},
				cluster.Member{ID: "n5", Address: "y", Voter: true}, cluster.Member{ID: "n6", Address: "z", Voter: true}), remove: "n6", wantWarn: ""},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				raft := &fakeRaft{selfID: "n1", members: tc.members}
				raft.leader.Store(true)
				rem, err := newManagerFixture(t, raft).Remove(ctx, tc.remove, "admin")
				if err != nil {
					t.Fatal(err)
				}
				if tc.wantWarn == "" && rem.Warning != "" {
					t.Fatalf("unexpected warning %q", rem.Warning)
				}
				if tc.wantWarn != "" && !strings.Contains(rem.Warning, tc.wantWarn) {
					t.Fatalf("warning = %q, want %q", rem.Warning, tc.wantWarn)
				}
			})
		}
	})
}

// fakeNodesState answers ListNodes; the embedded nil State panics on other calls.
type fakeNodesState struct {
	store.State
	nodes []store.Node
	err   error
}

func (f fakeNodesState) ListNodes(context.Context) ([]store.Node, error) { return f.nodes, f.err }

func TestManagerForwardRemoveRules(t *testing.T) {
	ctx := t.Context()
	raft := &fakeRaft{selfID: "n2", leaderAddr: "10.0.0.1:8443"}
	newFollower := func(dial func(string) (pb.ClusterServiceClient, func(), error)) *Manager {
		m := newManagerFixture(t, raft)
		m.DialLeader = dial
		return m
	}
	client := func(c pb.ClusterServiceClient) func(string) (pb.ClusterServiceClient, func(), error) {
		return func(string) (pb.ClusterServiceClient, func(), error) { return c, func() {}, nil }
	}

	t.Run("no leader known", func(t *testing.T) {
		f := &fakeRaft{selfID: "n2"}
		if _, err := newManagerFixture(t, f).Remove(ctx, "n3", "admin"); !errors.Is(err, ErrNotLeader) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("no dialer configured", func(t *testing.T) {
		if _, err := newFollower(nil).Remove(ctx, "n3", "admin"); err == nil || !strings.Contains(err.Error(), "no leader dialer") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("leader cannot be dialed", func(t *testing.T) {
		dial := func(string) (pb.ClusterServiceClient, func(), error) { return nil, nil, errors.New("refused") }
		if _, err := newFollower(dial).Remove(ctx, "n3", "admin"); !errors.Is(err, ErrLeaderUnavailable) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("leader moved or is too old", func(t *testing.T) {
		for _, code := range []codes.Code{codes.FailedPrecondition, codes.Unimplemented} {
			c := &fakeRemoveClient{err: status.Error(code, "nope")}
			if _, err := newFollower(client(c)).Remove(ctx, "n3", "admin"); !errors.Is(err, ErrNotLeader) {
				t.Fatalf("code %v: err = %v", code, err)
			}
		}
	})

	t.Run("transport failure is retryable", func(t *testing.T) {
		c := &fakeRemoveClient{err: status.Error(codes.Unavailable, "down")}
		if _, err := newFollower(client(c)).Remove(ctx, "n3", "admin"); !errors.Is(err, ErrLeaderUnavailable) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("rejection codes map to sentinels", func(t *testing.T) {
		for code, want := range map[string]error{"unknown_node": ErrUnknownNode, "remove_leader": ErrRemoveLeader, "last_voter": ErrLastVoter} {
			c := &fakeRemoveClient{resp: &pb.RemoveNodeResponse{ErrorCode: code}}
			if _, err := newFollower(client(c)).Remove(ctx, "n3", "admin"); !errors.Is(err, want) {
				t.Errorf("%s: err = %v, want %v", code, err, want)
			}
		}
	})

	t.Run("unknown rejection code is reported with its message", func(t *testing.T) {
		c := &fakeRemoveClient{resp: &pb.RemoveNodeResponse{ErrorCode: "weird", ErrorMessage: "something odd"}}
		if _, err := newFollower(client(c)).Remove(ctx, "n3", "admin"); err == nil || !strings.Contains(err.Error(), "something odd") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("success returns the leader's result and closes the connection", func(t *testing.T) {
		c := &fakeRemoveClient{resp: &pb.RemoveNodeResponse{VotersLeft: 2, Warning: "careful"}}
		closed := false
		m := newFollower(func(string) (pb.ClusterServiceClient, func(), error) {
			return c, func() { closed = true }, nil
		})
		rem, err := m.Remove(ctx, "n3", "admin-user")
		if err != nil || rem.VotersLeft != 2 || rem.Warning != "careful" {
			t.Fatalf("rem=%+v err=%v", rem, err)
		}
		if c.got.GetRequestedBy() != "admin-user" || c.got.GetNodeId() != "n3" || !closed {
			t.Fatalf("request = %+v, closed = %v", c.got, closed)
		}
	})
}
