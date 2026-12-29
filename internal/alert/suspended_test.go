// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package alert

import (
	"context"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/checker"
	"github.com/joinsider/pulsequorum/internal/cluster"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/store"
)

const suspendedTenantID = "acme"

// suspendTestTenant creates a second tenant with a channel and a DOWN monitor,
// and returns the clock and the alert key of its DOWN alert.
func suspendTestTenant(t *testing.T, f *fixture, resendMinutes int) (*clock, string) {
	t.Helper()
	if _, err := f.node.Apply(f.ctx, cluster.NewSetFeatureLevel("test-level", cluster.TenantAdminCommandLevel)); err != nil {
		t.Fatal(err)
	}
	create := &pb.Command{
		RequestId: "test-create-acme",
		Actor:     &pb.Actor{Kind: pb.Actor_KIND_USER},
		Payload: &pb.Command_CreateTenant{CreateTenant: &pb.CreateTenant{
			TenantId: suspendedTenantID, Name: "Acme", PlanId: "default", Source: "admin",
		}},
	}
	if _, err := f.node.Apply(f.ctx, create); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	enc, err := EncryptURL(f.kr, testChannelID, "https://hooks.example.com/secret-path")
	if err != nil {
		t.Fatal(err)
	}
	ch, err := cluster.NewPutChannel("", suspendedTenantID, testChannelID, cluster.ChannelDocument{
		Name: "acme", Kind: store.ChannelWebhook, URLEnc: enc, Events: []string{store.EventDown, store.EventUp},
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.node.Apply(f.ctx, ch); err != nil {
		t.Fatal(err)
	}
	doc := cluster.MonitorDocument{Name: "web", Type: "http", IntervalSeconds: 60, TimeoutSeconds: 10,
		RecoveryThreshold: 1, ResendIntervalMinutes: resendMinutes, Assignment: store.Assignment{Mode: "all"},
		ConsensusPolicy: "majority", NotificationChannelIDs: []string{testChannelID}}
	mon, err := cluster.NewPutMonitor("", suspendedTenantID, testMonitorID, doc, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.node.Apply(f.ctx, mon); err != nil {
		t.Fatal(err)
	}
	since := start.UnixMilli() + 1000
	incident := "22222222-2222-2222-2222-222222222222"
	if _, err := f.node.Apply(f.ctx, cluster.NewSetMonitorState(cluster.StateChange{
		TenantID: suspendedTenantID, MonitorID: testMonitorID, From: store.StatusPending, To: store.StatusDown,
		SinceMs: since, Incident: &store.Incident{ID: incident, Cause: "connection refused", ErrorClass: string(checker.ClassConnect)},
	})); err != nil {
		t.Fatal(err)
	}
	return &clock{t: start.Add(time.Minute)}, fmt.Sprintf("%s:%d:DOWN", testMonitorID, since)
}

// setSuspendedTenant suspends or resumes the tenant through the FSM.
func setSuspendedTenant(t *testing.T, f *fixture, tenantID string, suspended bool) {
	t.Helper()
	cmd := &pb.Command{
		RequestId: fmt.Sprintf("test-suspend-%s-%t-%d", tenantID, suspended, time.Now().UnixNano()),
		Actor:     &pb.Actor{Kind: pb.Actor_KIND_USER},
		Payload: &pb.Command_SetTenantSuspended{SetTenantSuspended: &pb.SetTenantSuspended{
			TenantId: tenantID, Suspended: suspended,
		}},
	}
	if _, err := f.node.Apply(f.ctx, cmd); err != nil {
		t.Fatal(err)
	}
}

func TestDeliverDueSkipsSuspendedTenantUntilResumed(t *testing.T) {
	f := newFixture(t)
	clk, key := suspendTestTenant(t, f, 0)
	s := &fakeSender{}
	d := f.dispatcher(s, clk, true, 10)

	setSuspendedTenant(t, f, suspendedTenantID, true)
	if err := d.DeliverDue(f.ctx); err != nil {
		t.Fatal(err)
	}
	if s.count() != 0 {
		t.Fatalf("sent %d alerts of a suspended tenant", s.count())
	}
	a, err := f.state.GetAlert(f.ctx, key, testChannelID)
	if err != nil {
		t.Fatal(err)
	}
	if a.State != store.AlertPending || a.Attempts != 0 {
		t.Fatalf("alert = %+v, want pending without attempts", a)
	}

	setSuspendedTenant(t, f, suspendedTenantID, false)
	if err := d.DeliverDue(f.ctx); err != nil {
		t.Fatal(err)
	}
	if s.count() != 1 {
		t.Fatalf("sent %d alerts after resume, want 1", s.count())
	}
}

func TestDeliverDueReadsPastSuspendedEntries(t *testing.T) {
	f := newFixture(t)
	clk, _ := suspendTestTenant(t, f, 0)
	// Add a second active tenant with one pending alert.
	enc, err := EncryptURL(f.kr, "ch-active", "https://hooks.example.com/active")
	if err != nil {
		t.Fatal(err)
	}
	ch, err := cluster.NewPutChannel("", "default", "ch-active", cluster.ChannelDocument{
		Name: "active", Kind: store.ChannelWebhook, URLEnc: enc, Events: []string{store.EventDown},
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.node.Apply(f.ctx, ch); err != nil {
		t.Fatal(err)
	}
	mon, err := cluster.NewPutMonitor("", "default", "m-active", cluster.MonitorDocument{
		Name: "active", Type: "http", IntervalSeconds: 60, TimeoutSeconds: 10,
		RecoveryThreshold: 1, Assignment: store.Assignment{Mode: "all"},
		ConsensusPolicy: "majority", NotificationChannelIDs: []string{"ch-active"},
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.node.Apply(f.ctx, mon); err != nil {
		t.Fatal(err)
	}
	if _, err := f.node.Apply(f.ctx, cluster.NewSetMonitorState(cluster.StateChange{
		TenantID: "default", MonitorID: "m-active", From: store.StatusPending, To: store.StatusDown,
		SinceMs: clk.now().UnixMilli(), Incident: &store.Incident{ID: "33333333-3333-3333-3333-333333333333", Cause: "down"},
	})); err != nil {
		t.Fatal(err)
	}
	// Seed >500 pending entries for the suspended tenant; SQL filtering must
	// still return the active tenant's alert in a single BatchSize=1 call.
	if err := f.state.Update(f.ctx, func(tx store.StateTx) error {
		for i := range 520 {
			if err := tx.EnqueueAlert(f.ctx, store.AlertDelivery{
				TenantID:      suspendedTenantID,
				AlertKey:      fmt.Sprintf("susp:%04d:DOWN", i),
				ChannelID:     testChannelID,
				MonitorID:     testMonitorID,
				Payload:       []byte(`{"event":"down"}`),
				NextAttemptMs: 1,
				CreatedMs:     1,
				UpdatedMs:     1,
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	s := &fakeSender{}
	d := NewDispatcher(DispatcherOptions{
		State: f.state, Cluster: f.node, Keyring: f.kr, Sender: s,
		IsLeader: func() bool { return true }, MaxAttempts: 10, BatchSize: 1,
		Logger: slog.New(slog.DiscardHandler), Now: clk.now, Jitter: func() float64 { return 0.5 },
	})
	setSuspendedTenant(t, f, suspendedTenantID, true)
	if err := d.DeliverDue(f.ctx); err != nil {
		t.Fatal(err)
	}
	if s.count() != 1 {
		t.Fatalf("sent = %d, want 1 (active tenant must not be starved by suspended backlog)", s.count())
	}
}

func TestEnqueueRemindersSkipsSuspendedTenant(t *testing.T) {
	f := newFixture(t)
	clk, _ := suspendTestTenant(t, f, 1)
	pendingCount := func(at time.Time) int {
		due, err := f.state.DueAlerts(f.ctx, at.UnixMilli(), 1000)
		if err != nil {
			t.Fatal(err)
		}
		return len(due)
	}
	later := clk.t.Add(time.Hour)

	// Control: an active tenant gets its reminders.
	active := f.dispatcher(&fakeSender{}, &clock{t: later}, true, 10)
	if err := active.EnqueueReminders(context.Background()); err != nil {
		t.Fatal(err)
	}
	before := pendingCount(later)
	if before < 2 {
		t.Fatalf("control: pending = %d, want the DOWN alert and a reminder", before)
	}

	setSuspendedTenant(t, f, suspendedTenantID, true)
	fresh := f.dispatcher(&fakeSender{}, &clock{t: later.Add(time.Hour)}, true, 10)
	if err := fresh.EnqueueReminders(context.Background()); err != nil {
		t.Fatal(err)
	}
	if after := pendingCount(later.Add(time.Hour)); after != before {
		t.Fatalf("pending grew from %d to %d while the tenant is suspended", before, after)
	}
}
