// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package backup

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/joinsider/pulsequorum/internal/store/sqlite"
	"github.com/joinsider/pulsequorum/internal/store/sqlite/sqlitetest"
)

// srcRecords maps every exported table of state.db to its record value.
// monitor_tags has no entry: it is covered by Monitor.Tags (see the guard).
var srcRecords = map[string]any{
	"plans":                       Plan{},
	"tenants":                     Tenant{},
	"deleted_tenants":             DeletedTenant{},
	"users":                       User{},
	"notification_channels":       NotificationChannel{},
	"monitors":                    Monitor{},
	"push_monitors":               PushMonitor{},
	"monitor_channels":            MonitorChannel{},
	"maintenance_windows":         MaintenanceWindow{},
	"status_pages":                StatusPage{},
	"status_page_slug_tombstones": StatusPageSlugTombstone{},
	"api_tokens":                  APIToken{},
	"incidents":                   Incident{},
	"monitor_status_history":      StatusHistory{},
	"audit_log":                   Audit{},
}

// srcOpenDB opens path with the driver the production store uses.
func srcOpenDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// srcFreshStateDB creates a migrated state.db, closes the store and returns a
// plain handle on the file.
func srcFreshStateDB(t *testing.T) (*sql.DB, string) {
	t.Helper()
	dir := t.TempDir()
	st := sqlitetest.OpenState(t, dir)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, sqlite.StateFile)
	return srcOpenDB(t, path), path
}

