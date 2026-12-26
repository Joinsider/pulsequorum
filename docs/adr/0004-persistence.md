# ADR 0004: Persistence layer (SQLite, schema, migrations, repository)

|                 |                                                                                                              |
|-----------------|--------------------------------------------------------------------------------------------------------------|
| **Status**      | Accepted                                                                                                     |
| **Date**        | 2026-10-19                                                                                                   |
| **Decider**     | Project owner                                                                                                     |
| **References**  | FA-TEN-01, FA-UPT-02..06, FA-NODE-06, NFA-PORT-03, NFA-MNT-04, PF-22..24, PF-35, PF-36, O-07, E10, Concept 6 |

## Context

Each voter keeps class-A data (materialized via Raft) and class-B data (heartbeats, up to ~13 million rows/day at
20-s intervals) locally in SQLite, CGO-free. PostgreSQL will be added later. Researched pitfalls: `SQLITE_BUSY` with
multiple writing pool connections, silently ignored DSN pragmas, growing files despite deletions, WAL growth due to long
read transactions, duplicate maintenance effort with `sqlc` for two dialects. Uptime Kuma became slow from ~500 monitors
due to full scans.

## Options

### Driver

- **A1: `modernc.org/sqlite`** (BSD-3, pure Go, transpiled C) – chosen in the concept, widely used;
  write performance in benchmarks below `mattn` (CGO).
- **A2: `ncruces/go-sqlite3`** (MIT, SQLite as WASM via wazero) – CGO-free, active; performance varies by benchmark.
- **A3: `mattn/go-sqlite3`** – fast, but CGO → contradicts a static multi-arch build.

### Data split

- **B1: One database file** for everything.
- **B2: Two files:** `state.db` (class A, written only by the Raft FSM) and `metrics.db` (class B).

### Query layer

- **C1: `sqlc` + `goose`** (concept) – type-safe, SQL remains visible; separate query files for PostgreSQL.
- **C2: Hand-written `database/sql`** – flexible, more boilerplate, no compile-time checking.
- **C3: ORM (GORM, ent)** – hides SQL, hard to optimize for time series.

## Decision

**A1 + B2 + C1**, subject to the SQLite spike (AP-0.15): if `ncruces` is more than a factor of 2 better in the heartbeat
benchmark (batch insert, range query, retention), a supplementary ADR follows.

**Connections and pragmas**

- One **write handle** per file (`SetMaxOpenConns(1)`, `_txlock=immediate`) and one **read handle** (pool, `mode=ro`,
  max. 8 connections).
- Pragmas via the DSN (`_pragma=journal_mode(WAL)`, `busy_timeout(5000)`, `synchronous(NORMAL)`, `foreign_keys(1)`,
  `journal_size_limit(67108864)`); a **startup self-test** reads the effective values back on every new connection and
  aborts on a deviation (FA-NODE-06).
- `auto_vacuum=INCREMENTAL` is set in the first migration (before the tables are created).
- Read transactions are short; streams (WebSocket, export) read page by page, never with an open cursor for a long time.
  Periodic `wal_checkpoint(TRUNCATE)`; WAL size as a metric.

**Two files (B2)**

- `state.db`: only the FSM writes; Raft snapshot = `VACUUM INTO` of this file (ADR 0005). Infrequent write accesses,
  `synchronous(FULL)`.
- `metrics.db`: heartbeats, latency minutes, rollups. Batch inserts (up to 500 rows or 1 s), retention in batches of ≤
  5,000 rows with `incremental_vacuum` afterwards.
- Queries that need both files are merged in the service layer (no `ATTACH` in the hot path).

**Schema rules (portable to PostgreSQL)**

- Timestamps `INTEGER` UTC milliseconds (`BIGINT` in PostgreSQL), booleans `INTEGER 0/1`, IDs as text (UUIDv7), JSON
  as `TEXT` (in PostgreSQL `JSONB` only in engine-specific queries).
- Heartbeats: `PRIMARY KEY (node_id, incarnation, seq)`, index `(monitor_id, ts_ms)`, index `(ts_ms)`; `WITHOUT ROWID`
  is measured in the spike.
- Every tenant-related table has `tenant_id NOT NULL`.

**Repository**

- Interfaces in `internal/store` (e.g. `MonitorRepo.Get(ctx, tenantID, id)`), implementations in
  `internal/store/sqlite` (later `internal/store/postgres`).
- The tenant ID is a mandatory parameter of every tenant-related method; a generic isolation test calls every method
  with a foreign tenant ID.
- `sqlc` has its own query directory per engine (`internal/store/sqlite/queries`, `…/postgres/queries`); generated code
  is checked in and checked for currency in CI.
- **Shared integration test suite** (`internal/store/storetest`), which runs against every implementation.

**Migrations**

- `goose` with embedded SQL migrations per file and engine; each node migrates its local files itself at startup
  (deterministic, independent of Raft).
- Expand/contract only: columns are never renamed or deleted in the same release in which their replacement is
  introduced (NFA-MNT-04).

## Consequences

- Positive: No busy errors by design, small Raft snapshots, separate maintenance of configuration and measurement data,
  PostgreSQL path prepared.
- Negative: Queries for PostgreSQL must be maintained twice (deliberately only in P5); two files mean two migration
  paths.
- Follow-up work: SQLite spike (AP-0.15), separate ADR for the PostgreSQL backend including partitioning and
  lease-based leader election (P5).

## Approval

| Date       | Status   | By       | Note                                      |
|------------|----------|----------|-------------------------------------------|
| 2026-10-19 | Proposed | Claude   |                                           |
| 2026-10-19 | Accepted | Project owner | confirmed in chat for all ADRs 0001–0011 |
