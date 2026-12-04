// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package backup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/joinsider/pulsequorum/internal/store/sqlite"
)

// MetaRestoredMetricsFrom is the metrics.db meta key of the metrics import
// marker. Its value is the backup ID of the imported metrics.
const MetaRestoredMetricsFrom = "restored_metrics_from"

// ErrMetricsImported reports that this backup's metrics were already imported here.
var ErrMetricsImported = errors.New("backup: the metrics of this backup were already imported on this node")

// SQLiteMetricsTarget writes the metrics of a backup into one transaction on
// a voter's metrics.db (ADR 0038, point 5). Series IDs are local to a file:
// the target maps the backup's series IDs to the local IDs of the same
// (tenant, monitor, node). Existing local rows win, so a second import of
// other rows never overwrites data the node already has.
type SQLiteMetricsTarget struct {
	tx        *sql.Tx
	ids       map[int64]int64 // backup series ID -> local series ID
	insSeries *sql.Stmt
	selSeries *sql.Stmt
	insRollup *sql.Stmt
	insMinute *sql.Stmt
}

var _ MetricsTarget = (*SQLiteMetricsTarget)(nil)

// NewSQLiteMetricsTarget prepares the inserts on tx. The statements end with
// the transaction, so the caller only commits or rolls back.
func NewSQLiteMetricsTarget(ctx context.Context, tx *sql.Tx) (*SQLiteMetricsTarget, error) {
	if tx == nil {
		return nil, errors.New("backup: metrics target needs a transaction")
	}
	t := &SQLiteMetricsTarget{tx: tx, ids: make(map[int64]int64)}
	prep := []struct {
		dst **sql.Stmt
		q   string
	}{
		{&t.insSeries, `INSERT INTO series (tenant_id, monitor_id, node_id) VALUES (?, ?, ?)
			ON CONFLICT (tenant_id, monitor_id, node_id) DO NOTHING`},
		{&t.selSeries, `SELECT id FROM series WHERE tenant_id = ? AND monitor_id = ? AND node_id = ?`},
		{&t.insRollup, `INSERT INTO rollups (series_id, bucket_ms, start_ms, up_ms, down_ms, maint_ms, unknown_ms,
			latency_count, latency_avg_us, latency_p95_us) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (series_id, bucket_ms, start_ms) DO NOTHING`},
		{&t.insMinute, `INSERT INTO minutes (series_id, minute_ms, min_ms, max_ms, avg_us, p95_us, ok_count, err_count)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (series_id, minute_ms) DO NOTHING`},
	}
	for _, p := range prep {
		stmt, err := tx.PrepareContext(ctx, p.q)
		if err != nil {
			return nil, fmt.Errorf("backup: prepare metrics insert: %w", err)
		}
		*p.dst = stmt
	}
	return t, nil
}

// Expect checks the import marker before any record is written. It returns
// ErrMetricsImported if the metrics of backupID were already imported. The
// caller runs it before ImportMetrics, because Finish runs only after all rows
// were written.
func (t *SQLiteMetricsTarget) Expect(backupID string) error {
	if backupID == "" {
		return errors.New("backup: metrics import needs a backup ID")
	}
	var marker string
	err := t.tx.QueryRow("SELECT value FROM meta WHERE key = ?", MetaRestoredMetricsFrom).Scan(&marker)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("backup: read metrics import marker: %w", err)
	}
	if marker == backupID {
		return ErrMetricsImported
	}
	return nil
}

// Put stores one metrics record; rec is a Series, UptimeRollup or
// LatencyMinute value. Series must come before the rows that reference them,
// which the format guarantees (TypeOrder).
func (t *SQLiteMetricsTarget) Put(ctx context.Context, typ string, rec any) error {
	switch typ {
	case TypeSeries:
		v, err := recordAs[Series](typ, rec)
		if err != nil {
			return err
		}
		return t.putSeries(ctx, v)
	case TypeUptimeRollup:
		v, err := recordAs[UptimeRollup](typ, rec)
		if err != nil {
			return err
		}
		id, err := t.localID(typ, v.SeriesID)
		if err != nil {
			return err
		}
		if _, err := t.insRollup.ExecContext(ctx, id, v.BucketMs, v.StartMs, v.UpMs, v.DownMs, v.MaintMs,
			v.UnknownMs, v.LatencyCount, v.LatencyAvgUs, v.LatencyP95Us); err != nil {
			return fmt.Errorf("backup: insert %s: %w", typ, err)
		}
		return nil
	case TypeLatencyMinute:
		v, err := recordAs[LatencyMinute](typ, rec)
		if err != nil {
			return err
		}
		id, err := t.localID(typ, v.SeriesID)
		if err != nil {
			return err
		}
		if _, err := t.insMinute.ExecContext(ctx, id, v.MinuteMs, v.MinMs, v.MaxMs, v.AvgUs, v.P95Us,
			v.OkCount, v.ErrCount); err != nil {
			return fmt.Errorf("backup: insert %s: %w", typ, err)
		}
		return nil
	}
	return fmt.Errorf("%w: %q", ErrUnknownType, typ)
}

