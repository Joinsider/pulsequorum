// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package sqlite

import (
	"context"
	"testing"

	"github.com/joinsider/pulsequorum/internal/store"
)

// TestIncidentRestoredMigrationUpDown covers migration 00024 (ADR 0038): the
// column incidents.restored appears on Up and disappears on Down.
func TestIncidentRestoredMigrationUpDown(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	stateMigs := openMigrated(t, stateMigrationFiles, "migrations/state", StateFile)
	if _, err := stateMigs.provider.UpTo(ctx, 23); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, stateMigs.db, `SELECT count(*) FROM pragma_table_info('incidents') WHERE name = 'restored'`); n != 0 {
		t.Fatalf("incidents.restored before 00024: %d columns", n)
	}
	if _, err := stateMigs.provider.Up(ctx); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, stateMigs.db, `SELECT count(*) FROM pragma_table_info('incidents') WHERE name = 'restored'`); n != 1 {
		t.Fatalf("incidents.restored after Up: %d columns", n)
	}
	if _, err := stateMigs.provider.DownTo(ctx, 23); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, stateMigs.db, `SELECT count(*) FROM pragma_table_info('incidents') WHERE name = 'restored'`); n != 0 {
		t.Errorf("incidents.restored after Down: %d columns", n)
	}
}

// TestIncidentRestoredRoundTrip covers the restored flag of an incident (ADR 0038).
func TestIncidentRestoredRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openState(t, t.TempDir())
	err := s.Update(ctx, func(tx store.StateTx) error {
		if err := tx.PutTenant(ctx, store.Tenant{ID: "t1", Name: "T1", Plan: "default", Source: "admin", CreatedMs: 1, UpdatedMs: 1}); err != nil {
			return err
		}
		if err := tx.PutMonitor(ctx, store.Monitor{TenantID: "t1", ID: "m1", Name: "m1", Type: "http",
			IntervalSeconds: 60, TimeoutSeconds: 48, Retries: 1, RecoveryThreshold: 1, Assignment: store.Assignment{Mode: "all"},
			ConsensusPolicy: "majority", CreatedMs: 1, UpdatedMs: 1}, 0); err != nil {
			return err
		}
		if err := tx.OpenIncident(ctx, store.Incident{TenantID: "t1", ID: "restored", MonitorID: "m1", StartedMs: 10,
			ResolvedMs: 50, Cause: "timeout", Confirmed: true, Restored: true}); err != nil {
			return err
		}
		return tx.OpenIncident(ctx, store.Incident{TenantID: "t1", ID: "plain", MonitorID: "m1", StartedMs: 60,
			ResolvedMs: 70, Cause: "timeout", Confirmed: true})
	})
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{"restored": true, "plain": false} {
		inc, err := s.GetIncident(ctx, "t1", id)
		if err != nil {
			t.Fatal(err)
		}
		if inc.Restored != want {
			t.Errorf("incident %s: Restored = %v, want %v", id, inc.Restored, want)
		}
	}
}
