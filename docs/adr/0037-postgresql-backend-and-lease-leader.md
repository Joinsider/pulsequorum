# ADR 0037: PostgreSQL Backend and Lease-Based Leader Election

|                 |                                                                                                                                                                                                                                                              |
|-----------------|--------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| **Status** | Accepted |
| **Date**       | 2026-11-19                                                                                                                                                                                                                                                   |
| **Decider** | Project owner                                                                                                                                                                                                                                                     |
| **References**       | Z-S-01, Z-S-04, NFA-PORT-03, NFA-MNT-04, NFA-REL-02, FA-CLU-05/06/07, FA-NODE-04, FA-REP-01..05, FA-ALR-03/10, FA-UPT-03..07, FA-PRB-03, PF-04, PF-35, R-03 · Concept 3, 6.3, E8, E10 · ADR 0004, 0005, 0012, 0013, 0016, 0017, 0018, 0021, 0024, 0025, 0033 |

## Context

E10 provides, in addition to the standard (SQLite + Raft per voter), an optional PostgreSQL backend. Concept 6.3 describes it
as follows: shared tables in PostgreSQL, heartbeats written directly to PostgreSQL, leader election via a lease in PostgreSQL,
high availability of the data provided by the database (Patroni, managed DB). The target audience is commercial hosting, very many
monitors, and existing DB infrastructure. ADR 0004 announced its own ADR "incl. partitioning and lease-based
leader election" for this. The requirements specification calls for a repository interface with the backends
`embedded` and `postgres` and a shared integration test suite (NFA-PORT-03, PF-35). It is configured via
`STORAGE_BACKEND=embedded|postgres` and `DATABASE_URL`; PostgreSQL ≥ 16 is supported.

**What the code currently assumes** (status after P4):

- `store.State` (about 100 methods) and `store.Metrics` (about 30 methods) are cleanly separated. The shared suite
  `internal/store/storetest` (about 3,500 lines, incl. tenant isolation), however, only runs against
  `internal/store/sqlite`. sqlc generates `statedb` and `metricsdb` from about 930 lines of SQLite SQL. goose migrates both
  files (18 + 6 migrations).
- Class A write access runs **only** via `cluster.Node.Apply` → Raft log → `FSM.Apply` → `State.Update(tx)`. The logic is in
  `applyPayload(ctx, tx, cmd)` and depends only on `store.StateTx`, not on Raft. The FSM writes deduplication, `applied_index`,
  `command_level`, `last_issued_at` and the audit in the same transaction.
- Leader tasks are wired via a function `IsLeader func() bool`: aggregator, dispatcher, flapping, maintenance, system alerts,
  gap job, reconciliation from degraded mode, self-health, keys, audit prune,
  configuration migration. Raft-specific, by contrast, are `clusterhost` and `membership` (join, promotion, `Members`),
  node health from Raft heartbeats (`OnHeartbeat`), `OnPeerResumed` → anti-entropy, snapshots, the checkpoint fingerprint (ADR 0025), and the recovery CLI (ADR 0019).
- Class B lives in `metrics.db` on each voter and is replicated (ADR 0006, AP-2.4). Rollups, compaction, retention and
  purge run **on every** voter over its local data.
- `StateEvent`s (status changes, incidents) and the signal `FSM.Changes()` arise on every node when the log is applied. The WebSocket
  hub and `scheduler.Reconcile` depend on them.

**Researched pitfalls:**

- **Session advisory locks** (`pg_advisory_lock`) belong to one connection. With PgBouncer in transaction pooling mode
  they do not work according to the PgBouncer documentation: locks remain stuck or end up with foreign clients. A half-open
  TCP connection holds the lock until the server detects it; without `tcp_keepalives_*` or `idle_session_timeout` this
  can take hours. The holder only notices a loss at its next query. There is no fencing token.
  `pg_advisory_xact_lock`, by contrast, is bound to the transaction and works with any pooling.