// srcColumns returns the column names of table in declaration order.
func srcColumns(t *testing.T, db *sql.DB, table string) []string {
	t.Helper()
	rows, err := db.Query("SELECT name FROM pragma_table_info(?)", table)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		out = append(out, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// srcJSONKeys returns the JSON keys of the struct v (its tags, not its Go names).
func srcJSONKeys(t *testing.T, v any) map[string]bool {
	t.Helper()
	typ := reflect.TypeOf(v)
	if typ.Kind() != reflect.Struct {
		t.Fatalf("record %T is not a struct", v)
	}
	keys := map[string]bool{}
	for i := range typ.NumField() {
		name := strings.Split(typ.Field(i).Tag.Get("json"), ",")[0]
		if name == "" || name == "-" {
			t.Fatalf("record %s field %s has no json tag", typ.Name(), typ.Field(i).Name)
		}
		keys[name] = true
	}
	return keys
}

// srcCheckColumns fails for every column without a JSON key and every JSON
// key without a column.
func srcCheckColumns(t *testing.T, table string, cols []string, keys map[string]bool) {
	t.Helper()
	colSet := map[string]bool{}
	for _, c := range cols {
		colSet[c] = true
		if !keys[c] {
			t.Errorf("column %s of table %s is not in the backup record (ADR 0038); add it to records_state.go", c, table)
		}
	}
	var stale []string
	for k := range keys {
		if !colSet[k] {
			stale = append(stale, k)
		}
	}
	sort.Strings(stale)
	for _, k := range stale {
		t.Errorf("json key %s of the backup record for table %s is not a column of the table (ADR 0038)", k, table)
	}
}

// TestColumnsCoveredByRecords guards that every column of every exported table
// has a JSON key in the record, and vice versa. The check runs against the
// schema after all migrations.
//
// monitor_tags is covered by Monitor.Tags: its key columns tenant_id and
// monitor_id are the key of Monitor, and its value column tag is the element
// type of Monitor.Tags ([]string).
func TestColumnsCoveredByRecords(t *testing.T) {
	db, _ := srcFreshStateDB(t)

	for table, how := range StateTables {
		if how != Exported || table == "monitor_tags" {
			continue
		}
		rec, ok := srcRecords[table]
		if !ok {
			t.Errorf("table %s is exported (ADR 0038) but has no record in records_state.go", table)
			continue
		}
		keys := srcJSONKeys(t, rec)
		if table == "monitors" {
			// Tags come from monitor_tags, checked below.
			if !keys["tags"] {
				t.Errorf("record Monitor has no tags key")
			}
			delete(keys, "tags")
		}
		srcCheckColumns(t, table, srcColumns(t, db, table), keys)
	}
	for table := range srcRecords {
		if how, ok := StateTables[table]; !ok || how != Exported {
			t.Errorf("record for table %s has no Exported entry in StateTables", table)
		}
	}

	// monitor_tags: the key columns must be the key of Monitor, the single
	// value column must be the element type of Monitor.Tags.
	tagCols := srcColumns(t, db, "monitor_tags")
	var values []string
	for _, c := range tagCols {
		if c != "tenant_id" && c != "monitor_id" {
			values = append(values, c)
		}
	}
	if !reflect.DeepEqual(values, []string{"tag"}) {
		t.Errorf("monitor_tags value columns = %v, want [tag]; map them in Monitor.Tags (ADR 0038)", values)
	}
	field, ok := reflect.TypeOf(Monitor{}).FieldByName("Tags")
	if !ok || field.Type != reflect.TypeOf([]string(nil)) {
		t.Errorf("Monitor.Tags must be []string for the monitor_tags value column tag")
	}
}

// srcSeed inserts one row per exported table plus two secret keys and the
// fsm_meta values. Monitor tags are inserted unsorted.
func srcSeed(t *testing.T, db *sql.DB) {
	t.Helper()
	stmts := []string{
		`INSERT INTO plans (id, name, limits_json, created_ms, updated_ms)
			VALUES ('free', 'Free', '{"monitors":5}', 10, 11)`,
		`INSERT INTO tenants (id, name, zitadel_org_id, plan, limits_json, suspended, created_ms, updated_ms, source)
			VALUES ('t-b', 'Beta', 'zit-b', 'free', '{}', 1, 20, 21, 'admin'),
			       ('t-a', 'Alpha', NULL, 'free', '{}', 0, 30, 31, 'bootstrap')`,
		`INSERT INTO deleted_tenants (id, deleted_ms) VALUES ('t-gone', 99)`,
		`INSERT INTO users (tenant_id, id, username, display_name, password_hash, role, disabled, revision,
			created_ms, updated_ms, last_login_ms)
			VALUES ('t-a', 'u-1', 'alice', 'Alice', 'hash-u1', 'admin', 0, 1, 40, 41, 42)`,
		`INSERT INTO notification_channels (tenant_id, id, name, kind, url_enc, webhook_method,
			webhook_headers_json, webhook_template, webhook_secrets_json, events_json, is_default, state, last_error, revision,
			created_ms, updated_ms)
			VALUES ('t-a', 'ch-1', 'Ops', 'webhook', 'ct:url', 'POST', '{"X-Key":"ct:hdr"}', '', '{"S":"ct:sec"}', '["down"]',
			1, 'ok', '', 1, 50, 51)`,
		`INSERT INTO monitors (tenant_id, id, name, description, type, config_json, interval_s, timeout_s,
			retries, recovery_threshold, resend_interval_min, assignment_json, consensus_policy, paused,
			revision, created_ms, updated_ms, secrets_json)
			VALUES ('t-a', 'm-2', 'Second', '', 'http', '{}', 60, 10, 1, 2, 30, '{}', 'majority', 0, 1, 60, 61, '{}'),
			       ('t-a', 'm-1', 'First', 'desc', 'http', '{"url":"x"}', 30, 5, 0, 1, 0, '{}', 'majority', 1,
			        2, 62, 63, 'ct:secrets')`,
		`INSERT INTO monitor_tags (tenant_id, monitor_id, tag)
			VALUES ('t-a', 'm-1', 'zeta'), ('t-a', 'm-1', 'alpha')`,
		`INSERT INTO push_monitors (tenant_id, monitor_id, token_hash, token_ms, last_ms, last_down, last_message)
			VALUES ('t-a', 'm-1', 'hash-push-1', 120, 130, 1, 'disk full'),
			       ('t-a', 'm-2', 'hash-push-2', 121, NULL, 0, '')`,
		`INSERT INTO monitor_channels (tenant_id, monitor_id, channel_id) VALUES ('t-a', 'm-1', 'ch-1')`,
		`INSERT INTO maintenance_windows (tenant_id, id, name, description, monitor_ids_json, schedule_json,
			active, revision, created_ms, updated_ms)
			VALUES ('t-a', 'mw-1', 'Nightly', '', '["m-1"]', '{"cron":"0 2 * * *"}', 1, 1, 70, 71)`,
		`INSERT INTO status_pages (tenant_id, id, slug, published, document_json, revision, created_ms, updated_ms)
			VALUES ('t-a', 'sp-1', 'main-status', 1, '{"title":"Main","description":"","language":"en",` +
			`"timezone":"UTC","groups":[]}', 2, 72, 73)`,
		`INSERT INTO status_page_slug_tombstones (slug, owner_tenant_id, deleted_ms, expires_ms)
			VALUES ('old-status', 't-a', 74, 75)`,
		`INSERT INTO api_tokens (id, tenant_id, scope, name, role, secret_hash, created_ms, expires_ms,
			created_by_kind, created_by_id, created_by_name)
			VALUES ('tok-1', 't-a', 'tenant', 'ci', 'viewer', 'hash-tok-1', 80, 900, 'user', 'u-1', 'alice')`,
		`INSERT INTO incidents (tenant_id, id, monitor_id, started_ms, resolved_ms, cause, error_class,
			affected_nodes_json, confirmed, reevaluated, restored)
			VALUES ('t-a', 'inc-1', 'm-1', 90, 95, 'timeout', 'net', '["n1"]', 1, 0, 1)`,
		`INSERT INTO monitor_status_history (tenant_id, monitor_id, since_ms, status)
			VALUES ('t-a', 'm-1', 100, 'down')`,
		`INSERT INTO audit_log (raft_index, sub, at_ms, tenant_id, actor_kind, actor_id, actor_name, action,
			object_kind, object_id, request_id)
			VALUES (7, 0, 110, 't-a', 'user', 'u-1', 'alice', 'monitor.create', 'monitor', 'm-1', 'req-1')`,
		`INSERT INTO secret_keys (key_id, wrapped_dek, kek_fingerprint, created_ms, retired_ms)
			VALUES ('k-2', x'0202', 'kek-1', 200, 0), ('k-1', x'0101', 'kek-1', 100, 150)`,
		`INSERT INTO fsm_meta (key, value) VALUES ('applied_index', 42), ('command_level', 11),
			('last_issued_at_ms', 1234)`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("seed: %v\n%s", err, s)
		}
	}
}

// srcCollect returns the values Each yields for typ.
func srcCollect(t *testing.T, src *SQLiteSource, typ string) []any {
	t.Helper()
	var out []any
	err := src.Each(context.Background(), typ, func(d any) error {
		out = append(out, d)
		return nil
	})
	if err != nil {
		t.Fatalf("Each(%s): %v", typ, err)
	}
	return out
}

func TestSQLiteSourceMeta(t *testing.T) {
	ctx := context.Background()

	empty, _ := srcFreshStateDB(t)
	got, err := NewSQLiteSource(empty, "fp-empty").Meta(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got.LastIssuedAtMs != 0 || got.AppliedIndex != 0 || got.CommandLevel != 0 {
		t.Errorf("Meta without fsm_meta rows = %+v, want zero values", got)
	}
	if got.Fingerprint != "fp-empty" {
		t.Errorf("Fingerprint = %q, want fp-empty", got.Fingerprint)
	}

	db, _ := srcFreshStateDB(t)
	srcSeed(t, db)
	got, err = NewSQLiteSource(db, "fp-test").Meta(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := SourceMeta{AppliedIndex: 42, CommandLevel: 11, Fingerprint: "fp-test", LastIssuedAtMs: 1234}
	if got != want {
		t.Errorf("Meta = %+v, want %+v", got, want)
	}
}

func TestSQLiteSourceSecretKeys(t *testing.T) {
	db, _ := srcFreshStateDB(t)
	srcSeed(t, db)
	keys, err := NewSQLiteSource(db, "fp").SecretKeys(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 2 {
		t.Fatalf("SecretKeys returned %d keys, want 2", len(keys))
	}
	// Ordered by created_ms: k-1 (100) before k-2 (200).
	if keys[0].KeyID != "k-1" || keys[1].KeyID != "k-2" {
		t.Errorf("SecretKeys order = %s, %s; want k-1, k-2", keys[0].KeyID, keys[1].KeyID)
	}
	if string(keys[0].WrappedDEK) != "\x01\x01" || keys[0].RetiredMs != 150 || keys[0].KEKFingerprint != "kek-1" {
		t.Errorf("SecretKeys[0] = %+v", keys[0])
	}
}

func TestSQLiteSourceEach(t *testing.T) {
	db, _ := srcFreshStateDB(t)
	src := NewSQLiteSource(db, "fp-test")

	// Migrations seed some rows (plans default and system), so the expected
	// counts are the baseline of the fresh copy plus the seeded rows.
	seeded := map[string]int{
		TypePlan: 1, TypeTenant: 2, TypeDeletedTenant: 1, TypeUser: 1, TypeNotificationChannel: 1,
		TypeMonitor: 2, TypePushMonitor: 2, TypeMonitorChannel: 1, TypeMaintenanceWindow: 1, TypeStatusPage: 1,
		TypeStatusPageSlugTombstone: 1,
		TypeAPIToken:                1,
		TypeIncident:                1, TypeStatusHistory: 1, TypeAudit: 1,
	}
	baseline := map[string]int{}
	for typ := range seeded {
		baseline[typ] = len(srcCollect(t, src, typ))
	}
	srcSeed(t, db)

	// Every state type except secret_key yields the baseline plus the seeded rows.
	for _, typ := range TypeOrder {
		if typ == TypeSecretKey || IsMetricsType(typ) {
			continue
		}
		want := baseline[typ] + seeded[typ]
		if got := len(srcCollect(t, src, typ)); got != want {
			t.Errorf("Each(%s) yielded %d records, want %d", typ, got, want)
		}
	}

	tenants := srcCollect(t, src, TypeTenant)
	ta, ok := tenants[0].(Tenant)
	if !ok {
		t.Fatalf("tenant record is %T, want Tenant value", tenants[0])
	}
	if ta.ID != "t-a" || ta.ZitadelOrgID != nil || ta.Source != "bootstrap" || ta.Suspended {
		t.Errorf("tenant t-a = %+v", ta)
	}
	tb := tenants[1].(Tenant)
	if tb.ID != "t-b" || tb.ZitadelOrgID == nil || *tb.ZitadelOrgID != "zit-b" || !tb.Suspended || tb.Source != "admin" {
		t.Errorf("tenant t-b = %+v", tb)
	}

	monitors := srcCollect(t, src, TypeMonitor)
	m1, ok := monitors[0].(Monitor)
	if !ok {
		t.Fatalf("monitor record is %T, want Monitor value", monitors[0])
	}
	if m1.ID != "m-1" || !reflect.DeepEqual(m1.Tags, []string{"alpha", "zeta"}) {
		t.Errorf("monitor m-1 = id %q tags %v, want tags [alpha zeta]", m1.ID, m1.Tags)
	}
	if m1.SecretsJSON != "ct:secrets" || !m1.Paused || m1.IntervalS != 30 {
		t.Errorf("monitor m-1 columns = %+v", m1)
	}
	m2 := monitors[1].(Monitor)
	if m2.ID != "m-2" || m2.Tags == nil || len(m2.Tags) != 0 {
		t.Errorf("monitor m-2 = id %q tags %#v, want empty non-nil tags", m2.ID, m2.Tags)
	}

	pushes := srcCollect(t, src, TypePushMonitor)
	if p := pushes[0].(PushMonitor); p.MonitorID != "m-1" || p.LastMs == nil || *p.LastMs != 130 ||
		!p.LastDown || p.LastMessage != "disk full" || p.TokenMs != 120 {
		t.Errorf("push monitor m-1 = %+v", p)
	}
	if p := pushes[1].(PushMonitor); p.MonitorID != "m-2" || p.LastMs != nil || p.LastDown {
		t.Errorf("push monitor m-2 = %+v, want nil last_ms and up", p)
	}

	users := srcCollect(t, src, TypeUser)
	if u := users[0].(User); u.Username != "alice" || u.LastLoginMs != 42 || u.Disabled {
		t.Errorf("user = %+v", u)
	}

	audit := srcCollect(t, src, TypeAudit)
	if a := audit[0].(Audit); a.RaftIndex != 7 || a.RequestID != "req-1" || a.Action != "monitor.create" {
		t.Errorf("audit = %+v", a)
	}

	// An emptied table yields no records.
	if _, err := db.Exec("DELETE FROM audit_log"); err != nil {
		t.Fatal(err)
	}
	if got := srcCollect(t, src, TypeAudit); len(got) != 0 {
		t.Errorf("Each(audit) after delete yielded %d records", len(got))
	}
}

func TestSQLiteSourceEachErrors(t *testing.T) {
	db, _ := srcFreshStateDB(t)
	src := NewSQLiteSource(db, "fp")
	ctx := context.Background()
	noop := func(any) error { return nil }

	if err := src.Each(ctx, "bogus", noop); !errors.Is(err, ErrUnknownType) {
		t.Errorf("Each(bogus) = %v, want ErrUnknownType", err)
	}
	if err := src.Each(ctx, TypeSecretKey, noop); err == nil {
		t.Errorf("Each(secret_key) succeeded, want error (use SecretKeys)")
	}
	if err := src.Each(ctx, TypeSeries, noop); err == nil {
		t.Errorf("Each(series) succeeded, want error (metrics type)")
	}

	// fn errors stop the stream and are returned unchanged.
	stop := errors.New("stop")
	db2, _ := srcFreshStateDB(t)
	srcSeed(t, db2)
	calls := 0
	err := NewSQLiteSource(db2, "fp").Each(ctx, TypeTenant, func(any) error {
		calls++
		return stop
	})
	if !errors.Is(err, stop) || calls != 1 {
		t.Errorf("Each with failing fn = %v after %d calls, want stop after 1 call", err, calls)
	}
}
