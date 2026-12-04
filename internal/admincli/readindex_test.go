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

// TestNoLeaderText: the shared no-leader error keeps the text of the recovery
// hint that the operator is pointed to.
func TestNoLeaderText(t *testing.T) {
	if !strings.Contains(errNoLeader().Error(), "pulsequorum admin recover") {
		t.Errorf("no-leader error lacks the recovery hint: %v", errNoLeader())
	}
}
