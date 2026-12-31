// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package sqlite

import (
	"context"
	"crypto/rand"
	"database/sql"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"path/filepath"
	"sync"

	"github.com/joinsider/pulsequorum/internal/store"
	"github.com/joinsider/pulsequorum/internal/store/sqlite/metricsdb"
)

//go:embed migrations/metrics/*.sql
var metricsMigrationFiles embed.FS

// MetricsFile is the file name of the data class B database inside the data directory.
const MetricsFile = "metrics.db"

const (
	metaIncarnation       = "incarnation"
	defaultHeartbeatLimit = 1000
	maxHeartbeatLimit     = 5000
	// DefaultMetricsCacheKiB is the writer page cache of metrics.db (ADR 0013 C5).
	DefaultMetricsCacheKiB = 64 << 10
	// ProbeMetricsCacheKiB is the reduced writer page cache for probes (NFA-PERF-02).
	ProbeMetricsCacheKiB = 2 << 10
)

// MetricsOptions tune metrics.db.
type MetricsOptions struct {
	// CacheSizeKiB of the writer; 0 = DefaultMetricsCacheKiB.
	CacheSizeKiB int
	// ReadConns is the size of the read pool; 0 = 4.
	ReadConns int
}

// MetricsStore implements store.Metrics on metrics.db.
type MetricsStore struct {
	db          *DB
	q           *metricsdb.Queries // bound to the read pool
	incarnation string
	series      seriesCache
	seriesTxMu  sync.Mutex // serializes writeSeries and PurgeTenant with cache updates (audit #151)
}

var (
	_ store.Metrics    = (*MetricsStore)(nil)
	_ store.Replicated = (*MetricsStore)(nil)
)

// OpenMetrics opens or creates dataDir/metrics.db. A new file gets a new random
// incarnation, even if the node ID is unchanged (ADR 0012 B4, PF-12).
func OpenMetrics(ctx context.Context, dataDir string, opts MetricsOptions) (*MetricsStore, error) {
	migrations, err := fs.Sub(metricsMigrationFiles, "migrations/metrics")
	if err != nil {
		return nil, err
	}
	if opts.CacheSizeKiB == 0 {
		opts.CacheSizeKiB = DefaultMetricsCacheKiB
	}
	readConns := opts.ReadConns
	if readConns <= 0 {
		readConns = 4 // small pool leaves gaps for checkpoints (ADR 0013 C4)
	}
	db, err := Open(ctx, Options{
		Path:         filepath.Join(dataDir, MetricsFile),
		Synchronous:  SyncNormal,
		ReadConns:    readConns,
		CacheSizeKiB: opts.CacheSizeKiB,
		Migrations:   migrations,
	})
	if err != nil {
		return nil, err
	}
	m := &MetricsStore{db: db, q: metricsdb.New(db.reader)}
	if m.incarnation, err = m.loadIncarnation(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := m.pruneOversizedStreamPositions(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return m, nil
}

const maxStreamIncarnationBytes = 64

func (m *MetricsStore) pruneOversizedStreamPositions(ctx context.Context) error {
	positions, err := m.StreamPositions(ctx)
	if err != nil {
		return fmt.Errorf("list stream positions: %w", err)
	}
	for _, p := range positions {
		if len(p.Incarnation) > maxStreamIncarnationBytes {
			if err := m.DeleteStreamPosition(ctx, p.NodeID, p.Incarnation); err != nil {
				return fmt.Errorf("prune oversized stream position %s: %w", p.NodeID, err)
			}
		}
	}
	return nil
}

func (m *MetricsStore) loadIncarnation(ctx context.Context) (string, error) {
	w := metricsdb.New(m.db.writer)
	value, err := w.GetMeta(ctx, metaIncarnation)
	if err == nil {
		return value, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("read incarnation: %w", err)
	}
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate incarnation: %w", err)
	}
	value = hex.EncodeToString(b[:])
	if err := w.InsertMeta(ctx, metricsdb.InsertMetaParams{Key: metaIncarnation, Value: value}); err != nil {
		return "", fmt.Errorf("store incarnation: %w", err)
	}
	return value, nil
}

// MetaRestoredMetricsFrom is the metrics.db meta key of the metrics import
// marker: the backup ID of the imported metrics (ADR 0038, point 5). It has
// the value of backup.MetaRestoredMetricsFrom, which sqlite cannot import.
const MetaRestoredMetricsFrom = "restored_metrics_from"

// RestoredMetricsFrom returns the backup ID whose metrics were imported into
// this database, or "" if none were.
func (m *MetricsStore) RestoredMetricsFrom(ctx context.Context) (string, error) {
	value, err := m.q.GetMeta(ctx, MetaRestoredMetricsFrom)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read metrics import marker: %w", err)
	}
	return value, nil
}

