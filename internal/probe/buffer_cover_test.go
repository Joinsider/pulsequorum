// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package probe

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/store/sqlite"
)

// errBufferStore fails one operation of the real store, selected by op.
type errBufferStore struct {
	BufferStore
	op  string
	err error
	// calls counts IncrementalVacuum calls; onVacuum, if set, sees them.
	mu       sync.Mutex
	vacuums  int
	onVacuum func(n int)
}

var errInjected = errors.New("injected store failure")

func (s *errBufferStore) fail(op string) error {
	if s.op == op {
		return s.err
	}
	return nil
}

func (s *errBufferStore) Watermark(ctx context.Context, name string) (int64, error) {
	if err := s.fail("watermark"); err != nil {
		return 0, err
	}
	return s.BufferStore.Watermark(ctx, name)
}

func (s *errBufferStore) SetWatermark(ctx context.Context, name string, value int64) error {
	if err := s.fail("setwatermark"); err != nil {
		return err
	}
	return s.BufferStore.SetWatermark(ctx, name, value)
}

func (s *errBufferStore) DeleteStreamHeartbeatsUpTo(ctx context.Context, nodeID, inc string, maxSeq uint64, limit int) (int64, error) {
	if err := s.fail("deleteacked"); err != nil {
		return 0, err
	}
	return s.BufferStore.DeleteStreamHeartbeatsUpTo(ctx, nodeID, inc, maxSeq, limit)
}

func (s *errBufferStore) DeleteStreamHeartbeatsOlderThan(ctx context.Context, nodeID, inc string, afterSeq uint64, beforeMs int64, limit int) (int64, uint64, error) {
	if err := s.fail("deleteexpired"); err != nil {
		return 0, 0, err
	}
	return s.BufferStore.DeleteStreamHeartbeatsOlderThan(ctx, nodeID, inc, afterSeq, beforeMs, limit)
}

func (s *errBufferStore) DeleteOldestStreamHeartbeats(ctx context.Context, nodeID, inc string, ackedSeq uint64, limit int) (int64, int64, uint64, error) {
	if err := s.fail("deleteoldest"); err != nil {
		return 0, 0, 0, err
	}
	return s.BufferStore.DeleteOldestStreamHeartbeats(ctx, nodeID, inc, ackedSeq, limit)
}

func (s *errBufferStore) DBSizeBytes(ctx context.Context) (int64, error) {
	if err := s.fail("dbsize"); err != nil {
		return 0, err
	}
	return s.BufferStore.DBSizeBytes(ctx)
}

func (s *errBufferStore) UnackedStats(ctx context.Context, nodeID, inc string, afterSeq uint64) (uint64, int64, error) {
	if err := s.fail("unacked"); err != nil {
		return 0, 0, err
	}
	return s.BufferStore.UnackedStats(ctx, nodeID, inc, afterSeq)
}

func (s *errBufferStore) IncrementalVacuum(ctx context.Context, pages int) error {
	s.mu.Lock()
	s.vacuums++
	n := s.vacuums
	s.mu.Unlock()
	if s.onVacuum != nil {
		s.onVacuum(n)
	}
	if err := s.fail("vacuum"); err != nil {
		return err
	}
	return s.BufferStore.IncrementalVacuum(ctx, pages)
}

func quietLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// TestNewBufferLoadFailures: a watermark that cannot be read stops the buffer
// from starting, so no state is guessed.
func TestNewBufferLoadFailures(t *testing.T) {
	m := openTestMetricsStore(t)
	_, err := NewBuffer(context.Background(), BufferOptions{Store: &errBufferStore{BufferStore: m, op: "watermark", err: errInjected}, NodeID: "n1"})
	if !errors.Is(err, errInjected) || !strings.HasPrefix(err.Error(), "load ") {
		t.Fatalf("NewBuffer = %v, want a wrapped load error", err)
	}
}

