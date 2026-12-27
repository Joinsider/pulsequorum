// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package tenantpurge

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/store"
	"github.com/joinsider/pulsequorum/internal/store/sqlite"
)

var errPurgeFault = errors.New("injected fault")

// faultMetrics wraps the SQLite metrics store and injects failures or hooks
// into the purge calls.
type faultMetrics struct {
	*sqlite.MetricsStore
	purgedErr     error
	purgeErr      error
	failTenant    string
	markErr       error
	onPurgedList  func()
	onPurgeTenant func()
}

func (m *faultMetrics) PurgedTenants(ctx context.Context) ([]string, error) {
	if m.purgedErr != nil {
		return nil, m.purgedErr
	}
	ids, err := m.MetricsStore.PurgedTenants(ctx)
	if m.onPurgedList != nil {
		m.onPurgedList()
	}
	return ids, err
}

func (m *faultMetrics) PurgeTenant(ctx context.Context, tenantID string, batch int) (int64, error) {
	if m.purgeErr != nil && tenantID == m.failTenant {
		return 0, m.purgeErr
	}
	n, err := m.MetricsStore.PurgeTenant(ctx, tenantID, batch)
	if m.onPurgeTenant != nil {
		m.onPurgeTenant()
	}
	return n, err
}

func (m *faultMetrics) MarkTenantPurged(ctx context.Context, tenantID string, atMs int64) error {
	if m.markErr != nil {
		return m.markErr
	}
	return m.MetricsStore.MarkTenantPurged(ctx, tenantID, atMs)
}

// countingState counts the tombstone lists and can cancel the run on a given call.
type countingState struct {
	store.State
	calls    int
	err      error
	cancelAt int
	cancel   context.CancelFunc
}

func (c *countingState) ListDeletedTenants(context.Context) ([]store.DeletedTenant, error) {
	c.calls++
	if c.calls == c.cancelAt && c.cancel != nil {
		c.cancel()
	}
	return nil, c.err
}

// faultJob builds a job over metrics with batches of one row and a long pause,
// so that a cancelled context is seen at the pause.
func faultJob(f *fixture, metrics store.Metrics, snapshot func() error) *Job {
	return New(Options{
		State: f.state, Metrics: metrics, Tombstones: NewTombstones(), Snapshot: snapshot,
		BatchSize: 1, Pause: time.Hour, Logger: slog.New(slog.DiscardHandler),
	})
}

func TestNewAppliesDefaults(t *testing.T) {
	j := New(Options{})
	if j.opts.Interval != DefaultInterval || j.opts.BatchSize != DefaultBatchSize || j.opts.Pause != defaultPause {
		t.Errorf("defaults: interval %v, batch %d, pause %v", j.opts.Interval, j.opts.BatchSize, j.opts.Pause)
	}
	if j.opts.Now == nil || j.opts.Logger == nil {
		t.Error("clock or logger not defaulted")
	}
}

func TestCycleStopsWhenContextEndsBeforePurge(t *testing.T) {
	f := newFixture(t)
	if _, err := f.metrics.InsertHeartbeats(f.ctx, f.heartbeats("gone", 3)); err != nil {
		t.Fatal(err)
	}
	f.state.deleted = []store.DeletedTenant{{ID: "gone"}}
	ctx, cancel := context.WithCancel(f.ctx)
	defer cancel()
	metrics := &faultMetrics{MetricsStore: f.metrics, onPurgedList: cancel}

	err := faultJob(f, metrics, nil).Cycle(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Cycle error = %v, want context.Canceled", err)
	}
	if got := f.count("gone"); got != 3 {
		t.Errorf("gone rows = %d, want 3 untouched", got)
	}
	if purged, _ := f.metrics.PurgedTenants(f.ctx); len(purged) != 0 {
		t.Errorf("purged = %v, want none", purged)
	}
}

func TestCycleReportsPurgedListError(t *testing.T) {
	f := newFixture(t)
	f.state.deleted = []store.DeletedTenant{{ID: "gone"}}
	metrics := &faultMetrics{MetricsStore: f.metrics, purgedErr: errPurgeFault}
	err := faultJob(f, metrics, nil).Cycle(f.ctx)
	if !errors.Is(err, errPurgeFault) {
		t.Fatalf("Cycle error = %v, want the list fault", err)
	}
}

