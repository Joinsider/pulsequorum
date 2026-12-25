// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package backup

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// defaultMetricsPageSize is the number of rows of one page if none is given.
const defaultMetricsPageSize = 1000

// SQLiteMetricsSource implements MetricsSource on metrics.db (ADR 0038, 3B).
// It reads page by page with keyset pagination over the primary key. Each page
// is one short query with its own read, so no transaction is held across
// pages and no write is blocked for the length of an export (ADR 0013 C4).
type SQLiteMetricsSource struct {
	db       *sql.DB
	pageSize int
}

var _ MetricsSource = (*SQLiteMetricsSource)(nil)

// NewSQLiteMetricsSource returns a source that reads db in pages of pageSize
// rows. A pageSize <= 0 means 1000.
func NewSQLiteMetricsSource(db *sql.DB, pageSize int) *SQLiteMetricsSource {
	if pageSize <= 0 {
		pageSize = defaultMetricsPageSize
	}
	return &SQLiteMetricsSource{db: db, pageSize: pageSize}
}

// msrcTable describes how one metrics table is read. All names are constants
// of this file, never input.
type msrcTable[T any] struct {
	name string
	// cols is the select list, in the order scan reads it.
	cols string
	// keys is the primary key in order. All key columns are integers.
	keys []string
	// timeCol is the column that [fromMs, cutoffMs] filters on, in
	// milliseconds. Empty if the table ignores the time range.
	timeCol string
	scan    func(*sql.Rows) (T, error)
	key     func(T) []int64
}

var msrcSeries = msrcTable[Series]{
	name: "series",
	cols: "id, tenant_id, monitor_id, node_id",
	keys: []string{"id"},
	scan: func(r *sql.Rows) (Series, error) {
		var v Series
		err := r.Scan(&v.ID, &v.TenantID, &v.MonitorID, &v.NodeID)
		return v, err
	},
	key: func(v Series) []int64 { return []int64{v.ID} },
}

// msrcRollups filters on start_ms. The table has an index on (bucket_ms,
// start_ms) only; the time filter is applied while scanning the primary key.
var msrcRollups = msrcTable[UptimeRollup]{
	name:    "rollups",
	cols:    "series_id, bucket_ms, start_ms, up_ms, down_ms, maint_ms, unknown_ms, latency_count, latency_avg_us, latency_p95_us",
	keys:    []string{"series_id", "bucket_ms", "start_ms"},
	timeCol: "start_ms",
	scan: func(r *sql.Rows) (UptimeRollup, error) {
		var v UptimeRollup
		err := r.Scan(&v.SeriesID, &v.BucketMs, &v.StartMs, &v.UpMs, &v.DownMs, &v.MaintMs, &v.UnknownMs,
			&v.LatencyCount, &v.LatencyAvgUs, &v.LatencyP95Us)
		return v, err
	},
	key: func(v UptimeRollup) []int64 { return []int64{v.SeriesID, v.BucketMs, v.StartMs} },
}

// msrcMinutes filters on minute_ms, which is the primary key's time part.
var msrcMinutes = msrcTable[LatencyMinute]{
	name:    "minutes",
	cols:    "series_id, minute_ms, min_ms, max_ms, avg_us, p95_us, ok_count, err_count",
	keys:    []string{"series_id", "minute_ms"},
	timeCol: "minute_ms",
	scan: func(r *sql.Rows) (LatencyMinute, error) {
		var v LatencyMinute
		err := r.Scan(&v.SeriesID, &v.MinuteMs, &v.MinMs, &v.MaxMs, &v.AvgUs, &v.P95Us, &v.OkCount, &v.ErrCount)
		return v, err
	},
	key: func(v LatencyMinute) []int64 { return []int64{v.SeriesID, v.MinuteMs} },
}

// Each calls fn for every record of the metrics type typ. Series ignore
// fromMs and cutoffMs. Rollups and minutes return the rows whose time lies in
// [fromMs, cutoffMs], both inclusive. fn receives record values, and it is
// never called while a query is open. An error from fn stops the iteration
// and is returned.
func (s *SQLiteMetricsSource) Each(ctx context.Context, typ string, fromMs, cutoffMs int64, fn func(d any) error) error {
	switch typ {
	case TypeSeries:
		return msrcEach(ctx, s, msrcSeries, fromMs, cutoffMs, fn)
	case TypeUptimeRollup:
		return msrcEach(ctx, s, msrcRollups, fromMs, cutoffMs, fn)
	case TypeLatencyMinute:
		return msrcEach(ctx, s, msrcMinutes, fromMs, cutoffMs, fn)
	}
	return fmt.Errorf("%w: %q is not a metrics type", ErrUnknownType, typ)
}

// msrcEach iterates tbl page by page. It stops after a short page, so the last
// page is not followed by an empty query.
func msrcEach[T any](ctx context.Context, s *SQLiteMetricsSource, tbl msrcTable[T], fromMs, cutoffMs int64, fn func(d any) error) error {
	var after []int64 // key of the last row of the previous page; nil on the first page
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		page, err := msrcPage(ctx, s.db, tbl, after, fromMs, cutoffMs, s.pageSize)
		if err != nil {
			return err
		}
		for _, v := range page {
			if err := fn(v); err != nil {
				return err
			}
		}
		if len(page) < s.pageSize {
			return nil
		}
		after = tbl.key(page[len(page)-1])
	}
}

// msrcPage reads up to limit rows after the key after, in primary key order.
// It returns them as a slice: the rows are closed before the caller uses them.
func msrcPage[T any](ctx context.Context, db *sql.DB, tbl msrcTable[T], after []int64, fromMs, cutoffMs int64, limit int) ([]T, error) {
	var where []string
	var args []any
	if after != nil {
		if len(tbl.keys) == 1 {
			where = append(where, tbl.keys[0]+" > ?")
		} else {
			where = append(where, "("+strings.Join(tbl.keys, ", ")+") > ("+strings.Repeat("?, ", len(tbl.keys)-1)+"?)")
		}
		for _, k := range after {
			args = append(args, k)
		}
	}
	if tbl.timeCol != "" {
		where = append(where, tbl.timeCol+" BETWEEN ? AND ?")
		args = append(args, fromMs, cutoffMs)
	}
	q := "SELECT " + tbl.cols + " FROM " + tbl.name //nolint:gosec // G202: constants of this file, never input
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += " ORDER BY " + strings.Join(tbl.keys, ", ") + " LIMIT ?"
	args = append(args, limit)

	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("backup: read %s: %w", tbl.name, err)
	}
	defer func() { _ = rows.Close() }()

	var page []T
	for rows.Next() {
		v, err := tbl.scan(rows)
		if err != nil {
			return nil, fmt.Errorf("backup: scan %s: %w", tbl.name, err)
		}
		page = append(page, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("backup: read %s: %w", tbl.name, err)
	}
	return page, nil
}