- **Lease without fencing** is unsafe: a process that pauses (GC, VM stall) keeps writing after its lease has expired.
  The remedy is a monotonically increasing token (epoch) that every protected write operation checks in the same
  transaction (Kleppmann, "How to do distributed locking").
- **Clocks:** If a lease expires according to the nodes' clocks, it is unsafe under clock skew (ADR 0020). The expiry time
  must therefore come from **one** clock, the database clock (`clock_timestamp()`). The holder measures its deadline with
  its own monotonic clock, starting from the *beginning* of the last successful renewal.
- **goose:** Several voters start simultaneously against the same database. goose's session locker requires
  session affinity. Since v3.26 there is `lock.NewPostgresTableLocker` (lease table with heartbeat, without
  session affinity); the project uses v3.30.1.
- **sqlc:** Engines cannot be mixed in one query file (`?` vs. `$1`, `sqlc.slice` vs.
  `= ANY($1::text[])`, `MAX(a, b)` vs. `GREATEST`). Each engine gets its own packages and types (PF-35). With
  `sql_package: pgx/v5`, nullable columns become `pgtype.*` instead of `sql.Null*`.
- **Portability:** `LIKE` is case-insensitive for ASCII in SQLite, but not in PostgreSQL (→ `ILIKE` with escaping).
  `ORDER BY` on text sorts in PostgreSQL according to the database's locale. Keyset paging over text IDs therefore needs
  `COLLATE "C"`, otherwise the order deviates from SQLite. `BLOB` becomes `BYTEA`. Timestamps as `BIGINT` ms and
  booleans as `INTEGER 0/1` remain portable (requirements specification 7.2); `timestamptz` and `boolean` would share the
  common mapping code. Partitioned tables need the partition key in the primary key.
- **pgx v5** (MIT) is the standard driver; `pgxpool` provides `CopyFrom` for batch inserts, and `pgx/v5/stdlib` supplies
  a `*sql.DB` for goose.
- **Test environment:** `testcontainers-go` (MIT) requires Docker or a Podman socket. `fergusstrange/embedded-postgres`
  (MIT) downloads PostgreSQL binaries (zonky, Apache-2.0) from Maven at test time. Both are an additional dependency. GitHub Actions offers service containers without a new Go dependency.

## Options

### Question 1 – Operating model

#### Option 1A: Raft remains for consensus, PostgreSQL is only storage

All voters continue to run Raft. The FSM writes not to SQLite but to the shared database, and only the
first node that applies an index actually writes
(`UPDATE fsm_meta SET applied_index … WHERE applied_index < $1`).

- Pros: Leader election, membership, feature gates and degraded mode remain unchanged.
- Cons: Two availability conditions (Raft quorum **and** database) instead of one. The HA of the database brings
  nothing, because the quorum still requires 3 voters. Snapshots, restore and fingerprint make no sense with a shared
  copy. This contradicts Concept 6.3.

#### Option 1B: Hybrid – Raft + SQLite for class A, PostgreSQL only for class B

Configuration and state remain as today. Only heartbeats, minutes and rollups lie together in PostgreSQL; heartbeat
replication is dropped.

- Pros: Smallest scope. FSM, determinism, membership, PKI and recovery remain untouched, and the actual volume problem
  (Concept 17: "from several thousand monitors") is solved.
- Cons: Voters remain stateful (volumes for `raft/` and `state.db`), and the Raft quorum remains necessary. This is
  not the model from Concept 6.3, and operators with a managed DB do not gain simpler HA. A third operating mode
  emerges that must be tested.

#### Option 1C: PostgreSQL replaces Raft (lease leader, shared state)

In `postgres` mode no Raft runs. Classes A and B lie in PostgreSQL, and leader election runs via a lease in the
database. The voters are stateless apart from a small local buffer.

