// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package backup

import (
	"bytes"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joinsider/pulsequorum/internal/store/sqlite"
	"github.com/joinsider/pulsequorum/internal/store/sqlite/sqlitetest"
)

// sterTx opens a writable copy of a fresh state.db and begins a transaction on
// it, the way BuildState does. The transaction is rolled back at the end of the
// test unless the test commits it first.
func sterTx(t *testing.T) (*sql.DB, *sql.Tx) {
	t.Helper()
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
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	return db, tx
}

// sterSeedMonitor writes a plan, a tenant and a monitor so that child rows
// (incidents, tags, status history) satisfy their foreign keys.
func sterSeedMonitor(t *testing.T, tgt *SQLiteTarget) {
	t.Helper()
	ctx := t.Context()
	if err := tgt.Put(ctx, TypePlan, Plan{ID: "p1", Name: "P1", LimitsJSON: "{}"}); err != nil {
		t.Fatalf("seed plan: %v", err)
	}
	if err := tgt.Put(ctx, TypeTenant, Tenant{ID: "t-a", Name: "Alpha", Plan: "p1", LimitsJSON: "{}",
		Source: "bootstrap"}); err != nil {
		t.Fatalf("seed tenant: %v", err)
	}
	if err := tgt.Put(ctx, TypeMonitor, Monitor{TenantID: "t-a", ID: "m-1", Name: "M", Type: "http",
		ConfigJSON: "{}", IntervalS: 30, TimeoutS: 5, RecoveryThreshold: 1, AssignmentJSON: "{}",
		ConsensusPolicy: "majority", SecretsJSON: "{}"}); err != nil {
		t.Fatalf("seed monitor: %v", err)
	}
}

func TestSQLiteTargetNewRequiresTransaction(t *testing.T) {
	t.Parallel()
	if _, err := NewSQLiteTarget(t.Context(), nil); err == nil {
		t.Fatal("NewSQLiteTarget accepted a nil transaction")
	}
}

func TestSQLiteTargetNewFailsWithoutSchema(t *testing.T) {
	t.Parallel()
	// A database without the state tables: the clearing must fail and name the table.
	db, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "empty.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	_, err = NewSQLiteTarget(t.Context(), tx)
	if err == nil || !strings.Contains(err.Error(), "backup: clear ") {
		t.Fatalf("err = %v, want a clear-table error", err)
	}
}

func TestSQLiteTargetPutTypeMismatch(t *testing.T) {
	t.Parallel()
	_, tx := sterTx(t)
	tgt, err := NewSQLiteTarget(t.Context(), tx)
	if err != nil {
		t.Fatal(err)
	}
	// Every record type gets a value of a type that is not its own. The target
	// must refuse it without writing or counting anything.
	for _, typ := range TypeOrder {
		if typ == TypeSecretKey || IsMetricsType(typ) {
			continue
		}
		err := tgt.Put(t.Context(), typ, struct{ X int }{1})
		if err == nil || !strings.Contains(err.Error(), "record is") {
			t.Errorf("Put(%s, foreign value) err = %v, want a type error", typ, err)
		}
	}
	if n := len(tgt.Counts()); n != 0 {
		t.Errorf("counts after rejected records = %v, want none", tgt.Counts())
	}
}

func TestSQLiteTargetPutRejectsMetricsTypes(t *testing.T) {
	t.Parallel()
	_, tx := sterTx(t)
	tgt, err := NewSQLiteTarget(t.Context(), tx)
	if err != nil {
		t.Fatal(err)
	}
	for _, typ := range []string{TypeSeries, TypeUptimeRollup, TypeLatencyMinute} {
		if err := tgt.Put(t.Context(), typ, Series{}); !errors.Is(err, ErrUnknownType) {
			t.Errorf("Put(%s) err = %v, want ErrUnknownType", typ, err)
		}
	}
}

func TestSQLiteTargetPutDuplicateKeyCountsNothing(t *testing.T) {
	t.Parallel()
	_, tx := sterTx(t)
	tgt, err := NewSQLiteTarget(t.Context(), tx)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	plan := Plan{ID: "p1", Name: "P1", LimitsJSON: "{}"}
	if err := tgt.Put(ctx, TypePlan, plan); err != nil {
		t.Fatal(err)
	}
	if err := tgt.Put(ctx, TypePlan, plan); err == nil {
		t.Fatal("second Put of the same plan succeeded")
	}
	if got := tgt.Counts()[TypePlan]; got != 1 {
		t.Errorf("plan count = %d after a failed Put, want 1", got)
	}
}

