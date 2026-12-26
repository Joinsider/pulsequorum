// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package pushcheck

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/checker"
)

// fixedNow is the clock of the node in every test.
var fixedNow = time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

// fakePushSource returns a fixed push state.
type fakePushSource struct {
	state checker.PushState
	err   error
}

func (f fakePushSource) PushState(context.Context, string, string) (checker.PushState, error) {
	return f.state, f.err
}

// ago returns the time d before fixedNow.
func ago(d time.Duration) time.Time { return fixedNow.Add(-d) }

// TestCheck covers the verdict of a push monitor (ADR 0045): no verdict while
// the node cannot know the pushes, UP within period and grace, DOWN after them
// and DOWN when the sender reports a failure.
func TestCheck(t *testing.T) {
	t.Parallel()
	const settled = 2 * time.Hour // well past every settle time
	tests := []struct {
		name      string
		noMonitor bool
		noSource  bool
		srcErr    error
		cfg       string
		synced    time.Duration
		state     checker.PushState
		want      checker.Status
		class     checker.ErrorClass
	}{
		{name: "no monitor in the context", noMonitor: true, cfg: `{}`, synced: settled,
			state: checker.PushState{Last: ago(time.Second)}, want: checker.StatusNone},
		{name: "no push source", noSource: true, cfg: `{}`, synced: settled,
			state: checker.PushState{Last: ago(time.Second)}, want: checker.StatusNone},
		{name: "push source fails", srcErr: errors.New("disk"), cfg: `{}`, synced: settled, want: checker.StatusNone},

		// The node waits min(max(grace, 15 s), 60 s) after an outage (minSettle, maxSettle).
		{name: "grace 0 synced for 14 s", cfg: `{"graceSeconds":0}`, synced: 14 * time.Second,
			state: checker.PushState{Last: ago(time.Second)}, want: checker.StatusNone},
		{name: "grace 0 synced for 15 s", cfg: `{"graceSeconds":0,"periodSeconds":60}`, synced: 15 * time.Second,
			state: checker.PushState{Last: ago(time.Second)}, want: checker.StatusUp},
		{name: "grace 300 synced for 59 s", cfg: `{"graceSeconds":300}`, synced: 59 * time.Second,
			state: checker.PushState{Last: ago(time.Second)}, want: checker.StatusNone},
		{name: "grace 300 synced for 60 s", cfg: `{"graceSeconds":300}`, synced: 60 * time.Second,
			state: checker.PushState{Last: ago(time.Second)}, want: checker.StatusUp},
		{name: "grace 30 synced for 29 s", cfg: `{"graceSeconds":30}`, synced: 29 * time.Second,
			state: checker.PushState{Last: ago(time.Second)}, want: checker.StatusNone},
		{name: "grace 30 synced for 30 s", cfg: `{"graceSeconds":30}`, synced: 30 * time.Second,
			state: checker.PushState{Last: ago(time.Second)}, want: checker.StatusUp},
		{name: "not synced at all", cfg: `{}`, synced: 0,
			state: checker.PushState{Last: ago(time.Second)}, want: checker.StatusNone},

		{name: "no push yet", cfg: `{}`, synced: settled, want: checker.StatusNone},
		{name: "push within the deadline", cfg: `{"periodSeconds":60,"graceSeconds":0}`, synced: settled,
			state: checker.PushState{Last: ago(30 * time.Second)}, want: checker.StatusUp},
		{name: "push exactly at period plus grace", cfg: `{"periodSeconds":60,"graceSeconds":30}`, synced: settled,
			state: checker.PushState{Last: ago(90 * time.Second)}, want: checker.StatusUp},
		{name: "push one second after period plus grace", cfg: `{"periodSeconds":60,"graceSeconds":30}`, synced: settled,
			state: checker.PushState{Last: ago(91 * time.Second)}, want: checker.StatusDown, class: checker.ClassTimeout},
		{name: "sender reports down without message", cfg: `{}`, synced: settled,
			state: checker.PushState{Last: ago(time.Second), Down: true}, want: checker.StatusDown, class: checker.ClassAssertion},
		{name: "sender reports down with message", cfg: `{}`, synced: settled,
			state: checker.PushState{Last: ago(time.Second), Down: true, Message: "disk full"}, want: checker.StatusDown, class: checker.ClassAssertion},

		// Defaults: period 3600 s, grace 300 s.
		{name: "defaults exactly at 3900 s", cfg: `{}`, synced: settled,
			state: checker.PushState{Last: ago(3900 * time.Second)}, want: checker.StatusUp},
		{name: "defaults after 3901 s", cfg: `{}`, synced: settled,
			state: checker.PushState{Last: ago(3901 * time.Second)}, want: checker.StatusDown, class: checker.ClassTimeout},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			if !tt.noMonitor {
				ctx = checker.WithMonitor(ctx, "t1", "push-1")
			}
			env := &checker.Env{Now: func() time.Time { return fixedNow }}
			if !tt.noSource {
				st := tt.state
				st.SyncedFor = tt.synced
				env.Pushes = fakePushSource{state: st, err: tt.srcErr}
			}
			res := Checker{}.Check(ctx, env, json.RawMessage(tt.cfg))
			if res.Status != tt.want {
				t.Fatalf("status = %v (%q), want %v", res.Status, res.Message, tt.want)
			}
			if res.ErrorClass != tt.class {
				t.Errorf("error class = %q, want %q", res.ErrorClass, tt.class)
			}
		})
	}
}

