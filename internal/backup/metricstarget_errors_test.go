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
)

// mtCraft writes a backup with the metrics scope whose records are produced by
// write. It is sealed for id and returned with the matching opener. It is used
// where the exporter cannot produce the damaged input a test needs.
func mtCraft(t *testing.T, write func(w *Writer) error) ([]byte, Opener) {
	t.Helper()
	id, sealer := expIdentity(t)
	var buf bytes.Buffer
	sealed, err := sealer.Seal(&buf)
	if err != nil {
		t.Fatal(err)
	}
	w, err := NewWriter(sealed, Header{
		BackupID:  expBackupID,
		CreatedMs: expCreatedMs,
		Scope:     Scope{Metrics: true, CutoffMs: expCreatedMs},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := write(w); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := sealed.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes(), tgtOpener(t, id)
}

func ptr(s string) *string { return &s }

// mtTxOn begins a transaction on a plain handle to dir's metrics.db and rolls
// it back at the end of the test.
func mtTxOn(t *testing.T, dir string) (*sql.DB, *sql.Tx) {
	t.Helper()
	db := mtOpen(t, dir)
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	return db, tx
}

func TestNewSQLiteMetricsTargetRequiresTransaction(t *testing.T) {
	t.Parallel()
	if _, err := NewSQLiteMetricsTarget(t.Context(), nil); err == nil {
		t.Fatal("NewSQLiteMetricsTarget accepted a nil transaction")
	}
	dirB := mtMetricsB(t, false)
	_, tx := mtTxOn(t, dirB)
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if _, err := NewSQLiteMetricsTarget(t.Context(), tx); err == nil {
		t.Fatal("NewSQLiteMetricsTarget prepared statements on a finished transaction")
	}
}

func TestSQLiteMetricsTargetExpect(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		marker  *string // nil: no marker row
		wantErr error
	}{
		{name: "no marker", marker: nil, wantErr: nil},
		{name: "another backup's marker", marker: ptr("0190-other"), wantErr: nil},
		{name: "same backup's marker", marker: ptr(expBackupID), wantErr: ErrMetricsImported},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dirB := mtMetricsB(t, false)
			if tt.marker != nil {
				db := mtOpen(t, dirB)
				expExec(t, db, `INSERT INTO meta (key, value) VALUES (?, ?)`, MetaRestoredMetricsFrom, *tt.marker)
			}
			_, tx := mtTxOn(t, dirB)
			tgt, err := NewSQLiteMetricsTarget(t.Context(), tx)
			if err != nil {
				t.Fatal(err)
			}
			if err := tgt.Expect(expBackupID); !errors.Is(err, tt.wantErr) {
				t.Errorf("Expect: err = %v, want %v", err, tt.wantErr)
			}
		})
	}
	dirB := mtMetricsB(t, false)
	_, tx := mtTxOn(t, dirB)
	tgt, err := NewSQLiteMetricsTarget(t.Context(), tx)
	if err != nil {
		t.Fatal(err)
	}
	if err := tgt.Expect(""); err == nil {
		t.Error("Expect accepted an empty backup ID")
	}
}

func TestSQLiteMetricsTargetExpectReadError(t *testing.T) {
	t.Parallel()
	dirB := mtMetricsB(t, false)
	_, tx := mtTxOn(t, dirB)
	tgt, err := NewSQLiteMetricsTarget(t.Context(), tx)
	if err != nil {
		t.Fatal(err)
	}
	// Without the meta table the marker cannot be read: the import must stop.
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := tgt.Expect(expBackupID); err == nil || !strings.Contains(err.Error(), "read metrics import marker") {
		t.Fatalf("Expect on a finished transaction: err = %v, want a read error", err)
	}
}

func TestSQLiteMetricsTargetPutTypeMismatch(t *testing.T) {
	t.Parallel()
	dirB := mtMetricsB(t, false)
	_, tx := mtTxOn(t, dirB)
	tgt, err := NewSQLiteMetricsTarget(t.Context(), tx)
	if err != nil {
		t.Fatal(err)
	}
	for _, typ := range []string{TypeSeries, TypeUptimeRollup, TypeLatencyMinute} {
		if err := tgt.Put(t.Context(), typ, Plan{}); err == nil || !strings.Contains(err.Error(), "record is") {
			t.Errorf("Put(%s, Plan) err = %v, want a type error", typ, err)
		}
	}
}

