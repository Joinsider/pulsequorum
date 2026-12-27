// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package sqlite

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/joinsider/pulsequorum/internal/store"
)

// corruptRowFixture is a tenant with one monitor, channel, window and status
// page, so that each corrupted column below is read back by the store.
func corruptRowFixture(t *testing.T, s *StateStore) {
	t.Helper()
	ctx := t.Context()
	err := s.Update(ctx, func(tx store.StateTx) error {
		if err := tx.PutTenant(ctx, store.Tenant{ID: "t1", Name: "t1", Plan: "default", CreatedMs: 1, UpdatedMs: 1}); err != nil {
			return err
		}
		if err := tx.PutMonitor(ctx, store.Monitor{TenantID: "t1", ID: "m1", Name: "m", Type: "http", IntervalSeconds: 60,
			TimeoutSeconds: 10, Assignment: store.Assignment{Mode: "all"}, ConsensusPolicy: "majority"}, 0); err != nil {
			return err
		}
		if err := tx.PutChannel(ctx, store.NotificationChannel{TenantID: "t1", ID: "c1", Name: "c", Kind: "webhook",
			URLEnc: "x", Events: []string{"down"}, State: "ok", CreatedMs: 1, UpdatedMs: 1}, 0); err != nil {
			return err
		}
		if err := tx.PutMaintenanceWindow(ctx, store.MaintenanceWindow{TenantID: "t1", ID: "w1", Name: "w",
			Schedule: store.MaintenanceSchedule{Kind: "once", StartsMs: 1, EndsMs: 2}}, 0); err != nil {
			return err
		}
		if err := tx.PutStatusPage(ctx, store.StatusPage{TenantID: "t1", ID: "p1", Slug: "page-one", Title: "P",
			Language: "en", Timezone: "UTC"}, 0); err != nil {
			return err
		}
		if err := tx.PutNode(ctx, store.Node{ID: "n1", Name: "n1", Role: store.NodeRoleVoter}); err != nil {
			return err
		}
		if err := tx.PutSystemAlert(ctx, store.SystemAlert{Kind: "disk", Subject: "/", Active: true,
			DetailsJSON: json.RawMessage(`{"used":1}`)}); err != nil {
			return err
		}
		if err := tx.EnqueueAlert(ctx, store.AlertDelivery{TenantID: "t1", AlertKey: "k1", ChannelID: "c1",
			MonitorID: "m1", Payload: json.RawMessage(`{"event":"down"}`), State: store.AlertPending, NextAttemptMs: 1, CreatedMs: 1}); err != nil {
			return err
		}
		return tx.OpenIncident(ctx, store.Incident{TenantID: "t1", ID: "i1", MonitorID: "m1", StartedMs: 1,
			Cause: "refused", ErrorClass: "connect", AffectedNodes: []string{"n1"}})
	})
	if err != nil {
		t.Fatal(err)
	}
}

// corruptColumn overwrites one stored JSON column, as a damaged row would have it.
func corruptColumn(t *testing.T, s *StateStore, query string) {
	t.Helper()
	if _, err := s.db.writer.ExecContext(t.Context(), query); err != nil {
		t.Fatal(err)
	}
}

// TestCorruptJSONRowsAreReadErrors: a row whose JSON column cannot be decoded
// fails the read that returns it; the store does not return a partial value
// as if it were complete.
func TestCorruptJSONRowsAreReadErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		corrupt string
		read    func(ctx context.Context, s *StateStore) error
	}{
		{"channel events", `UPDATE notification_channels SET events_json = '{' WHERE id = 'c1'`,
			func(ctx context.Context, s *StateStore) error { _, err := s.GetChannel(ctx, "t1", "c1"); return err }},
		{"channel events in list", `UPDATE notification_channels SET events_json = '{' WHERE id = 'c1'`,
			func(ctx context.Context, s *StateStore) error { _, err := s.ListChannels(ctx, "t1"); return err }},
		{"channel headers", `UPDATE notification_channels SET webhook_headers_json = 'nope' WHERE id = 'c1'`,
			func(ctx context.Context, s *StateStore) error { _, err := s.GetChannel(ctx, "t1", "c1"); return err }},
		{"monitor assignment", `UPDATE monitors SET assignment_json = '[' WHERE id = 'm1'`,
			func(ctx context.Context, s *StateStore) error { _, err := s.GetMonitor(ctx, "t1", "m1"); return err }},
		{"window schedule", `UPDATE maintenance_windows SET schedule_json = '{' WHERE id = 'w1'`,
			func(ctx context.Context, s *StateStore) error {
				_, err := s.GetMaintenanceWindow(ctx, "t1", "w1")
				return err
			}},
		{"window schedule in list", `UPDATE maintenance_windows SET schedule_json = '{' WHERE id = 'w1'`,
			func(ctx context.Context, s *StateStore) error {
				_, err := s.ListMaintenanceWindows(ctx, "t1")
				return err
			}},
		{"incident affected nodes", `UPDATE incidents SET affected_nodes_json = '{' WHERE id = 'i1'`,
			func(ctx context.Context, s *StateStore) error { _, err := s.GetIncident(ctx, "t1", "i1"); return err }},
		{"incident affected nodes in list", `UPDATE incidents SET affected_nodes_json = '{' WHERE id = 'i1'`,
			func(ctx context.Context, s *StateStore) error {
				_, err := s.ListIncidents(ctx, "t1", store.IncidentQuery{})
				return err
			}},
		{"node capabilities", `UPDATE nodes SET capabilities_json = '{' WHERE id = 'n1'`,
			func(ctx context.Context, s *StateStore) error { _, err := s.ListNodes(ctx); return err }},
		{"node labels", `UPDATE nodes SET labels_json = '[' WHERE id = 'n1'`,
			func(ctx context.Context, s *StateStore) error { _, err := s.ListNodes(ctx); return err }},
		{"window monitor IDs", `UPDATE maintenance_windows SET monitor_ids_json = '{' WHERE id = 'w1'`,
			func(ctx context.Context, s *StateStore) error {
				_, err := s.GetMaintenanceWindow(ctx, "t1", "w1")
				return err
			}},
		{"status page document", `UPDATE status_pages SET document_json = '{' WHERE id = 'p1'`,
			func(ctx context.Context, s *StateStore) error { _, err := s.GetStatusPage(ctx, "t1", "p1"); return err }},
		{"status page document by slug", `UPDATE status_pages SET document_json = '{' WHERE id = 'p1'`,
			func(ctx context.Context, s *StateStore) error {
				_, err := s.GetStatusPageBySlug(ctx, "page-one")
				return err
			}},
		{"status page document in list", `UPDATE status_pages SET document_json = '{' WHERE id = 'p1'`,
			func(ctx context.Context, s *StateStore) error { _, err := s.ListStatusPages(ctx, "t1"); return err }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := openState(t, t.TempDir())
			corruptRowFixture(t, s)
			corruptColumn(t, s, tt.corrupt)
			err := tt.read(t.Context(), s)
			if err == nil {
				t.Fatal("the corrupt row was read without an error")
			}
			if errors.Is(err, store.ErrNotFound) {
				t.Errorf("corrupt row reported as not found: %v", err)
			}
		})
	}
}
