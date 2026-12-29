// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package backup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/joinsider/pulsequorum/internal/secrets"
	"github.com/joinsider/pulsequorum/internal/store"
	"github.com/joinsider/pulsequorum/internal/store/sqlite"
)

// restoreBusyTimeoutMs is the busy timeout of the restore copy. It is the
// value of the production store (internal/store/sqlite).
const restoreBusyTimeoutMs = 5000

// restoreMarkerKey is the fsm_meta key that marks a restored state.db. Its
// value is the backup ID.
const restoreMarkerKey = "restored_from"

// MetaRestoredMetrics is the fsm_meta key that tells whether the restored
// backup carries metrics: 1 if it does, 0 if not. A node imports the metrics
// only when it is 1 (ADR 0038, point 5).
const MetaRestoredMetrics = "restored_metrics"

// typeTables maps every state record type to its table. monitor_tags has no
// record type of its own: its rows are written with their monitor.
var typeTables = map[string]string{
	TypePlan:                    "plans",
	TypeTenant:                  "tenants",
	TypeDeletedTenant:           "deleted_tenants",
	TypeUser:                    "users",
	TypeNotificationChannel:     "notification_channels",
	TypeMonitor:                 "monitors",
	TypePushMonitor:             "push_monitors",
	TypeMonitorChannel:          "monitor_channels",
	TypeMaintenanceWindow:       "maintenance_windows",
	TypeStatusPage:              "status_pages",
	TypeStatusPageSlugTombstone: "status_page_slug_tombstones",
	TypeAPIToken:                "api_tokens",
	TypeIncident:                "incidents",
	TypeStatusHistory:           "monitor_status_history",
	TypeAudit:                   "audit_log",
}

// restoreDeleteOrder lists the exported tables of StateTables, children before
// parents. The clearing does not depend on the cascades of the foreign keys.
var restoreDeleteOrder = []string{
	"push_monitors",
	"monitor_tags",
	"monitor_channels",
	"monitor_status_history",
	"incidents",
	"api_tokens",
	"audit_log",
	"maintenance_windows",
	"status_pages",
	"status_page_slug_tombstones",
	"notification_channels",
	"monitors",
	"users",
	"deleted_tenants",
	"tenants",
	"plans",
}

// restoreColumns lists the columns of every exported table in insert order.
// They mirror the SELECT lists of sqlitesource.go; a test checks them against
// the schema.
var restoreColumns = map[string][]string{
	"plans": {"id", "name", "limits_json", "created_ms", "updated_ms"},
	"tenants": {"id", "name", "zitadel_org_id", "plan", "limits_json", "suspended",
		"created_ms", "updated_ms", "source"},
	"deleted_tenants": {"id", "deleted_ms"},
	"users": {"tenant_id", "id", "username", "display_name", "password_hash", "role",
		"disabled", "revision", "created_ms", "updated_ms", "last_login_ms"},
	"notification_channels": {"tenant_id", "id", "name", "kind", "url_enc", "webhook_method",
		"webhook_headers_json", "webhook_template", "webhook_secrets_json", "events_json", "is_default", "state",
		"last_error", "revision", "created_ms", "updated_ms"},
	"monitors": {"tenant_id", "id", "name", "description", "type", "config_json", "interval_s",
		"timeout_s", "retries", "recovery_threshold", "resend_interval_min", "assignment_json",
		"consensus_policy", "paused", "revision", "created_ms", "updated_ms", "secrets_json"},
	"monitor_tags": {"tenant_id", "monitor_id", "tag"},
	"push_monitors": {"tenant_id", "monitor_id", "token_hash", "token_ms", "last_ms", "last_down",
		"last_message"},
	"monitor_channels": {"tenant_id", "monitor_id", "channel_id"},
	"maintenance_windows": {"tenant_id", "id", "name", "description", "monitor_ids_json",
		"schedule_json", "active", "revision", "created_ms", "updated_ms"},
	"status_pages": {"tenant_id", "id", "slug", "published", "document_json", "revision",
		"created_ms", "updated_ms"},
	"status_page_slug_tombstones": {"slug", "owner_tenant_id", "deleted_ms", "expires_ms"},
	"api_tokens": {"id", "tenant_id", "scope", "name", "role", "secret_hash", "created_ms",
		"expires_ms", "created_by_kind", "created_by_id", "created_by_name"},
	"incidents": {"tenant_id", "id", "monitor_id", "started_ms", "resolved_ms", "cause",
		"error_class", "affected_nodes_json", "confirmed", "reevaluated", "restored"},
	"monitor_status_history": {"tenant_id", "monitor_id", "since_ms", "status"},
	"audit_log": {"raft_index", "sub", "at_ms", "tenant_id", "actor_kind", "actor_id",
		"actor_name", "action", "object_kind", "object_id", "request_id"},
}

