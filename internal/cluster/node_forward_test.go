// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package cluster

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/raft"

	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
)

// forwarderFunc adapts a function to the Forwarder interface.
type forwarderFunc func(ctx context.Context, addr string, cmd *pb.Command) (ApplyResult, error)

func (f forwarderFunc) Forward(ctx context.Context, addr string, cmd *pb.Command) (ApplyResult, error) {
	return f(ctx, addr, cmd)
}

// startFwdPair starts a voter (leader) and a nonvoter that follows it, like
// rrPairWith. mkFwd receives the leader and returns the forwarder of the
// follower; nil means the follower has none. partition cuts the leader's
// link to the follower, heal restores it.
func startFwdPair(t *testing.T, mkFwd func(leader *Node) Forwarder) (leader, follower *Node, partition, heal func()) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)

	dirA := t.TempDir()
	addrA, trA := raft.NewInmemTransport("node1:9443")
	a, err := Start(ctx, Config{NodeID: "11111111-aaaa-1111-8111-111111111111", Advertise: "node1:9443",
		DataDir: dirA, Timeout: 200 * time.Millisecond, Transport: trA,
		Logger: slog.New(slog.DiscardHandler), RaftLogLevel: "error"}, openStore(t, dirA), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Shutdown() })
	if err := a.WaitLeader(ctx); err != nil {
		t.Fatal(err)
	}

	dirB := t.TempDir()
	addrB, trB := raft.NewInmemTransport("node2:9443")
	cfgB := Config{NodeID: "22222222-bbbb-2222-8222-222222222222", Advertise: "node2:9443",
		DataDir: dirB, Timeout: 200 * time.Millisecond, Join: true, Transport: trB,
		LeaderCommitIndex: func(context.Context, string) (uint64, error) { return a.Status().CommitIndex, nil },
		Logger:            slog.New(slog.DiscardHandler), RaftLogLevel: "error"}
	if mkFwd != nil {
		cfgB.Forwarder = mkFwd(a)
	}
	b, err := Start(ctx, cfgB, openStore(t, dirB), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Shutdown() })
	trA.Connect(addrB, trB)
	trB.Connect(addrA, trA)
	if _, err := a.AddNonvoter(b.ID(), "node2:9443", 0, 5*time.Second); err != nil {
		t.Fatalf("AddNonvoter: %v", err)
	}
	rrWaitFor(t, "the follower to learn the leader", func() bool {
		addr, _ := b.Leader()
		return addr != ""
	})
	// The follower forwards only with recent contact, so wait for a heartbeat.
	rrWaitFor(t, "the follower to hear from the leader", func() bool {
		return !b.raft.LastContact().IsZero()
	})
	partition = func() { trA.Disconnect(addrB) }
	heal = func() { trA.Connect(addrB, trB) }
	return a, b, partition, heal
}

// baseCommand is a command of command level 2, which every fresh cluster accepts.
func baseCommand() *pb.Command {
	cmd, err := NewPutTenant("fwd-"+time.Now().Format("150405.000000000"), "t-fwd", TenantDocument{Name: "Forwarded", Plan: "default"})
	if err != nil {
		panic(err)
	}
	return cmd
}

// fwdToLeader forwards every command to the leader's ApplyAsLeader.
func fwdToLeader(leader *Node) Forwarder {
	return forwarderFunc(func(ctx context.Context, _ string, cmd *pb.Command) (ApplyResult, error) {
		return leader.ApplyAsLeader(ctx, cmd)
	})
}

// TestFollowerApplyIsForwardedAndAppliedLocally: a command applied on a
// follower reaches the leader's log, and the follower has applied it when Apply
// returns.
func TestFollowerApplyIsForwardedAndAppliedLocally(t *testing.T) {
	t.Parallel()
	leader, follower, _, _ := startFwdPair(t, fwdToLeader)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	res, err := follower.Apply(ctx, baseCommand())
	if err != nil {
		t.Fatalf("follower Apply: %v", err)
	}
	if res.Index == 0 {
		t.Fatal("forwarded command has no log index")
	}
	if got := follower.AppliedIndex(); got < res.Index {
		t.Errorf("follower applied %d, want at least the command index %d", got, res.Index)
	}
	if got := leader.AppliedIndex(); got < res.Index {
		t.Errorf("leader applied %d, want at least the command index %d", got, res.Index)
	}
}