func TestSQLiteTargetPutMonitorTagConflict(t *testing.T) {
	t.Parallel()
	_, tx := sterTx(t)
	tgt, err := NewSQLiteTarget(t.Context(), tx)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	sterSeedMonitor(t, tgt)
	// The same tag twice violates the primary key of monitor_tags, so the
	// monitor itself is not counted either.
	m := Monitor{TenantID: "t-a", ID: "m-2", Name: "M2", Type: "http", ConfigJSON: "{}",
		IntervalS: 30, TimeoutS: 5, RecoveryThreshold: 1, AssignmentJSON: "{}",
		ConsensusPolicy: "majority", SecretsJSON: "{}", Tags: []string{"x", "x"}}
	if err := tgt.Put(ctx, TypeMonitor, m); err == nil {
		t.Fatal("Put accepted duplicate monitor tags")
	}
	if got := tgt.Counts()[TypeMonitor]; got != 1 {
		t.Errorf("monitor count = %d, want 1 (the seeded monitor only)", got)
	}
}

func TestSQLiteTargetInsertGuards(t *testing.T) {
	t.Parallel()
	_, tx := sterTx(t)
	tgt, err := NewSQLiteTarget(t.Context(), tx)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if err := tgt.insert(ctx, "no_such_table", 1); err == nil || !strings.Contains(err.Error(), "no columns") {
		t.Errorf("insert into unknown table err = %v, want a no-columns error", err)
	}
	if err := tgt.insert(ctx, "plans", "only-one-value"); err == nil || !strings.Contains(err.Error(), "1 values") {
		t.Errorf("insert with too few values err = %v, want a count error", err)
	}
	// The statement is cached per table: the second insert reuses it.
	for _, id := range []string{"a", "b"} {
		if err := tgt.insert(ctx, "plans", id, "n", "{}", int64(1), int64(2)); err != nil {
			t.Fatalf("insert %s: %v", id, err)
		}
	}
	if len(tgt.stmts) != 1 {
		t.Errorf("prepared statements = %d, want 1 for plans", len(tgt.stmts))
	}
}

func TestSQLiteTargetInsertAfterRollbackFails(t *testing.T) {
	t.Parallel()
	_, tx := sterTx(t)
	tgt, err := NewSQLiteTarget(t.Context(), tx)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := tgt.Put(t.Context(), TypePlan, Plan{ID: "p", Name: "P"}); err == nil {
		t.Fatal("Put on a rolled back transaction succeeded")
	}
}

