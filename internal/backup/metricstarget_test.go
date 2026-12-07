// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package backup

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/joinsider/pulsequorum/internal/store/sqlite"
)

const (
	mtRollupQ = `SELECT s.tenant_id, s.monitor_id, s.node_id, r.bucket_ms, r.start_ms, r.up_ms, r.down_ms,
		r.maint_ms, r.unknown_ms, r.latency_count, r.latency_avg_us, r.latency_p95_us
		FROM rollups r JOIN series s ON s.id = r.series_id
		WHERE r.start_ms <= ? ORDER BY s.tenant_id, s.monitor_id, s.node_id, r.bucket_ms, r.start_ms`
	mtMinuteQ = `SELECT s.tenant_id, s.monitor_id, s.node_id, m.minute_ms, m.min_ms, m.max_ms, m.avg_us,
		m.p95_us, m.ok_count, m.err_count
		FROM minutes m JOIN series s ON s.id = m.series_id
		WHERE m.minute_ms <= ? ORDER BY s.tenant_id, s.monitor_id, s.node_id, m.minute_ms`
	mtSeriesQ = `SELECT tenant_id, monitor_id, node_id FROM series ORDER BY tenant_id, monitor_id, node_id`
)

// mtSeedSource fills the metrics of a source: two series, rollups and minutes
// inside the backup window, and one minute after the cutoff that must not be
// exported.
func mtSeedSource(t *testing.T, mdb *sql.DB) {
	t.Helper()
	expExec(t, mdb, `INSERT INTO series (id, tenant_id, monitor_id, node_id) VALUES
		(1, 't-a', 'm-1', 'n1'), (2, 't-a', 'm-2', 'n1')`)
	const rollupQ = `INSERT INTO rollups (series_id, bucket_ms, start_ms, up_ms, down_ms, maint_ms, unknown_ms,
		latency_count, latency_avg_us, latency_p95_us) VALUES (?, 60000, ?, 50000, 10000, 0, 0, 4, 1234, 2345)`
	expExec(t, mdb, rollupQ, 1, expInWindowMs)
	expExec(t, mdb, rollupQ, 2, expInWindowMs)
	expExec(t, mdb, rollupQ, 1, expAfterMs)
	const minuteQ = `INSERT INTO minutes (series_id, minute_ms, min_ms, max_ms, avg_us, p95_us, ok_count, err_count)
		VALUES (?, ?, 1, 2, 3, 4, ?, ?)`
	expExec(t, mdb, minuteQ, 1, expInWindowMs, 5, 0)
	expExec(t, mdb, minuteQ, 2, expInWindowMs, 11, 1)
	expExec(t, mdb, minuteQ, 1, expAfterMs, 5, 0)
}

// mtBackup exports a source with the metrics that seed writes into its
// metrics.db (only when metrics is true). It returns the encrypted backup, the
// opener of its identity and the source data directory.
func mtBackup(t *testing.T, metrics bool, seed func(*sql.DB)) ([]byte, Opener, string) {
	t.Helper()
	kek := expKEK(t)
	st, dir, _ := expNewState(t, kek)
	var mdb *sql.DB
	if metrics {
		mdb = expNewMetricsDB(t, dir)
		seed(mdb)
	}
	id, sealer := expIdentity(t)
	var buf bytes.Buffer
	if _, err := ExportLocal(t.Context(), st, mdb, &buf, expOptions(sealer, kek, metrics)); err != nil {
		t.Fatalf("ExportLocal: %v", err)
	}
	opener, err := ParseIdentities(strings.NewReader(id.String()))
	if err != nil {
		t.Fatal(err)
	}
	return buf.Bytes(), opener, dir
}

// mtMetricsB creates a fresh metrics.db for a restoring node and gives it a
// series of its own, so local series IDs differ from the backup's. The store
// stays open until the test ends if keepOpen is true, otherwise it is closed.
func mtMetricsB(t *testing.T, keepOpen bool) string {
	t.Helper()
	dir := t.TempDir()
	m, err := sqlite.OpenMetrics(t.Context(), dir, sqlite.MetricsOptions{})
	if err != nil {
		t.Fatalf("open metrics: %v", err)
	}
	if keepOpen {
		t.Cleanup(func() { _ = m.Close() })
	} else if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	db := expOpenDB(t, filepath.Join(dir, sqlite.MetricsFile))
	t.Cleanup(func() { _ = db.Close() })
	expExec(t, db, `INSERT INTO series (id, tenant_id, monitor_id, node_id) VALUES (1, 't-b', 'm-9', 'n9')`)
	return dir
}

