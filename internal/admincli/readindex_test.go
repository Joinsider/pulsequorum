// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package admincli

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// fixedSource returns a context-aware fake for values, one per call; the last
// one repeats. The number of calls is returned as well.
func fixedSource(values ...uint64) (func(context.Context) (uint64, error), *int) {
	applied, calls := appliedSequence(values...)
	return func(context.Context) (uint64, error) { return applied() }, calls
}

// appliedSequence returns the values of a fake applied index, one per call;
// the last one repeats.
func appliedSequence(values ...uint64) (func() (uint64, error), *int) {
	calls := 0
	return func() (uint64, error) {
		i := min(calls, len(values)-1)
		calls++
		return values[i], nil
	}, &calls
}

func TestWaitAppliedCatchesUp(t *testing.T) {
	applied, calls := appliedSequence(0, 5, 9, 10)
	if err := waitApplied(context.Background(), 10, time.Second, time.Millisecond, applied); err != nil {
		t.Fatal(err)
	}
	if *calls != 4 {
		t.Errorf("polled %d times, want 4", *calls)
	}
}

func TestWaitAppliedAlreadyCaughtUp(t *testing.T) {
	applied, calls := appliedSequence(12)
	if err := waitApplied(context.Background(), 10, time.Second, time.Millisecond, applied); err != nil {
		t.Fatal(err)
	}
	if *calls != 1 {
		t.Errorf("polled %d times, want 1", *calls)
	}
}

func TestWaitAppliedTimeout(t *testing.T) {
	applied, _ := appliedSequence(3)
	err := waitApplied(context.Background(), 10, 20*time.Millisecond, time.Millisecond, applied)
	if err == nil || !strings.Contains(err.Error(), "applied 3 < commit 10") {
		t.Fatalf("err = %v, want the catch-up error", err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want the deadline wrapped", err)
	}
}

func TestWaitAppliedReadError(t *testing.T) {
	boom := errors.New("disk gone")
	applied := func() (uint64, error) { return 0, boom }
	err := waitApplied(context.Background(), 1, time.Second, time.Millisecond, applied)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want %v", err, boom)
	}
}

func TestWaitAppliedContextCanceled(t *testing.T) {
	applied, _ := appliedSequence(0)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := waitApplied(ctx, 1, time.Minute, time.Millisecond, applied)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestWaitStableSettles(t *testing.T) {
	applied, calls := appliedSequence(3, 4, 5, 5, 9)
	if err := waitStable(context.Background(), time.Second, time.Millisecond, applied); err != nil {
		t.Fatal(err)
	}
	if *calls != 4 {
		t.Errorf("polled %d times, want 4 (stable at the second 5)", *calls)
	}
}

func TestWaitStableTimeout(t *testing.T) {
	var n uint64
	applied := func() (uint64, error) { n++; return n, nil } // never stable
	err := waitStable(context.Background(), 20*time.Millisecond, time.Millisecond, applied)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the deadline wrapped", err)
	}
}

func TestWaitStableReadError(t *testing.T) {
	boom := errors.New("disk gone")
	err := waitStable(context.Background(), time.Second, time.Millisecond, func() (uint64, error) { return 0, boom })
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want %v", err, boom)
	}
}

// TestWaitReadIndexNoOpEntry: the leader's commit index runs ahead of the FSM
// (no-op entries never reach it). The read index still completes, because the
// node status reaches the commit index and the FSM index stays stable.
func TestWaitReadIndexNoOpEntry(t *testing.T) {
	commit, _ := fixedSource(10)
	node, nodeCalls := fixedSource(4, 9, 10)
	fsm, _ := fixedSource(7)
	src := readIndexSource{Commit: commit, NodeApplied: node, FSMApplied: fsm}
	got, err := waitReadIndex(context.Background(), src, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if got != 10 {
		t.Errorf("read index = %d, want 10", got)
	}
	if *nodeCalls < 3 {
		t.Errorf("node status polled %d times, want at least 3", *nodeCalls)
	}
}

// TestWaitReadIndexWaitsForFSMBatch: the FSM index moves once more after the
// node status has reached the commit index; the wait ends only when it is stable.
func TestWaitReadIndexWaitsForFSMBatch(t *testing.T) {
	commit, _ := fixedSource(10)
	node, _ := fixedSource(10)
	fsm, fsmCalls := appliedSequence(5, 6, 8, 8, 8)
	src := readIndexSource{Commit: commit, NodeApplied: node, FSMApplied: func(context.Context) (uint64, error) { return fsm() }}
	if _, err := waitReadIndex(context.Background(), src, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	if *fsmCalls != 4 {
		t.Errorf("FSM polled %d times, want 4 (stable at the second 8)", *fsmCalls)
	}
}

func TestWaitReadIndexNoLeader(t *testing.T) {
	commit := func(context.Context) (uint64, error) { return 0, errNoLeader() }
	node, nodeCalls := fixedSource(10)
	src := readIndexSource{Commit: commit, NodeApplied: node, FSMApplied: node}
	_, err := waitReadIndex(context.Background(), src, time.Second)
	if err == nil || !strings.Contains(err.Error(), "pulsequorum admin recover") {
		t.Fatalf("err = %v, want the no-leader error", err)
	}
	if *nodeCalls != 0 {
		t.Errorf("node status polled %d times after a failed commit read, want 0", *nodeCalls)
	}
}

func TestWaitReadIndexCatchUpTimeout(t *testing.T) {
	commit, _ := fixedSource(10)
	node, _ := fixedSource(3)
	fsm, _ := fixedSource(0)
	src := readIndexSource{Commit: commit, NodeApplied: node, FSMApplied: fsm}
	_, err := waitReadIndex(context.Background(), src, 20*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "applied 3 < commit 10") {
		t.Fatalf("err = %v, want the catch-up error", err)
	}
}

// TestNoLeaderText: the shared no-leader error keeps the text of the recovery
// hint that the operator is pointed to.
func TestNoLeaderText(t *testing.T) {
	if !strings.Contains(errNoLeader().Error(), "pulsequorum admin recover") {
		t.Errorf("no-leader error lacks the recovery hint: %v", errNoLeader())
	}
}