// TestBufferCleanupStoreFailures: each failing store operation stops the
// cleanup with an error that names the step; the buffer keeps no half state.
func TestBufferCleanupStoreFailures(t *testing.T) {
	tests := []struct {
		name    string
		op      string
		prepare func(t *testing.T, m *sqlite.MetricsStore, clk *fakeClock, buf *Buffer)
		wantErr string
	}{
		{
			name: "acked deletion", op: "deleteacked", wantErr: "delete acked heartbeats",
			prepare: func(t *testing.T, _ *sqlite.MetricsStore, clk *fakeClock, buf *Buffer) {
				if err := buf.RecordAck(context.Background(), 1); err != nil {
					t.Fatal(err)
				}
				clk.Advance(defaultAckRetain + time.Minute)
			},
		},
		{
			name: "expired deletion", op: "deleteexpired", wantErr: "delete expired heartbeats",
		},
		{
			name: "database size", op: "dbsize", wantErr: "read db size",
		},
		{
			name: "vacuum", op: "vacuum", wantErr: "incremental vacuum",
		},
		{
			name: "oldest deletion", op: "deleteoldest", wantErr: "delete oldest heartbeats",
			prepare: func(_ *testing.T, _ *sqlite.MetricsStore, _ *fakeClock, buf *Buffer) {
				buf.maxBytes = 1
			},
		},
		{
			name: "persisting the loss watermark", op: "setwatermark", wantErr: "persist probe_lost_below",
			prepare: func(t *testing.T, m *sqlite.MetricsStore, clk *fakeClock, _ *Buffer) {
				insertTestHeartbeats(t, m, "probe-x", []uint64{1}, func(uint64) int64 {
					return clk.Now().Add(-2 * defaultMaxAge).UnixMilli()
				})
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			m := openTestMetricsStore(t)
			clk := newFakeClock(time.Unix(1_700_000_000, 0).UTC())
			fs := &errBufferStore{BufferStore: m, op: tc.op, err: errInjected}
			buf, err := NewBuffer(ctx, BufferOptions{Store: fs, NodeID: "probe-x", Now: clk.Now, Log: quietLog()})
			if err != nil {
				t.Fatal(err)
			}
			if tc.prepare != nil {
				tc.prepare(t, m, clk, buf)
			}
			err = buf.Cleanup(ctx)
			if !errors.Is(err, errInjected) || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Cleanup = %v, want %q wrapping the store failure", err, tc.wantErr)
			}
		})
	}
}

// TestBufferStatusStoreFailures: Status reports which read failed.
func TestBufferStatusStoreFailures(t *testing.T) {
	m := openTestMetricsStore(t)
	for op, want := range map[string]string{"dbsize": "read db size", "unacked": "read unacked stats"} {
		fs := &errBufferStore{BufferStore: m, op: op, err: errInjected}
		buf, err := NewBuffer(context.Background(), BufferOptions{Store: fs, NodeID: "probe-s", Log: quietLog()})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := buf.Status(context.Background()); !errors.Is(err, errInjected) || !strings.Contains(err.Error(), want) {
			t.Errorf("Status with %s failing = %v, want %q", op, err, want)
		}
	}
}

// TestBufferCleanupCanceled: a cancelled context stops the cleanup before it
// deletes anything.
func TestBufferCleanupCanceled(t *testing.T) {
	m := openTestMetricsStore(t)
	clk := newFakeClock(time.Unix(1_700_000_000, 0).UTC())
	insertTestHeartbeats(t, m, "probe-c", []uint64{1, 2}, func(uint64) int64 {
		return clk.Now().Add(-2 * defaultMaxAge).UnixMilli()
	})
	buf, err := NewBuffer(context.Background(), BufferOptions{Store: m, NodeID: "probe-c", Now: clk.Now, Log: quietLog()})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := buf.Cleanup(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Cleanup(canceled) = %v, want context.Canceled", err)
	}
	if got := remainingTestSeqs(t, m, "probe-c"); len(got) != 2 {
		t.Errorf("remaining = %v, want both heartbeats kept", got)
	}
}

// TestRunCleanupRunsPeriodicallyAndSurvivesErrors: the loop runs Cleanup on
// every tick, keeps running after a failed Cleanup, and returns when its
// context ends. It is driven by the store calls, not by sleeps.
func TestRunCleanupRunsPeriodicallyAndSurvivesErrors(t *testing.T) {
	m := openTestMetricsStore(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	secondRun := make(chan struct{})
	var once sync.Once
	fs := &errBufferStore{BufferStore: m, op: "dbsize", err: errInjected}
	fs.onVacuum = func(n int) {
		if n >= 2 {
			once.Do(func() { close(secondRun) })
		}
	}
	buf, err := NewBuffer(ctx, BufferOptions{Store: fs, NodeID: "probe-r", Log: quietLog()})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		buf.RunCleanup(ctx, time.Millisecond)
		close(done)
	}()
	select {
	case <-secondRun:
	case <-t.Context().Done():
		t.Fatal("RunCleanup did not run a second cycle after a failed one")
	}
	cancel()
	<-done
}

// TestRunCleanupReturnsWhenCanceledBeforeStart: a context that is already
// done makes RunCleanup return without running Cleanup.
func TestRunCleanupReturnsWhenCanceledBeforeStart(t *testing.T) {
	m := openTestMetricsStore(t)
	fs := &errBufferStore{BufferStore: m}
	buf, err := NewBuffer(context.Background(), BufferOptions{Store: fs, NodeID: "probe-d", Log: quietLog()})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	buf.RunCleanup(ctx, 0) // default interval; must return at once
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if fs.vacuums != 0 {
		t.Errorf("Cleanup ran %d times after cancellation", fs.vacuums)
	}
}