// SQLiteTarget writes restored records into one transaction on a copy of
// state.db (ADR 0038, 4 step 4). Nothing is visible before the caller commits
// the transaction.
type SQLiteTarget struct {
	tx     *sql.Tx
	stmts  map[string]*sql.Stmt
	counts map[string]int64
}

var _ Target = (*SQLiteTarget)(nil)

// NewSQLiteTarget clears the exported tables in tx. The restore precondition
// guarantees that they hold only bootstrap data, which the backup replaces.
// secret_keys is not cleared: the cluster's own data keys stay, so the
// restored ciphertexts can be read with the keys of this cluster.
func NewSQLiteTarget(ctx context.Context, tx *sql.Tx) (*SQLiteTarget, error) {
	if tx == nil {
		return nil, errors.New("backup: restore target needs a transaction")
	}
	for _, table := range restoreDeleteOrder {
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+table); err != nil { //nolint:gosec // G202: fixed table names
			return nil, fmt.Errorf("backup: clear %s: %w", table, err)
		}
	}
	return &SQLiteTarget{
		tx:     tx,
		stmts:  make(map[string]*sql.Stmt),
		counts: make(map[string]int64),
	}, nil
}

// Counts returns how many records of each type were written so far.
func (t *SQLiteTarget) Counts() map[string]int64 {
	out := make(map[string]int64, len(t.counts))
	for k, v := range t.counts {
		out[k] = v
	}
	return out
}

// PutSecretKeys inserts the wrapped data keys under their original key IDs. A
// key ID that the cluster already has is an error: the restore never replaces
// a data key of this cluster.
func (t *SQLiteTarget) PutSecretKeys(ctx context.Context, keys []store.SecretKey) error {
	for _, k := range keys {
		if _, err := t.tx.ExecContext(ctx, `INSERT INTO secret_keys
			(key_id, wrapped_dek, kek_fingerprint, created_ms, retired_ms) VALUES (?, ?, ?, ?, ?)`,
			k.KeyID, k.WrappedDEK, k.KEKFingerprint, k.CreatedMs, k.RetiredMs); err != nil {
			return fmt.Errorf("backup: insert secret key %s: %w", k.KeyID, err)
		}
	}
	return nil
}