// DB exposes the underlying database for maintenance (checkpoints, vacuum).
func (m *MetricsStore) DB() *DB { return m.db }

// Close closes the database.
func (m *MetricsStore) Close() error { return m.db.Close() }

// Incarnation returns the incarnation of this metrics database.
func (m *MetricsStore) Incarnation() string { return m.incarnation }

// InsertHeartbeats stores heartbeats in one transaction; duplicates are ignored.
// The same transaction advances the position of each stream it touches.
func (m *MetricsStore) InsertHeartbeats(ctx context.Context, hbs []store.Heartbeat) (int, error) {
	if len(hbs) == 0 {
		return 0, nil
	}
	tx, err := m.db.writer.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin heartbeat insert: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	q := metricsdb.New(tx)
	inserted := 0
	for _, hb := range hbs {
		seq, err := toInt64(hb.Seq)
		if err != nil {
			return 0, err
		}
		details := string(hb.Details)
		if details == "" {
			details = "{}"
		}
		n, err := q.InsertHeartbeat(ctx, metricsdb.InsertHeartbeatParams{
			NodeID:      hb.NodeID,
			Incarnation: hb.Incarnation,
			Seq:         seq,
			TenantID:    hb.TenantID,
			MonitorID:   hb.MonitorID,
			TsMs:        hb.TsMs,
			Status:      int64(hb.Status),
			LatencyMs:   int64(hb.LatencyMs),
			ErrorClass:  hb.ErrorClass,
			Message:     hb.Message,
			DetailsJson: details,
		})
		if err != nil {
			return 0, fmt.Errorf("insert heartbeat %s/%s/%d: %w", hb.NodeID, hb.Incarnation, hb.Seq, mapErr(err))
		}
		inserted += int(n)
	}
	// Advance the position of every stream the batch touched, in the same
	// transaction, so a position never covers a heartbeat that did not commit.
	type stream struct{ nodeID, incarnation string }
	advanced := make(map[stream]struct{}, 1)
	for _, hb := range hbs {
		key := stream{hb.NodeID, hb.Incarnation}
		if _, ok := advanced[key]; ok {
			continue
		}
		advanced[key] = struct{}{}
		if err := advanceStreamPosition(ctx, q, hb.NodeID, hb.Incarnation); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit heartbeat insert: %w", err)
	}
	return inserted, nil
}

// streamPageSize bounds one read of a stream's seqs while its position advances.
const streamPageSize = 1000

// advanceStreamPosition moves the position of one stream over the run of stored
// seqs directly above it and stops at the first gap. Gaps are heartbeats that
// have not arrived yet; a later insert that fills one advances the position then.
func advanceStreamPosition(ctx context.Context, q *metricsdb.Queries, nodeID, incarnation string) error {
	pos, err := q.GetStreamPosition(ctx, metricsdb.GetStreamPositionParams{NodeID: nodeID, Incarnation: incarnation})
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("read stream position %s/%s: %w", nodeID, incarnation, mapErr(err))
	}
	next := pos
	for {
		seqs, err := q.ListStreamSeqsAfter(ctx, metricsdb.ListStreamSeqsAfterParams{
			NodeID:      nodeID,
			Incarnation: incarnation,
			AfterSeq:    next,
			RowLimit:    streamPageSize,
		})
		if err != nil {
			return fmt.Errorf("list seqs of stream %s/%s: %w", nodeID, incarnation, mapErr(err))
		}
		gap := false
		for _, seq := range seqs {
			if seq != next+1 {
				gap = true
				break
			}
			next = seq
		}
		if gap || len(seqs) < streamPageSize {
			break
		}
	}
	if next == pos {
		return nil
	}
	if err := q.UpsertStreamPosition(ctx, metricsdb.UpsertStreamPositionParams{
		NodeID:      nodeID,
		Incarnation: incarnation,
		Seq:         next,
	}); err != nil {
		return fmt.Errorf("advance stream position %s/%s: %w", nodeID, incarnation, mapErr(err))
	}
	return nil
}