- Pros: Corresponds to Concept 6.3 and E10. The database is the only availability condition: a single voter
  remains fully functional as long as it can reach the database (no majority quorum of voters required). No
  replication, no snapshots, no fingerprint comparison. Voters can run as a Kubernetes deployment without a PVC.
- Cons: Largest scope (see consequences). The "coordination" layer must become replaceable behind an interface. A second
  write path for class A emerges, the degraded mode must be redesigned, and the database becomes a single point of failure if it is not itself operated highly available.

### Question 2 – Leader election (only for 1C)

#### Option 2A: Session advisory lock (`pg_try_advisory_lock`) on its own connection

- Pros: Little code, release automatically on connection loss.
- Cons: Does not work behind PgBouncer in transaction pooling mode. A loss is detected late (half-open
  connections, TCP keepalive). No fencing token, so no protection against a paused former leader. The
  failover time depends on server settings that we do not control (NFA-REL-02).

#### Option 2B: Lease table with epoch as fencing token and expiry according to the database clock

A row `leader_lease(id=1, holder, epoch, expires_at)`. Acquisition and renewal occur with a single
conditional `UPDATE … WHERE expires_at < clock_timestamp() OR holder = $me`; when the holder changes, `epoch` increases.
Leader write access checks the epoch in its transaction.

- Pros: Independent of the pooling mode. Fencing in the database itself, expiry only according to one clock, failover time
  controllable and testable via TTL. The lease is visible in the admin API.
- Cons: Somewhat more custom code. A write load of one row per second. Side effects outside the database
  (alert dispatch) are not fenced, only their booking.

#### Option 2C: External coordinator (etcd, Kubernetes lease)

- Cons: Another dependency, which contradicts Z8. Kubernetes only for some of the operators.

### Question 3 – Write path for class A (only for 1C)

#### Option 3A: Only the leader writes, followers forward (as today)

- Pros: Same semantics as in Raft mode, `issued_at_ms` from one clock.
- Cons: Inter-node forwarding remains mandatory. Writing fails as long as no leader is established (until TTL), even though
  the database is reachable.

#### Option 3B: Every voter applies commands itself, serialized via a transaction lock

`BEGIN; SELECT pg_advisory_xact_lock(<constant>); … applyPayload(tx, cmd) …; COMMIT`. The same `pb.Command`, the same
function `applyPayload`, the same deduplication table. `applied_index` becomes a gapless counter that is incremented under the lock.
The transaction sets `issued_at_ms` from the database clock before `applyPayload` runs. Leader commands
additionally carry the epoch and are only applied if it is still valid.

- Pros: The entire FSM logic is reused. The serialization corresponds to today's single writer, so revision checks, plan limits and counts remain correct unchanged. Works with PgBouncer. No forwarding
  necessary, and API write access also works without a leader.
- Cons: All class A write accesses run serially (uncritical: class A is rare, heartbeats do not take the lock).
  Result "unknown" on connection loss during `COMMIT` (as with PF-04, solved by request ID).

#### Option 3C: `SERIALIZABLE` without a global lock

- Pros: Parallelism.
- Cons: Every command needs retry logic for serialization errors. The FSM functions were written for a single
  writer; subtle differences would be hard to test.

### Question 4 – Change feed for other nodes (only for 1C)

#### Option 4A: `LISTEN/NOTIFY`

- Cons: Requires a session (not behind transaction pooling); notifications are lost on connection loss.

#### Option 4B: Table `state_events` in the same commit, polling the index

The `StateEvent`s collected during application are stored as JSON with the `applied_index`. Every node queries
`fsm_meta.applied_index` every second and reads new entries in index order. From this, `Changes()` and
`OnStateChange` arise as before.

- Pros: Lossless, ordered, pooling-proof, testable. `NOTIFY` can be added later as a pure wake-up call.
- Cons: Up to 1 s delay for changes from other nodes; a retention job is needed (24 h).

### Question 5 – Heartbeats and database outage (only for 1C)

