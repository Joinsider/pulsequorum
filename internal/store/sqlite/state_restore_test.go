// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package sqlite

import (
	"context"
	"errors"
	"strings"
	"testing"
)

const restoreSelfNode = "self"

// insertDefaultTenant is the row cluster.EnsureDefaultTenant creates at bootstrap.
// Every case starts from a bootstrapped state, so child rows can reference it.
const insertDefaultTenant = `INSERT INTO tenants (id, name, created_ms, updated_ms) VALUES ('default', 'Default', 0, 0)`

func TestCheckRestorable(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		stmt string
		// wantTable is the table named in the error; empty means the check passes.
		wantTable string
	}{
		{name: "fresh store"},
		{name: "system tenant", stmt: `INSERT INTO tenants (id, name, created_ms, updated_ms) VALUES ('_system', 'System', 0, 0)`},
		{name: "own node", stmt: `INSERT INTO nodes (id, name, role, healthy, health_changed_ms, registered_ms, updated_ms)
			VALUES ('self', 'n', 'voter', 1, 0, 0, 0)`},
		{name: "other tenant", stmt: `INSERT INTO tenants (id, name, created_ms, updated_ms) VALUES ('acme', 'Acme', 0, 0)`, wantTable: "tenants"},
		{name: "extra plan", stmt: `INSERT INTO plans (id, name, created_ms, updated_ms) VALUES ('pro', 'Pro', 0, 0)`, wantTable: "plans"},
		{name: "standard plan removed", stmt: `DELETE FROM plans WHERE id = 'system'`, wantTable: "plans"},
		{name: "other node", stmt: `INSERT INTO nodes (id, name, role, healthy, health_changed_ms, registered_ms, updated_ms)
			VALUES ('other', 'n', 'voter', 1, 0, 0, 0)`, wantTable: "nodes"},
		{name: "users", stmt: `INSERT INTO users (tenant_id, id, username, password_hash, role, revision, created_ms, updated_ms)
			VALUES ('default', 'u1', 'alice', 'h', 'admin', 1, 0, 0)`, wantTable: "users"},
		{name: "monitors", stmt: `INSERT INTO monitors (tenant_id, id, name, type, config_json, interval_s, timeout_s, retries,
			recovery_threshold, resend_interval_min, assignment_json, consensus_policy, revision, created_ms, updated_ms)
			VALUES ('default', 'm1', 'M', 'http', '{}', 60, 10, 0, 1, 0, '{}', 'any', 1, 0, 0)`, wantTable: "monitors"},
		{name: "monitor_tags", stmt: `INSERT INTO monitor_tags (tenant_id, monitor_id, tag) VALUES ('default', 'm1', 't')`, wantTable: "monitor_tags"},
		{name: "notification_channels", stmt: `INSERT INTO notification_channels (tenant_id, id, name, kind, url_enc, events_json, revision, created_ms, updated_ms)
			VALUES ('default', 'c1', 'C', 'webhook', 'x', '[]', 1, 0, 0)`, wantTable: "notification_channels"},
		{name: "monitor_channels", stmt: `INSERT INTO monitor_channels (tenant_id, monitor_id, channel_id) VALUES ('default', 'm1', 'c1')`, wantTable: "monitor_channels"},
		{name: "maintenance_windows", stmt: `INSERT INTO maintenance_windows (tenant_id, id, name, schedule_json, revision, created_ms, updated_ms)
			VALUES ('default', 'w1', 'W', '{}', 1, 0, 0)`, wantTable: "maintenance_windows"},
		{name: "api_tokens", stmt: `INSERT INTO api_tokens (id, tenant_id, scope, name, role, secret_hash, created_ms, expires_ms, created_by_kind, created_by_id)
			VALUES ('k1', 'default', 's', 'n', 'r', 'h', 0, 0, 'user', 'u')`, wantTable: "api_tokens"},
		{name: "incidents", stmt: `INSERT INTO incidents (tenant_id, id, monitor_id, started_ms) VALUES ('default', 'i1', 'm1', 0)`, wantTable: "incidents"},
		{name: "monitor_status_history", stmt: `INSERT INTO monitor_status_history (tenant_id, monitor_id, since_ms, status) VALUES ('default', 'm1', 0, 'up')`, wantTable: "monitor_status_history"},
		{name: "deleted_tenants", stmt: `INSERT INTO deleted_tenants (id, deleted_ms) VALUES ('gone', 0)`, wantTable: "deleted_tenants"},
		{name: "restore marker", stmt: `INSERT INTO fsm_meta (key, value) VALUES ('restored_from', 1)`, wantTable: MetaRestoredFrom},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			s := openState(t, t.TempDir())
			// Child rows are inserted without their parents: the foreign keys
			// are switched off on the writer connection, so each case reaches
			// the check of its own table.
			conn, err := s.db.writer.Conn(ctx)
			if err != nil {
				t.Fatalf("writer conn: %v", err)
			}
			defer func() { _ = conn.Close() }()
			for _, stmt := range []string{"PRAGMA foreign_keys = OFF", insertDefaultTenant, tc.stmt} {
				if stmt == "" {
					continue
				}
				if _, err := conn.ExecContext(ctx, stmt); err != nil {
					t.Fatalf("exec %q: %v", stmt, err)
				}
			}
			err = s.CheckRestorable(ctx, restoreSelfNode)
			if tc.wantTable == "" {
				if err != nil {
					t.Fatalf("CheckRestorable = %v; want nil", err)
				}
				return
			}
			if !errors.Is(err, ErrNotFresh) {
				t.Fatalf("CheckRestorable = %v; want ErrNotFresh", err)
			}
			if !strings.Contains(err.Error(), tc.wantTable) {
				t.Errorf("error %q does not name %q", err, tc.wantTable)
			}
		})
	}
}

