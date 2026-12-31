// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package sqlite

import (
	"context"
	"fmt"
	"testing"

	"github.com/joinsider/pulsequorum/internal/store"
)

func TestDueAlertsFairAndOpenUnconfirmedFair(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := OpenState(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("OpenState: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	if err := s.Update(ctx, func(tx store.StateTx) error {
		for _, ten := range []store.Tenant{
			{ID: "t-susp", Name: "susp", Suspended: true},
			{ID: "t-noisy", Name: "noisy"},
			{ID: "t-quiet", Name: "quiet"},
		} {
			if err := tx.PutTenant(ctx, ten); err != nil {
				return err
			}
		}
		for _, pair := range [][2]string{{"t-susp", "c0"}, {"t-noisy", "c1"}, {"t-quiet", "c2"}} {
			if err := tx.PutChannel(ctx, store.NotificationChannel{
				TenantID: pair[0], ID: pair[1], Name: pair[1], Kind: store.ChannelWebhook,
			}, 0); err != nil {
				return err
			}
		}
		for i := range 20 {
			if err := tx.EnqueueAlert(ctx, store.AlertDelivery{
				TenantID: "t-susp", AlertKey: fmt.Sprintf("s:%02d", i), ChannelID: "c0", Payload: []byte(`{}`), NextAttemptMs: 1,
			}); err != nil {
				return err
			}
			if err := tx.EnqueueAlert(ctx, store.AlertDelivery{
				TenantID: "t-noisy", AlertKey: fmt.Sprintf("n:%02d", i), ChannelID: "c1", Payload: []byte(`{}`), NextAttemptMs: 2,
			}); err != nil {
				return err
			}
		}
		if err := tx.EnqueueAlert(ctx, store.AlertDelivery{
			TenantID: "t-quiet", AlertKey: "q:00", ChannelID: "c2", Payload: []byte(`{}`), NextAttemptMs: 100,
		}); err != nil {
			return err
		}
		// Seed 10 old open unconfirmed alerts for t-noisy and 1 newer for t-quiet.
		unconf := make([]store.UnconfirmedAlert, 0, 11)
		for i := range 10 {
			unconf = append(unconf, store.UnconfirmedAlert{
				NodeID: "n1", LocalID: int64(i + 1), TenantID: "t-noisy", MonitorID: "m1", ChannelID: "c1",
				Status: "DOWN", SinceMs: int64(i + 1), SentMs: 1, Outcome: "sent", Reporters: []string{"n1"},
			})
		}
		unconf = append(unconf, store.UnconfirmedAlert{
			NodeID: "n1", LocalID: 100, TenantID: "t-quiet", MonitorID: "m2", ChannelID: "c2",
			Status: "DOWN", SinceMs: 999, SentMs: 1, Outcome: "sent", Reporters: []string{"n1"},
		})
		return tx.InsertUnconfirmedAlerts(ctx, unconf)
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	due, err := s.DueAlertsFair(ctx, 1000, 3, 10)
	if err != nil {
		t.Fatalf("DueAlertsFair: %v", err)
	}
	// Should exclude t-susp, include q:00 in rank 1, and cap c1 at 3 entries.
	if len(due) != 4 {
		t.Fatalf("DueAlertsFair len = %d, want 4 (%+v)", len(due), due)
	}
	hasQuiet := false
	for _, a := range due {
		if a.TenantID == "t-susp" {
			t.Fatalf("suspended tenant returned by DueAlertsFair: %+v", a)
		}
		if a.AlertKey == "q:00" {
			hasQuiet = true
		}
	}
	if !hasQuiet {
		t.Fatal("quiet tenant starved by noisy channel")
	}

	open, err := s.ListOpenUnconfirmedAlerts(ctx, 2)
	if err != nil {
		t.Fatalf("ListOpenUnconfirmedAlerts: %v", err)
	}
	if len(open) != 2 || open[0].TenantID != "t-noisy" || open[1].TenantID != "t-quiet" {
		t.Fatalf("open unconfirmed = %+v, want [t-noisy, t-quiet]", open)
	}

	// 60 distinct channels of one tenant must not starve another tenant's newer alert in a limit-50 batch.
	if err := s.Update(ctx, func(tx store.StateTx) error {
		for i := range 60 {
			cid := fmt.Sprintf("flood-%02d", i)
			if err := tx.PutChannel(ctx, store.NotificationChannel{
				TenantID: "t-noisy", ID: cid, Name: cid, Kind: store.ChannelWebhook,
			}, 0); err != nil {
				return err
			}
			if err := tx.EnqueueAlert(ctx, store.AlertDelivery{
				TenantID: "t-noisy", AlertKey: fmt.Sprintf("f:%02d", i), ChannelID: cid, Payload: []byte(`{}`), NextAttemptMs: 1,
			}); err != nil {
				return err
			}
		}
		return tx.EnqueueAlert(ctx, store.AlertDelivery{
			TenantID: "t-quiet", AlertKey: "q:flood", ChannelID: "c2", Payload: []byte(`{}`), NextAttemptMs: 500,
		})
	}); err != nil {
		t.Fatalf("seed 60 channels: %v", err)
	}
	due50, err := s.DueAlertsFair(ctx, 1000, 5, 50)
	if err != nil {
		t.Fatalf("DueAlertsFair(50): %v", err)
	}
	foundQuiet := false
	for _, a := range due50 {
		if a.AlertKey == "q:flood" {
			foundQuiet = true
		}
	}
	if !foundQuiet {
		t.Fatal("60 channels of t-noisy starved t-quiet in limit-50 batch")
	}
}
