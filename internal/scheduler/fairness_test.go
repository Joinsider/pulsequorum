// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package scheduler

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/checker"
	"github.com/joinsider/pulsequorum/internal/store"
)

type tenantBlockingChecker struct {
	quietRan atomic.Bool
	release  chan struct{}
}

func (c *tenantBlockingChecker) Type() string { return "tblock" }
func (c *tenantBlockingChecker) Name() string { return "tblock" }
func (c *tenantBlockingChecker) ConfigSchema() json.RawMessage {
	return json.RawMessage(`{"type":"object"}`)
}
func (c *tenantBlockingChecker) Validate(json.RawMessage) error { return nil }
func (c *tenantBlockingChecker) Check(ctx context.Context, _ *checker.Env, raw json.RawMessage) checker.Result {
	var cfg struct {
		Tenant string `json:"tenant"`
	}
	_ = json.Unmarshal(raw, &cfg)
	if cfg.Tenant == "noisy" {
		select {
		case <-c.release:
		case <-ctx.Done():
			return checker.Down(ctx.Err(), 0, nil)
		}
	} else {
		c.quietRan.Store(true)
	}
	return checker.Result{Status: checker.StatusUp}
}

func TestPerTenantShareAndRuntimeTimeoutCap(t *testing.T) {
	t.Parallel()
	reg := checker.NewRegistry()
	tc := &tenantBlockingChecker{release: make(chan struct{})}
	defer close(tc.release)
	reg.Register(tc)
	rec := &recorder{}
	s := New(Options{
		Registry:      reg,
		Env:           &checker.Env{},
		Sink:          rec,
		MaxConcurrent: 4,
		Unit:          10 * time.Millisecond,
		Logger:        slog.New(slog.NewTextHandler(io.Discard, nil)),
	})

	var ms []store.Monitor
	for i := range 6 {
		ms = append(ms, store.Monitor{
			TenantID: "noisy", ID: fmt.Sprintf("n-%d", i), Type: "tblock",
			IntervalSeconds: 2, TimeoutSeconds: 9999,
			Config: json.RawMessage(`{"tenant":"noisy"}`), Revision: 1,
		})
	}
	ms = append(ms, store.Monitor{
		TenantID: "quiet", ID: "q-1", Type: "tblock",
		IntervalSeconds: 2, TimeoutSeconds: 10,
		Config: json.RawMessage(`{"tenant":"quiet"}`), Revision: 1,
	})
	s.Sync(ms)
	stop := start(t, s)
	defer stop()

	// Quiet tenant must still execute even while noisy tenant has 6 blocked monitors.
	eventually(t, tc.quietRan.Load, "noisy tenant starved quiet tenant")
	// Noisy tenant checks must time out at MaxCheckTimeoutSeconds * Unit (480ms), not 99.99s.
	eventually(t, func() bool {
		o, ok := rec.last("n-0")
		return ok && o.Result.ErrorClass == checker.ClassTimeout
	}, "noisy check timeout was not capped at MaxCheckTimeoutSeconds")
}