// StreamPositions returns the position of every stream known locally.
func (m *MetricsStore) StreamPositions(ctx context.Context) ([]store.StreamPosition, error) {
	rows, err := m.q.ListStreamPositions(ctx)
	if err != nil {
		return nil, mapErr(err)
	}
	out := make([]store.StreamPosition, 0, len(rows))
	for _, r := range rows {
		out = append(out, store.StreamPosition{
			NodeID:      r.NodeID,
			Incarnation: r.Incarnation,
			Seq:         uint64(max(r.Seq, 0)),
		})
	}
	return out, nil
}

// StreamPosition returns the stored position of one stream, and whether it exists.
func (m *MetricsStore) StreamPosition(ctx context.Context, nodeID, incarnation string) (uint64, bool, error) {
	seq, err := m.q.GetStreamPosition(ctx, metricsdb.GetStreamPositionParams{NodeID: nodeID, Incarnation: incarnation})
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, mapErr(err)
	}
	return uint64(max(seq, 0)), true, nil
}

// NodeStreamPositions returns the positions of all known incarnations of one node.
func (m *MetricsStore) NodeStreamPositions(ctx context.Context, nodeID string) ([]store.StreamPosition, error) {
	rows, err := m.q.ListNodeStreamPositions(ctx, nodeID)
	if err != nil {
		return nil, mapErr(err)
	}
	out := make([]store.StreamPosition, 0, len(rows))
	for _, r := range rows {
		out = append(out, store.StreamPosition{
			NodeID:      r.NodeID,
			Incarnation: r.Incarnation,
			Seq:         uint64(max(r.Seq, 0)),
		})
	}
	return out, nil
}

// DeleteStreamPosition removes a stream position entry.
func (m *MetricsStore) DeleteStreamPosition(ctx context.Context, nodeID, incarnation string) error {
	if err := metricsdb.New(m.db.writer).DeleteStreamPosition(ctx, metricsdb.DeleteStreamPositionParams{
		NodeID:      nodeID,
		Incarnation: incarnation,
	}); err != nil {
		return fmt.Errorf("delete stream position %s/%s: %w", nodeID, incarnation, mapErr(err))
	}
	return nil
}

// StreamHasHeartbeats reports whether any heartbeat rows remain for the stream.
func (m *MetricsStore) StreamHasHeartbeats(ctx context.Context, nodeID, incarnation string) (bool, error) {
	has, err := m.q.StreamHasHeartbeats(ctx, metricsdb.StreamHasHeartbeatsParams{
		NodeID:      nodeID,
		Incarnation: incarnation,
	})
	if err != nil {
		return false, mapErr(err)
	}
	return has, nil
}

// StreamSeqsAfter returns up to limit seqs of one stream with
// afterSeq < seq <= untilSeq in ascending order, and whether more follow.
// untilSeq 0 means no upper bound.
func (m *MetricsStore) StreamSeqsAfter(ctx context.Context, nodeID, incarnation string, afterSeq, untilSeq uint64, limit int) ([]uint64, bool, error) {
	after, err := toInt64(afterSeq)
	if err != nil {
		return nil, false, err
	}
	until := int64(math.MaxInt64)
	if untilSeq != 0 {
		if until, err = toInt64(untilSeq); err != nil {
			return nil, false, err
		}
	}
	limit = clampLimit(limit, 1, maxHeartbeatLimit)
	rows, err := m.q.ListStreamSeqsRange(ctx, metricsdb.ListStreamSeqsRangeParams{
		NodeID:      nodeID,
		Incarnation: incarnation,
		AfterSeq:    after,
		UntilSeq:    until,
		RowLimit:    int64(limit + 1),
	})
	if err != nil {
		return nil, false, mapErr(err)
	}
	more := len(rows) > limit
	if more {
		rows = rows[:limit]
	}
	out := make([]uint64, len(rows))
	for i, s := range rows {
		out[i] = uint64(max(s, 0))
	}
	return out, more, nil
}