// TestRestoreMarker: a state without a restore reads as not restored; the
// marker rows written by the restore give the backup ID and the metrics flag.
func TestRestoreMarker(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openState(t, t.TempDir())

	id, withMetrics, err := s.RestoreMarker(ctx)
	if err != nil || id != "" || withMetrics {
		t.Fatalf("fresh RestoreMarker = %q, %v, %v; want empty, false, nil", id, withMetrics, err)
	}
	const backupID = "0190a6c2-7d1e-7b00-8000-000000000042"
	for _, flag := range []int{1, 0} {
		if _, err := s.db.writer.ExecContext(ctx,
			`INSERT OR REPLACE INTO fsm_meta (key, value) VALUES (?, ?), (?, ?)`,
			MetaRestoredFrom, backupID, MetaRestoredMetrics, flag); err != nil {
			t.Fatal(err)
		}
		id, withMetrics, err = s.RestoreMarker(ctx)
		if err != nil || id != backupID || withMetrics != (flag == 1) {
			t.Fatalf("RestoreMarker with flag %d = %q, %v, %v; want %q, %v, nil", flag, id, withMetrics, err, backupID, flag == 1)
		}
	}
}

// TestRestoredMetricsFrom: the metrics import marker reads as "" until an
// import sets it.
func TestRestoredMetricsFrom(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := openMetrics(t, t.TempDir())

	got, err := m.RestoredMetricsFrom(ctx)
	if err != nil || got != "" {
		t.Fatalf("fresh RestoredMetricsFrom = %q, %v; want empty, nil", got, err)
	}
	const backupID = "0190a6c2-7d1e-7b00-8000-000000000042"
	if _, err := m.DB().writer.ExecContext(ctx,
		`INSERT INTO meta (key, value) VALUES (?, ?)`, MetaRestoredMetricsFrom, backupID); err != nil {
		t.Fatal(err)
	}
	got, err = m.RestoredMetricsFrom(ctx)
	if err != nil || got != backupID {
		t.Fatalf("RestoredMetricsFrom = %q, %v; want %q, nil", got, err, backupID)
	}
}
