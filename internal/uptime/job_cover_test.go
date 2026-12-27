// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package uptime

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"
)

// TestJobRunRepeatsUntilCanceled: Run keeps calling RunOnce on each tick and
// returns once its context ends. The ticks are observed through the clock the
// job reads, not with sleeps.
func TestJobRunRepeatsUntilCanceled(t *testing.T) {
	w := newWorld(t)
	metrics := w.newMetrics()
	now := t0.Add(5 * time.Hour)
	var mu sync.Mutex
	calls := 0
	secondCall := make(chan struct{})
	j := NewJob(JobOptions{State: w.state, Metrics: metrics, Logger: slog.New(slog.DiscardHandler),
		Now: func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			calls++
			if calls == 2 {
				close(secondCall)
			}
			return now
		},
	})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		j.Run(ctx, time.Millisecond)
		close(done)
	}()
	select {
	case <-secondCall:
	case <-t.Context().Done():
		t.Fatal("Run did not repeat RunOnce")
	}
	cancel()
	<-done
}

// TestJobRunOnceReportsStateFailure: a failure to read the monitors is returned
// to the caller, which then logs it and keeps going.
func TestJobRunOnceReportsStateFailure(t *testing.T) {
	w := newWorld(t)
	metrics := w.newMetrics()
	now := t0.Add(5 * time.Hour)
	j := w.job(metrics, &now, Retention{})
	if err := w.state.Close(); err != nil {
		t.Fatal(err)
	}
	if err := j.RunOnce(context.Background()); err == nil {
		t.Fatal("RunOnce with a closed state succeeded")
	}
}