// TestForwardedRejectionIsReturned: the leader rejects the command; the follower
// returns the same CommandError and does not retry elsewhere.
func TestForwardedRejectionIsReturned(t *testing.T) {
	t.Parallel()
	calls := 0
	_, follower, _, _ := startFwdPair(t, func(*Node) Forwarder {
		return forwarderFunc(func(context.Context, string, *pb.Command) (ApplyResult, error) {
			calls++
			return ApplyResult{}, &CommandError{Code: CodeConflict, Message: "stale"}
		})
	})
	_, err := follower.Apply(t.Context(), baseCommand())
	var ce *CommandError
	if !errors.As(err, &ce) || ce.Code != CodeConflict {
		t.Fatalf("Apply = %v, want the leader's conflict", err)
	}
	if calls != 1 {
		t.Errorf("forwarded %d times, want once", calls)
	}
}

// TestForwardedFailureIsReturnedUnchanged: a forwarding error that does not
// say the command was not applied ends the attempt with that error.
func TestForwardedFailureIsReturnedUnchanged(t *testing.T) {
	t.Parallel()
	_, follower, _, _ := startFwdPair(t, func(*Node) Forwarder {
		return forwarderFunc(func(context.Context, string, *pb.Command) (ApplyResult, error) {
			return ApplyResult{}, errSysSentinel
		})
	})
	_, err := follower.Apply(t.Context(), baseCommand())
	if !errors.Is(err, errSysSentinel) {
		t.Fatalf("Apply = %v, want the forwarding error", err)
	}
}

var errSysSentinel = errors.New("forward transport failed")