// Put inserts one record of typ. rec must be the value type of typ (see
// records_state.go). A monitor also inserts its tags into monitor_tags.
func (t *SQLiteTarget) Put(ctx context.Context, typ string, rec any) error {
	switch typ {
	case TypePlan:
		v, err := recordAs[Plan](typ, rec)
		if err != nil {
			return err
		}
		return t.written(typ, t.insert(ctx, "plans", v.ID, v.Name, v.LimitsJSON, v.CreatedMs, v.UpdatedMs))
	case TypeTenant:
		v, err := recordAs[Tenant](typ, rec)
		if err != nil {
			return err
		}
		return t.written(typ, t.insert(ctx, "tenants", v.ID, v.Name, v.ZitadelOrgID, v.Plan,
			v.LimitsJSON, v.Suspended, v.CreatedMs, v.UpdatedMs, v.Source))
	case TypeDeletedTenant:
		v, err := recordAs[DeletedTenant](typ, rec)
		if err != nil {
			return err
		}
		return t.written(typ, t.insert(ctx, "deleted_tenants", v.ID, v.DeletedMs))
	case TypeUser:
		v, err := recordAs[User](typ, rec)
		if err != nil {
			return err
		}
		return t.written(typ, t.insert(ctx, "users", v.TenantID, v.ID, v.Username, v.DisplayName,
			v.PasswordHash, v.Role, v.Disabled, v.Revision, v.CreatedMs, v.UpdatedMs, v.LastLoginMs))
	case TypeNotificationChannel:
		v, err := recordAs[NotificationChannel](typ, rec)
		if err != nil {
			return err
		}
		secretsJSON := v.WebhookSecretsJSON
		if secretsJSON == "" {
			secretsJSON = "{}"
		}
		return t.written(typ, t.insert(ctx, "notification_channels", v.TenantID, v.ID, v.Name, v.Kind,
			v.URLEnc, v.WebhookMethod, v.WebhookHeadersJSON, v.WebhookTemplate, secretsJSON, v.EventsJSON,
			v.IsDefault, v.State, v.LastError, v.Revision, v.CreatedMs, v.UpdatedMs))
	case TypeMonitor:
		v, err := recordAs[Monitor](typ, rec)
		if err != nil {
			return err
		}
		if err := t.insert(ctx, "monitors", v.TenantID, v.ID, v.Name, v.Description, v.Type,
			v.ConfigJSON, v.IntervalS, v.TimeoutS, v.Retries, v.RecoveryThreshold, v.ResendIntervalMin,
			v.AssignmentJSON, v.ConsensusPolicy, v.Paused, v.Revision, v.CreatedMs, v.UpdatedMs,
			v.SecretsJSON); err != nil {
			return err
		}
		for _, tag := range v.Tags {
			if err := t.insert(ctx, "monitor_tags", v.TenantID, v.ID, tag); err != nil {
				return err
			}
		}
		return t.written(typ, nil)
	case TypePushMonitor:
		v, err := recordAs[PushMonitor](typ, rec)
		if err != nil {
			return err
		}
		return t.written(typ, t.insert(ctx, "push_monitors", v.TenantID, v.MonitorID, v.TokenHash,
			v.TokenMs, v.LastMs, v.LastDown, v.LastMessage))
	case TypeMonitorChannel:
		v, err := recordAs[MonitorChannel](typ, rec)
		if err != nil {
			return err
		}
		return t.written(typ, t.insert(ctx, "monitor_channels", v.TenantID, v.MonitorID, v.ChannelID))
	case TypeMaintenanceWindow:
		v, err := recordAs[MaintenanceWindow](typ, rec)
		if err != nil {
			return err
		}
		return t.written(typ, t.insert(ctx, "maintenance_windows", v.TenantID, v.ID, v.Name,
			v.Description, v.MonitorIDsJSON, v.ScheduleJSON, v.Active, v.Revision, v.CreatedMs, v.UpdatedMs))
	case TypeStatusPage:
		v, err := recordAs[StatusPage](typ, rec)
		if err != nil {
			return err
		}
		return t.written(typ, t.insert(ctx, "status_pages", v.TenantID, v.ID, v.Slug, v.Published,
			v.DocumentJSON, v.Revision, v.CreatedMs, v.UpdatedMs))
	case TypeStatusPageSlugTombstone:
		v, err := recordAs[StatusPageSlugTombstone](typ, rec)
		if err != nil {
			return err
		}
		return t.written(typ, t.insert(ctx, "status_page_slug_tombstones", v.Slug, v.OwnerTenantID,
			v.DeletedMs, v.ExpiresMs))
	case TypeAPIToken:
		v, err := recordAs[APIToken](typ, rec)
		if err != nil {
			return err
		}
		return t.written(typ, t.insert(ctx, "api_tokens", v.ID, v.TenantID, v.Scope, v.Name, v.Role,
			v.SecretHash, v.CreatedMs, v.ExpiresMs, v.CreatedByKind, v.CreatedByID, v.CreatedByName))
	case TypeIncident:
		v, err := recordAs[Incident](typ, rec)
		if err != nil {
			return err
		}
		return t.written(typ, t.insert(ctx, "incidents", v.TenantID, v.ID, v.MonitorID, v.StartedMs,
			v.ResolvedMs, v.Cause, v.ErrorClass, v.AffectedNodesJSON, v.Confirmed, v.Reevaluated, v.Restored))
	case TypeStatusHistory:
		v, err := recordAs[StatusHistory](typ, rec)
		if err != nil {
			return err
		}
		return t.written(typ, t.insert(ctx, "monitor_status_history", v.TenantID, v.MonitorID, v.SinceMs, v.Status))
	case TypeAudit:
		v, err := recordAs[Audit](typ, rec)
		if err != nil {
			return err
		}
		return t.written(typ, t.insert(ctx, "audit_log", v.RaftIndex, v.Sub, v.AtMs, v.TenantID,
			v.ActorKind, v.ActorID, v.ActorName, v.Action, v.ObjectKind, v.ObjectID, v.RequestID))
	}
	return fmt.Errorf("%w: %q", ErrUnknownType, typ)
}