#### Option 5A: Write directly to PostgreSQL, discard on error

- Cons: Every disruption of the database tears gaps into the measurement data.

#### Option 5B: Local spool (SQLite file `spool.db`) with later delivery

The scheduler writes locally as today. A shipper transfers the data in batches (`CopyFrom` into a staging table
or `INSERT … ON CONFLICT DO NOTHING`) and deletes it afterwards. Limited to 24 h or 100 MB like the probe buffer
(FA-PRB-03). Key and incarnation remain `(node_id, incarnation, seq)`.

- Pros: No gaps during short DB outages or failover (Patroni). Reuse of `store/sqlite` and the
  probe buffer from AP-5.1.
- Cons: Double write path; rollups must wait for the later delivery (as today they wait for replication).

### Question 6 – Degraded mode (E8, FA-ALR-10) in `postgres` mode

#### Option 6A: No dispatch without database, only detection

Without a reachable database there is no confirmed state and no channels with decryptable targets. The node
continues to measure, buffers locally, reports `degraded` in `/health` and in Prometheus. After the return, the leader
re-evaluates the gap (ADR 0024 point 7).

- Pros: Simple; no cleartext secrets in memory, no second configuration copy.
- Cons: In the event of a total DB outage, no monitor alerts are sent. This deviates from E8; in `postgres` mode
  the database's HA takes over the role of the quorum.

#### Option 6B: Local shadow copy of class A and degraded dispatch as in ADR 0024

Every node keeps a periodic copy of the configuration in a local SQLite file. The sender is the smallest
reachable node without database access; only its own heartbeats are evaluated.

- Pros: E8 also applies here.
- Cons: Second copy of all class A data incl. encrypted secrets on every node; export logic, consistency
  questions; considerable additional scope.

### Question 7 – Test environment for the shared suite

#### Option 7A: testcontainers-go

- Pros: Self-contained tests, well-known library.
- Cons: New dependency with a large dependency tree; requires a Docker or Podman socket, including locally.

#### Option 7B: embedded-postgres

- Cons: Downloads binaries from the internet at test time; arm64/macOS variants maintained inconsistently.

#### Option 7C: External database via environment variable

`UC_TEST_POSTGRES_URL`; in CI a service container `postgres:16` and `postgres:18`; locally `make test-postgres` starts
a Podman or Docker container. Each test creates its own schema and deletes it afterwards.

- Pros: No new Go dependency, fast, parallel, several PG versions in the matrix.
- Cons: Without the variable the Postgres tests are skipped; CI must therefore enforce them (failure instead of skip
  when `CI=true`).

## Decision

Decision: **1C + 2B + 3B + 4B + 5B + 6A + 7A.** Implementation takes place in two stages; for stage 1 the inclusion in
Release 1.0 is open (see open question 1).

**1. Operating model (1C).**

- `STORAGE_BACKEND=postgres` replaces Raft completely. Classes A and B lie in **one** PostgreSQL database per cluster,
  in its own schema (`DATABASE_SCHEMA`, default `pulsequorum`). The database *is* the cluster.
- **Mixed operation is prohibited.**
    - A node with `postgres` does not start if its data directory contains Raft state (`raft/`, `state.db`), and vice versa.
    - The database records `backend = postgres` and a `cluster_id` in `cluster_meta`. A node with a foreign
      `cluster_id` in its data directory or certificate does not start.
    - `RegisterNode` and `GetStatus` report the backend; a join between backends is rejected
      (`FAILED_PRECONDITION`).
- The `embedded` mode remains the default and unchanged (Z-M-08).

**2. Coordination layer.**

- New interface `cluster.Coordinator` with `IsLeader`, `Leader`, `Apply`, `ApplyAsLeader`, `Changes`,
  `OnStateChange`, `Status`, `Members`, `AppliedIndex`, `CommandLevel`, `Shutdown`.
