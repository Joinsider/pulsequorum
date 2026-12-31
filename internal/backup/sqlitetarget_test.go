// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package backup

import (
	"bytes"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"filippo.io/age"

	"github.com/joinsider/pulsequorum/internal/secrets"
	"github.com/joinsider/pulsequorum/internal/store/sqlite"
	"github.com/joinsider/pulsequorum/internal/store/sqlite/sqlitetest"
)

// tgtSeedA are the rows of the source cluster: one record of every exported
// table, an open incident and a data key wrapped with its KEK.
var tgtSeedAStmts = []string{
	`INSERT INTO plans (id, name, limits_json, created_ms, updated_ms)
		VALUES ('free', 'Free', '{"monitors":5}', 10, 11)`,
	`INSERT INTO tenants (id, name, zitadel_org_id, plan, limits_json, suspended, created_ms, updated_ms, source)
		VALUES ('t-a', 'Alpha', NULL, 'free', '{}', 0, 30, 31, 'bootstrap')`,
	`INSERT INTO deleted_tenants (id, deleted_ms) VALUES ('t-gone', 33)`,
	`INSERT INTO users (tenant_id, id, username, display_name, password_hash, role, disabled, revision,
		created_ms, updated_ms, last_login_ms)
		VALUES ('t-a', 'u-1', 'alice', 'Alice', 'hash-1', 'admin', 0, 3, 40, 41, 42)`,
	`INSERT INTO notification_channels (tenant_id, id, name, kind, url_enc, webhook_method,
		webhook_headers_json, webhook_template, webhook_secrets_json, events_json, is_default, state, last_error, revision,
		created_ms, updated_ms)
		VALUES ('t-a', 'ch-1', 'Mail', 'webhook', 'enc:v1:k1:AAAA', 'POST', '{}', '', '{}', '["down"]', 1, 'ok', '', 1, 50, 51)`,
	`INSERT INTO monitors (tenant_id, id, name, description, type, config_json, interval_s, timeout_s,
		retries, recovery_threshold, resend_interval_min, assignment_json, consensus_policy, paused,
		revision, created_ms, updated_ms, secrets_json)
		VALUES ('t-a', 'm-1', 'First', 'desc', 'http', '{"url":"x"}', 30, 5, 0, 1, 0, '{}', 'majority', 1,
		2, 62, 63, '{"auth":"enc:v1:k1:BBBB"}')`,
	`INSERT INTO monitor_tags (tenant_id, monitor_id, tag) VALUES ('t-a', 'm-1', 'zeta'), ('t-a', 'm-1', 'alpha')`,
	`INSERT INTO push_monitors (tenant_id, monitor_id, token_hash, token_ms, last_ms, last_down, last_message)
		VALUES ('t-a', 'm-1', 'sha256-push', 70, 75, 1, 'boom')`,
	`INSERT INTO monitor_channels (tenant_id, monitor_id, channel_id) VALUES ('t-a', 'm-1', 'ch-1')`,
	`INSERT INTO maintenance_windows (tenant_id, id, name, description, monitor_ids_json, schedule_json,
		active, revision, created_ms, updated_ms)
		VALUES ('t-a', 'mw-1', 'Night', '', '["m-1"]', '{}', 1, 1, 60, 61)`,
	`INSERT INTO status_pages (tenant_id, id, slug, published, document_json, revision, created_ms, updated_ms)
		VALUES ('t-a', 'sp-1', 'main-status', 1, '{"title":"Main","description":"All systems","language":"en",` +
		`"timezone":"Europe/Berlin","groups":[{"name":"Web","entries":[{"monitorId":"m-1","name":"Shop"}]}]}', 2, 62, 63)`,
	`INSERT INTO status_page_slug_tombstones (slug, owner_tenant_id, deleted_ms, expires_ms)
		VALUES ('old-status', 't-a', 64, 65)`,
	`INSERT INTO api_tokens (id, tenant_id, scope, name, role, secret_hash, created_ms, expires_ms,
		created_by_kind, created_by_id, created_by_name)
		VALUES ('tok-1', 't-a', 'tenant', 'ci', 'viewer', 'sha256-hex', 70, 0, 'user', 'u-1', 'alice')`,
	`INSERT INTO incidents (tenant_id, id, monitor_id, started_ms, resolved_ms, cause, error_class,
		affected_nodes_json, confirmed, reevaluated, restored)
		VALUES ('t-a', 'inc-1', 'm-1', 1699999000000, 0, 'timeout', 'connect', '["n1"]', 1, 0, 0)`,
	`INSERT INTO monitor_status_history (tenant_id, monitor_id, since_ms, status)
		VALUES ('t-a', 'm-1', 80, 'up')`,
	`INSERT INTO audit_log (raft_index, sub, at_ms, tenant_id, actor_kind, actor_id, actor_name, action,
		object_kind, object_id, request_id)
		VALUES (7, 0, 90, 't-a', 'user', 'u-1', 'alice', 'monitor.create', 'monitor', 'm-1', 'req-1')`,
	`INSERT OR REPLACE INTO fsm_meta (key, value) VALUES ('applied_index', 42), ('command_level', 11)`,
}