// mtDump returns the rows of q as strings, in the order q returns them.
func mtDump(t *testing.T, db *sql.DB, q string, args ...any) []string {
	t.Helper()
	rows, err := db.QueryContext(t.Context(), q, args...)
	if err != nil {
		t.Fatalf("query: %v", err)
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
		out = append(out, fmt.Sprintf("%v", vals))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// mtCount returns the number of rows of table in db.
func mtCount(t *testing.T, db *sql.DB, table string) int {
	t.Helper()
	var n int
	if err := db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM "+table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// mtMarker returns the metrics import marker of db, or "" if it is missing.
func mtMarker(t *testing.T, db *sql.DB) string {
	t.Helper()
	var v string
	err := db.QueryRowContext(t.Context(), "SELECT value FROM meta WHERE key = ?", MetaRestoredMetricsFrom).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// mtOpen opens the metrics.db of dir for reading in the test.
func mtOpen(t *testing.T, dir string) *sql.DB {
	t.Helper()
	return expOpenDB(t, filepath.Join(dir, sqlite.MetricsFile))
}

func TestRestoreMetricsImportsRemapped(t *testing.T) {
	for _, keepOpen := range []bool{false, true} {
		t.Run(fmt.Sprintf("store open=%v", keepOpen), func(t *testing.T) {
			backup, opener, srcDir := mtBackup(t, true, func(db *sql.DB) { mtSeedSource(t, db) })
			dirB := mtMetricsB(t, keepOpen)

			sum, err := RestoreMetrics(t.Context(), dirB, expBackupID, bytes.NewReader(backup), opener)
			if err != nil {
				t.Fatalf("RestoreMetrics: %v", err)
			}
			if !sum.Header.Scope.Metrics || sum.Counts[TypeLatencyMinute] != 2 {
				t.Errorf("summary = %+v, want metrics and two minutes", sum.Counts)
			}

			src := mtOpen(t, srcDir)
			dst := mtOpen(t, dirB)
			for _, c := range []struct{ name, q string }{
				{"rollups", mtRollupQ}, {"minutes", mtMinuteQ},
			} {
				want := mtDump(t, src, c.q, expCreatedMs)
				got := mtDump(t, dst, c.q, expCreatedMs)
				if len(want) == 0 || !reflect.DeepEqual(got, want) {
					t.Errorf("%s differ:\n got  %v\n want %v", c.name, got, want)
				}
			}
			if n := mtCount(t, dst, "minutes"); n != 2 {
				t.Errorf("minutes = %d, want 2 (the row after the cutoff is not exported)", n)
			}
			// Series 1 of the backup must have a local ID other than 1, as
			// node t-b already holds ID 1.
			var localID int64
			if err := dst.QueryRow("SELECT id FROM series WHERE monitor_id = 'm-1'").Scan(&localID); err != nil {
				t.Fatal(err)
			}
			if localID == 1 {
				t.Errorf("series m-1 got local ID 1, the remap did not happen")
			}
			if got := mtMarker(t, dst); got != expBackupID {
				t.Errorf("marker = %q, want %q", got, expBackupID)
			}
		})
	}
}

func TestRestoreMetricsIdempotent(t *testing.T) {
	backup, opener, _ := mtBackup(t, true, func(db *sql.DB) { mtSeedSource(t, db) })
	dirB := mtMetricsB(t, false)
	if _, err := RestoreMetrics(t.Context(), dirB, expBackupID, bytes.NewReader(backup), opener); err != nil {
		t.Fatalf("first RestoreMetrics: %v", err)
	}
	dst := mtOpen(t, dirB)
	before := mtDump(t, dst, mtMinuteQ, expCreatedMs)
	rollupsBefore := mtDump(t, dst, mtRollupQ, expCreatedMs)
	seriesBefore := mtDump(t, dst, mtSeriesQ)

	_, err := RestoreMetrics(t.Context(), dirB, expBackupID, bytes.NewReader(backup), opener)
	if !errors.Is(err, ErrMetricsImported) {
		t.Fatalf("second RestoreMetrics: err = %v, want ErrMetricsImported", err)
	}
	if got := mtDump(t, dst, mtMinuteQ, expCreatedMs); !reflect.DeepEqual(got, before) {
		t.Errorf("minutes changed by the second import")
	}
	if got := mtDump(t, dst, mtRollupQ, expCreatedMs); !reflect.DeepEqual(got, rollupsBefore) {
		t.Errorf("rollups changed by the second import")
	}
	if got := mtDump(t, dst, mtSeriesQ); !reflect.DeepEqual(got, seriesBefore) {
		t.Errorf("series changed by the second import")
	}
}

func TestRestoreMetricsKeepsLocalRows(t *testing.T) {
	backup, opener, _ := mtBackup(t, true, func(db *sql.DB) { mtSeedSource(t, db) })
	dirB := mtMetricsB(t, false)
	dst := mtOpen(t, dirB)
	// The node already has m-1 with its own minute at the same time.
	expExec(t, dst, `INSERT INTO series (id, tenant_id, monitor_id, node_id) VALUES (7, 't-a', 'm-1', 'n1')`)
	expExec(t, dst, `INSERT INTO minutes (series_id, minute_ms, min_ms, max_ms, avg_us, p95_us, ok_count, err_count)
		VALUES (7, ?, 100, 200, 300, 400, 99, 9)`, expInWindowMs)

	if _, err := RestoreMetrics(t.Context(), dirB, expBackupID, bytes.NewReader(backup), opener); err != nil {
		t.Fatalf("RestoreMetrics: %v", err)
	}
	var ok, errCount int64
	if err := dst.QueryRow(`SELECT ok_count, err_count FROM minutes WHERE series_id = 7 AND minute_ms = ?`,
		expInWindowMs).Scan(&ok, &errCount); err != nil {
		t.Fatal(err)
	}
	if ok != 99 || errCount != 9 {
		t.Errorf("local minute = ok %d err %d, want the local 99 and 9", ok, errCount)
	}
	// The conflicting backup minute is dropped, the one of m-2 is imported.
	if n := mtCount(t, dst, "minutes"); n != 2 {
		t.Errorf("minutes = %d, want the local m-1 minute and the imported m-2 minute", n)
	}
}

func TestRestoreMetricsRejectsOtherBackup(t *testing.T) {
	backup, opener, _ := mtBackup(t, true, func(db *sql.DB) { mtSeedSource(t, db) })
	dirB := mtMetricsB(t, false)
	dst := mtOpen(t, dirB)

	for _, restoredFrom := range []string{"", "0190a6c2-0000-7000-8000-00000000ffff"} {
		_, err := RestoreMetrics(t.Context(), dirB, restoredFrom, bytes.NewReader(backup), opener)
		if err == nil || errors.Is(err, ErrMetricsImported) {
			t.Fatalf("restoredFrom %q: err = %v, want a mismatch error", restoredFrom, err)
		}
	}
	if n := mtCount(t, dst, "minutes") + mtCount(t, dst, "rollups"); n != 0 {
		t.Errorf("rows written for a rejected backup: %d", n)
	}
	if got := mtMarker(t, dst); got != "" {
		t.Errorf("marker = %q after a rejected backup, want none", got)
	}
}

func TestRestoreMetricsWithoutMetrics(t *testing.T) {
	backup, opener, _ := mtBackup(t, false, nil)
	dirB := mtMetricsB(t, false)
	_, err := RestoreMetrics(t.Context(), dirB, expBackupID, bytes.NewReader(backup), opener)
	if !errors.Is(err, ErrNoMetrics) {
		t.Fatalf("err = %v, want ErrNoMetrics", err)
	}
	dst := mtOpen(t, dirB)
	if got := mtMarker(t, dst); got != "" {
		t.Errorf("marker = %q, want none", got)
	}
}

func TestRestoreMetricsTruncated(t *testing.T) {
	backup, opener, _ := mtBackup(t, true, func(db *sql.DB) { mtSeedSource(t, db) })
	dirB := mtMetricsB(t, false)
	dst := mtOpen(t, dirB)

	cut := backup[:len(backup)/2]
	if _, err := RestoreMetrics(t.Context(), dirB, expBackupID, bytes.NewReader(cut), opener); err == nil {
		t.Fatal("truncated backup imported without error")
	}
	if n := mtCount(t, dst, "minutes") + mtCount(t, dst, "rollups"); n != 0 {
		t.Errorf("rows written for a truncated backup: %d", n)
	}
	if got := mtMarker(t, dst); got != "" {
		t.Errorf("marker = %q after a truncated backup, want none", got)
	}
}

func TestSQLiteMetricsTargetUnknownSeries(t *testing.T) {
	dirB := mtMetricsB(t, false)
	db := mtOpen(t, dirB)
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	tgt, err := NewSQLiteMetricsTarget(t.Context(), tx)
	if err != nil {
		t.Fatal(err)
	}
	err = tgt.Put(t.Context(), TypeLatencyMinute, LatencyMinute{SeriesID: 99, MinuteMs: expInWindowMs})
	if err == nil || !strings.Contains(err.Error(), "unknown series 99") {
		t.Fatalf("err = %v, want unknown series error", err)
	}
	if err := tgt.Put(t.Context(), TypeIncident, Incident{}); !errors.Is(err, ErrUnknownType) {
		t.Errorf("non-metrics type: err = %v, want ErrUnknownType", err)
	}
}

// TestMarkerKeysMatchSQLite: the marker keys are written by backup and read
// by sqlite, which cannot import backup. Both sides must agree.
func TestMarkerKeysMatchSQLite(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, backup, sqlite string }{
		{"restored_from", restoreMarkerKey, sqlite.MetaRestoredFrom},
		{"restored_metrics", MetaRestoredMetrics, sqlite.MetaRestoredMetrics},
		{"restored_metrics_from", MetaRestoredMetricsFrom, sqlite.MetaRestoredMetricsFrom},
	} {
		if c.backup != c.sqlite {
			t.Errorf("%s: backup has %q, sqlite has %q", c.name, c.backup, c.sqlite)
		}
	}
}