// Finish runs after the whole backup was verified. It closes the incidents
// that were open at the cutoff, because the copy cannot tell whether their
// outage still lasted. Each of them is marked restored (incidents.restored), so
// that its end is shown as the backup time and not as an observed recovery.
// Incidents that were already closed in the backup keep their own flag value.
// The fsm_meta row written here and the backup.restore audit entry mark the
// restore as a whole (ADR 0038, 4). Monitor states are not restored; they are
// rebuilt.
func (t *SQLiteTarget) Finish(ctx context.Context, h Header) error {
	if _, err := t.tx.ExecContext(ctx,
		`UPDATE incidents SET resolved_ms = MAX(started_ms, ?), restored = 1 WHERE resolved_ms = 0`,
		h.Scope.CutoffMs); err != nil {
		return fmt.Errorf("backup: close open incidents: %w", err)
	}
	// fsm_meta.value is INTEGER. A UUID is not numeric, so SQLite stores it as
	// text. The FSM and SQLiteSource read only their own integer keys.
	if _, err := t.tx.ExecContext(ctx,
		`INSERT OR REPLACE INTO fsm_meta (key, value) VALUES (?, ?)`,
		restoreMarkerKey, h.BackupID); err != nil {
		return fmt.Errorf("backup: set restore marker: %w", err)
	}
	withMetrics := 0
	if h.Scope.Metrics {
		withMetrics = 1
	}
	if _, err := t.tx.ExecContext(ctx,
		`INSERT OR REPLACE INTO fsm_meta (key, value) VALUES (?, ?)`,
		MetaRestoredMetrics, withMetrics); err != nil {
		return fmt.Errorf("backup: set metrics marker: %w", err)
	}
	return nil
}

// insert writes one row of table. args hold one value per column of
// restoreColumns, in order. The statement is prepared once per table.
func (t *SQLiteTarget) insert(ctx context.Context, table string, args ...any) error {
	cols, ok := restoreColumns[table]
	if !ok {
		return fmt.Errorf("backup: no columns for table %s", table)
	}
	if len(args) != len(cols) {
		return fmt.Errorf("backup: %s: %d values for %d columns", table, len(args), len(cols))
	}
	stmt, ok := t.stmts[table]
	if !ok {
		marks := strings.TrimSuffix(strings.Repeat("?, ", len(cols)), ", ")
		// table and columns come from the fixed lists above, never from input.
		q := "INSERT INTO " + table + " (" + strings.Join(cols, ", ") + ") VALUES (" + marks + ")" //nolint:gosec // G202: fixed lists
		prepared, err := t.tx.PrepareContext(ctx, q)
		if err != nil {
			return fmt.Errorf("backup: prepare insert %s: %w", table, err)
		}
		t.stmts[table] = prepared
		stmt = prepared
	}
	if _, err := stmt.ExecContext(ctx, args...); err != nil {
		return fmt.Errorf("backup: insert %s: %w", table, err)
	}
	return nil
}

// written counts one record of typ if its write succeeded and returns err.
func (t *SQLiteTarget) written(typ string, err error) error {
	if err == nil {
		t.counts[typ]++
	}
	return err
}

// recordAs returns rec as the value type T of typ.
func recordAs[T any](typ string, rec any) (T, error) {
	v, ok := rec.(T)
	if !ok {
		var want T
		return v, fmt.Errorf("backup: %s record is %T, want %T", typ, rec, want)
	}
	return v, nil
}