// putSeries gets or creates the local series of v and remembers its ID.
// Series of old node IDs stay as historical series (ADR 0038).
func (t *SQLiteMetricsTarget) putSeries(ctx context.Context, v Series) error {
	if _, err := t.insSeries.ExecContext(ctx, v.TenantID, v.MonitorID, v.NodeID); err != nil {
		return fmt.Errorf("backup: insert %s: %w", TypeSeries, err)
	}
	var id int64
	if err := t.selSeries.QueryRowContext(ctx, v.TenantID, v.MonitorID, v.NodeID).Scan(&id); err != nil {
		return fmt.Errorf("backup: read %s: %w", TypeSeries, err)
	}
	if prev, ok := t.ids[v.ID]; ok && prev != id {
		return fmt.Errorf("backup: series %d appears twice with different keys", v.ID)
	}
	t.ids[v.ID] = id
	return nil
}

// localID maps a backup series ID to the local series ID.
func (t *SQLiteMetricsTarget) localID(typ string, seriesID int64) (int64, error) {
	id, ok := t.ids[seriesID]
	if !ok {
		return 0, fmt.Errorf("backup: %s references unknown series %d", typ, seriesID)
	}
	return id, nil
}

// Finish sets the import marker to h.BackupID. The rows were written in the
// same transaction, so the marker becomes visible only with them.
func (t *SQLiteMetricsTarget) Finish(ctx context.Context, h Header) error {
	if _, err := t.tx.ExecContext(ctx,
		`INSERT OR REPLACE INTO meta (key, value) VALUES (?, ?)`,
		MetaRestoredMetricsFrom, h.BackupID); err != nil {
		return fmt.Errorf("backup: set metrics import marker: %w", err)
	}
	return nil
}

// RestoreMetrics imports the metrics of a backup into dataDir/metrics.db on
// this node (ADR 0038, 5). restoredFrom is the cluster's restore marker
// (fsm_meta restored_from); the backup must be that one. It is idempotent: a
// second import of the same backup returns ErrMetricsImported and changes
// nothing. Everything happens in one transaction.
func RestoreMetrics(ctx context.Context, dataDir, restoredFrom string, src io.ReadSeeker, o Opener) (sum Summary, err error) {
	if restoredFrom == "" {
		return Summary{}, errors.New("backup: this cluster was not restored from a backup")
	}
	if src == nil {
		return Summary{}, errors.New("backup: metrics restore needs a backup")
	}
	// Verify reads the whole backup first, so a bad file writes nothing and
	// the backup ID is known before the first row is inserted.
	sum, err = Verify(ctx, src, o)
	if err != nil {
		return Summary{}, err
	}
	if !sum.Header.Scope.Metrics {
		return Summary{}, ErrNoMetrics
	}
	if sum.Header.BackupID != restoredFrom {
		return Summary{}, fmt.Errorf("backup: the metrics belong to backup %s, but this cluster was restored from %s",
			sum.Header.BackupID, restoredFrom)
	}
	if _, err := src.Seek(0, io.SeekStart); err != nil {
		return Summary{}, fmt.Errorf("backup: rewind backup: %w", err)
	}

	db, err := openMetricsWritable(ctx, dataDir)
	if err != nil {
		return Summary{}, err
	}
	defer func() {
		if cerr := db.Close(); cerr != nil && err == nil {
			sum, err = Summary{}, fmt.Errorf("backup: close metrics: %w", cerr)
		}
	}()

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Summary{}, fmt.Errorf("backup: begin metrics import: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()
	tgt, err := NewSQLiteMetricsTarget(ctx, tx)
	if err != nil {
		return Summary{}, err
	}
	if err := tgt.Expect(sum.Header.BackupID); err != nil {
		return Summary{}, err
	}
	sum, err = ImportMetrics(ctx, src, o, tgt)
	if err != nil {
		return Summary{}, err
	}
	if err := tx.Commit(); err != nil {
		return Summary{}, fmt.Errorf("backup: commit metrics import: %w", err)
	}
	committed = true
	return sum, nil
}

// openMetricsWritable opens dataDir/metrics.db for an import with the pragmas
// of the production store. The file must exist: the node creates it on start.
// It uses one connection, so the transaction sees one database.
func openMetricsWritable(ctx context.Context, dataDir string) (*sql.DB, error) {
	path := filepath.Join(dataDir, sqlite.MetricsFile)
	if strings.ContainsAny(path, "?#") {
		return nil, fmt.Errorf("data directory %q must not contain '?' or '#'", dataDir)
	}
	if _, err := os.Stat(path); err != nil {
		return nil, fmt.Errorf("no metrics in %s: %w", dataDir, err)
	}
	db, err := sql.Open("sqlite", "file:"+path+
		"?_pragma=foreign_keys(1)&_pragma=busy_timeout("+strconv.Itoa(restoreBusyTimeoutMs)+")")
	if err != nil {
		return nil, fmt.Errorf("open metrics: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("open metrics %s: %w", path, err)
	}
	return db, nil
}