// AdvanceStreamPosition raises the position of a stream to pos.Seq; a lower seq
// is ignored. An unknown stream is created.
func (m *MetricsStore) AdvanceStreamPosition(ctx context.Context, pos store.StreamPosition) error {
	if pos.NodeID == "" || pos.Incarnation == "" {
		return errors.New("advance stream position: node ID and incarnation are required")
	}
	seq, err := toInt64(pos.Seq)
	if err != nil {
		return fmt.Errorf("advance stream position: %w", err)
	}
	if err := metricsdb.New(m.db.writer).UpsertStreamPosition(ctx, metricsdb.UpsertStreamPositionParams{
		NodeID:      pos.NodeID,
		Incarnation: pos.Incarnation,
		Seq:         seq,
	}); err != nil {
		return fmt.Errorf("advance stream position %s/%s: %w", pos.NodeID, pos.Incarnation, mapErr(err))
	}
	return nil
}

// HeartbeatsAfter returns up to limit heartbeats of one stream with
// afterSeq < seq <= untilSeq in seq order, and whether more follow. untilSeq 0
// means no upper bound.
func (m *MetricsStore) HeartbeatsAfter(ctx context.Context, nodeID, incarnation string, afterSeq, untilSeq uint64, limit int) ([]store.Heartbeat, bool, error) {
	after, err := toInt64(afterSeq)
	if err != nil {
		return nil, false, err
	}
	until := int64(math.MaxInt64)
	if untilSeq != 0 {
		if until, err = toInt64(untilSeq); err != nil {
			return nil, false, err
		}
	}
	limit = clampLimit(limit, 1, maxHeartbeatLimit)
	rows, err := m.q.ListStreamHeartbeatsAfter(ctx, metricsdb.ListStreamHeartbeatsAfterParams{
		NodeID:      nodeID,
		Incarnation: incarnation,
		AfterSeq:    after,
		UntilSeq:    until,
		RowLimit:    int64(limit + 1), // one extra row tells whether more follow
	})
	if err != nil {
		return nil, false, mapErr(err)
	}
	more := len(rows) > limit
	if more {
		rows = rows[:limit]
	}
	out := make([]store.Heartbeat, 0, len(rows))
	for _, r := range rows {
		out = append(out, heartbeatFromRow(r))
	}
	return out, more, nil
}

// LastSeq returns the highest stored seq of the stream, or 0.
func (m *MetricsStore) LastSeq(ctx context.Context, nodeID, incarnation string) (uint64, error) {
	seq, err := m.q.LastSeq(ctx, metricsdb.LastSeqParams{NodeID: nodeID, Incarnation: incarnation})
	if err != nil {
		return 0, mapErr(err)
	}
	return uint64(max(seq, 0)), nil
}

// ListHeartbeats returns one page of the tenant's heartbeats of a monitor.
func (m *MetricsStore) ListHeartbeats(ctx context.Context, tenantID string, q store.HeartbeatQuery) (store.HeartbeatPage, error) {
	limit := clampLimit(q.Limit, defaultHeartbeatLimit, maxHeartbeatLimit)
	toMs := q.ToMs
	if toMs == 0 {
		toMs = math.MaxInt64
	}
	// Without a cursor start just before FromMs; the keyset condition ts > after_ts
	// then means ts >= FromMs.
	after := store.HeartbeatCursor{TsMs: q.FromMs - 1}
	if q.After != nil {
		after = *q.After
	}
	afterSeq, err := toInt64(after.Seq)
	if err != nil {
		return store.HeartbeatPage{}, err
	}

	rows, err := m.q.ListHeartbeats(ctx, metricsdb.ListHeartbeatsParams{
		TenantID:  tenantID,
		MonitorID: q.MonitorID,
		NodeID:    q.NodeID,
		ToMs:      toMs,
		AfterTs:   after.TsMs,
		AfterNode: after.NodeID,
		AfterInc:  after.Incarnation,
		AfterSeq:  afterSeq,
		RowLimit:  int64(limit + 1),
	})
	if err != nil {
		return store.HeartbeatPage{}, mapErr(err)
	}

	page := store.HeartbeatPage{Items: make([]store.Heartbeat, 0, min(len(rows), limit))}
	for i, r := range rows {
		if i == limit {
			last := page.Items[limit-1]
			page.Next = &store.HeartbeatCursor{TsMs: last.TsMs, NodeID: last.NodeID, Incarnation: last.Incarnation, Seq: last.Seq}
			break
		}
		page.Items = append(page.Items, heartbeatFromRow(r))
	}
	return page, nil
}