func TestSQLiteMetricsTargetPutRollupAndMinuteFailures(t *testing.T) {
	t.Parallel()
	dirB := mtMetricsB(t, false)
	_, tx := mtTxOn(t, dirB)
	tgt, err := NewSQLiteMetricsTarget(t.Context(), tx)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if err := tgt.Put(ctx, TypeSeries, Series{ID: 1, TenantID: "t-a", MonitorID: "m-1", NodeID: "n1"}); err != nil {
		t.Fatal(err)
	}
	// A rollup or minute of a series that the backup did not define.
	if err := tgt.Put(ctx, TypeUptimeRollup, UptimeRollup{SeriesID: 2, BucketMs: 60000, StartMs: 1}); err == nil ||
		!strings.Contains(err.Error(), "unknown series 2") {
		t.Errorf("rollup of unknown series: err = %v", err)
	}
	if err := tgt.Put(ctx, TypeLatencyMinute, LatencyMinute{SeriesID: 2, MinuteMs: 1}); err == nil ||
		!strings.Contains(err.Error(), "unknown series 2") {
		t.Errorf("minute of unknown series: err = %v", err)
	}
	// Valid rows of a known series are accepted after the failed ones.
	if err := tgt.Put(ctx, TypeUptimeRollup, UptimeRollup{SeriesID: 1, BucketMs: 60000, StartMs: 1}); err != nil {
		t.Fatalf("valid rollup: %v", err)
	}
	if err := tgt.Put(ctx, TypeLatencyMinute, LatencyMinute{SeriesID: 1, MinuteMs: 1}); err != nil {
		t.Fatalf("valid minute: %v", err)
	}
}

func TestSQLiteMetricsTargetFailsAfterRollback(t *testing.T) {
	t.Parallel()
	dirB := mtMetricsB(t, false)
	_, tx := mtTxOn(t, dirB)
	tgt, err := NewSQLiteMetricsTarget(t.Context(), tx)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if err := tgt.Put(ctx, TypeSeries, Series{ID: 1, TenantID: "t-a", MonitorID: "m-1", NodeID: "n1"}); err == nil {
		t.Error("series insert on a finished transaction succeeded")
	}
	if err := tgt.Finish(ctx, Header{BackupID: expBackupID}); err == nil {
		t.Error("Finish on a finished transaction succeeded")
	}
}

