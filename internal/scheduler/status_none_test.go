// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package scheduler

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/checker"
	"github.com/joinsider/pulsequorum/internal/store"
)

// namingChecker never reaches a verdict (StatusNone, as a push monitor does
// without pushes) and reports the monitor its check context names.
type namingChecker struct {
	seen chan [2]string
}

func (namingChecker) Type() string                  { return "named" }
func (namingChecker) Name() string                  { return "Named" }
func (namingChecker) ConfigSchema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (namingChecker) Validate(json.RawMessage) error {
	return nil
}

func (c namingChecker) Check(ctx context.Context, _ *checker.Env, _ json.RawMessage) checker.Result {
	tenantID, monitorID, _ := checker.MonitorFrom(ctx)
	select {
	case c.seen <- [2]string{tenantID, monitorID}:
	case <-ctx.Done():
	}
	return checker.Result{Status: checker.StatusNone, Message: "no verdict"}
}

// TestStatusNoneIsNotRecorded covers FA-CON-05 on the scheduler side: a run
// without a verdict is not recorded, so it counts as missing, while the
// results of other monitors are still recorded. The check context names the
// monitor it runs for.
func TestStatusNoneIsNotRecorded(t *testing.T) {
	t.Parallel()
	seen := make(chan [2]string, 64)
	reg := checker.NewRegistry()
	reg.Register(namingChecker{seen: seen})
	reg.Register(&fakeChecker{})
	rec := &recorder{}
	s := New(Options{Registry: reg, Env: &checker.Env{}, Sink: rec, Unit: unit})
	s.Sync([]store.Monitor{
		{TenantID: "t1", ID: "none-1", Type: "named", IntervalSeconds: 2, TimeoutSeconds: 1, Config: json.RawMessage(`{}`), Revision: 1},
		{TenantID: "t1", ID: "ok", Type: "fake", IntervalSeconds: 2, TimeoutSeconds: 1, Config: json.RawMessage(`{"key":"ok"}`), Revision: 1},
	})
	stop := start(t, s)

	// Three runs of the monitor without verdict; each names it in its context.
	for range 3 {
		select {
		case got := <-seen:
			if got != [2]string{"t1", "none-1"} {
				t.Fatalf("check context names %v, want t1/none-1", got)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the monitor without verdict did not run")
		}
	}
	eventually(t, func() bool { return rec.count("ok") >= 1 }, "the monitor with a verdict was not recorded")
	stop()

	if n := rec.count("none-1"); n != 0 {
		t.Errorf("%d outcomes recorded for a run without verdict, want 0", n)
	}
}