// ListHeartbeatSamples returns one page of lightweight heartbeat samples
// (omitting message and details_json) for rollups and compaction.
func (m *MetricsStore) ListHeartbeatSamples(ctx context.Context, tenantID string, q store.HeartbeatQuery) (store.HeartbeatPage, error) {
	limit := clampLimit(q.Limit, defaultHeartbeatLimit, maxHeartbeatLimit)
	toMs := q.ToMs
	if toMs == 0 {
		toMs = math.MaxInt64
	}
	after := store.HeartbeatCursor{TsMs: q.FromMs - 1}
	if q.After != nil {
		after = *q.After
	}
	afterSeq, err := toInt64(after.Seq)
	if err != nil {
		return store.HeartbeatPage{}, err
	}

	rows, err := m.q.ListHeartbeatSamples(ctx, metricsdb.ListHeartbeatSamplesParams{
		TenantID:  tenantID,
		MonitorID: q.MonitorID,
		NodeID:    q.NodeID,
		ToMs:      toMs,
		AfterTs:   after.TsMs,
		AfterNode: after.NodeID,
		AfterInc:  after.Incarnation,
		AfterSeq:  afterSeq,
		RowLimit:  int64(limit + 1),
	})
	if err != nil {
		return store.HeartbeatPage{}, mapErr(err)
	}

	page := store.HeartbeatPage{Items: make([]store.Heartbeat, 0, min(len(rows), limit))}
	for i, r := range rows {
		if i == limit {
			last := page.Items[limit-1]
			page.Next = &store.HeartbeatCursor{TsMs: last.TsMs, NodeID: last.NodeID, Incarnation: last.Incarnation, Seq: last.Seq}
			break
		}
		page.Items = append(page.Items, store.Heartbeat{
			NodeID:      r.NodeID,
			Incarnation: r.Incarnation,
			Seq:         uint64(max(r.Seq, 0)),
			TenantID:    tenantID,
			MonitorID:   q.MonitorID,
			TsMs:        r.TsMs,
			Status:      store.CheckStatus(r.Status),
			LatencyMs:   int(r.LatencyMs),
		})
	}
	return page, nil
}

func heartbeatFromRow(r metricsdb.Heartbeat) store.Heartbeat {
	return store.Heartbeat{
		NodeID:      r.NodeID,
		Incarnation: r.Incarnation,
		Seq:         uint64(max(r.Seq, 0)),
		TenantID:    r.TenantID,
		MonitorID:   r.MonitorID,
		TsMs:        r.TsMs,
		Status:      store.CheckStatus(r.Status),
		LatencyMs:   int(r.LatencyMs),
		ErrorClass:  r.ErrorClass,
		Message:     r.Message,
		Details:     []byte(r.DetailsJson),
	}
}

// LatestHeartbeats returns the newest heartbeats of a monitor, newest first.
func (m *MetricsStore) LatestHeartbeats(ctx context.Context, tenantID, monitorID, nodeID string, limit int) ([]store.Heartbeat, error) {
	rows, err := m.q.LatestHeartbeats(ctx, metricsdb.LatestHeartbeatsParams{
		TenantID:  tenantID,
		MonitorID: monitorID,
		NodeID:    nodeID,
		RowLimit:  int64(clampLimit(limit, 1, maxHeartbeatLimit)),
	})
	if err != nil {
		return nil, mapErr(err)
	}
	out := make([]store.Heartbeat, 0, len(rows))
	for _, r := range rows {
		out = append(out, heartbeatFromRow(r))
	}
	return out, nil
}

