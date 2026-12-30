// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package cluster

import (
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/secrets"
	"github.com/joinsider/pulsequorum/internal/store"
)

// testKEK returns a master key for the tests.
func testKEK(t *testing.T) *secrets.KEK {
	t.Helper()
	kek, err := secrets.LoadKEK("", base64.StdEncoding.EncodeToString([]byte(strings.Repeat("k", 32))), "")
	if err != nil {
		t.Fatal(err)
	}
	return kek
}

var errKeysFault = errors.New("injected key fault")

// fakeKeyCoordinator is a Coordinator whose leadership and proposals are set by the test.
type fakeKeyCoordinator struct {
	Coordinator
	waitErr, applyErr error
	leader            bool
	applied           int
}

func (c *fakeKeyCoordinator) WaitLeader(context.Context) error { return c.waitErr }

func (c *fakeKeyCoordinator) IsLeader() bool { return c.leader }

func (c *fakeKeyCoordinator) Apply(context.Context, *pb.Command) (ApplyResult, error) {
	c.applied++
	return ApplyResult{}, c.applyErr
}

// keyListState fails ListSecretKeys with keysErr, if set, and calls onList on each call.
type keyListState struct {
	store.State
	keysErr error
	onList  func()
}

func (s *keyListState) ListSecretKeys(ctx context.Context) ([]store.SecretKey, error) {
	if s.onList != nil {
		s.onList()
	}
	if s.keysErr != nil {
		return nil, s.keysErr
	}
	return s.State.ListSecretKeys(ctx)
}

func TestEnsureSecretKeyFailures(t *testing.T) {
	t.Parallel()
	kek := testKEK(t)
	st := openStore(t, t.TempDir())
	ctx := t.Context()

	t.Run("no leader before the context ends", func(t *testing.T) {
		c := &fakeKeyCoordinator{waitErr: errKeysFault}
		if err := EnsureSecretKey(ctx, c, st, kek); !errors.Is(err, errKeysFault) {
			t.Fatalf("err = %v, want the wait error", err)
		}
		if c.applied != 0 {
			t.Errorf("%d proposals without a leader, want none", c.applied)
		}
	})

	t.Run("key list fails", func(t *testing.T) {
		c := &fakeKeyCoordinator{leader: true}
		failing := &keyListState{State: st, keysErr: errKeysFault}
		if err := EnsureSecretKey(ctx, c, failing, kek); !errors.Is(err, errKeysFault) {
			t.Fatalf("err = %v, want the list error", err)
		}
		if c.applied != 0 {
			t.Errorf("%d proposals after a failed list, want none", c.applied)
		}
	})

	t.Run("follower does not create a key", func(t *testing.T) {
		c := &fakeKeyCoordinator{leader: false}
		if err := EnsureSecretKey(ctx, c, st, kek); err != nil {
			t.Fatalf("err = %v, want nil", err)
		}
		if c.applied != 0 {
			t.Errorf("follower proposed %d keys, want none", c.applied)
		}
	})

	t.Run("rejected creation is returned", func(t *testing.T) {
		c := &fakeKeyCoordinator{leader: true, applyErr: errKeysFault}
		if err := EnsureSecretKey(ctx, c, st, kek); !errors.Is(err, errKeysFault) {
			t.Fatalf("err = %v, want the proposal error", err)
		}
	})
}

// TestRotateSecretKeyReportsProposalFailure: a data key that cannot be stored is
// an error and is not reported as stored.
func TestRotateSecretKeyReportsProposalFailure(t *testing.T) {
	t.Parallel()
	c := &fakeKeyCoordinator{leader: true, applyErr: errKeysFault}
	err := RotateSecretKey(t.Context(), c, newAlertFSM(t, t.TempDir()).st, testKEK(t), "rotate:test")
	if !errors.Is(err, errKeysFault) {
		t.Fatalf("RotateSecretKey err = %v, want the proposal error", err)
	}
	if c.applied != 1 {
		t.Errorf("proposals = %d, want 1", c.applied)
	}
}

// TestRunKeyRotationRotatesOldKeys: a leader rotates the data key once the
// active one is older than maxAge; the run ends with its context.
func TestRunKeyRotationRotatesOldKeys(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	dir := t.TempDir()
	st := openStore(t, dir)
	n, err := Start(ctx, Config{NodeID: "77777777-7777-4777-8777-777777777777", Advertise: "node1:9443", DataDir: dir,
		Timeout: 200 * time.Millisecond, Logger: slog.New(slog.DiscardHandler), RaftLogLevel: "error"}, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = n.Shutdown() }()
	if err := n.WaitLeader(ctx); err != nil {
		t.Fatal(err)
	}
	kek := testKEK(t)
	if err := EnsureSecretKey(ctx, n, st, kek); err != nil {
		t.Fatal(err)
	}

	runCtx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		RunKeyRotation(runCtx, n, st, kek, time.Nanosecond, time.Millisecond, slog.New(slog.DiscardHandler))
	}()
	rrWaitFor(t, "a rotated key", func() bool {
		keys, err := st.ListSecretKeys(ctx)
		return err == nil && len(keys) >= 2
	})
	stop()
	<-done
}

// TestRunKeyRotationKeepsYoungKey: a key younger than maxAge is not rotated.
func TestRunKeyRotationKeepsYoungKey(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	dir := t.TempDir()
	st := openStore(t, dir)
	n, err := Start(ctx, Config{NodeID: "88888888-8888-4888-8888-888888888888", Advertise: "node1:9443", DataDir: dir,
		Timeout: 200 * time.Millisecond, Logger: slog.New(slog.DiscardHandler), RaftLogLevel: "error"}, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = n.Shutdown() }()
	if err := n.WaitLeader(ctx); err != nil {
		t.Fatal(err)
	}
	kek := testKEK(t)
	if err := EnsureSecretKey(ctx, n, st, kek); err != nil {
		t.Fatal(err)
	}

	// Each tick lists the keys once; the run ends after three ticks.
	var ticks atomic.Int32
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	counting := &keyListState{State: st, onList: func() {
		if ticks.Add(1) == 3 {
			stop()
		}
	}}
	RunKeyRotation(runCtx, n, counting, kek, 24*time.Hour, time.Millisecond, slog.New(slog.DiscardHandler))
	if ticks.Load() < 3 {
		t.Fatalf("ticks = %d, want the run to check the key three times", ticks.Load())
	}
	keys, err := st.ListSecretKeys(ctx)
	if err != nil || len(keys) != 1 {
		t.Errorf("keys = %d, %v; want the one young key", len(keys), err)
	}
}

// TestRunAuditPruneEndsWithContext: the prune loop returns when its context ends.
func TestRunAuditPruneEndsWithContext(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	RunAuditPrune(ctx, nil, nil, time.Hour, 0, slog.New(slog.DiscardHandler))
}