- `cluster.Node` (Raft) implements it unchanged; `ApplyAsLeader` corresponds there to `ApplyLocal`.
- New package `internal/pgcoord` implements it for PostgreSQL.
- `main` and `clusterhost` only wire the interface now. Raft-specific parts (membership join/promotion,
  snapshots, fingerprint checkpoint, recovery CLI, heartbeat replication, anti-entropy, `raft_stale` alert) run
  only in `embedded` mode. The recovery CLI rejects the `postgres` mode with a clear message.

**3. Lease (2B).**

- Table
  `leader_lease(id SMALLINT PRIMARY KEY CHECK (id = 1), holder TEXT, epoch BIGINT, acquired_at, expires_at TIMESTAMPTZ)`.
  `TIMESTAMPTZ` is permitted here because the table is engine-specific and is never read via `store`.
- Acquisition and renewal in one statement:
  `UPDATE … SET holder = $me, epoch = CASE WHEN holder = $me THEN epoch ELSE epoch + 1 END, expires_at = clock_timestamp() + $ttl WHERE id = 1 AND (holder = $me OR expires_at < clock_timestamp()) RETURNING epoch`.
- Default values: `LEASE_TTL` 6 s, renewal every second, candidacy of the other nodes every second.
- **Self-demotion:** The holder only counts as leader until TTL − 1 s have passed since the *start* of the last successful
  renewal (monotonic clock). Its leadership thus ends locally before expiry in the database; if a renewal fails,
  it steps down at the latest at that point.
- Failover after a hard failure ≤ TTL + 1 s ≈ 7 s (NFA-REL-02 < 10 s).
- On shutdown the leader sets `expires_at = clock_timestamp()`, so that another node takes over within ≤ 1 s (FA-NODE-04).
- **Fencing:** `ApplyAsLeader` passes the epoch. The apply transaction checks
  `SELECT 1 FROM leader_lease WHERE id = 1 AND holder = $me AND epoch = $e AND expires_at > clock_timestamp() FOR SHARE`;
  without a match the command is rejected with `ErrNotApplied` (not leader). All leader jobs (aggregator, dispatcher,
  system alerts, node health, gap job, reconciliation, rollups) write exclusively via `ApplyAsLeader` or
  epoch-checked metrics transactions.
- The alert dispatch itself is a side effect outside the database. A paused former leader can trigger a dispatch
  twice; this stays within *at least once* (FA-ALR-03) and corresponds to today's behavior on
  `ErrLeadershipLost`.
- After a leader change, the grace periods from ADR 0017 and 0021 (10 s) apply unchanged.
- **Node health** (ADR 0017): Every node writes
  `node_presence(node_id, seen_at = clock_timestamp())` every second. The leader sets `SetNodeHealth` with the same thresholds (10 s)
  according to the database clock. `OnHeartbeat` from Raft is dropped in this mode.

**4. Write path for class A (3B).**

- `pgcoord.Apply` executes in one transaction:
    1. `pg_advisory_xact_lock(<constant>)`
    2. Deduplication via `request_id`
    3. Set `issued_at_ms` from `clock_timestamp()`
    4. Check the feature gate (`command_level`, ADR 0018)
    5. `applyPayload(tx, cmd)`, audit, `last_issued_at`
    6. `applied_index + 1`
    7. Write `state_events`
    8. `COMMIT`
- `applyPayload` and the helper functions are extracted from `FSM.Apply` for this purpose and used by both backends. There
  are **no** second domain logic.
- Error mapping as in ADR 0012 A8: abort before `COMMIT` → `ErrNotApplied`; connection loss during `COMMIT` →
  `ErrUnknownOutcome`; retry with the same request ID is idempotent (FA-CLU-06, PF-04).
- **Determinism** (FA-CLU-07) is no longer a prerequisite in `postgres` mode, because only one copy exists;
  `applyPayload` nevertheless remains deterministic, because it is shared.