// latestHeartbeatsByMonitorSQL is LatestHeartbeatsByMonitor's query. It is
// written by hand because sqlc cannot type json_each or recursive CTEs. The ids
// drive one seek each on heartbeats_monitor_ts: the correlated MAX reads a
// single index entry, and the join then reads only the rows at that instant.
// TestLatestHeartbeatsByMonitorPlan guards this plan.
const latestHeartbeatsByMonitorSQL = `
WITH ids AS (SELECT value AS monitor_id FROM json_each(?)),
newest AS (
    SELECT ids.monitor_id AS monitor_id,
           (SELECT MAX(l.ts_ms) FROM heartbeats AS l
            WHERE l.monitor_id = ids.monitor_id AND l.tenant_id = ?) AS ts_ms
    FROM ids
)
SELECT h.node_id, h.incarnation, h.seq, h.tenant_id, h.monitor_id, h.ts_ms, h.status,
       h.latency_ms, h.error_class, h.message, h.details_json
FROM newest AS n
JOIN heartbeats AS h ON h.monitor_id = n.monitor_id AND h.ts_ms = n.ts_ms
WHERE h.tenant_id = ?`

// LatestHeartbeatsByMonitor returns the newest heartbeat of each listed monitor
// over all nodes, in one query. Rows that share the newest instant are resolved
// by the highest seq, as LatestHeartbeats orders them.
func (m *MetricsStore) LatestHeartbeatsByMonitor(ctx context.Context, tenantID string, monitorIDs []string) (map[string]store.Heartbeat, error) {
	out := make(map[string]store.Heartbeat, len(monitorIDs))
	if len(monitorIDs) == 0 {
		return out, nil
	}
	ids, err := json.Marshal(monitorIDs)
	if err != nil {
		return nil, fmt.Errorf("latest heartbeats: monitor IDs: %w", err)
	}
	rows, err := m.db.reader.QueryContext(ctx, latestHeartbeatsByMonitorSQL, string(ids), tenantID, tenantID)
	if err != nil {
		return nil, mapErr(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var r metricsdb.Heartbeat
		if err := rows.Scan(&r.NodeID, &r.Incarnation, &r.Seq, &r.TenantID, &r.MonitorID, &r.TsMs, &r.Status,
			&r.LatencyMs, &r.ErrorClass, &r.Message, &r.DetailsJson); err != nil {
			return nil, mapErr(err)
		}
		hb := heartbeatFromRow(r)
		if cur, ok := out[hb.MonitorID]; !ok || hb.TsMs > cur.TsMs || (hb.TsMs == cur.TsMs && hb.Seq > cur.Seq) {
			out[hb.MonitorID] = hb
		}
	}
	if err := rows.Err(); err != nil {
		return nil, mapErr(err)
	}
	return out, nil
}

// DeleteHeartbeatsBefore deletes one batch of heartbeats older than beforeMs.
func (m *MetricsStore) DeleteHeartbeatsBefore(ctx context.Context, beforeMs int64, batchSize int) (int64, error) {
	if batchSize <= 0 {
		return 0, errors.New("delete heartbeats: batch size must be positive")
	}
	n, err := metricsdb.New(m.db.writer).DeleteHeartbeatsBefore(ctx, metricsdb.DeleteHeartbeatsBeforeParams{
		BeforeMs:  beforeMs,
		BatchSize: int64(batchSize),
	})
	if err != nil {
		return 0, fmt.Errorf("delete heartbeats: %w", mapErr(err))
	}
	return n, nil
}

// MinSeq returns the lowest stored seq of the stream, or 0 if empty.
func (m *MetricsStore) MinSeq(ctx context.Context, nodeID, incarnation string) (uint64, error) {
	seq, err := m.q.MinSeq(ctx, metricsdb.MinSeqParams{NodeID: nodeID, Incarnation: incarnation})
	if err != nil {
		return 0, mapErr(err)
	}
	return uint64(max(seq, 0)), nil
}

// UnackedStats returns the count of heartbeats with seq > afterSeq and the
// oldest timestamp in milliseconds (0 if count is 0).
func (m *MetricsStore) UnackedStats(ctx context.Context, nodeID, incarnation string, afterSeq uint64) (uint64, int64, error) {
	after, err := toInt64(afterSeq)
	if err != nil {
		return 0, 0, err
	}
	row, err := m.q.UnackedStats(ctx, metricsdb.UnackedStatsParams{
		NodeID:      nodeID,
		Incarnation: incarnation,
		AfterSeq:    after,
	})
	if err != nil {
		return 0, 0, mapErr(err)
	}
	return uint64(max(row.UnackedCount, 0)), row.OldestTsMs, nil
}

// DeleteStreamHeartbeatsUpTo deletes up to limit heartbeats of the stream with
// seq <= maxSeq, in ascending seq order.
func (m *MetricsStore) DeleteStreamHeartbeatsUpTo(ctx context.Context, nodeID, incarnation string, maxSeq uint64, limit int) (int64, error) {
	if limit <= 0 {
		return 0, errors.New("delete stream heartbeats: limit must be positive")
	}
	maxS, err := toInt64(maxSeq)
	if err != nil {
		return 0, err
	}
	n, err := metricsdb.New(m.db.writer).DeleteStreamHeartbeatsUpTo(ctx, metricsdb.DeleteStreamHeartbeatsUpToParams{
		NodeID:      nodeID,
		Incarnation: incarnation,
		MaxSeq:      maxS,
		RowLimit:    int64(limit),
	})
	if err != nil {
		return 0, fmt.Errorf("delete stream heartbeats up to %d: %w", maxSeq, mapErr(err))
	}
	return n, nil
}

const (
	deleteStreamSeqsSQL = `DELETE FROM heartbeats WHERE node_id = ? AND incarnation = ? AND seq IN (SELECT value FROM json_each(?))`

	largestBufferTenantSQL = `
SELECT tenant_id FROM heartbeats
WHERE node_id = ? AND incarnation = ?
GROUP BY tenant_id
ORDER BY SUM(LENGTH(details_json) + LENGTH(message) + 64) DESC, tenant_id ASC
LIMIT 1`

	oldestTenantStreamSeqsSQL = `
SELECT seq FROM heartbeats
WHERE node_id = ? AND incarnation = ? AND tenant_id = ?
ORDER BY seq ASC
LIMIT ?`
)

// DeleteStreamHeartbeatsOlderThan deletes up to limit unacked heartbeats
// (seq > afterSeq) with ts_ms < beforeMs and returns the number deleted and
// the highest deleted seq.
func (m *MetricsStore) DeleteStreamHeartbeatsOlderThan(ctx context.Context, nodeID, incarnation string, afterSeq uint64, beforeMs int64, limit int) (int64, uint64, error) {
	if limit <= 0 {
		return 0, 0, errors.New("delete stream heartbeats: limit must be positive")
	}
	after, err := toInt64(afterSeq)
	if err != nil {
		return 0, 0, err
	}
	tx, err := m.db.writer.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, fmt.Errorf("begin delete older heartbeats: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	q := metricsdb.New(tx)
	seqs, err := q.ListStreamSeqsOlderThan(ctx, metricsdb.ListStreamSeqsOlderThanParams{
		NodeID:      nodeID,
		Incarnation: incarnation,
		AfterSeq:    after,
		BeforeMs:    beforeMs,
		RowLimit:    int64(limit),
	})
	if err != nil {
		return 0, 0, fmt.Errorf("list older heartbeats: %w", mapErr(err))
	}
	if len(seqs) == 0 {
		return 0, 0, nil
	}
	payload, err := json.Marshal(seqs)
	if err != nil {
		return 0, 0, fmt.Errorf("encode seqs: %w", err)
	}
	res, err := tx.ExecContext(ctx, deleteStreamSeqsSQL, nodeID, incarnation, string(payload))
	if err != nil {
		return 0, 0, fmt.Errorf("delete older heartbeats: %w", mapErr(err))
	}
	deleted, _ := res.RowsAffected()
	if err := tx.Commit(); err != nil {
		return 0, 0, fmt.Errorf("commit delete older heartbeats: %w", err)
	}
	var maxSeq uint64
	for _, s := range seqs {
		if s > 0 && uint64(s) > maxSeq {
			maxSeq = uint64(s)
		}
	}
	return deleted, maxSeq, nil
}

// DeleteOldestStreamHeartbeats evicts up to limit oldest heartbeats from the
// tenant consuming the most buffer space (audit #146, #147), returning total
// deleted, how many had seq > ackedSeq, and the highest safe unacked seq
// deleted (clamped below any surviving row's seq so lost_below never skips
// another tenant's heartbeats).
func (m *MetricsStore) DeleteOldestStreamHeartbeats(ctx context.Context, nodeID, incarnation string, ackedSeq uint64, limit int) (int64, int64, uint64, error) {
	if limit <= 0 {
		return 0, 0, 0, errors.New("delete oldest heartbeats: limit must be positive")
	}
	tx, err := m.db.writer.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("begin delete oldest heartbeats: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	seqs, found, err := oldestLargestTenantSeqs(ctx, tx, nodeID, incarnation, limit)
	if err != nil || !found {
		return 0, 0, 0, err
	}
	deleted, remainingMinSeq, err := deleteStreamSeqs(ctx, tx, nodeID, incarnation, seqs)
	if err != nil {
		return 0, 0, 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, 0, fmt.Errorf("commit delete oldest heartbeats: %w", err)
	}
	unackedDeleted, maxUnacked := summarizeUnackedDeleted(seqs, ackedSeq, remainingMinSeq)
	return deleted, unackedDeleted, maxUnacked, nil
}

func oldestLargestTenantSeqs(ctx context.Context, tx *sql.Tx, nodeID, incarnation string, limit int) ([]int64, bool, error) {
	var tenantID string
	err := tx.QueryRowContext(ctx, largestBufferTenantSQL, nodeID, incarnation).Scan(&tenantID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("find largest buffer tenant: %w", mapErr(err))
	}
	rows, err := tx.QueryContext(ctx, oldestTenantStreamSeqsSQL, nodeID, incarnation, tenantID, int64(limit))
	if err != nil {
		return nil, false, fmt.Errorf("list oldest heartbeats: %w", mapErr(err))
	}
	defer func() { _ = rows.Close() }()
	var seqs []int64
	for rows.Next() {
		var seq int64
		if err := rows.Scan(&seq); err != nil {
			return nil, false, fmt.Errorf("scan oldest heartbeat seq: %w", mapErr(err))
		}
		seqs = append(seqs, seq)
	}
	if err := rows.Err(); err != nil {
		return nil, false, fmt.Errorf("iterate oldest heartbeat seqs: %w", mapErr(err))
	}
	return seqs, len(seqs) > 0, nil
}

func deleteStreamSeqs(ctx context.Context, tx *sql.Tx, nodeID, incarnation string, seqs []int64) (int64, int64, error) {
	payload, err := json.Marshal(seqs)
	if err != nil {
		return 0, 0, fmt.Errorf("encode seqs: %w", err)
	}
	res, err := tx.ExecContext(ctx, deleteStreamSeqsSQL, nodeID, incarnation, string(payload))
	if err != nil {
		return 0, 0, fmt.Errorf("delete oldest heartbeats: %w", mapErr(err))
	}
	deleted, _ := res.RowsAffected()
	remainingMinSeq, err := metricsdb.New(tx).MinSeq(ctx, metricsdb.MinSeqParams{NodeID: nodeID, Incarnation: incarnation})
	if err != nil {
		return 0, 0, fmt.Errorf("read remaining min seq: %w", mapErr(err))
	}
	return deleted, remainingMinSeq, nil
}

func summarizeUnackedDeleted(seqs []int64, ackedSeq uint64, remainingMinSeq int64) (int64, uint64) {
	var unackedDeleted int64
	var maxUnacked uint64
	for _, s := range seqs {
		if s > 0 && uint64(s) > ackedSeq {
			unackedDeleted++
			if uint64(s) > maxUnacked {
				maxUnacked = uint64(s)
			}
		}
	}
	if remainingMinSeq > 0 && maxUnacked >= uint64(remainingMinSeq) {
		maxUnacked = uint64(remainingMinSeq) - 1
	}
	return unackedDeleted, maxUnacked
}

// DBSizeBytes returns the allocated database size in bytes (page_count * page_size).
func (m *MetricsStore) DBSizeBytes(ctx context.Context) (int64, error) {
	var pageCount, pageSize int64
	if err := m.db.reader.QueryRowContext(ctx, "PRAGMA page_count").Scan(&pageCount); err != nil {
		return 0, fmt.Errorf("read page_count: %w", mapErr(err))
	}
	if err := m.db.reader.QueryRowContext(ctx, "PRAGMA page_size").Scan(&pageSize); err != nil {
		return 0, fmt.Errorf("read page_size: %w", mapErr(err))
	}
	return pageCount * pageSize, nil
}

// IncrementalVacuum returns up to pages free pages to the filesystem (0 = all).
func (m *MetricsStore) IncrementalVacuum(ctx context.Context, pages int) error {
	return m.db.IncrementalVacuum(ctx, pages)
}