// tgtNewStore creates a fresh state store in dir, lets seed write rows through
// a plain handle, and opens the store again. The store is closed by the test.
func tgtNewStore(t *testing.T, dir string, seed func(db *sql.DB)) *sqlite.StateStore {
	t.Helper()
	first := sqlitetest.OpenState(t, dir)
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	db := expOpenDB(t, filepath.Join(dir, sqlite.StateFile))
	seed(db)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	st := sqlitetest.OpenState(t, dir)
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// tgtSeedKey inserts one data key wrapped with kek.
func tgtSeedKey(t *testing.T, db *sql.DB, kek *secrets.KEK, keyID string, dek []byte) {
	t.Helper()
	wrapped, err := kek.Wrap(keyID, dek)
	if err != nil {
		t.Fatal(err)
	}
	expExec(t, db, `INSERT INTO secret_keys (key_id, wrapped_dek, kek_fingerprint, created_ms, retired_ms)
		VALUES (?, ?, ?, ?, ?)`, keyID, wrapped, kek.Fingerprint, 100, 0)
}

// tgtSeedA returns the source store, its directory and its raw data key "k1".
func tgtSeedA(t *testing.T, kek *secrets.KEK) (*sqlite.StateStore, string, []byte) {
	t.Helper()
	dek, err := secrets.NewDEK()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	st := tgtNewStore(t, dir, func(db *sql.DB) {
		for _, s := range tgtSeedAStmts {
			expExec(t, db, s)
		}
		tgtSeedKey(t, db, kek, "k1", dek)
	})
	return st, dir, dek
}

// tgtSeedB returns a store that belongs to a restoring cluster: its own data
// key keyID, a node, a CA and a tenant that the restore must replace. It also
// returns the directory and the raw data key.
func tgtSeedB(t *testing.T, kek *secrets.KEK, keyID string) (*sqlite.StateStore, string, []byte) {
	t.Helper()
	dek, err := secrets.NewDEK()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	st := tgtNewStore(t, dir, func(db *sql.DB) {
		expExec(t, db, `INSERT INTO cluster_ca (fingerprint, cluster_id, cert_der, key_enc, created_ms)
			VALUES ('fp-b', 'cl-b', x'0102', 'enc:v1:kb:CCCC', 5)`)
		expExec(t, db, `INSERT INTO nodes (id, name, role, healthy, health_changed_ms, registered_ms, updated_ms)
			VALUES ('n-b', 'node-b', 'voter', 1, 6, 6, 6)`)
		expExec(t, db, `INSERT INTO plans (id, name, limits_json, created_ms, updated_ms)
			VALUES ('pro', 'Pro', '{}', 7, 7)`)
		expExec(t, db, `INSERT INTO tenants (id, name, zitadel_org_id, plan, limits_json, suspended, created_ms, updated_ms, source)
			VALUES ('t-b', 'Beta', NULL, 'pro', '{}', 0, 8, 8, 'bootstrap')`)
		tgtSeedKey(t, db, kek, keyID, dek)
	})
	return st, dir, dek
}

// tgtExport exports st with kek to a buffer sealed for id.
func tgtExport(t *testing.T, st *sqlite.StateStore, kek *secrets.KEK, id *age.X25519Identity) []byte {
	t.Helper()
	recips, err := ParseRecipients(id.Recipient().String())
	if err != nil {
		t.Fatal(err)
	}
	sealer, err := ForRecipients(recips)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if _, err := ExportLocal(t.Context(), st, nil, &buf, expOptions(sealer, kek, false)); err != nil {
		t.Fatalf("ExportLocal: %v", err)
	}
	return buf.Bytes()
}

// tgtOpener returns the opener of the identity id.
func tgtOpener(t *testing.T, id *age.X25519Identity) Opener {
	t.Helper()
	o, err := ParseIdentities(strings.NewReader(id.String()))
	if err != nil {
		t.Fatal(err)
	}
	return o
}

// tgtDumpAll returns the rows of every table of db as sorted strings, keyed by
// table name. Tables and rows are compared, not their physical order.
func tgtDumpAll(t *testing.T, db *sql.DB) map[string][]string {
	t.Helper()
	ctx := t.Context()
	rows, err := db.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		names = append(names, n)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	out := make(map[string][]string, len(names))
	for _, n := range names {
		out[n] = tgtDumpTable(t, db, n)
	}
	return out
}

// tgtDumpTable returns the rows of table as sorted strings.
func tgtDumpTable(t *testing.T, db *sql.DB, table string) []string {
	t.Helper()
	rows, err := db.QueryContext(t.Context(), "SELECT * FROM "+table) //nolint:gosec // G202: table names of this test
	if err != nil {
		t.Fatalf("dump %s: %v", table, err)
	}
	defer func() { _ = rows.Close() }()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprint(vals))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	sort.Strings(out)
	return out
}