- Snapshot, restore and fingerprint comparison (ADR 0025 `fingerprint_mismatch`) are dropped. `Fingerprint` remains as a
  method for export and migration checks.
- **Feature gates** (ADR 0018) continue to apply: `command_level` lies in the shared `fsm_meta`. The leader raises it
  as soon as all registered, non-blocked voters with presence in the last 10 min support it.

**5. Change feed (4B).** Table `state_events(applied_index BIGINT PRIMARY KEY, events JSONB)`. Every node polls every
second (configurable) and delivers events in order to `OnStateChange`; the signal goes to `Changes()`. The hub filters
first by tenant, as before. The 24 h retention is handled by a leader job.

**6. Class B.**

- Heartbeats, series, latency minutes, rollups, watermarks and purge markers lie together in PostgreSQL. Replication
  and anti-entropy are dropped.
- `heartbeats` is partitioned **from the start** by `ts_ms` by day (declarative, without `pg_partman`). A later
  conversion would otherwise require copying the largest table.
    - Primary key `(node_id, incarnation, seq, ts_ms)`. A heartbeat always carries the same `ts_ms`, so
      `ON CONFLICT DO NOTHING` remains idempotent.
    - A leader job creates partitions 3 days in advance. Retention removes entire partitions beyond the raw-data retention and
      deletes row by row only in the edge partition.
    - `latency_minutes` and `uptime_rollups` remain unpartitioned (compact schema from ADR 0016, `series_id BIGINT`,
      now cluster-wide instead of node-local).
- Rollups, compaction, retention and purge run **only on the leader** and write with epoch checks. FA-UPT-03
  (same uptime on all voters) is thereby trivially fulfilled.
- The waiting condition from AP-2.4 ("only after full replication, at most 1 h") becomes: only once all nodes
  with presence have emptied their spool up to the end of the bucket (`node_presence.flushed_until_ms`), at most 1 h.
- Only `spool.db` (5B) remains locally, an SQLite file with the existing `store/sqlite` code. `degraded_alerts` is
  not needed with 6A; with 6B it would go into the same file.
- The storage interface `store.Metrics` is split for this: replication methods (`StreamPositions`,
  `AdvanceStreamPosition`, `HeartbeatsAfter`, `LastSeq`) move into a separate interface `store.Replicated`, which only
  `embedded` fulfills.

**7. Degraded mode (6A) – open question 2.**

- In `postgres` mode a node counts as degraded if, since `DEGRADED_AFTER`, it can neither read a valid lease nor reach
  the database.
- It continues to measure, buffers in the spool, reports `degraded` in `/health`, Prometheus and the cluster view, and sends
  **no** monitor alerts.
- After the return, the re-evaluation of the gap (ADR 0024 point 7, ADR 0033) applies unchanged, because it only needs
  `last_issued_at` and the heartbeats.
- The documentation makes clear: in `postgres` mode the database's HA replaces the voter quorum. A single
  database server is a single point of failure.

**8. Query layer and migrations.**

- `internal/store/postgres` with its own `queries/state.sql` and `queries/metrics.sql` and sqlc `engine: postgresql`,
  `sql_package: pgx/v5` in the same `sqlc.yaml`.
- A separate migration series per engine; for Postgres in **one** series (`migrations/postgres/`), because there is only one
  database. The base migration maps the state of the 18 + 6 SQLite migrations in one step; from then on
  expand/contract applies (NFA-MNT-04).
- **Against divergence (PF-35):** A check script in `make generate-check` compares the `-- name:` list of both
  engines; every query needs its counterpart or a justification in an exception list.
- **Portability rules** (supplement ADR 0004):
    - Text keys with `COLLATE "C"`
    - Search with `ILIKE` and escaping of `%`/`_`
    - `GREATEST` instead of `MAX(a, b)`
    - `= ANY($n::text[])` instead of `sqlc.slice`
    - `BYTEA` instead of `BLOB`
    - Timestamps `BIGINT` ms, booleans `INTEGER` with `CHECK (x IN (0, 1))`
    - JSON in shared paths as `TEXT`