func TestSQLiteMetricsTargetRollupAndMinuteInsertFailure(t *testing.T) {
	t.Parallel()
	dirB := mtMetricsB(t, false)
	_, tx := mtTxOn(t, dirB)
	tgt, err := NewSQLiteMetricsTarget(t.Context(), tx)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if err := tgt.Put(ctx, TypeSeries, Series{ID: 1, TenantID: "t-a", MonitorID: "m-1", NodeID: "n1"}); err != nil {
		t.Fatal(err)
	}
	// Refuse every rollup and minute row at the database level: the target
	// must report the insert failure with the record type.
	if _, err := tx.ExecContext(ctx, `CREATE TRIGGER no_rollup BEFORE INSERT ON rollups
		BEGIN SELECT RAISE(ABORT, 'no rollups'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `CREATE TRIGGER no_minute BEFORE INSERT ON minutes
		BEGIN SELECT RAISE(ABORT, 'no minutes'); END`); err != nil {
		t.Fatal(err)
	}
	if err := tgt.Put(ctx, TypeUptimeRollup, UptimeRollup{SeriesID: 1, BucketMs: 60000, StartMs: 1}); err == nil ||
		!strings.Contains(err.Error(), "insert "+TypeUptimeRollup) {
		t.Errorf("rollup insert failure: err = %v", err)
	}
	if err := tgt.Put(ctx, TypeLatencyMinute, LatencyMinute{SeriesID: 1, MinuteMs: 1}); err == nil ||
		!strings.Contains(err.Error(), "insert "+TypeLatencyMinute) {
		t.Errorf("minute insert failure: err = %v", err)
	}
}

func TestSQLiteMetricsTargetSeriesConflictKeepsFirstMapping(t *testing.T) {
	t.Parallel()
	// Two different keys under one backup series ID: the import must refuse.
	data, opener := mtCraft(t, func(w *Writer) error {
		if err := w.Write(TypeSeries, Series{ID: 1, TenantID: "t-a", MonitorID: "m-1", NodeID: "n1"}); err != nil {
			return err
		}
		return w.Write(TypeSeries, Series{ID: 1, TenantID: "t-a", MonitorID: "m-2", NodeID: "n1"})
	})
	dirB := mtMetricsB(t, false)
	_, err := RestoreMetrics(t.Context(), dirB, expBackupID, bytes.NewReader(data), opener)
	if err == nil || !strings.Contains(err.Error(), "appears twice") {
		t.Fatalf("err = %v, want a conflicting series error", err)
	}
	dst := mtOpen(t, dirB)
	if got := mtCount(t, dst, "series"); got != 1 {
		t.Errorf("series rows = %d after a rejected import, want 1 (the local one)", got)
	}
	if got := mtMarker(t, dst); got != "" {
		t.Errorf("marker = %q after a rejected import, want none", got)
	}
}

func TestRestoreMetricsRejectsRollupOfUnknownSeries(t *testing.T) {
	t.Parallel()
	data, opener := mtCraft(t, func(w *Writer) error {
		return w.Write(TypeUptimeRollup, UptimeRollup{SeriesID: 9, BucketMs: 60000, StartMs: expInWindowMs})
	})
	dirB := mtMetricsB(t, false)
	dst := mtOpen(t, dirB)
	_, err := RestoreMetrics(t.Context(), dirB, expBackupID, bytes.NewReader(data), opener)
	if err == nil || !strings.Contains(err.Error(), "unknown series 9") {
		t.Fatalf("err = %v, want an unknown series error", err)
	}
	if n := mtCount(t, dst, "rollups"); n != 0 {
		t.Errorf("rollups = %d after a rejected import, want 0", n)
	}
}

func TestRestoreMetricsRejectsNilSource(t *testing.T) {
	t.Parallel()
	_, opener := mtCraft(t, func(*Writer) error { return nil })
	dirB := mtMetricsB(t, false)
	if _, err := RestoreMetrics(t.Context(), dirB, expBackupID, nil, opener); err == nil {
		t.Fatal("RestoreMetrics accepted a nil source")
	}
}

func TestRestoreMetricsNeedsMetricsDB(t *testing.T) {
	t.Parallel()
	backup, opener, _ := mtBackup(t, true, func(db *sql.DB) { mtSeedSource(t, db) })
	// A data directory without metrics.db: the node has not created it.
	if _, err := RestoreMetrics(t.Context(), t.TempDir(), expBackupID, bytes.NewReader(backup), opener); err == nil ||
		!strings.Contains(err.Error(), "no metrics") {
		t.Fatalf("err = %v, want a missing metrics.db error", err)
	}
}

func TestRestoreMetricsRejectsURLMetacharacterDir(t *testing.T) {
	t.Parallel()
	backup, opener, _ := mtBackup(t, true, func(db *sql.DB) { mtSeedSource(t, db) })
	dir := filepath.Join(t.TempDir(), "x?y")
	if _, err := RestoreMetrics(t.Context(), dir, expBackupID, bytes.NewReader(backup), opener); err == nil ||
		!strings.Contains(err.Error(), "must not contain") {
		t.Fatalf("err = %v, want a path error", err)
	}
}

func TestRestoreMetricsFailsWithoutMetaTable(t *testing.T) {
	t.Parallel()
	backup, opener, _ := mtBackup(t, true, func(db *sql.DB) { mtSeedSource(t, db) })
	dirB := mtMetricsB(t, false)
	dst := mtOpen(t, dirB)
	expExec(t, dst, `DROP TABLE meta`)
	if _, err := RestoreMetrics(t.Context(), dirB, expBackupID, bytes.NewReader(backup), opener); err == nil ||
		!strings.Contains(err.Error(), "import marker") {
		t.Fatalf("err = %v, want a marker read error", err)
	}
	if n := mtCount(t, dst, "series"); n != 1 {
		t.Errorf("series = %d, want only the local row", n)
	}
}

func TestRestoreMetricsReplacesOtherImportMarker(t *testing.T) {
	t.Parallel()
	backup, opener, _ := mtBackup(t, true, func(db *sql.DB) { mtSeedSource(t, db) })
	dirB := mtMetricsB(t, false)
	dst := mtOpen(t, dirB)
	expExec(t, dst, `INSERT INTO meta (key, value) VALUES (?, ?)`, MetaRestoredMetricsFrom, "0190-earlier")
	if _, err := RestoreMetrics(t.Context(), dirB, expBackupID, bytes.NewReader(backup), opener); err != nil {
		t.Fatalf("RestoreMetrics over another marker: %v", err)
	}
	if got := mtMarker(t, dst); got != expBackupID {
		t.Errorf("marker = %q, want %q", got, expBackupID)
	}
}

func TestOpenMetricsWritableMissingFile(t *testing.T) {
	t.Parallel()
	if _, err := openMetricsWritable(t.Context(), t.TempDir()); err == nil {
		t.Fatal("openMetricsWritable opened a missing metrics.db")
	}
	if _, err := openMetricsWritable(t.Context(), filepath.Join(t.TempDir(), "a#b")); err == nil {
		t.Fatal("openMetricsWritable accepted a path with '#'")
	}
}
