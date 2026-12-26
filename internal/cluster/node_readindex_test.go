// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package cluster

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/raft"
)

// rrWaitFor polls cond until it holds or ctx ends. It is the only wait in these
// tests: raft reports leadership and membership changes asynchronously.
func rrWaitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.After(20 * time.Second)
	for !cond() {
		select {
		case <-deadline:
			t.Fatalf("timed out waiting for %s", what)
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// rrPair starts a voter (leader) and a nonvoter that follows it over an
// in-memory transport. The follower asks the leader for its commit index
// through LeaderCommitIndex: with reader true the closure answers the leader's
// commit index, or an error while failing is set; with reader false the
// follower has no reader at all.
func rrPair(t *testing.T, reader bool, failing *atomic.Bool) (leader, follower *Node) {
	t.Helper()
	leader, follower, _, _ = rrPairWith(t, func(a *Node) func(context.Context, string) (uint64, error) {
		if !reader {
			return nil
		}
		return func(context.Context, string) (uint64, error) {
			if failing != nil && failing.Load() {
				return 0, errors.New("leader unreachable")
			}
			return a.Status().CommitIndex, nil
		}
	})
	return leader, follower
}

// rrPairWith is rrPair with a custom commit index reader. mkReader receives the
// leader once it runs; a nil result leaves the follower without a reader.
// partition cuts the leader's replication to the follower and heal restores it.
func rrPairWith(t *testing.T, mkReader func(leader *Node) func(context.Context, string) (uint64, error)) (leader, follower *Node, partition, heal func()) {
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
	b, err := Start(ctx, Config{NodeID: "22222222-bbbb-2222-8222-222222222222", Advertise: "node2:9443",
		DataDir: dirB, Timeout: 200 * time.Millisecond, Join: true, Transport: trB,
		LeaderCommitIndex: mkReader(a), Logger: slog.New(slog.DiscardHandler), RaftLogLevel: "error"},
		openStore(t, dirB), nil)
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
	partition = func() { trA.Disconnect(addrB) }
	heal = func() { trA.Connect(addrB, trB) }
	return a, b, partition, heal
}

// A node that is not the leader cannot install a restored state.
func TestRestoreStateRequiresLeader(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	dir := t.TempDir()
	n, err := Start(ctx, Config{NodeID: "77777777-7777-7777-7777-777777777777", Advertise: "node2:9443", DataDir: dir,
		Timeout: 200 * time.Millisecond, Join: true, Logger: slog.New(slog.DiscardHandler), RaftLogLevel: "error"},
		openStore(t, dir), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = n.Shutdown() }()

	err = n.RestoreState(ctx, filepath.Join(dir, "unused.db"), 0, time.Second)
	if !errors.Is(err, ErrNotApplied) {
		t.Fatalf("RestoreState on a follower = %v, want ErrNotApplied", err)
	}
}

// The leader reports a missing or cancelled restore file before it touches raft.
func TestRestoreStateRejectsMissingFileAndCancelledContext(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	dir := t.TempDir()
	n, err := Start(ctx, Config{NodeID: "88888888-8888-8888-8888-888888888888", Advertise: "node1:9443", DataDir: dir,
		Timeout: 200 * time.Millisecond, Logger: slog.New(slog.DiscardHandler), RaftLogLevel: "error"},
		openStore(t, dir), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = n.Shutdown() }()
	if err := n.WaitLeader(ctx); err != nil {
		t.Fatal(err)
	}

	err = n.RestoreState(ctx, filepath.Join(dir, "missing.db"), 0, time.Second)
	if err == nil || !strings.Contains(err.Error(), "open state file") {
		t.Errorf("missing file: err = %v, want an open error", err)
	}

	cancelled, stop := context.WithCancel(ctx)
	stop()
	err = n.RestoreState(cancelled, filepath.Join(dir, "missing.db"), 0, time.Second)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled context: err = %v, want context.Canceled", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "missing.db")); statErr == nil {
		t.Error("RestoreState created the file it was given")
	}
}

// ADR 0038, 3B: a follower takes the read index from the leader's commit index
// and waits for its own FSM to reach it.
func TestWaitReadIndexFollower(t *testing.T) {
	t.Parallel()
	var failing atomic.Bool
	leader, follower := rrPair(t, true, &failing)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	cmd, err := NewPutTenant("readindex:f1", "tenant-f", TenantDocument{Name: "f", Plan: "default"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := leader.Apply(ctx, cmd)
	if err != nil {
		t.Fatal(err)
	}

	failing.Store(true)
	if _, err := follower.WaitReadIndex(ctx, 5*time.Second); err == nil || !strings.Contains(err.Error(), "read commit index of leader") {
		t.Fatalf("WaitReadIndex with an unreachable leader: err = %v", err)
	}

	failing.Store(false)
	idx, err := follower.WaitReadIndex(ctx, 5*time.Second)
	if err != nil {
		t.Fatalf("WaitReadIndex: %v", err)
	}
	if idx < res.Index {
		t.Errorf("read index = %d, want >= %d (the applied command)", idx, res.Index)
	}
	if got := follower.FSM().AppliedIndex(); got < res.Index {
		t.Errorf("follower FSM applied index = %d after WaitReadIndex, want >= %d", got, res.Index)
	}
}

// A follower without a commit index reader cannot take a read index.
func TestWaitReadIndexFollowerWithoutReader(t *testing.T) {
	t.Parallel()
	_, follower := rrPair(t, false, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_, err := follower.WaitReadIndex(ctx, 5*time.Second)
	if err == nil || !strings.Contains(err.Error(), "no leader commit index reader") {
		t.Fatalf("err = %v, want the missing-reader error", err)
	}
}

// A follower whose log holds only configuration and no-op entries has no
// command to wait for: the read index is the leader's commit index at once.
func TestWaitReadIndexFollowerWithoutCommands(t *testing.T) {
	t.Parallel()
	leader, follower := rrPair(t, true, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// Nothing is applied on the leader after the nonvoter joined, so its commit
	// index is stable. Wait until the follower has applied up to it: then every
	// command lies at or below the local applied index.
	want := leader.Status().CommitIndex
	rrWaitFor(t, "the follower to apply the commit index", func() bool {
		return follower.Status().AppliedIndex >= want
	})
	idx, err := follower.WaitReadIndex(ctx, 5*time.Second)
	if err != nil {
		t.Fatalf("WaitReadIndex: %v", err)
	}
	if idx < want {
		t.Errorf("read index = %d, want >= the leader's commit index %d", idx, want)
	}
}

// The commit index names an entry the follower has not received yet. The
// follower is partitioned from the leader while the call starts. The reader
// makes the leader commit the next entry, and the partition heals only after a
// short delay. WaitReadIndex must wait for that entry instead of failing on the
// missing log entry. Without the wait the call fails at once with
// "read raft log entry N: log not found", because the delay outlasts the scan.
func TestWaitReadIndexFollowerEntryArrivesLater(t *testing.T) {
	t.Parallel()
	var partition, heal func()
	var leader, follower *Node
	leader, follower, partition, heal = rrPairWith(t, func(l *Node) func(context.Context, string) (uint64, error) {
		return func(ctx context.Context, _ string) (uint64, error) {
			cmd, err := NewPutTenant("readindex:late", "tenant-late", TenantDocument{Name: "late", Plan: "default"})
			if err != nil {
				return 0, err
			}
			if _, err := l.Apply(ctx, cmd); err != nil {
				return 0, err
			}
			// The follower receives the entry only after the delay.
			timer := time.AfterFunc(100*time.Millisecond, heal)
			t.Cleanup(func() { timer.Stop() })
			return l.Status().CommitIndex, nil
		}
	})
	partition()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	idx, err := follower.WaitReadIndex(ctx, 10*time.Second)
	if err != nil {
		t.Fatalf("WaitReadIndex: %v", err)
	}
	if idx != leader.Status().CommitIndex {
		t.Errorf("read index = %d, want the leader's commit index %d", idx, leader.Status().CommitIndex)
	}
	if got := follower.FSM().AppliedIndex(); got < idx {
		t.Errorf("follower FSM applied index = %d after WaitReadIndex, want >= %d", got, idx)
	}
}

// A commit index that the leader never reaches ends the wait with the context's
// deadline error.
func TestWaitReadIndexFollowerDeadline(t *testing.T) {
	t.Parallel()
	_, follower, _, _ := rrPairWith(t, func(l *Node) func(context.Context, string) (uint64, error) {
		return func(context.Context, string) (uint64, error) {
			return l.Status().CommitIndex + 1000, nil
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	_, err := follower.WaitReadIndex(ctx, 300*time.Millisecond)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("WaitReadIndex for an index never reached: err = %v, want context.DeadlineExceeded", err)
	}
}

// Once the applied index covers the commit index, a missing log entry was
// compacted into a snapshot. lastCommandIndex then reports no command.
func TestLastCommandIndexMissingEntry(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	dir := t.TempDir()
	n, err := Start(ctx, Config{NodeID: "99999999-9999-9999-8999-999999999999", Advertise: "node1:9443", DataDir: dir,
		Timeout: 200 * time.Millisecond, Logger: slog.New(slog.DiscardHandler), RaftLogLevel: "error"},
		openStore(t, dir), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = n.Shutdown() }()

	// No entry at this index exists in the log.
	got, err := n.lastCommandIndex(0, 1<<40)
	if err != nil {
		t.Fatalf("lastCommandIndex with a missing entry: err = %v, want nil", err)
	}
	if got != 0 {
		t.Errorf("lastCommandIndex with a missing entry = %d, want 0", got)
	}
}
