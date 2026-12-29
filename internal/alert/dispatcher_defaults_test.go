// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package alert

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/store"
)

// dueFailure is a store whose due-alert read or tenant read fails.
type dueFailure struct {
	store.State
	failDue bool
}

func (d dueFailure) DueAlerts(ctx context.Context, nowMs int64, limit int) ([]store.AlertDelivery, error) {
	if d.failDue {
		return nil, errors.New("outbox unreadable")
	}
	return d.State.DueAlerts(ctx, nowMs, limit)
}

func (d dueFailure) DueAlertsFair(ctx context.Context, nowMs int64, perChannel, limit int) ([]store.AlertDelivery, error) {
	if d.failDue {
		return nil, errors.New("outbox unreadable")
	}
	return d.State.DueAlertsFair(ctx, nowMs, perChannel, limit)
}

func (d dueFailure) ListTenants(context.Context) ([]store.Tenant, error) {
	return nil, errors.New("tenants unreadable")
}

// TestNewDispatcherAppliesDefaults: options left unset get the documented defaults.
func TestNewDispatcherAppliesDefaults(t *testing.T) {
	t.Parallel()
	d := NewDispatcher(DispatcherOptions{})
	if d.opts.MaxAttempts != defaultMaxAttempts || d.opts.Interval != defaultInterval ||
		d.opts.ReminderInterval != defaultReminderInterval {
		t.Errorf("intervals and attempts = %d %s %s, want the defaults", d.opts.MaxAttempts, d.opts.Interval, d.opts.ReminderInterval)
	}
	if d.opts.Logger == nil || d.opts.Now == nil || d.opts.Jitter == nil || d.opts.IsLeader == nil {
		t.Fatal("a dependency was left nil")
	}
	if d.opts.IsLeader() {
		t.Error("the default leader check answers yes")
	}
	if j := d.opts.Jitter(); j < 0 || j >= 1 {
		t.Errorf("default jitter = %v, want [0, 1)", j)
	}
	if !d.opts.Now().After(time.Now().Add(-time.Minute)) {
		t.Error("the default clock is not the wall clock")
	}
	kept := NewDispatcher(DispatcherOptions{MaxAttempts: 3, Interval: time.Second, ReminderInterval: time.Minute})
	if kept.opts.MaxAttempts != 3 || kept.opts.Interval != time.Second || kept.opts.ReminderInterval != time.Minute {
		t.Errorf("explicit options were overwritten: %+v", kept.opts)
	}
}

// TestDeliverDueReadFailures: an unreadable outbox or tenant list stops the
// round before anything is sent.
func TestDeliverDueReadFailures(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	clk, _ := downAlert(t, f, store.ChannelWebhook, 0)

	tests := []struct {
		name    string
		failDue bool
		want    string
	}{
		{"outbox", true, "load due alerts"},
		{"tenants", false, "load tenants"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := &fakeSender{}
			d := NewDispatcher(DispatcherOptions{
				State: dueFailure{State: f.state, failDue: tt.failDue}, Cluster: f.node, Keyring: f.kr, Sender: s,
				IsLeader: func() bool { return true }, Logger: nil, Now: clk.now, Jitter: func() float64 { return 0.5 },
			})
			err := d.DeliverDue(f.ctx)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("DeliverDue = %v, want an error containing %q", err, tt.want)
			}
			if s.count() != 0 {
				t.Errorf("%d alerts were sent after the read failed", s.count())
			}
		})
	}
}
