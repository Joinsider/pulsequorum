// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"

	"github.com/joinsider/pulsequorum/internal/store"
	"github.com/joinsider/pulsequorum/internal/tenant"
)

// ErrNotFresh reports that a restore target is not a fresh cluster (ADR 0038, 5B).
var ErrNotFresh = errors.New("restore needs a fresh cluster")

// MetaRestoredFrom is the fsm_meta key of the restore marker.
const MetaRestoredFrom = "restored_from"

// MetaRestoredMetrics is the fsm_meta key that tells whether the restored
// backup carries metrics: 1 if it does, 0 if not. It has the value of
// backup.MetaRestoredMetrics, which sqlite cannot import.
const MetaRestoredMetrics = "restored_metrics"

// RestoreMarker returns the restore marker of this state: the backup ID the
// state was restored from, and whether that backup carried metrics (ADR 0038,
// point 5). A state that was not restored returns "" and false.
func (s *StateStore) RestoreMarker(ctx context.Context) (backupID string, withMetrics bool, err error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	err = s.db.reader.QueryRowContext(ctx, "SELECT value FROM fsm_meta WHERE key = ?", MetaRestoredFrom).Scan(&backupID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read restore marker: %w", err)
	}
	var flag string
	err = s.db.reader.QueryRowContext(ctx, "SELECT value FROM fsm_meta WHERE key = ?", MetaRestoredMetrics).Scan(&flag)
	if errors.Is(err, sql.ErrNoRows) {
		return backupID, false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read metrics marker: %w", err)
	}
	return backupID, flag == "1", nil
}

// restoreEmptyTables lists the tables that must hold no rows before a restore
// (ADR 0038, 5B). audit_log is not listed: the bootstrap commands, such as the
// creation of the default tenant, are audited by the FSM, and an audit trail
// is history rather than business data. Bootstrap creates no notification
// channels: the system tenant gets its channels only from users. So no bootstrap
// exception applies to the tables below.
var restoreEmptyTables = []struct {
	table, query string
}{
	{"users", "SELECT COUNT(*) FROM users"},
	{"monitors", "SELECT COUNT(*) FROM monitors"},
	{"monitor_tags", "SELECT COUNT(*) FROM monitor_tags"},
	{"notification_channels", "SELECT COUNT(*) FROM notification_channels"},
	{"monitor_channels", "SELECT COUNT(*) FROM monitor_channels"},
	{"maintenance_windows", "SELECT COUNT(*) FROM maintenance_windows"},
	{"status_pages", "SELECT COUNT(*) FROM status_pages"},
	{"status_page_slug_tombstones", "SELECT COUNT(*) FROM status_page_slug_tombstones"},
	{"api_tokens", "SELECT COUNT(*) FROM api_tokens"},
	{"incidents", "SELECT COUNT(*) FROM incidents"},
	{"monitor_status_history", "SELECT COUNT(*) FROM monitor_status_history"},
	{"deleted_tenants", "SELECT COUNT(*) FROM deleted_tenants"},
}

// restoreTenants and restorePlans are the rows the bootstrap creates. The
// default tenant is created by cluster.EnsureDefaultTenant, the system tenant
// lazily by the system jobs, and the plans by migration 00017.
var (
	restoreTenants = []string{tenant.DefaultTenantID, store.SystemTenantID}
	restorePlans   = []string{tenant.DefaultPlanID, tenant.SystemPlanID}
)

// CheckRestorable reports whether this state may receive a restore: no
// business data beyond the bootstrap rows, no other node in the register, and
// no earlier restore marker. selfNodeID is this node. The Raft configuration
// (exactly one voter) is checked by the caller.
//
// All checks read one read transaction, so they see a consistent state. A
// violation is returned as an error wrapping ErrNotFresh.
func (s *StateStore) CheckRestorable(ctx context.Context, selfNodeID string) error {
	s.mu.RLock()
	defer s.mu.RUnlock()

	tx, err := s.db.reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return fmt.Errorf("check restorable: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := checkTenants(ctx, tx); err != nil {
		return err
	}
	if err := checkPlans(ctx, tx); err != nil {
		return err
	}
	for _, t := range restoreEmptyTables {
		n, err := restoreCount(ctx, tx, t.query)
		if err != nil {
			return fmt.Errorf("check restorable: count %s: %w", t.table, err)
		}
		if n > 0 {
			return notFresh("%d rows in %s", n, t.table)
		}
	}
	if err := checkNodes(ctx, tx, selfNodeID); err != nil {
		return err
	}
	return checkRestoreMarker(ctx, tx)
}

// notFresh builds an ErrNotFresh error with an English reason.
func notFresh(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrNotFresh, fmt.Sprintf(format, args...))
}

// restoreCount runs a COUNT query with the given arguments on tx.
func restoreCount(ctx context.Context, tx *sql.Tx, query string, args ...any) (int, error) {
	var n int
	if err := tx.QueryRowContext(ctx, query, args...).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

// checkTenants allows only the bootstrap tenants.
func checkTenants(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, "SELECT id FROM tenants ORDER BY id")
	if err != nil {
		return fmt.Errorf("check restorable: read tenants: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var extra []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return fmt.Errorf("check restorable: scan tenant: %w", err)
		}
		if !slices.Contains(restoreTenants, id) {
			extra = append(extra, id)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("check restorable: read tenants: %w", err)
	}
	if len(extra) > 0 {
		return notFresh("%d rows in tenants besides the bootstrap tenants %v", len(extra), restoreTenants)
	}
	return nil
}

// checkPlans requires the plan rows to be exactly the seeded standard plans.
// Only the IDs are compared.
func checkPlans(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, "SELECT id FROM plans ORDER BY id")
	if err != nil {
		return fmt.Errorf("check restorable: read plans: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return fmt.Errorf("check restorable: scan plan: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("check restorable: read plans: %w", err)
	}
	var extra int
	for _, id := range ids {
		if !slices.Contains(restorePlans, id) {
			extra++
		}
	}
	if extra > 0 {
		return notFresh("%d rows in plans besides the standard plans %v", extra, restorePlans)
	}
	for _, id := range restorePlans {
		if !slices.Contains(ids, id) {
			return notFresh("standard plan %s is missing from plans", id)
		}
	}
	return nil
}

// checkNodes allows the register to hold this node and nothing else.
func checkNodes(ctx context.Context, tx *sql.Tx, selfNodeID string) error {
	n, err := restoreCount(ctx, tx, "SELECT COUNT(*) FROM nodes WHERE id <> ?", selfNodeID)
	if err != nil {
		return fmt.Errorf("check restorable: count nodes: %w", err)
	}
	if n > 0 {
		return notFresh("%d other nodes in nodes", n)
	}
	return nil
}

// checkRestoreMarker rejects a state that already received a restore.
func checkRestoreMarker(ctx context.Context, tx *sql.Tx) error {
	n, err := restoreCount(ctx, tx, "SELECT COUNT(*) FROM fsm_meta WHERE key = ?", MetaRestoredFrom)
	if err != nil {
		return fmt.Errorf("check restorable: read restore marker: %w", err)
	}
	if n > 0 {
		return notFresh("fsm_meta holds the %s marker: this state was already restored", MetaRestoredFrom)
	}
	return nil
}