// TestCheckMessages checks the texts that reach the operator.
func TestCheckMessages(t *testing.T) {
	t.Parallel()
	check := func(st checker.PushState) checker.Result {
		env := &checker.Env{Now: func() time.Time { return fixedNow }, Pushes: fakePushSource{state: st}}
		return Checker{}.Check(checker.WithMonitor(context.Background(), "t1", "push-1"), env, json.RawMessage(`{}`))
	}
	synced := 2 * time.Hour
	if got := check(checker.PushState{SyncedFor: synced, Last: ago(time.Second), Down: true}); got.Message != "the sender reported a failure" {
		t.Errorf("message without sender text = %q", got.Message)
	}
	if got := check(checker.PushState{SyncedFor: synced, Last: ago(time.Second), Down: true, Message: "disk full"}); got.Message != "disk full" {
		t.Errorf("message = %q, want the sender text", got.Message)
	}
	if got := check(checker.PushState{SyncedFor: synced, Last: ago(time.Hour + 6*time.Minute)}); got.Status != checker.StatusDown || got.Message == "" {
		t.Errorf("timeout result = %+v, want DOWN with a message", got)
	}
}

// TestConfigSchema checks that the schema of the configuration rejects values
// outside the bounds and unknown fields, and accepts the bounds themselves.
func TestConfigSchema(t *testing.T) {
	t.Parallel()
	r := checker.NewRegistry()
	r.Register(Checker{})
	tests := []struct {
		name string
		cfg  string
		ok   bool
	}{
		{"empty object", `{}`, true},
		{"period at its minimum", `{"periodSeconds":30}`, true},
		{"period at its maximum", `{"periodSeconds":2678400}`, true},
		{"grace at its minimum", `{"graceSeconds":0}`, true},
		{"grace at its maximum", `{"graceSeconds":86400}`, true},
		{"period 29", `{"periodSeconds":29}`, false},
		{"period 2678401", `{"periodSeconds":2678401}`, false},
		{"grace -1", `{"graceSeconds":-1}`, false},
		{"grace 86401", `{"graceSeconds":86401}`, false},
		{"unknown field", `{"periodSeconds":60,"token":"x"}`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := r.Validate(Type, json.RawMessage(tt.cfg))
			if tt.ok && err != nil {
				t.Errorf("Validate(%s) = %v, want nil", tt.cfg, err)
			}
			if !tt.ok && err == nil {
				t.Errorf("Validate(%s) = nil, want an error", tt.cfg)
			}
		})
	}
}