func TestCycleContinuesPastFailingTenant(t *testing.T) {
	f := newFixture(t)
	if _, err := f.metrics.InsertHeartbeats(f.ctx, append(f.heartbeats("bad", 2), f.heartbeats("good", 2)...)); err != nil {
		t.Fatal(err)
	}
	f.state.deleted = []store.DeletedTenant{{ID: "bad"}, {ID: "good"}}
	metrics := &faultMetrics{MetricsStore: f.metrics, failTenant: "bad", purgeErr: errPurgeFault}
	job := faultJob(f, metrics, nil)
	job.opts.Pause = time.Microsecond

	err := job.Cycle(f.ctx)
	if !errors.Is(err, errPurgeFault) {
		t.Fatalf("Cycle error = %v, want the fault of the bad tenant", err)
	}
	if got := f.count("good"); got != 0 {
		t.Errorf("good rows = %d, want 0: a failing tenant must not stop the others", got)
	}
	if got := f.count("bad"); got != 2 {
		t.Errorf("bad rows = %d, want 2 untouched", got)
	}
	purged, _ := f.metrics.PurgedTenants(f.ctx)
	if !slices.Equal(purged, []string{"good"}) {
		t.Errorf("purged = %v, want [good] only", purged)
	}
}

func TestCycleMarkFailureRetriedNextCycle(t *testing.T) {
	f := newFixture(t)
	if _, err := f.metrics.InsertHeartbeats(f.ctx, f.heartbeats("gone", 2)); err != nil {
		t.Fatal(err)
	}
	f.state.deleted = []store.DeletedTenant{{ID: "gone"}}
	metrics := &faultMetrics{MetricsStore: f.metrics, markErr: errPurgeFault}
	job := faultJob(f, metrics, nil)
	job.opts.Pause = time.Microsecond

	if err := job.Cycle(f.ctx); !errors.Is(err, errPurgeFault) {
		t.Fatalf("first Cycle error = %v, want the mark fault", err)
	}
	if got := f.count("gone"); got != 0 {
		t.Errorf("rows after the purge = %d, want 0", got)
	}
	if purged, _ := f.metrics.PurgedTenants(f.ctx); len(purged) != 0 {
		t.Errorf("purged = %v after a failed mark, want none", purged)
	}

	metrics.markErr = nil
	if err := job.Cycle(f.ctx); err != nil {
		t.Fatalf("second Cycle: %v", err)
	}
	if purged, _ := f.metrics.PurgedTenants(f.ctx); !slices.Equal(purged, []string{"gone"}) {
		t.Errorf("purged = %v after the retry, want [gone]", purged)
	}
}

func TestPurgeStopsWhenContextEndsBetweenBatches(t *testing.T) {
	f := newFixture(t)
	if _, err := f.metrics.InsertHeartbeats(f.ctx, f.heartbeats("gone", 3)); err != nil {
		t.Fatal(err)
	}
	f.state.deleted = []store.DeletedTenant{{ID: "gone"}}
	ctx, cancel := context.WithCancel(f.ctx)
	defer cancel()
	// The first batch cancels the run after it is deleted: the pause must return at once.
	metrics := &faultMetrics{MetricsStore: f.metrics, onPurgeTenant: cancel}

	err := faultJob(f, metrics, nil).Cycle(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Cycle error = %v, want context.Canceled", err)
	}
	if got := f.count("gone"); got != 2 {
		t.Errorf("gone rows = %d, want 2 after one batch of one", got)
	}
	if purged, _ := f.metrics.PurgedTenants(f.ctx); len(purged) != 0 {
		t.Errorf("purged = %v, want none: the tenant is unfinished", purged)
	}
}

func TestRunCyclesUntilCancelled(t *testing.T) {
	f := newFixture(t)
	ctx, cancel := context.WithCancel(f.ctx)
	defer cancel()
	// The first cycle fails and is only logged; the second cancels the run.
	state := &countingState{err: errPurgeFault, cancelAt: 2, cancel: cancel}
	job := New(Options{
		State: state, Metrics: f.metrics, Tombstones: NewTombstones(),
		Interval: time.Millisecond, Logger: slog.New(slog.DiscardHandler),
	})
	job.Run(ctx)
	if state.calls != 2 {
		t.Errorf("cycles = %d, want 2: one at start and one on the ticker", state.calls)
	}
}