- goose with `goose.DialectPostgres` via `pgx/v5/stdlib` and `lock.NewPostgresTableLocker`, so that voters starting in parallel
  migrate only once, also behind PgBouncer.
- An older binary must start against a newer, only extended schema (rolling update, NFA-PORT-04); this is
  tested. A binary refuses to start if the schema contains a contract migration it does not know
  (marker in `cluster_meta.min_binary_version`).

**9. Driver and pool.**

- `github.com/jackc/pgx/v5` (MIT), current v5 version at the time of integration; `pgxpool` for the application, `stdlib` only for goose.
- Pool size configurable (`DATABASE_MAX_CONNS`, default 10).
- All statements are compatible with PgBouncer in transaction pooling mode: no session locks, no `SET` without
  `LOCAL`, no server-side prepared statements across transactions (`default_query_exec_mode` configurable,
  default `cache_describe`).

**10. Security** (to be implemented by the main agent).

- `DATABASE_URL` is a secret:
    - `DATABASE_URL_FILE` is supported.
    - The password is masked in logs, error messages, `/health` and the admin API.
    - With `sslmode` below `verify-full` to a non-loopback host there is a warning at startup;
      `DATABASE_TLS_REQUIRED=true` turns this into an abort.
- Secrets in the database remain encrypted or hashed as in SQLite (ADR 0011, 0015). Whoever has database access
  sees no cleartext secrets as long as they do not have the master key. The master key remains outside the database.
- **Tenant separation:** Every query carries the tenant ID as in SQLite. `storetest` with all isolation tests runs against
  both engines and is a merge condition. Row-level security is **not** part of this ADR (open question 4).
- **Node identity:** Join token, CSR and mTLS remain (probes, `GetStatus`, clock comparison). A blocked node thereby loses
  its certificate, but **not** its database access. The operating documentation therefore requires database credentials per
  node, or their rotation when blocking.

**11. Change of backend.**

- Only offline, via export/import from AP-5.5 (Z-S-04).
- `embedded → postgres`: stop the cluster, export from the leader (class A complete, class B optional),
  `admin import --target postgres` into an **empty** database, fingerprint comparison of class A, start new voters with
  `postgres`. `postgres → embedded` works analogously.
- A live change and mixed operation during the change are excluded. Without AP-5.5 the `postgres` mode
  is usable only for new installations.

**12. Tests (7A, testcontainers-go).**

- `github.com/testcontainers/testcontainers-go` (MIT) with the module `modules/postgres`, only in test code, never in the
  product binary; the license check (ADR 0010) covers the dependency tree.
- One container per test package (`TestMain`), one schema per test; images `postgres:16` and `postgres:18`, pinned by
  digest, as a matrix.
- Without a Docker or Podman socket the tests are skipped locally; with `CI=true` they fail instead of
  being skipped.
- `storetest.RunState`/`RunMetrics` run against both engines.
- In addition:
    - Lease tests: acquisition, renewal, expiry, self-demotion, fencing of a paused holder, shutdown handover
    - Cluster test with 3 voters over one database: kill the leader hard → new leader < 10 s, exactly one alert per
      transition (AS-03 analogously)
    - DB restart during load: no heartbeat lost (spool)
    - Test with PgBouncer in transaction pooling mode (Compose under `deploy/postgres-dev/`)

**Stages.**

- **Stage 1** (AP-5.4): Points 1–6 and 8–10, spool, 6A, tests, Compose example, operating documentation.
- **Stage 2** (after AP-5.5): Import/export change (11).
- Later extensions, each with its own ADR if desired: Option 6B, `NOTIFY` as wake-up call, RLS.

## Consequences

