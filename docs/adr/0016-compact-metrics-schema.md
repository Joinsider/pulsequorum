# ADR 0016: Compact Schema for Latency Minutes and Rollups

|                 |                                                              |
|-----------------|--------------------------------------------------------------|
| **Status**      | Accepted                                                     |
| **Date**        | 2026-10-22                                                   |
| **Decider**     | Project owner                                                     |
| **References**  | AS-10, FA-UPT-03..06, NFA-PERF-03, PF-23, ADR 0004, ADR 0013 |

## Context

During the load test for AP-1.15, the storage size of `metrics.db` was measured with generated data (`test/load/gendata`, 50
monitors, 10 days, 60-s interval, consolidation on; measurement via `dbstat`):

| Table incl. indexes                                                       | Rows    | Bytes per row  |
|---------------------------------------------------------------------------|---------|----------------|
| `latency_minutes` (table 62 MB, PK index 57 MB, index `minute_ms` 9 MB)   | 573,826 | **224**        |
| `heartbeats` (raw, last 48 h)                                             | 148,556 | 320            |
| `uptime_rollups`                                                          | 25,000  | ≈ 210          |

Extrapolated to AS-10 (1,000 monitors at 60 s, 30 days, one node):

- Latency minutes: 1,000 × 28 days × 1,440 ≈ 40 million rows × 224 B ≈ **9 GB**
- Raw data 48 h: 2.9 million rows × 320 B ≈ 0.9 GB
- Hourly rollups 30 days: ≈ 0.3 GB (after the default retention of 365 days ≈ 3.7 GB)

Total ≈ **10 GB**. AS-10 requires ≤ 4 GB per voter. The requirement is not achievable with the current schema.

Causes:

1. At a 60-s interval, consolidation (FA-UPT-04) produces exactly one minute row per heartbeat – it consolidates nothing, it
   only moves data.
2. Each row carries `tenant_id`, `monitor_id` and `node_id` as UUID text (36 bytes each), in the table B-tree **and** in the
   primary-key index (table with `rowid` plus `sqlite_autoindex`), plus a third index on `minute_ms` for retention.
3. `avg_ms`/`p95_ms` are `REAL` (8 bytes), although integer milliseconds are sufficient.

## Options

### Option A: Compact schema (series key, WITHOUT ROWID, integers)

- New table `series(id INTEGER PRIMARY KEY, tenant_id, monitor_id, node_id, UNIQUE(monitor_id, node_id))` in
  `metrics.db`; `latency_minutes` and `uptime_rollups` reference `series_id` (integer, 1–3 bytes) instead of three UUID
  texts. Tenant separation remains: every query first resolves `(tenant_id, monitor_id)` → `series_id`; the repository
  methods continue to receive the tenant ID explicitly.
- `WITHOUT ROWID` with primary key `(series_id, minute_ms)` or `(series_id, bucket, start_ms)`: the data is stored only once
  in the B-tree.
- Latencies as `INTEGER` (ms), counters as `INTEGER`.
- Retention without its own time index: deletion per series via the primary key (`series_id = ? AND minute_ms < ?`) in
  batches (FA-UPT-06 remains fulfilled).
- Estimated ≈ 40–50 B per minute row → AS-10 ≈ 1.8 GB minutes + 0.9 GB raw data + 0.1 GB rollups ≈ **2.8 GB**; rollups
  after one year ≈ 1 GB.
- Pros: Meets AS-10 without compromises on resolution and retention (FA-UPT-04/05 unchanged). Queries become rather faster
  (smaller pages, less I/O).
- Cons: Migration of `metrics.db` (re-create tables and copy over; before 1.0 not critical). Series IDs are node-local and
  must never be replicated (rollups are computed per voter anyway; FA-UPT-03 compares contents, not IDs). One more level of
  indirection in the code.

### Option B: Tiered resolution

Minute values for 7 days, then 5-minute values up to 30 days.

- Pros: Fewer rows (≈ 17 million instead of 40 million).
- Cons: Changes FA-UPT-04/05 (requirements specification); with the current schema ≈ 3.7 GB + raw data – alone not enough for
  4 GB. Additional consolidation step.

### Option C: Shorter retention of minute values (e.g., 7 days, then only hourly rollups)

- Pros: Simple.
- Cons: Changes FA-UPT-05; latency histories older than 7 days only hourly.

### Option D: Raise the AS-10 limit

- Cons: Contradicts the goal of small VPS nodes (requirements specification ch. 3); only shifts the problem (rollups keep
  growing over a year).

## Decision

Proposed: **Option A.** It fixes the cause (storage format) without changing the functional requirements, and creates
headroom for several nodes per monitor (P2: heartbeats of all nodes are replicated, one series per node). Option B remains
possible as a later, configurable addition if larger installations need it.

Not part of this ADR: the schema of `heartbeats`. It carries the replication key `(node_id, incarnation, seq)` (FA-REP-01,
ADR 0006); raw data is consolidated after 48 h, and its share (≈ 0.9 GB at AS-10) is tolerable. A slimming there will be
considered with heartbeat replication (AP-2.4).

## Consequences

- Positive: AS-10 achievable (estimate ≈ 2.8 GB); smaller file, faster queries, shorter retention runs.
- Negative / risks: Migration of existing `metrics.db` (copying over; for large installations minutes; acceptable before
  release 1.0); the estimate must be confirmed with `gendata` before AS-10 is accepted.
- Follow-up work (as AP-1.17, after acceptance):
    - Migration `metrics/00003`: `series`, new `latency_minutes`/`uptime_rollups` (WITHOUT ROWID, integers), copying over,
      drop old tables, `incremental_vacuum`.
    - Store: series resolution with cache, adaptation of `CompactHeartbeats`, `PutRollups`, `ListRollups`, retention; shared
      store test suite incl. tenant isolation.
    - Measure AS-10 again (`gendata` 1,000 × 30 days, retention run, API p95).

## Approval

| Date       | Status   | By       | Note              |
|------------|----------|----------|-------------------|
| 2026-10-22 | Proposed | Claude   |                   |
| 2026-10-22 | Accepted | Project owner | confirmed in chat |