// tgtRecords returns the records of typ of src in Each order.
func tgtRecords(t *testing.T, src *SQLiteSource, typ string) []any {
	t.Helper()
	var out []any
	if err := src.Each(t.Context(), typ, func(d any) error {
		out = append(out, d)
		return nil
	}); err != nil {
		t.Fatalf("each %s: %v", typ, err)
	}
	return out
}

// tgtDirNames returns the sorted file names in dir.
func tgtDirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func TestTgtRoundTrip(t *testing.T) {
	ctx := t.Context()
	kekA := expKEK(t)
	kekB := expKEK(t)
	id, _ := expIdentity(t)

	stA, _, dekA := tgtSeedA(t, kekA)
	data := tgtExport(t, stA, kekA, id)

	stB, dirB, dekB := tgtSeedB(t, kekB, "kb1")
	liveBefore := tgtDumpAll(t, stB.ReadDB())

	path, sum, err := BuildState(ctx, stB, bytes.NewReader(data), tgtOpener(t, id), kekB)
	if err != nil {
		t.Fatalf("BuildState: %v", err)
	}
	t.Cleanup(func() { _ = removeCopy(path) })

	if filepath.Dir(path) != dirB {
		t.Errorf("copy in %s, want the data directory %s", filepath.Dir(path), dirB)
	}
	if fi, err := os.Stat(path); err != nil {
		t.Fatal(err)
	} else if fi.Mode().Perm() != 0o600 {
		t.Errorf("copy mode = %v, want 0600", fi.Mode().Perm())
	}
	if sum.Header.BackupID != expBackupID {
		t.Errorf("summary backup id = %q", sum.Header.BackupID)
	}
	if got := tgtDirNames(t, dirB); countPrefix(got, ".backup-") != 1 {
		t.Errorf("data dir holds copies %v, want exactly the returned one", got)
	}

	cp, err := sqlite.OpenStateCopy(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cp.Close() })
	res := NewSQLiteSource(cp.ReadDB(), "")
	want := NewSQLiteSource(stA.ReadDB(), "")

	cutoff := sum.Header.Scope.CutoffMs
	if cutoff != expCreatedMs {
		t.Fatalf("cutoff = %d, want %d (no last_issued_at_ms in the source)", cutoff, expCreatedMs)
	}
	for _, typ := range TypeOrder {
		if typ == TypeSecretKey || IsMetricsType(typ) {
			continue
		}
		wantRecs := tgtRecords(t, want, typ)
		if typ == TypeIncident {
			// Open incidents are closed at the cutoff (or their start, if later).
			for i, v := range wantRecs {
				inc := v.(Incident)
				if inc.ResolvedMs == 0 {
					inc.ResolvedMs = max(inc.StartedMs, cutoff)
					inc.Restored = true
					wantRecs[i] = inc
				}
			}
		}
		gotRecs := tgtRecords(t, res, typ)
		if !reflect.DeepEqual(gotRecs, wantRecs) {
			t.Errorf("%s records differ:\n got  %+v\n want %+v", typ, gotRecs, wantRecs)
		}
	}
	if inc := tgtRecords(t, res, TypeIncident); len(inc) != 1 || inc[0].(Incident).ResolvedMs != cutoff || !inc[0].(Incident).Restored {
		t.Errorf("open incident not closed at the cutoff or not marked restored: %+v", inc)
	}

	keys, err := res.SecretKeys(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]struct {
		fp  string
		dek []byte
	}{}
	for _, k := range keys {
		raw, err := kekB.Unwrap(k.KeyID, k.WrappedDEK)
		if err != nil {
			t.Fatalf("unwrap %s with KEK B: %v", k.KeyID, err)
		}
		byID[k.KeyID] = struct {
			fp  string
			dek []byte
		}{k.KEKFingerprint, raw}
	}
	if len(keys) != 2 {
		t.Fatalf("secret keys = %d, want own kb1 and restored k1", len(keys))
	}
	if got := byID["k1"]; got.fp != kekB.Fingerprint || !bytes.Equal(got.dek, dekA) {
		t.Errorf("restored k1: fingerprint %q or DEK does not match the source DEK under KEK B", got.fp)
	}
	if got := byID["kb1"]; got.fp != kekB.Fingerprint || !bytes.Equal(got.dek, dekB) {
		t.Errorf("own kb1 changed")
	}

	var marker string
	if err := cp.ReadDB().QueryRowContext(ctx,
		"SELECT CAST(value AS TEXT) FROM fsm_meta WHERE key = ?", restoreMarkerKey).Scan(&marker); err != nil {
		t.Fatalf("restore marker: %v", err)
	}
	if marker != expBackupID {
		t.Errorf("restored_from = %q, want %q", marker, expBackupID)
	}

	// The identity tables of the restoring cluster are the ones it had.
	resDump := tgtDumpAll(t, cp.ReadDB())
	for _, table := range []string{"cluster_ca", "nodes", "node_incarnations", "revoked_nodes",
		"revoked_certs", "join_tokens"} {
		if !slices.Equal(resDump[table], liveBefore[table]) {
			t.Errorf("identity table %s changed:\n got  %v\n want %v", table, resDump[table], liveBefore[table])
		}
	}

	// BuildState touched only the copy.
	if liveAfter := tgtDumpAll(t, stB.ReadDB()); !reflect.DeepEqual(liveAfter, liveBefore) {
		t.Error("live store changed during BuildState")
	}

	if err := removeCopy(path); err != nil {
		t.Fatal(err)
	}
	expNoCopies(t, dirB)
}

