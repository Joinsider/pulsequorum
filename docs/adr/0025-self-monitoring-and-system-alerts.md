# ADR 0025: Self-Monitoring, System Alerts and Prometheus Metrics

|                 |                                                                                                                                                                                                                                                                                               |
|-----------------|-----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| **Status**      | Accepted                                                                                                                                                                                                                                                                                      |
| **Date**        | 2026-11-17                                                                                                                                                                                                                                                                                    |
| **Decider**     | Project owner                                                                                                                                                                                                                                                                                      |
| **References**  | FA-OBS-01/02, FA-REP-05/06, FA-PKI-06, Z-S-03, AS-05, PF-12, PF-21; ADR 0012 (A7, snapshot timeout), 0013 (WAL size), 0014 (outbox), 0017 (node health), 0018 (feature gates, mixed versions), 0020 (clock skew), 0022 (self-health), 0023 (throttling), 0024 (degraded mode) |

## Context

The cluster already detects many disturbances, but reports them only in the log, in the health API or in the cluster view.
A platform admin does not learn of them actively. Required is:

- **FA-OBS-01:** System alerts to a platform-wide admin channel for the following disturbances:
    - voter offline
    - quorum lost or restored
    - replication lag
    - clock deviation > 2 s
    - disk space low (< 15%)
    - WAL file > 512 MB
    - Raft state `stale`
    - certificate expiry
    - incarnation change
    - deviating FSM fingerprint
- **FA-REP-05:** From a replication lag of 5 min (default), there is a system alert.
- **FA-REP-06:** An unexpected incarnation change of a node (data loss) is reported.
- **FA-PKI-06:** A warning is given before the expiry of the CA and the node certificates, 30, 7 and 1 days in advance.
- **FA-OBS-02:** Prometheus metrics under `/metrics`, optional, can be switched off, and separately securable.
- **Open system alerts from earlier ADRs:**
    - Node with restricted connectivity (ADR 0022, AS-05)
    - mixed versions over a longer period (ADR 0018)
    - snapshot timeout during join (ADR 0012)

What already exists:

| Signal                       | Where                                                              |
|------------------------------|--------------------------------------------------------------------|
| Voter reachable (`healthy`)  | Registry, the leader decides (ADR 0017)                            |
| Connectivity restricted      | Registry (ADR 0022)                                                |
| Clock offset per peer        | `clockwatch` on every voter (ADR 0020)                             |
| Replication lag              | `replication.PeerStatus.Lag` (only the node's own view)            |
| Raft state `stale`           | `/api/v1/health` of the respective node                            |
| WAL size                     | `sqlite.DB.WALSize`                                                |
| Incarnation                  | locally in `metrics.db`; not in the registry                       |
| CA certificate               | replicated state; node certificates only on the respective node    |
| FSM fingerprint              | is computed, but never compared between nodes in operation         |
| Degraded state               | `internal/degraded` (ADR 0024)                                     |
| Disk space                   | not measured                                                       |

The leader queries all voters every 15 s via `GetStatus`. There are no Prometheus metrics yet.

## Options

### Where does the admin channel live?

**A1: Channel from the environment (`SYSTEM_ALERT_URL`) on every node, sent locally**

- Pros: Works without quorum.
- Cons:
    - The secret lies in plaintext in the configuration of every node.
    - No UI, no test send, no event filters, no throttling across the cluster.
    - Every node reports on its own, so duplicates arise.

**A2: Normal notification channels in a reserved system tenant, sent via the outbox**

- Pros: Encryption, masking, UI, test send, rate limit, bundling and *at least once* are already built. Per disturbance, only
  the leader reports.
- Cons: Without quorum there is no outbox. Precisely “quorum lost” would not get out this way.

**A3: A2, plus “quorum lost” via the degraded sender from ADR 0024**

- Pros: As A2. The one case without a leader is covered by the path that already exists for it. It reads the system channels
  from the local state and marks the alert as unconfirmed.
- Cons: Two delivery paths for system alerts.

### Who detects the disturbances?

**B1: Each node reports its own disturbances**

- Cons: A failed node reports nothing. Similar disturbances arrive multiple times. The hysteresis would be local and would be
  lost on restart.

**B2: The leader collects all signals via the existing `GetStatus` round, evaluates them and writes only state changes via
Raft**

- Pros: One decision point, as with `SetNodeHealth` and `SetNodeConnectivity`. The state survives a leader change, and
  delivery follows ADR 0014.
- Cons: New additive fields in `GetStatus`, a new command and a new table.

### How do the metrics come about?

**C1: `prometheus/client_golang` (Apache-2.0) with its own registry, without global state**

- Pros: Widespread standard, correct text format, histograms.
- Cons: New dependency, with `prometheus/common`, `procfs` and `client_model`; `protobuf` and `x/sys` are already present.

**C2: Own text format (~200 lines)**

- Pros: No new dependency.
- Cons: Histograms, escaping and the OpenMetrics format would have to be maintained by ourselves. Errors become visible only
  when scraping.

## Decision

**A3, B2 and C1.**

### 1. System tenant and system channels

- Reserved tenant with the ID `_system`, which is created once via Raft at bootstrap or when raising to level 6. It has no
  monitors, no users and no quota.
- Its channels are ordinary notification channels. They have the new event type `system` and the same encryption, masking and
  target checking as tenant channels.
- They are managed via `/api/v1/admin/system-channels` (list, create, change, delete, test send), **only with the role
  `platform-admin`**. The tenant API rejects `_system` everywhere; the tenant boundary thus remains closed.
- If no system channel is set up, there is only the log, the metric and the hint in the admin UI.

### 2. Signals: additive fields in `GetStatusResponse`

Every voter reports:

| Field                                  | Content                                                                   |
|----------------------------------------|---------------------------------------------------------------------------|
| `incarnation`                          | incarnation from `metrics.db`                                             |
| `disk_free_ratio`                      | share of free bytes in the data directory, via `statfs`                   |
| `state_wal_bytes`, `metrics_wal_bytes` | WAL sizes of both databases                                               |
| `cert_not_after_ms`                    | expiry of the own node certificate                                        |
| `replication_lag_ms`                   | largest own lag to a connected peer; `-1` = never caught up              |
| `fingerprint_index`, `fingerprint`     | last checkpoint, see point 4                                              |

Older nodes do not send these fields. For them there is no signal and no alert. The applied and commit index as well as
`last_contact_ms` are already delivered by `GetStatus` today; from these the leader derives `stale` as the health API does.

### 3. Evaluation on the leader (`internal/sysalert`)

A collector on the leader evaluates every 30 s:

| Kind (`kind`)          | Subject      | Condition (default)                                                                    | Hysteresis                                  |
|------------------------|--------------|----------------------------------------------------------------------------------------|---------------------------------------------|
| `voter_offline`        | Node         | `healthy = false` in the registry                                                      | immediate (the registry has its own)        |
| `node_impaired`        | Node         | `connectivity_impaired` in the registry                                                | immediate                                   |
| `replication_lag`      | Node         | `replication_lag_ms` ≥ `REPLICATION_LAG_ALERT` (5 min) or never caught up for > 5 min  | 2 evaluations                               |
| `clock_skew`           | Node         | \|offset\| > `CLOCK_SKEW_ALERT` (2 s)                                                  | 2 evaluations                               |
| `disk_low`             | Node         | `disk_free_ratio` < `DISK_FREE_ALERT` (0.15)                                           | 2 evaluations                               |
| `wal_large`            | Node         | one WAL > `WAL_SIZE_ALERT` (512 MB)                                                    | 2 evaluations                               |
| `raft_stale`           | Node         | applied lag or `last_contact` above the threshold from ADR 0012 A9                     | 2 evaluations                               |
| `cert_expiry`          | CA or node   | expiry in ≤ 30 / 7 / 1 days                                                            | once per level                              |
| `incarnation_changed`  | Node         | reported incarnation ≠ last known                                                      | once, no end                                |
| `fingerprint_mismatch` | Checkpoint   | fingerprints differ at the same index                                                  | once per checkpoint                         |
| `mixed_versions`       | Cluster      | `max_command_version` of the voters differs for > 24 h                                 | once a day                                  |
| `quorum`               | Cluster      | see point 5                                                                            | –                                           |

- An alert ends when the condition has not applied for 2 evaluations. Then an all-clear is sent. The exceptions are the
  one-time kinds.
- Evaluation takes place only after a complete `GetStatus` round in the current leadership, as in ADR 0022.
- If a node does not report at all, only `voter_offline` applies. For a node that nobody reaches, therefore no follow-on
  alerts arise.
- The last known incarnation per node is in the replicated state (point 6). A leader change therefore does not count as a
  change. Newly registered nodes are adopted without an alert.

### 4. FSM fingerprint checkpoints

- The leader proposes `Checkpoint{}` every hour; the command changes nothing.
- Every node computes the fingerprint when applying, in the same transaction, and keeps it only in memory, that is, not
  replicated. The value depends only on the state, so `Apply` remains deterministic.
- The cost arises once per hour. Roughly measured, a fingerprint with 1,000 monitors and 30 days of history takes under one
  second; the acceptance measures this.
- If a fingerprint differs at the same `fingerprint_index`, the leader reports `fingerprint_mismatch` with the affected nodes.
  It repairs nothing automatically; the runbook describes resynchronization via snapshot.

### 5. Quorum

- **Loss:** The degraded sender of each partition (ADR 0024) sends “Quorum lost (x/n nodes reachable)” once when entering the
  degraded mode, to the system channels from the local state. The alert is unconfirmed and has its own prefix for the
  `alertId`. It is noted in the local log, but not reported and not judged.
- **Return:** The first leader with a gap from ADR 0024 (`last_issued_at_ms`) creates the `quorum` all-clear “Quorum
  restored after <duration>”. Short leader changes without a gap (< 5 s) remain silent.

### 6. Data model (command version 6)

- Table `system_alerts(kind, subject, active, level, since_ms, updated_ms, details_json)` with the primary key
  `(kind, subject)`. `level` is the expiry level or a counter. The table enters the fingerprint.
- Table `node_incarnations(node_id, incarnation, seen_ms)`.
- Command `SetSystemAlert{kind, subject, active, level, details}`, only from the leader and only on changes. The FSM writes the
  row and, for each active channel of the tenant `_system` that subscribes to `system`, creates an outbox entry:
    - `alert_key = sys:<kind>:<subject>:<since>:<active|clear>`
    - event `system`
    - payload with `kind`, `subject`, `active`, `details` and the sender view from ADR 0024
- Command `RecordIncarnation{node_id, incarnation}`.
- Command `Checkpoint{}`.
- `details` contains only measured values and node IDs, no secrets and no error texts from targets.
- Below level 6, nothing is written; the collector then only logs.
- Throttling and bundling work as for tenant channels (ADR 0023).

### 7. Prometheus

- Dependency `github.com/prometheus/client_golang`, one own `prometheus.Registry` per process, no global collectors.
- **Endpoint:** `METRICS_ADDR` (default empty, thus off) starts a separate listener with only `/metrics`. It runs separately
  from the API port and can thus be secured via firewall or network.
- **Optional bearer token:** `METRICS_TOKEN` or `METRICS_TOKEN_FILE`, comparison in constant time.
- There are no labels with tenant or monitor names, only types, node IDs and states. This keeps the metrics tenant-neutral and
  the cardinality small.

| Metric                                                                                                           | Type       |
|------------------------------------------------------------------------------------------------------------------|------------|
| `pulsequorum_checks_total{type,result}`                                                                        | Counter    |
| `pulsequorum_check_duration_seconds{type}`                                                                     | Histogram  |
| `pulsequorum_checks_running`                                                                                   | Gauge      |
| `pulsequorum_raft_state{state}`                                                                                | Gauge      |
| `pulsequorum_raft_applied_index`, `pulsequorum_raft_commit_index`, `pulsequorum_raft_last_contact_seconds` | Gauges     |
| `pulsequorum_replication_lag_seconds{peer}`                                                                    | Gauge      |
| `pulsequorum_replication_dropped_total{peer}`                                                                  | Counter    |
| `pulsequorum_db_size_bytes{db}`, `pulsequorum_db_wal_bytes{db}`                                              | Gauges     |
| `pulsequorum_disk_free_ratio`                                                                                  | Gauge      |
| `pulsequorum_outbox_pending`                                                                                   | Gauge      |
| `pulsequorum_alert_deliveries_total{kind,outcome}`                                                             | Counter    |
| `pulsequorum_degraded`                                                                                         | Gauge      |
| `pulsequorum_system_alerts_active{kind}`                                                                       | Gauge      |
| `pulsequorum_clock_offset_seconds{peer}`                                                                       | Gauge      |
| `pulsequorum_build_info{version}`                                                                              | Gauge      |

### 8. UI

- Cluster view: list of the active system alerts.
- Admin area: management of the system channels (form as for tenant channels).

## Consequences

- **Positive:**
    - Platform admins learn actively of every disturbance from FA-OBS-01, once per disturbance and with an all-clear.
    - Encryption, masking, throttling and *at least once* apply without a new delivery path.
    - Deviating replicas are noticed in operation and not only in tests.
    - Prometheus covers long-term observation and own thresholds.
- **Negative / risks:**
    - New dependency (C1) with three transitive modules. The license check (`make licenses`) is extended to include them.
    - `Checkpoint` costs one fingerprint computation per hour on every node and briefly blocks the application of the log
      meanwhile.
    - A failed leader delays all system alerts until the next election. This is intended, because Raft elections run within
      seconds.
    - “Quorum lost” occurs multiple times with several partitions, once per partition, but marked (PF-28).
    - The reserved tenant `_system` must be excluded at every tenant interface. Tests secure this.
- **Follow-up work:**
    - Probe-offline alerts with P5.
    - Thresholds per platform in the UI (P4).
    - Runbook “Fingerprint deviates”.
    - Acceptance of AS-05 (system alert “Node unhealthy”) in the chaos harness (AP-3.7).
    - Tests: table test of the collector per kind incl. hysteresis and leader change; FSM table test of the three commands at
      level 5 and 6; exclusion of `_system` from the tenant API; metrics endpoint with and without token; cluster test for
      voter offline → alert → all-clear and for a forced fingerprint difference.

## Approval

| Date       | Status   | By       | Note                                                                |
|------------|----------|----------|---------------------------------------------------------------------|
| 2026-11-17 | Proposed | Claude   |                                                                     |
| 2026-11-17 | Accepted | Project owner | accepted in chat (“Accept, implement”), entered by Claude |