- **Positive:**
    - Concept 6.3 is implemented without duplicating the domain logic: `applyPayload` and the leader jobs remain one implementation.
    - Voters in `postgres` mode are nearly stateless; a single voter is enough for full functionality as long as the
      database is reachable.
    - Lease and fencing do not depend on node clocks or pooling mode; failover is controllable via the TTL.
    - The shared suite covers both engines; the check script makes missing counterparts visible.
    - Rollups and uptime are cluster-wide identical in `postgres` mode, and large installations get
      partitioning and a database that the operator scales.
- **Negative / risks:**
    - **Scope:** Porting about 930 lines of SQL, a second implementation with about 130 methods, a new coordination layer with rework of `main` and `clusterhost`, lease, feed, spool, partitions, CI job. This roughly corresponds to the scope of P2 (estimate in the implementation plan: 20–28 working days). R-03 (duplicate backends tie up capacity) occurs.
    - Two class A write paths (Raft FSM and `pgcoord`) must produce the same side effects (audit, deduplication,
      events). The remedy is a shared table test "command → state" against both paths.
    - In `postgres` mode there are no monitor alerts during a DB outage (6A); this is a deliberate deviation from
      E8 and must be noted in the requirements specification.
    - The global transaction lock limits class A throughput; with very many status changes per second this would
      need to be reassessed (measurement in the load test).
    - A blocked node keeps its database access until the operator changes the credentials.
    - Partition management is custom code; an error there can block inserts. Remedy: default partition plus
      system alert `partition_missing`.
    - The `postgres` mode permanently doubles the test matrix (unit, integration, cluster).
- **Follow-up work:**
    - Requirements specification:
        - FA-ALR-10 and FA-UPT-03 with a note on the `postgres` mode
        - new configuration `LEASE_TTL`, `DATABASE_URL_FILE`, `DATABASE_SCHEMA`, `DATABASE_MAX_CONNS`,
          `DATABASE_TLS_REQUIRED`
        - possibly postponement of Z-S-01/NFA-PORT-03 (open question 1)
    - ADR 0004 and 0025 receive a note "supplemented by 0037".
    - Operating documentation `docs/operations/postgres.md`: HA requirement, PgBouncer, credentials per node, backup via PostgreSQL tools.
    - Compose example `deploy/compose/postgres/`.
    - System alerts `database_unreachable` and `partition_missing`; metrics for lease epoch, spool size and
      feed backlog.

**Open questions for the project owner:**

1. **Scope/release:** Z-S-01 is a *should* criterion, but NFA-PORT-03 requires Postgres as a *must* in P5. Should stage
   1 go into Release 1.0 (P5 then becomes significantly longer), or is the PostgreSQL backend postponed to 1.1 and NFA-PORT-03
   changed for 1.0 to "interface + suite prepared"? Recommendation in the implementation plan: postpone, in P5 only the
   preparatory work (coordination interface, split of `store.Replicated`, check script).
2. **Degraded in `postgres` mode:** Is 6A (no dispatch on DB outage, only detection and re-evaluation) acceptable,
   or must E8 apply here too (6B, considerably more scope)?
3. **Option 1B (hybrid)** as a smaller intermediate step for installations that only have the volume problem – wanted or deliberately not?
4. **Row-level security** as a second line of defense for tenant separation: as a separate ADR later, or already in
   stage 1?
5. **Supported versions:** PostgreSQL 16 to 18 in the CI matrix, PgBouncer in transaction pooling officially
   supported – agreed?
6. **Backend change:** Is the offline change via export/import (with downtime) sufficient, and should the return path `postgres → embedded` also be supported and tested?

## Approval

| Date      | Status   | By  | Note |
|------------|----------|--------|-----------|
| 2026-11-19 | Proposed | Claude |           |
| 2026-11-20 | Accepted | Project owner | in chat; tests changed to 7A (testcontainers-go); open questions adopted as proposed (stage 1 after Release 1.0) |