// countPrefix counts the names with prefix.
func countPrefix(names []string, prefix string) int {
	n := 0
	for _, s := range names {
		if strings.HasPrefix(s, prefix) {
			n++
		}
	}
	return n
}

func TestTgtBuildStateFailures(t *testing.T) {
	ctx := t.Context()
	kekA := expKEK(t)
	kekB := expKEK(t)
	id, _ := expIdentity(t)
	stA, _, _ := tgtSeedA(t, kekA)
	data := tgtExport(t, stA, kekA, id)

	tests := []struct {
		name string
		seed string // own key ID of the restoring cluster
		data func() []byte
	}{
		{
			name: "tampered",
			seed: "kb1",
			data: func() []byte {
				d := append([]byte(nil), data...)
				d[len(d)/2] ^= 0xff
				return d
			},
		},
		{
			name: "truncated",
			seed: "kb1",
			data: func() []byte { return data[:len(data)/2] },
		},
		{
			name: "key_id collision",
			seed: "k1", // the restoring cluster already has k1
			data: func() []byte { return data },
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			stB, dirB, _ := tgtSeedB(t, kekB, tc.seed)
			before := tgtDumpAll(t, stB.ReadDB())

			path, _, err := BuildState(ctx, stB, bytes.NewReader(tc.data()), tgtOpener(t, id), kekB)
			if err == nil {
				_ = removeCopy(path)
				t.Fatal("BuildState succeeded, want an error")
			}
			if path != "" {
				t.Errorf("path = %q on error, want empty", path)
			}
			expNoCopies(t, dirB)
			if after := tgtDumpAll(t, stB.ReadDB()); !reflect.DeepEqual(after, before) {
				t.Error("live store changed after a failed BuildState")
			}
		})
	}
}

