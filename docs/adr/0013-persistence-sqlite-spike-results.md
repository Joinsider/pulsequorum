# ADR 0013: Persistence – Results of the SQLite Spike

|                 |                                                                                                                                                                                                       |
|-----------------|-------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| **Status**      | Accepted                                                                                                                                                                                              |
| **Date**        | 2026-10-19                                                                                                                                                                                            |
| **Decider**     | Project owner                                                                                                                                                                                              |
| **References**  | Supplements ADR 0004 (closes O-07) · [Spike AP-0.15](../../spikes/sqlite/README.md), [Measurements](../../spikes/sqlite/RESULTS.md) · ADR 0012 (Part C) · FA-NODE-06, FA-UPT-06, NFA-PERF-01/03, PF-22..24 |

## Context

ADR 0004 chose `modernc.org/sqlite`, subject to a benchmark: if `ncruces/go-sqlite3` is **more than a factor of 2 better**
under heartbeat load, a supplementing ADR follows. Spike AP-0.15 measured both drivers with the setup from ADR 0004 (WAL, one
write handle with `_txlock=immediate`, read pool with 8 connections, `auto_vacuum=INCREMENTAL`, batch inserts of 500 rows
each, retention in batches of 5,000 rows each). Data volumes: 2 h (1.08 million rows) and 12 h (6.48 million rows) with
1,000 monitors, 3 nodes, 20-s interval. Single runs on a notebook (Apple M4 Pro); the figures are guideline values, not
acceptance values.

### Measurement Results (12 h, table with rowid)

| Metric                                        | modernc         | ncruces         | Factor            |
|-----------------------------------------------|-----------------|-----------------|-------------------|
| Batch insert (without readers)                | 25,400 rows/s   | 32,300 rows/s   | 1.3×              |
| Writes under full load (8 readers without pause) | 12,700 rows/s | 37,700 rows/s  | 3.0×              |
| Readers p50 / p95 (24-h range query, full load) | 102 / 168 ms  | 51 / 66 ms      | 2.0× / 2.5×       |
| Readers p50 / p95 (100 ms pause, 2 h)         | 18 / 31 ms      | 3.8 / 13 ms     | 4.8× / 2.4×       |
| Max. WAL under full load                      | 1.4 GB          | 4.1 GB          | 0.3× (worse)      |
| Retention, 3.24 million rows total            | 30.5 s          | 34.5 s          | 0.9×              |
| Retention batch p95 / max                     | 52 / 65 ms      | 61 / 90 ms      | 0.9×              |
| DB size per 1 million rows                    | 122 MB          | 122 MB          | 1.0×              |
| `SQLITE_BUSY`                                 | 0               | 0               | –                 |

Further findings:

1. **Pragma order:** If `journal_mode(WAL)` comes before `auto_vacuum(INCREMENTAL)` in the DSN, `ncruces` keeps
   `auto_vacuum=0`. `modernc` tolerates the order. The pragma self-test from ADR 0004 detected this.
2. **`journal_size_limit`** is a connection setting and is `-1` on read connections.
3. **WAL growth (PF-24 confirmed):** With eight readers without pause, overlapping read transactions prevent each other
   from resetting the WAL (1.3–4.1 GB). With a 100 ms pause between queries, the WAL stays at 10–13 MB.
4. **Insert throughput decreases with database size**, presumably because of the default page cache (2 MB); not
   measured.
5. **Outliers:** Individual load transactions took up to 4.7 s (p95 stable at about 30 ms); one retention batch took 538
   ms. Cause unclear, not reproduced.
6. Retention with `incremental_vacuum` releases the space completely (freelist 0 afterwards); the cross-compile for
   `linux/arm64` without CGO works with both drivers.

### Classification

The requirement is far below both drivers: 1,000 monitors at 20 s on 3 nodes produce about **150 heartbeat rows/s**,
that is, less than 1% of the measured write throughput under full load. According to ADR 0004 and NFA-PERF-03, the
dashboards read from rollups, not from raw heartbeats; the measured full load (eight readers continuously querying 24-h
raw ranges) is an extreme case. `ncruces` is about twice as fast for reading but produces a three times larger WAL under
full load. The threshold from ADR 0004 is reached only for individual metrics.

## Options

### Option A: Stay with `modernc.org/sqlite`

- Pros: Most widely used CGO-free solution, no change to ADR 0004, smaller WAL under load; performance is sufficient by a
  wide margin.
- Cons: Read access is about half as fast as with `ncruces`.

### Option B: Switch to `ncruces/go-sqlite3`

- Pros: About 2× faster read access, about 3× more write throughput under full load.
- Cons: Significantly larger WAL under load; pragma order more sensitive; smaller user base; the advantage is not needed
  at our load.

## Decision

**C1 – Driver: Option A, `modernc.org/sqlite` stays (O-07 closed).** The driver remains encapsulated behind the repository
layer, so that a later change affects only `internal/store/sqlite`. **Re-evaluation** if the load test in AP-1.15 misses
NFA-PERF-01 or NFA-PERF-03; then a supplementing ADR with measurements on server hardware.

**C2 – Table variant: rowid.** Heartbeats are created as a normal table with `PRIMARY KEY (node_id, incarnation, seq)`,
**not** `WITHOUT ROWID`: about 4.5% smaller, faster range queries under load, and no consistent advantage of the
alternative for inserts and retention. Retention deletes via `rowid` in batches.

**C3 – Pragma order and self-test.** In the DSN, `auto_vacuum` comes **before** `journal_mode`. The startup self-test
(FA-NODE-06) checks `journal_mode`, `busy_timeout`, `synchronous`, `foreign_keys` and `auto_vacuum` on every connection,
and `journal_size_limit` only on the write handle.

**C4 – Protection against WAL growth** (specifies ADR 0004, PF-24):

- Read transactions on `metrics.db` are short; the API's raw heartbeat queries are paginated and limited to a time range
  (see `limit` ≤ 5,000 in the OpenAPI contract). Uptime and latency views read from rollups or minute aggregates.
- The read pool of `metrics.db` is limited to **4** connections (instead of 8) so that gaps arise for checkpoints.
- A background job periodically (default: every 60 s) runs `wal_checkpoint(TRUNCATE)` and logs if it does not fully
  succeed.
- The WAL size is a metric; from 512 MB there is a system alert (FA-OBS-01).

**C5 – Page cache.** `cache_size` is made configurable for the write handle of `metrics.db` (default 64 MB); the effect
is measured in load test AP-1.15, and the default is adjusted if necessary.

**C6 – Investigate outliers.** Load test AP-1.15 measures the maximum write transaction duration separately. First
hypothesis: the automatic WAL checkpoint runs in the writer's commit path. If this is confirmed, `wal_autocheckpoint` is
disabled on the write handle and only the background job from C4 performs checkpoints.

## Consequences

- Positive: ADR 0004 remains unchanged on the driver question; the measurements show sufficient headroom (factor > 80 for
  writes); concrete measures against WAL growth and for the self-test.
- Negative: Read access is slower than `ncruces` could be; this is uncritical for rollup-based views but will be checked
  in the load test.
- Follow-up work after acceptance: C2–C5 in AP-1.1, AP-1.9 and AP-3.6; C1 and C6 in load test AP-1.15.
- Limits of the spike: notebook instead of server, single runs, no 2-day data volume (26 million rows only extrapolated),
  no long-term run with repeated retention.

## Approval

| Date       | Status   | By       | Note              |
|------------|----------|----------|-------------------|
| 2026-10-19 | Proposed | Claude   |                   |
| 2026-10-19 | Accepted | Project owner | confirmed in chat |