func TestSQLiteTargetFinishSetsMarkers(t *testing.T) {
	t.Parallel()
	db, tx := sterTx(t)
	tgt, err := NewSQLiteTarget(t.Context(), tx)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	sterSeedMonitor(t, tgt)
	const cutoff = int64(1_000)
	if err := tgt.Put(ctx, TypeMonitor, Monitor{TenantID: "t-a", ID: "m-2", Name: "M2", Type: "http",
		ConfigJSON: "{}", IntervalS: 30, TimeoutS: 5, RecoveryThreshold: 1, AssignmentJSON: "{}",
		ConsensusPolicy: "majority", SecretsJSON: "{}"}); err != nil {
		t.Fatal(err)
	}
	// Open at the cutoff but started after it: the close time may not precede the start.
	if err := tgt.Put(ctx, TypeIncident, Incident{TenantID: "t-a", ID: "open-late", MonitorID: "m-1",
		StartedMs: 2_000, Cause: "timeout", ErrorClass: "connect", AffectedNodesJSON: "[]"}); err != nil {
		t.Fatal(err)
	}
	// Open and started before the cutoff: closed at the cutoff.
	if err := tgt.Put(ctx, TypeIncident, Incident{TenantID: "t-a", ID: "open-early", MonitorID: "m-2",
		StartedMs: 500, Cause: "timeout", ErrorClass: "connect", AffectedNodesJSON: "[]"}); err != nil {
		t.Fatal(err)
	}
	// Closed in the backup before the cutoff: keeps its end and its flag.
	if err := tgt.Put(ctx, TypeIncident, Incident{TenantID: "t-a", ID: "closed", MonitorID: "m-1",
		StartedMs: 100, ResolvedMs: 300, Cause: "timeout", ErrorClass: "connect", AffectedNodesJSON: "[]"}); err != nil {
		t.Fatal(err)
	}
	// Closed in the backup and already flagged as restored: stays flagged.
	if err := tgt.Put(ctx, TypeIncident, Incident{TenantID: "t-a", ID: "closed-restored", MonitorID: "m-2",
		StartedMs: 100, ResolvedMs: 400, Cause: "timeout", ErrorClass: "connect", AffectedNodesJSON: "[]",
		Restored: true}); err != nil {
		t.Fatal(err)
	}
	h := Header{BackupID: "b-42", Scope: Scope{Metrics: true, CutoffMs: cutoff}}
	if err := tgt.Finish(ctx, h); err != nil {
		t.Fatalf("Finish: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	resolved := func(id string) int64 {
		t.Helper()
		var v int64
		if err := db.QueryRowContext(ctx, `SELECT resolved_ms FROM incidents WHERE id = ?`, id).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	if got := resolved("open-late"); got != 2_000 {
		t.Errorf("incident started after the cutoff resolved at %d, want its start 2000", got)
	}
	if got := resolved("open-early"); got != cutoff {
		t.Errorf("incident open at the cutoff resolved at %d, want the cutoff %d", got, cutoff)
	}
	restoredFlag := func(id string) int64 {
		t.Helper()
		var v int64
		if err := db.QueryRowContext(ctx, `SELECT restored FROM incidents WHERE id = ?`, id).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	for id, want := range map[string]int64{"open-late": 1, "open-early": 1, "closed": 0, "closed-restored": 1} {
		if got := restoredFlag(id); got != want {
			t.Errorf("incident %s restored = %d, want %d", id, got, want)
		}
	}
	if got := resolved("closed"); got != 300 {
		t.Errorf("closed incident resolved at %d, want its own end 300", got)
	}
	var restored, withMetrics string
	if err := db.QueryRowContext(ctx, `SELECT CAST(value AS TEXT) FROM fsm_meta WHERE key = ?`,
		restoreMarkerKey).Scan(&restored); err != nil {
		t.Fatal(err)
	}
	if restored != "b-42" {
		t.Errorf("restore marker = %q, want b-42", restored)
	}
	if err := db.QueryRowContext(ctx, `SELECT CAST(value AS TEXT) FROM fsm_meta WHERE key = ?`,
		MetaRestoredMetrics).Scan(&withMetrics); err != nil {
		t.Fatal(err)
	}
	if withMetrics != "1" {
		t.Errorf("restored_metrics = %q, want 1 for a backup with metrics", withMetrics)
	}
}

func TestSQLiteTargetFinishWithoutMetricsMarker(t *testing.T) {
	t.Parallel()
	db, tx := sterTx(t)
	tgt, err := NewSQLiteTarget(t.Context(), tx)
	if err != nil {
		t.Fatal(err)
	}
	if err := tgt.Finish(t.Context(), Header{BackupID: "b-1"}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var v string
	if err := db.QueryRowContext(t.Context(), `SELECT CAST(value AS TEXT) FROM fsm_meta WHERE key = ?`,
		MetaRestoredMetrics).Scan(&v); err != nil {
		t.Fatal(err)
	}
	if v != "0" {
		t.Errorf("restored_metrics = %q, want 0 for a backup without metrics", v)
	}
}

func TestSQLiteTargetFinishFailures(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		trigger string // a statement that makes one of Finish's writes fail
		wantErr string
	}{
		{
			name: "close incidents",
			trigger: `CREATE TRIGGER fail_close BEFORE UPDATE ON incidents
				BEGIN SELECT RAISE(ABORT, 'boom'); END`,
			wantErr: "close open incidents",
		},
		{
			name: "restore marker",
			trigger: `CREATE TRIGGER fail_marker BEFORE INSERT ON fsm_meta
				WHEN NEW.key = 'restored_from' BEGIN SELECT RAISE(ABORT, 'boom'); END`,
			wantErr: "set restore marker",
		},
		{
			name: "metrics marker",
			trigger: `CREATE TRIGGER fail_metrics BEFORE INSERT ON fsm_meta
				WHEN NEW.key = 'restored_metrics' BEGIN SELECT RAISE(ABORT, 'boom'); END`,
			wantErr: "set metrics marker",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, tx := sterTx(t)
			tgt, err := NewSQLiteTarget(t.Context(), tx)
			if err != nil {
				t.Fatal(err)
			}
			sterSeedMonitor(t, tgt)
			if err := tgt.Put(t.Context(), TypeIncident, Incident{TenantID: "t-a", ID: "i-1", MonitorID: "m-1",
				StartedMs: 1, Cause: "timeout", ErrorClass: "connect", AffectedNodesJSON: "[]"}); err != nil {
				t.Fatal(err)
			}
			// Armed after the seed, so that only Finish hits the failure.
			if _, err := tx.ExecContext(t.Context(), tt.trigger); err != nil {
				t.Fatal(err)
			}
			err = tgt.Finish(t.Context(), Header{BackupID: "b", Scope: Scope{Metrics: true}})
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Finish err = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

func TestSQLiteTargetPutFailsOnInsertTrigger(t *testing.T) {
	t.Parallel()
	_, tx := sterTx(t)
	if _, err := tx.ExecContext(t.Context(), `CREATE TRIGGER no_tags BEFORE INSERT ON monitor_tags
		BEGIN SELECT RAISE(ABORT, 'no tags'); END`); err != nil {
		t.Fatal(err)
	}
	tgt, err := NewSQLiteTarget(t.Context(), tx)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	sterSeedMonitor(t, tgt)
	m := Monitor{TenantID: "t-a", ID: "m-3", Name: "M3", Type: "http", ConfigJSON: "{}",
		IntervalS: 30, TimeoutS: 5, RecoveryThreshold: 1, AssignmentJSON: "{}",
		ConsensusPolicy: "majority", SecretsJSON: "{}", Tags: []string{"x"}}
	if err := tgt.Put(ctx, TypeMonitor, m); err == nil || !strings.Contains(err.Error(), "insert monitor_tags") {
		t.Fatalf("Put err = %v, want an insert monitor_tags error", err)
	}
	if got := tgt.Counts()[TypeMonitor]; got != 1 {
		t.Errorf("monitor count = %d, want 1", got)
	}
}

func TestVerifyRowCounts(t *testing.T) {
	t.Parallel()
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
	ctx := t.Context()

	// A fresh state has no plan rows beyond the bootstrap ones: wanting a
	// different number must fail with ErrCountMismatch.
	var have int64
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM plans").Scan(&have); err != nil {
		t.Fatal(err)
	}
	if err := verifyRowCounts(ctx, db, map[string]int64{TypePlan: have}); err != nil {
		t.Fatalf("matching counts: %v", err)
	}
	err = verifyRowCounts(ctx, db, map[string]int64{TypePlan: have + 7})
	if !errors.Is(err, ErrCountMismatch) {
		t.Fatalf("mismatch err = %v, want ErrCountMismatch", err)
	}
}

func TestVerifyRowCountsMissingTable(t *testing.T) {
	t.Parallel()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "bare.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := verifyRowCounts(t.Context(), db, nil); err == nil || !strings.Contains(err.Error(), "count") {
		t.Fatalf("err = %v, want a count error for a missing table", err)
	}
}

func TestOpenCopyWritableRejectsURLMetacharacters(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/tmp/a?b.db", "/tmp/a#b.db"} {
		if db, err := openCopyWritable(path); err == nil {
			_ = db.Close()
			t.Errorf("openCopyWritable(%q) accepted the path", path)
		}
	}
}

func TestBuildStateRequiresStoreAndKey(t *testing.T) {
	t.Parallel()
	kek := expKEK(t)
	id, _ := expIdentity(t)
	o := tgtOpener(t, id)
	if _, _, err := BuildState(t.Context(), nil, bytes.NewReader(nil), o, kek); err == nil {
		t.Error("BuildState accepted a nil store")
	}
	st, _, _ := tgtSeedA(t, kek)
	if _, _, err := BuildState(t.Context(), st, bytes.NewReader(nil), o, nil); err == nil {
		t.Error("BuildState accepted a nil master key")
	}
}

// sterFailingReader returns the first n bytes of data and then fails.
type sterFailingReader struct {
	data []byte
}

func (r *sterFailingReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, errors.New("network reset")
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

func TestBuildStateSourceFailureRemovesCopy(t *testing.T) {
	t.Parallel()
	kekA := expKEK(t)
	kekB := expKEK(t)
	id, _ := expIdentity(t)
	stA, _, _ := tgtSeedA(t, kekA)
	data := tgtExport(t, stA, kekA, id)

	stB, dirB, _ := tgtSeedB(t, kekB, "kb1")
	src := &sterFailingReader{data: data[:len(data)/3]}
	path, sum, err := BuildState(t.Context(), stB, src, tgtOpener(t, id), kekB)
	if err == nil {
		_ = removeCopy(path)
		t.Fatal("BuildState succeeded on a failing source")
	}
	if path != "" || sum.Header.BackupID != "" {
		t.Errorf("results on error = (%q, %+v), want empty", path, sum)
	}
	expNoCopies(t, dirB)
}
