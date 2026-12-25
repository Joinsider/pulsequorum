// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package backup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/joinsider/pulsequorum/internal/store/sqlite"
)

// msrcOpen returns a connection to a fresh, fully migrated metrics.db.
func msrcOpen(t *testing.T) *sql.DB {
	t.Helper()
	ctx := t.Context()
	dir := t.TempDir()
	m, err := sqlite.OpenMetrics(ctx, dir, sqlite.MetricsOptions{})
	if err != nil {
		t.Fatalf("open metrics db: %v", err)
	}
	if err := m.Close(); err != nil {
		t.Fatalf("close metrics db: %v", err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, sqlite.MetricsFile))
	if err != nil {
		t.Fatalf("reopen metrics db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// msrcExec runs the statements of one insert with args and fails the test on error.
func msrcExec(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(context.Background(), q, args...); err != nil {
		t.Fatalf("exec %q: %v", q, err)
	}
}

// msrcCollect runs Each and returns every record in the order fn received it.
func msrcCollect(t *testing.T, src *SQLiteMetricsSource, typ string, fromMs, cutoffMs int64) []any {
	t.Helper()
	var got []any
	err := src.Each(t.Context(), typ, fromMs, cutoffMs, func(d any) error {
		got = append(got, d)
		return nil
	})
	if err != nil {
		t.Fatalf("Each(%s): %v", typ, err)
	}
	return got
}

func msrcCheck(t *testing.T, got, want []any) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %d records, want %d:\n got  %+v\n want %+v", len(got), len(want), got, want)
	}
	for i := range want {
		if !reflect.DeepEqual(got[i], want[i]) {
			t.Errorf("record %d:\n got  %+v\n want %+v", i, got[i], want[i])
		}
	}
}

// msrcSeedSeries inserts 5 series with IDs 1..5, in shuffled insertion order.
func msrcSeedSeries(t *testing.T, db *sql.DB) []any {
	t.Helper()
	for _, id := range []int{3, 1, 5, 2, 4} {
		msrcExec(t, db, `INSERT INTO series (id, tenant_id, monitor_id, node_id) VALUES (?, ?, ?, ?)`,
			id, "t1", fmt.Sprintf("m%d", id), "n1")
	}
	return msrcSeriesRows()
}

func TestMetricsColumnCoverage(t *testing.T) {
	db := msrcOpen(t)
	cases := []struct {
		table string
		rec   any
	}{
		{"series", Series{}},
		{"rollups", UptimeRollup{}},
		{"minutes", LatencyMinute{}},
	}
	for _, c := range cases {
		tags := map[string]bool{}
		rt := reflect.TypeOf(c.rec)
		for i := range rt.NumField() {
			tag := rt.Field(i).Tag.Get("json")
			if tag == "" {
				t.Errorf("%s.%s has no json tag", rt.Name(), rt.Field(i).Name)
			}
			tags[tag] = true
		}
		cols := msrcColumns(t, db, c.table)
		for _, col := range cols {
			if !tags[col] {
				t.Errorf("column %s.%s is not in records_metrics.go: add it to records_metrics.go (ADR 0038)", c.table, col)
			}
			delete(tags, col)
		}
		for tag := range tags {
			t.Errorf("%s has no column %q: fix the json tag in records_metrics.go (ADR 0038)", rt.Name(), tag)
		}
	}
}

// msrcColumns returns the column names of table in declaration order.
func msrcColumns(t *testing.T, db *sql.DB, table string) []string {
	t.Helper()
	rows, err := db.QueryContext(context.Background(), `SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		t.Fatalf("table_info %s: %v", table, err)
	}
	defer func() { _ = rows.Close() }()
	var cols []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan column: %v", err)
		}
		cols = append(cols, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("columns of %s: %v", table, err)
	}
	if len(cols) == 0 {
		t.Fatalf("table %s has no columns", table)
	}
	return cols
}

func TestMetricsPagingExactlyOnce(t *testing.T) {
	db := msrcOpen(t)
	wantSeries := msrcSeedSeries(t, db)

	// Rollups over two series, inserted out of key order.
	msrcExec(t, db, `INSERT INTO rollups VALUES (2, 60000, 3000, 1, 2, 3, 4, 5, 6000, 7000)`)
	msrcExec(t, db, `INSERT INTO rollups VALUES (1, 60000, 1000, 1, 2, 3, 4, 5, 6000, 7000)`)
	msrcExec(t, db, `INSERT INTO rollups VALUES (1, 60000, 2000, 1, 2, 3, 4, 5, 6000, 7000)`)
	msrcExec(t, db, `INSERT INTO rollups VALUES (2, 60000, 1000, 1, 2, 3, 4, 5, 6000, 7000)`)
	msrcExec(t, db, `INSERT INTO rollups VALUES (1, 300000, 1000, 1, 2, 3, 4, 5, 6000, 7000)`)
	wantRollups := []any{
		UptimeRollup{1, 60000, 1000, 1, 2, 3, 4, 5, 6000, 7000},
		UptimeRollup{1, 60000, 2000, 1, 2, 3, 4, 5, 6000, 7000},
		UptimeRollup{1, 300000, 1000, 1, 2, 3, 4, 5, 6000, 7000},
		UptimeRollup{2, 60000, 1000, 1, 2, 3, 4, 5, 6000, 7000},
		UptimeRollup{2, 60000, 3000, 1, 2, 3, 4, 5, 6000, 7000},
	}

	msrcExec(t, db, `INSERT INTO minutes VALUES (2, 120000, 1, 2, 3, 4, 5, 0)`)
	msrcExec(t, db, `INSERT INTO minutes VALUES (1, 180000, 1, 2, 3, 4, 5, 0)`)
	msrcExec(t, db, `INSERT INTO minutes VALUES (1, 60000, 1, 2, 3, 4, 5, 0)`)
	msrcExec(t, db, `INSERT INTO minutes VALUES (2, 60000, 1, 2, 3, 4, 5, 0)`)
	msrcExec(t, db, `INSERT INTO minutes VALUES (1, 120000, 1, 2, 3, 4, 5, 0)`)
	wantMinutes := []any{
		LatencyMinute{1, 60000, 1, 2, 3, 4, 5, 0},
		LatencyMinute{1, 120000, 1, 2, 3, 4, 5, 0},
		LatencyMinute{1, 180000, 1, 2, 3, 4, 5, 0},
		LatencyMinute{2, 60000, 1, 2, 3, 4, 5, 0},
		LatencyMinute{2, 120000, 1, 2, 3, 4, 5, 0},
	}

	src := NewSQLiteMetricsSource(db, 2)
	const all = int64(1) << 60
	msrcCheck(t, msrcCollect(t, src, TypeSeries, 0, 0), wantSeries)
	msrcCheck(t, msrcCollect(t, src, TypeUptimeRollup, 0, all), wantRollups)
	msrcCheck(t, msrcCollect(t, src, TypeLatencyMinute, 0, all), wantMinutes)
}

func TestMetricsTimeRangeInclusive(t *testing.T) {
	db := msrcOpen(t)
	msrcSeedSeries(t, db)
	for _, start := range []int64{999, 1000, 2000, 3000, 3001} {
		msrcExec(t, db, `INSERT INTO rollups VALUES (1, 60000, ?, 1, 2, 3, 4, 5, 6000, 7000)`, start)
	}
	for _, minute := range []int64{59999, 60000, 120000, 180000, 180001} {
		msrcExec(t, db, `INSERT INTO minutes VALUES (1, ?, 1, 2, 3, 4, 5, 0)`, minute)
	}
	src := NewSQLiteMetricsSource(db, 2)

	wantRollups := []any{
		UptimeRollup{1, 60000, 1000, 1, 2, 3, 4, 5, 6000, 7000},
		UptimeRollup{1, 60000, 2000, 1, 2, 3, 4, 5, 6000, 7000},
		UptimeRollup{1, 60000, 3000, 1, 2, 3, 4, 5, 6000, 7000},
	}
	msrcCheck(t, msrcCollect(t, src, TypeUptimeRollup, 1000, 3000), wantRollups)

	wantMinutes := []any{
		LatencyMinute{1, 60000, 1, 2, 3, 4, 5, 0},
		LatencyMinute{1, 120000, 1, 2, 3, 4, 5, 0},
		LatencyMinute{1, 180000, 1, 2, 3, 4, 5, 0},
	}
	msrcCheck(t, msrcCollect(t, src, TypeLatencyMinute, 60000, 180000), wantMinutes)

	// Series ignore the range entirely.
	msrcCheck(t, msrcCollect(t, src, TypeSeries, 10, 11), msrcSeriesRows())
}

// msrcSeriesRows returns the 5 series that msrcSeedSeries inserts.
func msrcSeriesRows() []any {
	var want []any
	for id := 1; id <= 5; id++ {
		want = append(want, Series{ID: int64(id), TenantID: "t1", MonitorID: fmt.Sprintf("m%d", id), NodeID: "n1"})
	}
	return want
}

func TestMetricsEachStopsOnFnError(t *testing.T) {
	db := msrcOpen(t)
	msrcSeedSeries(t, db)
	src := NewSQLiteMetricsSource(db, 2)
	errStop := errors.New("msrc stop")

	calls := 0
	err := src.Each(t.Context(), TypeSeries, 0, 0, func(_ any) error {
		calls++
		if calls == 3 {
			return errStop
		}
		return nil
	})
	if !errors.Is(err, errStop) {
		t.Fatalf("Each error = %v, want %v", err, errStop)
	}
	if calls != 3 {
		t.Errorf("fn called %d times, want 3", calls)
	}
}

func TestMetricsEachRejectsUnknownType(t *testing.T) {
	db := msrcOpen(t)
	src := NewSQLiteMetricsSource(db, 0)
	for _, typ := range []string{"bogus", TypeAudit, TypeSecretKey} {
		err := src.Each(t.Context(), typ, 0, 0, func(_ any) error {
			t.Errorf("fn called for %q", typ)
			return nil
		})
		if !errors.Is(err, ErrUnknownType) {
			t.Errorf("Each(%q) error = %v, want ErrUnknownType", typ, err)
		}
	}
}

func TestMetricsEachHonorsCancel(t *testing.T) {
	db := msrcOpen(t)
	msrcSeedSeries(t, db)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	src := NewSQLiteMetricsSource(db, 2)
	err := src.Each(ctx, TypeSeries, 0, 0, func(_ any) error { return nil })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Each error = %v, want context.Canceled", err)
	}
}

func TestMetricsDefaultPageSize(t *testing.T) {
	db := msrcOpen(t)
	if got := NewSQLiteMetricsSource(db, 0).pageSize; got != 1000 {
		t.Errorf("pageSize = %d, want 1000", got)
	}
	if got := NewSQLiteMetricsSource(db, -5).pageSize; got != 1000 {
		t.Errorf("pageSize = %d, want 1000", got)
	}
}