// BuildState builds the state.db file for a restore (ADR 0038, 4 step 4). A
// VACUUM INTO copy of the live store keeps this cluster's identity (CA,
// nodes, KEK-wrapped DEKs, command level); the business data come from the
// backup. It verifies the result with PRAGMA quick_check and compares the row
// counts with the backup's trailer. On success the caller owns the returned
// file (mode 0600, in the data directory) and must remove it; on error it is
// removed here.
func BuildState(ctx context.Context, live *sqlite.StateStore, src io.Reader, o Opener, kek *secrets.KEK) (path string, sum Summary, err error) {
	if live == nil || kek == nil {
		return "", Summary{}, errors.New("backup: restore needs the live store and a master key")
	}
	keys, err := live.ListSecretKeys(ctx)
	if err != nil {
		return "", Summary{}, fmt.Errorf("backup: read data keys: %w", err)
	}
	// During a master key rotation the other voters may only have the old key.
	if kek, err = kek.InUse(keys); err != nil {
		return "", Summary{}, fmt.Errorf("backup: %w", err)
	}
	path, err = live.BackupCopy(ctx)
	if err != nil {
		return "", Summary{}, err
	}
	defer func() {
		if err == nil {
			return
		}
		err = errors.Join(err, removeCopy(path))
		path, sum = "", Summary{}
	}()
	sum, err = buildCopy(ctx, path, src, o, kek)
	if err != nil {
		return path, Summary{}, err
	}
	return path, sum, nil
}

// buildCopy imports the backup into the copy at path in one transaction and
// checks the result. It does not remove the copy.
func buildCopy(ctx context.Context, path string, src io.Reader, o Opener, kek *secrets.KEK) (sum Summary, err error) {
	db, err := openCopyWritable(path)
	if err != nil {
		return Summary{}, err
	}
	defer func() {
		if cerr := db.Close(); cerr != nil && err == nil {
			err = fmt.Errorf("backup: close restore copy: %w", cerr)
		}
	}()

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Summary{}, fmt.Errorf("backup: begin restore: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()
	// Foreign keys are checked at COMMIT, so the restored rows may reference
	// each other in any order.
	if _, err := tx.ExecContext(ctx, "PRAGMA defer_foreign_keys = ON"); err != nil {
		return Summary{}, fmt.Errorf("backup: defer foreign keys: %w", err)
	}
	tgt, err := NewSQLiteTarget(ctx, tx)
	if err != nil {
		return Summary{}, err
	}
	sum, err = Import(ctx, src, o, kek, tgt)
	if err != nil {
		return Summary{}, err
	}
	if err := tx.Commit(); err != nil {
		return Summary{}, fmt.Errorf("backup: commit restore: %w", err)
	}
	committed = true

	var check string
	if err := db.QueryRowContext(ctx, "PRAGMA quick_check").Scan(&check); err != nil {
		return Summary{}, fmt.Errorf("backup: quick_check: %w", err)
	}
	if check != "ok" {
		return Summary{}, fmt.Errorf("backup: restored state fails quick_check: %s", check)
	}
	if err := verifyRowCounts(ctx, db, sum.Counts); err != nil {
		return Summary{}, err
	}
	// A self-contained file: leave WAL mode, which checkpoints and removes the
	// -wal file, before the copy is handed over.
	var mode string
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode = DELETE").Scan(&mode); err != nil {
		return Summary{}, fmt.Errorf("backup: journal mode: %w", err)
	}
	if !strings.EqualFold(mode, "delete") {
		return Summary{}, fmt.Errorf("backup: restored state is in %s journal mode", mode)
	}
	return sum, nil
}

// verifyRowCounts compares the rows of every record table with the number of
// records the backup carried. monitor_tags is covered by the monitors.
func verifyRowCounts(ctx context.Context, db *sql.DB, want map[string]int64) error {
	for _, typ := range TypeOrder {
		table, ok := typeTables[typ]
		if !ok {
			continue
		}
		var got int64
		if err := db.QueryRowContext(ctx, "SELECT count(*) FROM "+table).Scan(&got); err != nil {
			return fmt.Errorf("backup: count %s: %w", table, err)
		}
		if w := want[typ]; got != w {
			return fmt.Errorf("backup: restored %s has %d rows, backup has %d: %w", table, got, w, ErrCountMismatch)
		}
	}
	return nil
}

// openCopyWritable opens the copy at path for the restore with the pragmas of
// the production store: foreign keys on and the busy timeout. It uses one
// connection, so the transaction and the checks see the same database.
func openCopyWritable(path string) (*sql.DB, error) {
	if strings.ContainsAny(path, "?#") {
		return nil, fmt.Errorf("backup: restore copy path %q must not contain '?' or '#'", path)
	}
	db, err := sql.Open("sqlite", "file:"+path+
		"?_pragma=foreign_keys(1)&_pragma=busy_timeout("+strconv.Itoa(restoreBusyTimeoutMs)+")")
	if err != nil {
		return nil, fmt.Errorf("backup: open restore copy: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	return db, nil
}