// TestForwardingRetriesUntilDeadline: a command the leader never takes is
// reported as not applied when the caller's deadline ends, and the follower
// retries until then.
func TestForwardingRetriesUntilDeadline(t *testing.T) {
	t.Parallel()
	calls := 0
	var mu sync.Mutex
	_, follower, _, _ := startFwdPair(t, func(*Node) Forwarder {
		return forwarderFunc(func(context.Context, string, *pb.Command) (ApplyResult, error) {
			mu.Lock()
			defer mu.Unlock()
			calls++
			return ApplyResult{}, ErrNotApplied
		})
	})
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	_, err := follower.Apply(ctx, baseCommand())
	if !errors.Is(err, ErrNotApplied) {
		t.Fatalf("Apply = %v, want ErrNotApplied", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if calls < 2 {
		t.Errorf("forwarded %d times, want retries before the deadline", calls)
	}
}

// TestFollowerWithoutForwarderRefuses: a follower with no forwarder cannot
// apply a command; the leader is not known to it, so it reports not applied.
func TestFollowerWithoutForwarderRefuses(t *testing.T) {
	t.Parallel()
	_, follower, _, _ := startFwdPair(t, nil)
	_, err := follower.Apply(t.Context(), baseCommand())
	if !errors.Is(err, ErrNotApplied) {
		t.Fatalf("Apply = %v, want ErrNotApplied", err)
	}
}

// TestFollowerWithoutContactRefuses: once the leader has been silent for too
// long, a follower does not forward; the command is not applied.
func TestFollowerWithoutContactRefuses(t *testing.T) {
	t.Parallel()
	leader, follower, partition, _ := startFwdPair(t, fwdToLeader)
	_ = leader
	partition()
	rrWaitFor(t, "the follower to lose contact", func() bool {
		return leaderContactStale(follower.raft.LastContact(), time.Now(), follower.heartbeatTimeout())
	})
	_, err := follower.Apply(t.Context(), baseCommand())
	if !errors.Is(err, ErrNotApplied) {
		t.Fatalf("Apply without leader contact = %v, want ErrNotApplied", err)
	}
}

// TestApplyAsLeaderRules: only the leader proposes; a command from a newer
// binary than this node supports is refused before it reaches the log.
func TestApplyAsLeaderRules(t *testing.T) {
	t.Parallel()
	leader, follower, _, _ := startFwdPair(t, nil)
	_, err := follower.ApplyAsLeader(t.Context(), baseCommand())
	if !errors.Is(err, ErrNotApplied) {
		t.Errorf("ApplyAsLeader on a follower = %v, want ErrNotApplied", err)
	}

	cmd := baseCommand()
	cmd.Version = leader.MaxCommandVersion() + 1
	_, err = leader.ApplyAsLeader(t.Context(), cmd)
	var ce *CommandError
	if !errors.As(err, &ce) || ce.Code != CodeNotEnabled {
		t.Errorf("newer command version = %v, want %s", err, CodeNotEnabled)
	}
}

// TestMembersAndStaleMembershipChange: the configuration lists both servers
// with their suffrage; a membership change against an outdated index is
// refused as a concurrent change and leaves the configuration as it was.
func TestMembersAndStaleMembershipChange(t *testing.T) {
	t.Parallel()
	leader, follower, _, _ := startFwdPair(t, nil)
	members, index, err := leader.Members()
	if err != nil {
		t.Fatal(err)
	}
	voters := map[string]bool{}
	for _, m := range members {
		voters[m.ID] = m.Voter
	}
	if len(members) != 2 || !voters[leader.ID()] || voters[follower.ID()] {
		t.Fatalf("members %+v, want the leader as voter and the follower as nonvoter", members)
	}

	_, err = leader.RemoveServer(follower.ID(), index+1000, time.Second)
	if !errors.Is(err, ErrMembershipChanged) {
		t.Fatalf("RemoveServer with a stale index = %v, want ErrMembershipChanged", err)
	}
	if after, _, _ := leader.Members(); len(after) != 2 {
		t.Errorf("members after a refused change = %d, want 2", len(after))
	}

	_, err = follower.AddVoter("33333333-cccc-3333-8333-333333333333", "node3:9443", 0, time.Second)
	if !errors.Is(err, ErrNotApplied) {
		t.Errorf("AddVoter on a follower = %v, want ErrNotApplied", err)
	}
	_, err = follower.RemoveServer(leader.ID(), 0, time.Second)
	if !errors.Is(err, ErrNotApplied) {
		t.Errorf("RemoveServer on a follower = %v, want ErrNotApplied", err)
	}
}

// TestRemoveNonvoterSucceeds: the leader removes the nonvoter and the
// configuration shows the removal.
func TestRemoveNonvoterSucceeds(t *testing.T) {
	t.Parallel()
	leader, follower, _, _ := startFwdPair(t, nil)
	idx, err := leader.RemoveServer(follower.ID(), 0, 5*time.Second)
	if err != nil {
		t.Fatalf("RemoveServer: %v", err)
	}
	if idx == 0 {
		t.Error("removal has no configuration index")
	}
	members, _, err := leader.Members()
	if err != nil {
		t.Fatal(err)
	}
	if len(members) != 1 || members[0].ID != leader.ID() {
		t.Errorf("members after removal = %+v, want the leader only", members)
	}
}

// TestHeartbeatObservationsReachCallbacks: a partitioned peer reports failed
// heartbeats and, once healed, a resumed heartbeat; both reach the callbacks.
func TestHeartbeatObservationsReachCallbacks(t *testing.T) {
	t.Parallel()
	leader, follower, partition, heal := startFwdPair(t, nil)
	type event struct {
		peer string
		ok   bool
	}
	events := make(chan event, 64)
	leader.OnHeartbeat(func(peer string, ok bool, at time.Time) {
		if at.IsZero() {
			t.Error("observation without time")
		}
		events <- event{peer, ok}
	})
	resumed := make(chan string, 64)
	leader.OnPeerResumed(func(peer string) { resumed <- peer })

	partition()
	waitEvent(t, events, func(e event) bool { return e.peer == follower.ID() && !e.ok })
	heal()
	waitEvent(t, events, func(e event) bool { return e.peer == follower.ID() && e.ok })
	select {
	case peer := <-resumed:
		if peer != follower.ID() {
			t.Errorf("resumed peer %s, want %s", peer, follower.ID())
		}
	case <-time.After(20 * time.Second):
		t.Fatal("no resumed peer observed")
	}
}

// waitEvent reads events until one matches or the wait ends.
func waitEvent[T any](t *testing.T, events <-chan T, match func(T) bool) {
	t.Helper()
	deadline := time.After(20 * time.Second)
	for {
		select {
		case e := <-events:
			if match(e) {
				return
			}
		case <-deadline:
			t.Fatal("timed out waiting for the observation")
		}
	}
}

// TestNextBackoffDoublesToTheLimit and sleepContext are the pieces of the
// forwarding retry loop.
func TestNextBackoffDoublesToTheLimit(t *testing.T) {
	t.Parallel()
	cases := []struct{ in, want time.Duration }{
		{forwardBackoffStart, 2 * forwardBackoffStart},
		{forwardBackoffLimit / 2, forwardBackoffLimit},
		{forwardBackoffLimit, forwardBackoffLimit},
	}
	for _, tc := range cases {
		if got := nextBackoff(tc.in); got != tc.want {
			t.Errorf("nextBackoff(%v) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestSleepContextStopsOnCancel(t *testing.T) {
	t.Parallel()
	if !sleepContext(t.Context(), 0) {
		t.Error("sleepContext(0) = false, want true")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if sleepContext(ctx, time.Hour) {
		t.Error("sleepContext on a cancelled context = true, want false")
	}
}

func TestHeartbeatTimeoutUsesConfig(t *testing.T) {
	t.Parallel()
	n := &Node{cfg: Config{Timeout: 150 * time.Millisecond}}
	if got := n.heartbeatTimeout(); got != 150*time.Millisecond {
		t.Errorf("heartbeatTimeout = %v, want the configured 150ms", got)
	}
	n.cfg.Timeout = 0
	if got := n.heartbeatTimeout(); got != raft.DefaultConfig().HeartbeatTimeout {
		t.Errorf("heartbeatTimeout = %v, want the raft default", got)
	}
}

// TestHasStateReportsRaftData: an empty data directory has no state, a
// directory with a corrupt raft database is an error, and a started node has state.
func TestHasStateReportsRaftData(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	empty := t.TempDir()
	if has, err := HasState(empty); has || err != nil {
		t.Errorf("empty dir: HasState = %v, %v; want false, nil", has, err)
	}

	corrupt := t.TempDir()
	if err := os.MkdirAll(filepath.Join(corrupt, "raft"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(corrupt, "raft", raftDBFilename), []byte("not a database"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := HasState(corrupt); err == nil {
		t.Error("corrupt raft database: HasState returned no error")
	}

	dir := t.TempDir()
	n, err := Start(ctx, Config{NodeID: "44444444-4444-4444-8444-444444444444", Advertise: "node4:9443", DataDir: dir,
		Timeout: 200 * time.Millisecond, Logger: slog.New(slog.DiscardHandler), RaftLogLevel: "error"},
		openStore(t, dir), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := n.WaitLeader(ctx); err != nil {
		t.Fatal(err)
	}
	if err := n.Shutdown(); err != nil {
		t.Fatal(err)
	}
	if has, err := HasState(dir); !has || err != nil {
		t.Errorf("started node: HasState = %v, %v; want true, nil", has, err)
	}
}

// TestStartRejectsInvalidConfig: a node needs an ID and an advertise address,
// and a data directory that is not a directory is an error.
func TestStartRejectsInvalidConfig(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	dir := t.TempDir()
	notDir := filepath.Join(dir, "file")
	if err := os.WriteFile(notDir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		cfg  Config
	}{
		{name: "no node ID", cfg: Config{Advertise: "node1:9443", DataDir: t.TempDir()}},
		{name: "no advertise address", cfg: Config{NodeID: "55555555-5555-4555-8555-555555555555", DataDir: t.TempDir()}},
		{name: "data directory is a file", cfg: Config{NodeID: "55555555-5555-4555-8555-555555555555", Advertise: "node1:9443", DataDir: filepath.Join(notDir, "sub")}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.cfg.Logger = slog.New(slog.DiscardHandler)
			tc.cfg.RaftLogLevel = "error"
			if n, err := Start(ctx, tc.cfg, openStore(t, t.TempDir()), nil); err == nil {
				_ = n.Shutdown()
				t.Error("Start returned no error")
			}
		})
	}
}