func TestTgtVerifyDryRun(t *testing.T) {
	ctx := t.Context()
	kek := expKEK(t)
	id, _ := expIdentity(t)
	st, dir, _ := tgtSeedA(t, kek)
	data := tgtExport(t, st, kek, id)
	o := tgtOpener(t, id)

	before := tgtDirNames(t, dir)
	sum, err := Verify(ctx, bytes.NewReader(data), o)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if sum.Header.BackupID != expBackupID {
		t.Errorf("backup id = %q", sum.Header.BackupID)
	}
	// Three plans: the bootstrap plans of a fresh store and the test plan.
	for typ, n := range map[string]int64{TypePlan: 3, TypeTenant: 1, TypeMonitor: 1, TypePushMonitor: 1,
		TypeIncident: 1, TypeAudit: 1} {
		if got := sum.Counts[typ]; got != n {
			t.Errorf("count %s = %d, want %d", typ, got, n)
		}
	}
	if got := tgtDirNames(t, dir); !slices.Equal(got, before) {
		t.Errorf("dry run changed the data directory: %v, was %v", got, before)
	}

	bad := append([]byte(nil), data...)
	bad[len(bad)/2] ^= 0xff
	if _, err := Verify(ctx, bytes.NewReader(bad), o); err == nil {
		t.Error("Verify accepted a tampered backup")
	}
}

func TestTgtPutRejectsMismatch(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	first := sqlitetest.OpenState(t, dir)
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := openCopyWritable(filepath.Join(dir, sqlite.StateFile))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	tgt, err := NewSQLiteTarget(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	if err := tgt.Put(ctx, TypePlan, Tenant{}); err == nil {
		t.Error("Put accepted a Tenant as a plan")
	}
	if err := tgt.Put(ctx, "bogus", Plan{}); err == nil {
		t.Error("Put accepted an unknown type")
	}
	if err := tgt.Put(ctx, TypePlan, Plan{ID: "p", Name: "P"}); err != nil {
		t.Fatalf("Put plan: %v", err)
	}
	if got := tgt.Counts()[TypePlan]; got != 1 {
		t.Errorf("plan count = %d, want 1", got)
	}
}

func TestTgtTablesMatchSchema(t *testing.T) {
	dir := t.TempDir()
	st := sqlitetest.OpenState(t, dir)
	t.Cleanup(func() { _ = st.Close() })
	db := st.ReadDB()

	var exported []string
	for name, h := range StateTables {
		if h == Exported {
			exported = append(exported, name)
		}
	}
	sort.Strings(exported)
	ordered := slices.Clone(restoreDeleteOrder)
	sort.Strings(ordered)
	if !slices.Equal(exported, ordered) {
		t.Errorf("restoreDeleteOrder = %v, want the exported tables %v", ordered, exported)
	}

	var columned []string
	for name := range restoreColumns {
		columned = append(columned, name)
	}
	sort.Strings(columned)
	if !slices.Equal(columned, exported) {
		t.Errorf("restoreColumns has %v, want %v", columned, exported)
	}

	for table, cols := range restoreColumns {
		rows, err := db.QueryContext(t.Context(), `SELECT name FROM pragma_table_info(?)`, table)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for rows.Next() {
			var n string
			if err := rows.Scan(&n); err != nil {
				t.Fatal(err)
			}
			names = append(names, n)
		}
		if err := rows.Close(); err != nil {
			t.Fatal(err)
		}
		want := slices.Clone(cols)
		sort.Strings(want)
		sort.Strings(names)
		if !slices.Equal(names, want) {
			t.Errorf("%s: columns %v, schema has %v", table, want, names)
		}
	}
	for typ, table := range typeTables {
		if _, ok := restoreColumns[table]; !ok {
			t.Errorf("type %s maps to %s without columns", typ, table)
		}
	}
}
