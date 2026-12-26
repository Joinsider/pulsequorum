# ADR 0034: Probe Protocol, Keepalive, Failover and Local Buffer

| | |
|-----------------|------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| **Status** | Accepted |
| **Date**        | 2026-11-19 |
| **Decider**     | Project owner |
| **References**  | FA-PRB-01..04, FA-PRB-07, FA-REP-01..03/07, FA-PKI-01..03, FA-SCH-01/02, NFA-PERF-02, AS-08, PF-11, PF-12, PF-30; ADR 0006 (gRPC parameters, replication), ADR 0012 B2/B3/B5, ADR 0015 (secrets on probes), ADR 0017 (registry, assignment, health), ADR 0018 (command versions), ADR 0021 (consensus slots), ADR 0025 (signals via `GetStatus`), ADR 0039 (bundle reconciliation for probes, Proposed); tenant binding: ADR 0035 |

## Context

AP-5.1 builds the probe role: a process with `NODE_ROLE=probe`, without Raft, without API/UI, which connects outbound via gRPC/mTLS
to a voter, subscribes to its monitors, runs the checks and uploads the heartbeats. It is often behind NAT
(home network, customer network, CGNAT) and has an unstable connection.

**Requirements**

- FA-PRB-01: Connection to a voter from `CLUSTER_SEEDS`, failover with backoff and jitter, switch after voter failure
  in < 30 s.
- FA-PRB-02: Subscription to the assigned monitors; changes arrive in ≤ 5 s.
- FA-PRB-03: Upload; on connection loss, buffer locally (default 24 h or 100 MB) and deliver later. Acceptance: 1 h
  offline, then fully delivered afterward.
- FA-PRB-04: Client ping 30–60 s; the server allows pings without active calls at a suitable minimum rate;
  the connection duration is limited. Acceptance: 24 h behind NAT.
- FA-PRB-07: Probes are not Raft members and do not affect the quorum.
- AS-08: Probe 24 h behind NAT, 1 h connection loss. Result: all heartbeats delivered, no duplicates.
- NFA-PERF-02: A probe with 100 monitors needs < 64 MB RAM; resource frame 0.25 vCPU and 1 GB disk.

**What already exists (state of `master`, AP-4.6)**

| Component | State |
|---------------------------|----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| `proto/.../probe.proto`   | `ProbeService` with `Subscribe` (server stream) and `UploadHeartbeats` (bidi). The contract is drafted, but not implemented and not registered. |
| `pki` | Role `probe`, URI SAN `uc://<cluster>/probe/<id>[?tenant=<t>]`, join token `uc1.…` with CA fingerprint. |
| `clusterpki.Authority`    | Create and redeem probe tokens (also with tenant). The certificate carries the role and tenant from the stored token. |
| `membership.Service.Join` | For probes: redeem token, issue certificate. No `AddVoter`, no registry entry, no voter list in the response. |
| `clusternet` | ALPN mux. Raft (`uc-raft/1`) only for voter certificates (test present). gRPC access per method via `Access` (`Anonymous`, `AnyNode`, `VoterOnly`). Server keepalive: `MinTime` 10 s, `PermitWithoutStream`, `MaxConnectionAge` 1 h, grace 30 s. |
| `scheduler` | `Scheduler.Sync([]store.Monitor)`, `Sink`, `HeartbeatWriter` (seq per incarnation, batches), `Assigner` (probes still excluded), `Options.Unit` for shortened tests. |
| `store` / `metrics.db`    | Heartbeat key `(node_id, incarnation, seq)`, `InsertHeartbeats` idempotent, gapless `stream_positions`, `HeartbeatsAfter`, incarnation in `metrics.db` (ADR 0012 B4). |
| `replication` | Push best effort; anti-entropy pulls all streams, including those of third nodes. Backoff with jitter (private in the package). |
| `cmd/pulsequorum`       | `NODE_ROLE=probe` only waits for the end ("not implemented yet"). |
| Registry | `nodes` table without `owner_tenant_id`. `nodeFromInfo` discards the owner. `SetNodeHealth` relies on Raft observations and therefore does not capture probes. |

**Constraints from the research**

- gRPC keepalive: A client ping below the server's `MinTime` leads to `GOAWAY too_many_pings`. Without
  `PermitWithoutStream` on the server, this also applies to pings without active streams. grpc-go raises a client `Time` < 10 s
  to 10 s. In grpc-go, `MaxConnectionAge` gets ±10 % jitter. The gRPC documentation advises against client intervals well
  below one minute. Our server policy explicitly allows this (`MinTime` 10 s).
- NAT idle timeouts: AWS NAT Gateway 350 s, Azure NAT Gateway 4 min (default, drops silently without RST), GCP Cloud
  NAT 20 min (established). Home routers and CGNAT are inconsistent. RFC 5382 requires ≥ 2 h 4 min, but in practice
  5 min and less occur. A ping every 30 s is below all known values.
- Backoff: The gRPC connection backoff specification uses 1 s start, factor 1.6, ±20 % jitter, max. 120 s and
  at least 20 s connect timeout. ADR 0006 sets base 1 s, max. 30 s and jitter for us. "Full Jitter" (AWS
  Architecture Blog) distributes reconnect storms best.
- Heartbeats are already idempotent under FA-REP-01. Deduplication needs no new mechanism, only a correct acknowledgment.

## Options

### Question 1: Form of the protocol

**1A Two streams as drafted: `Subscribe` (server stream) and `UploadHeartbeats` (bidi)**

- Pros: The contract already exists. Separate flow control (large assignment snapshots do not block
  upload acknowledgments and vice versa). Both run as HTTP/2 streams over **one** TCP connection; keepalive applies to
  both. Each stream is simple to test on its own.
- Cons: Two streams that must be re-established together during failover. The voter must assign them to a probe session
  via the certificate identity of a probe.

**1B One bidi stream `Session` with `oneof` for assignment, upload, acknowledgment, tick**

- Pros: One session, one lifecycle, unambiguous session assignment.
- Cons: Own multiplexing and flow control in the application protocol, head-of-line blocking between snapshot and
  upload. The contract would have to be redesigned. Harder to test.

**1C Unary calls (`GetAssignment` polling, `Upload` per batch)**

- Pros: Simplest, stateless, robust on unstable connections.
- Cons: FA-PRB-02 (≤ 5 s) requires polling every ≤ 5 s for each probe. More load, no fast failure detection
  via the stream.

### Question 2: Detecting a dead voter (FA-PRB-01 < 30 s) while also meeting FA-PRB-04 (ping 30–60 s)

**2A Only gRPC keepalive (`Time` 30 s, `Timeout` 10 s)**

- Pros: No application logic.
- Cons: With silent packet loss (host gone, partition, Azure NAT drops without RST), the client only detects the failure
  after up to 40 s. Only then does the connection to the next seed begin. This misses < 30 s. A shorter
  ping contradicts FA-PRB-04.

**2B Keepalive 30 s for NAT plus an application tick in the `Subscribe` stream**

- The voter sends an empty `SubscribeResponse` as a tick every 5 s. If it stays silent for 15 s, the session counts as dead,
  and the probe switches.
- Pros: Detection ≤ 15 s, independent of the ping interval. Data frames do not fall under the server's ping policy. The tick also carries the bundle reconciliation from ADR 0039 and the server time.
- Cons: About 1 small message every 5 s per probe (negligible for ≤ 50 probes).

**2C Shorter keepalive (`Time` 10 s, `Timeout` 5 s)**

- Pros: No application logic.
- Cons: Violates FA-PRB-04 (30–60 s). More ping load on mobile and radio connections.

### Question 3: Local buffer

**3A Own `metrics.db` of the probe (SQLite, existing store)**

- The probe opens `metrics.db` like a voter and writes with the existing `HeartbeatWriter`. The buffer is its own
  stream. Uploading means `HeartbeatsAfter(position)`, cleanup means batch deletion.
- Pros: No new dependency, no new format. Incarnation, seq continuation after restart, crash safety (WAL),
  idempotent insertion and range reads are tested. The same semantics as replication between voters.
- Cons: The schema contains tables the probe does not use (rollups, latency minutes). SQLite memory must be kept small for
  NFA-PERF-02 (`cache_size`). The file size follows deletions only with incremental vacuum
  (PF-23, `auto_vacuum=INCREMENTAL` is already set).

**3B bbolt (already a direct dependency via `raft-boltdb`)**

- Key = seq (big-endian), value = protobuf heartbeat, one bucket per incarnation.
- Pros: Very lean, sorted keys suit range reads.
- Cons: New code for incarnation, seq continuation, acknowledgment state and size limit. bbolt does not return freed pages
  to the file system (the file grows up to its peak; compacting only by copying). A second storage format
  alongside SQLite.

**3C Own append log in segments (e.g., 4 MB, CRC per record)**

- Pros: Minimal memory, deleting whole segments is cheap, size limit exact.
- Cons: The most custom code in a delicate place (torn writes, fsync, index from seq to offset, recovery).
  No reuse of existing tests.

### Question 4: Acknowledgment and redelivery during failover

**4A Acknowledgment = gapless position of the probe stream on the receiving voter; the probe deletes immediately**

- Pros: Simple.
- Cons: If the voter dies permanently after the acknowledgment and before replication, the heartbeats are lost.

**4B Acknowledgment as in 4A, but the probe keeps acknowledged heartbeats for a protection period and, after each (re-)
connect, sends from the position of the new voter**

- Pros: Covers the case "acknowledged, but not yet replicated" as long as the protection period is longer than push plus
  anti-entropy (30 s). Duplicates are harmless thanks to the key.
- Cons: Somewhat more disk space. Duplicate transmission after failover (only from the position of the new voter).

**4C Acknowledgment only once the majority of voters has the heartbeat**

- Pros: Strongest guarantee.
- Cons: The voter would have to query positions of other voters. The acknowledgment then depends on replication, and without
  quorum there would be no acknowledgment. This contradicts class B ("writable without quorum").

### Question 5: Health and registry entry of probes (prerequisite for `count` and probe alerts)

**5A The probe periodically writes a Raft command (heartbeat of life)**

- Cons: Log write load proportional to the number of probes. Without quorum there would be no signs of life. Probes may not call
  `Apply` (FA-CLU-05).

**5B Each voter reports its probe sessions in `GetStatus`; the leader decides and writes only changes (
`SetNodeHealth`)**

- Pros: Same pattern as ADR 0017 and ADR 0025. The leader polls `GetStatus` every 30 s anyway. Only
  state changes reach the log. `SetNodeHealth` already exists.
- Cons: Detection on the order of the polling interval. With 30 s polling plus hysteresis, this is ≈ 60–90 s,
  which is sufficient for `count` takeover and alerts.

**5C Health from the freshness of the probe's heartbeats**

- Cons: A probe without monitors appears offline. A buffered backlog simulates health. Not deterministic across voters.

## Decision

**1A, 2B, 3A, 4B, 5B.** In detail:

### 1. Roles and packages

- **Probe side** `internal/probe` (new package): seeds and known voters, connection setup and failover, `Subscribe`
  client, upload client, buffer maintenance. Reused are `scheduler.Scheduler` (`Sync` with the subscribed
  monitors, no `Resolve`, because the configuration arrives already resolved), `scheduler.HeartbeatWriter` as `Sink` into the
  local `metrics.db`, the checker registry and `clusterpki.NodeCert` (certificate, renewal).
- **Voter side** `internal/probegw` (new package): `ProbeService` server, session management, assignment per probe,
  acceptance of the heartbeats. Registered on the cluster port in the `h2` branch.
- **Access:** new level `clusternet.ProbeOnly` for both RPCs (certificate with role `probe`, otherwise
  `PermissionDenied`). `RenewCertificate` stays `AnyNode`. All other RPCs stay `VoterOnly`.
- **`main`:** `runProbe` starts `metrics.db`, self-test (ICMP etc. as on the voter, FA-NODE-06 without Raft parts),
  `NodeCert`, join on first start, checker registry, scheduler, `internal/probe`. HTTP only for `/healthz` and
  `/readyz` on `HTTP_ADDR`, `/metrics` only with `METRICS_ADDR`. No API, no SPA.

### 2. Joining and identity

- First start: No certificate in `DATA_DIR/tls` → `Join` with `CLUSTER_JOIN_TOKEN` to a seed (the join is forwarded to the
  leader, as for voters). The probe checks the CA fingerprint from the token before sending (existing
  `membership.Join` path, PF-10). Stored are key, chain and bundle (ADR 0039: `ca-bundle.pem` is the
  only trust anchor of the probe).
- Subsequent starts: The token is ignored (info log). A rejected certificate (revoked, foreign CA) ends the probe
  with a comprehensible message and exit code ≠ 0 ("rejoin"). There is no endless loop.
- `JoinResponse.voters` is now also populated for probes.
- The leader creates the registry entry on join (see 7), so that the probe appears immediately in the admin UI and assignment.
- Renewal at 2/3 of the lifetime via `RenewCertificate` on the connected voter (`AnyNode`). The voter forwards it to the
  leader. Bundle reconciliation under ADR 0039 Section 6 via the fields in the tick (see 4).

### 3. Connection, keepalive, failover

**Addresses.** `CLUSTER_SEEDS` takes a comma-separated list of `host:port` or `https://host:port` (as in the concept 16.3). In addition,
the most recently learned voter list in `DATA_DIR/probe/voters.json` (from `JoinResponse.voters` and
`SubscribeResponse.voters`). Candidates are the union, seeds first as a fallback in case the learned list
is outdated. The server is verified exclusively via the certificate (`pki.OnlyVoters`, same cluster ID), not
via the hostname.

**Selection.** The candidates are shuffled randomly once at startup so that probes spread out. The probe stays
with the connected voter until the session ends. On switching, it first tries the next candidate **without
waiting**. Only when a whole round fails does backoff follow: base 1 s, factor 2, max. 30 s, full jitter
(`rand(0, min(30 s, 1 s · 2^n))`), as in ADR 0006. Connect timeout per candidate 5 s. The existing backoff from
`internal/replication` is moved into a small shared package `internal/backoff` for this (without behavior change
for replication).

**gRPC parameters**

| Side | Parameter | Value | Reason |
|---------------------------|-------------------------------------|---------------------------------------|------------------------------------------------------------------------|
| Probe (client) | `keepalive.ClientParameters.Time`   | **30 s** | FA-PRB-04, below all known NAT timeouts (Azure 4 min, AWS 350 s)       |
| | `Timeout` | 10 s | |
| | `PermitWithoutStream` | true | Connection stays open between streams |
| Voter (server, existing)  | `EnforcementPolicy.MinTime`         | 10 s | ≤ client `Time`, otherwise `too_many_pings` |
| | `PermitWithoutStream` | true | |
| | `ServerParameters.Time` / `Timeout` | 15 s / 10 s | Server pings itself too, cleans up dead probe connections |
| | `MaxConnectionAge` / `Grace`        | 1 h (±10 % jitter from grpc-go) / 30 s | Certificate rotation takes effect (PF-11), probes redistribute         |

- `MaxConnectionAge` ends both streams after the grace period. The probe treats `GOAWAY`/`Unavailable` after connection age
  as a normal switch: it reconnects immediately, preferably to the same voter, without backoff.
- **Tick (2B):** The voter sends a `SubscribeResponse` without changes every **5 s**. After **15 s** without a message,
  the probe drops the connection (`ClientConn.Close`) and switches. Budget for FA-PRB-01: 15 s detection + ≤ 5 s
  connect + snapshot < 30 s.
- A voter without `ProbeService` (older binary) responds with `Unimplemented`. The probe takes the next candidate (ADR
  0018 Section 6).

### 4. Contract (`probe.proto`, changes before the first implementation)

The contract is not implemented anywhere yet. The changes are therefore free, but they are made only additively, with new
field numbers.

```proto
message SubscribeRequest {
  repeated string capabilities = 1;
  string version = 2;
  uint64 known_revision = 3;          // informational only, see below
  uint32 protocol_version = 4;        // 1; the voter rejects unknown values with FAILED_PRECONDITION
  string incarnation = 5;             // incarnation of the probe's metrics.db
  string name = 6;                    // NODE_NAME
  string region = 7;
  map<string, string> labels = 8;
  int64 wall_clock_unix_ms = 9;       // clock skew (ADR 0020)
  int64 cert_not_after_ms = 10;       // FA-PKI-06
  string cert_issuer_fingerprint = 11;        // ADR 0039
  repeated string trust_bundle_fingerprints = 12; // ADR 0039
  ProbeBufferStatus buffer = 13;      // fill level for admin UI/alerts
}

message ProbeBufferStatus {
  int64 bytes = 1;
  uint64 unacked = 2;
  int64 oldest_unacked_ms = 3;
  uint64 dropped_total = 4;           // discarded due to limit, never acknowledged
}

message SubscribeResponse {
  uint64 revision = 1;                // applied_index of the voter at calculation time
  bool full_snapshot = 2;
  repeated ProbeMonitor upserts = 3;
  repeated string removed_monitor_ids = 4;
  StreamPosition stream_position = 5; // position of the probe stream on this voter
  repeated NodeInfo voters = 6;       // for voters.json (only in the first message and when changed)
  int64 server_time_ms = 7;
  string active_ca_fingerprint = 8;   // ADR 0039
  repeated string trust_bundle_fingerprints = 9; // ADR 0039
}

message UploadHeartbeatsRequest {
  repeated Heartbeat heartbeats = 1;
  // Everything with seq < lost_below is lost on the probe without acknowledgment
  // (buffer limit). 0 = nothing lost.
  uint64 lost_below = 2;
}
```

- **Snapshot and deltas:** Each new `Subscribe` stream begins with a complete snapshot
  (`full_snapshot=true`). `known_revision` is not used for deltas across voter boundaries, because `applied_index` is
  different on each voter. After that, the voter recalculates the probe's assignment on every FSM change signal (like `scheduler.Reconcile`,
  debounced 250 ms). It compares a hash over the resolved configuration per monitor and sends
  only upserts and removals. This keeps FA-PRB-02 (≤ 5 s) with a wide margin.
- **`ProbeMonitor.config_json`** contains secrets in plain text (ADR 0015 point 5). The probe holds them only in memory
  and never writes them to `metrics.db` or logs. A test secures this.
- **Sizes:** Snapshot in parts of ≤ 500 monitors (several messages, `full_snapshot` only on the first). Upload batch
  ≤ 500 heartbeats. The existing `MaxRecvMsgSize` of 4 MB applies, as well as the field limits of replication
  (`message` ≤ 1 KiB, `details` ≤ 16 KiB).

### 5. Buffer (3A)

- The probe uses its own `metrics.db` with the existing schema and store. The incarnation is created as on the voter
  (FA-NODE-03). If the file is missing, there is a new incarnation. The stream then starts at seq 1, and the voters see an
  incarnation change (FA-REP-06, alert under ADR 0035).
- Configure SQLite sparingly for the probe: small read pool (1–2), `cache_size` limited, so that NFA-PERF-02 (< 64 MB
  with 100 monitors) holds. It is measured during acceptance.
- **Acknowledgment state** as watermark `probe_acked_seq` (existing `SetWatermark`). It is increased with each acknowledgment, never
  decreased.
- **Cleanup** (every 60 s, batches ≤ 5,000, FA-UPT-06):
    1. Acknowledged heartbeats that have been acknowledged for **≥ 10 min** (`PROBE_ACK_RETAIN`, protection period for 4B,
       well above push + anti-entropy of 30 s).
    2. Unacknowledged heartbeats older than `PROBE_BUFFER_MAX_AGE` (default **24 h**).
    3. As long as the file is larger than `PROBE_BUFFER_MAX_BYTES` (default **100 MB**, measured as
       `page_count · page_size` after `incremental_vacuum`): the oldest heartbeats by seq.

    - For 2 and 3, the probe sets `lost_below` to the highest deleted unacknowledged seq + 1, increments `dropped_total`
      and logs a warning. The probe does not generate rollups or latency minutes.
- No `fsync` per heartbeat: `synchronous=NORMAL` applies, as on the voter (PF-36). A power failure of the probe may cost
  the last few seconds, which is accepted for class B.

### 6. Upload, acknowledgment, deduplication (4B)

- After each (re-)connect, the probe reads `stream_position` from the first `SubscribeResponse` and sends from
  `max(position, smallest existing seq − 1)`. The window is ≤ 4 unacknowledged batches. After that, new heartbeats
  go out immediately (flush 1 s, as with the `HeartbeatWriter`).
- The voter checks each batch (rules for tenant and identity checks: ADR 0035). Then:
    1. `InsertHeartbeats` (idempotent, `ON CONFLICT DO NOTHING`)
    2. `OnStored` to the aggregator (ADR 0021)
    3. `Replicator.Publish` to the other voters (best effort, ADR 0012 B3)
    4. Response with the gapless `StreamPosition` of the probe stream
- `lost_below`: The voter raises the position of the **own stream of the calling probe** (node ID from the certificate)
  with `AdvanceStreamPosition` to `lost_below − 1`. Without this, the position would stick at the gap, and every reconnect
  would resend endlessly. A probe cannot affect other streams this way. `lost_below` is set only for **never acknowledged, truly lost** heartbeats, never for acknowledged-and-deleted ones. Otherwise a
  voter could cover a gap that another voter would still fill.
- **Deduplication:** The key `(node_id, incarnation, seq)` makes every repetition harmless. AS-08 "no duplicates"
  is thus a property of the schema, not of the protocol. The test checks it nonetheless.
- **Late heartbeats:** Redelivered heartbeats end up in raw data, history and latency charts. Consensus slots
  that have already been evaluated do not change them (ADR 0021). An offline probe counts there as a "missing report".
  Rollups wait for late heartbeats at most `maxReplicationHoldBack = 1 h` (`internal/uptime`). Afterwards, buffered
  probe heartbeats are missing from the hourly rollups of the probe series (consensus series unaffected). See open question F3.

### 7. Registry, health, assignment (5B)

- **Registry:** New command `RegisterProbe{NodeInfo node, string owner_tenant_id}` with minimum version **10** (ADR
  0018). `RegisterNode` stays at the base version and for voters. Only a voter proposes the command: the leader on
  join, and the gateway voter on `Subscribe`, when name, region, labels, version or capabilities have changed.
  Role, ID and owner always come from the certificate, never from the request. Migration (expand):
  `nodes.owner_tenant_id TEXT NOT NULL DEFAULT ''`, `nodes.incarnation TEXT NOT NULL DEFAULT ''`. Below level 10, the gateway accepts
  probes but does not register them. They then receive an empty assignment and a log warning.
- **Sessions in `GetStatus`:** new additive field `repeated ProbeSession probe_sessions` (`node_id`,
  `connected_since_ms`, `last_message_ms`). The leader merges the reports of all voters.
- **Health:** Unhealthy if **60 s** pass with no voter reporting a live session. Healthy again after **30 s**
  of uninterrupted session. The leader writes changes with the existing `SetNodeHealth`. 60 s is above the failover budget (30 s)
  and the polling interval, so that a voter switch does not flutter. New leader: grace period as in ADR
  0017, or a full `GetStatus` round.
- **Assignment:** `Assigner.candidates` takes up probes, with the tenant rule from ADR 0035:
    - `all`: all capable voters + all capable **public** probes (concept 7.1)
    - `count`: rendezvous across healthy, capable voters + public probes
    - `nodes`: the named nodes, if capable and permitted for the tenant
    - The golden test of the weights remains unchanged.
- **Removal:** Existing `RevokeNode` (registry entry removed, certificates revoked). A connected probe is rejected at the
  next handshake; the gateway closes running sessions immediately on revocation.

### 8. FA-PRB-07: Quorum neutrality

Binding and tested:

- The join of a probe never calls `AddVoter`/`AddNonvoter`. Probes are never in the Raft configuration.
- ALPN `uc-raft/1` rejects probe certificates (existing test).
- `Apply`, `GetStatus`, `RemoveNode` and replication stay `VoterOnly`. Probes never propose commands.
- Command level (ADR 0018), degraded count "x/n nodes" (ADR 0024), promotion and leader election count only voters of the
  Raft configuration.
- Probes have no degraded mode (ADR 0024). Without quorum, they keep checking and buffering. A voter accepts uploads
  even without quorum (class B); there are then no assignment changes.

### 9. Test strategy

| Level | Content | Tool |
|---------------------------|---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|--------------------------------------|
| Unit (`internal/probe`)   | Candidate list, shuffling, backoff with full jitter (deterministic randomness), tick timeout, buffer cleanup (order 1–3, `lost_below`), acknowledgment state, snapshot/delta application, no plain-text secret in `metrics.db`/log | Table tests, fake clock |
| Unit (`internal/probegw`) | Delta calculation, hash comparison, tick, acceptance/rejection of batches, `lost_below` only for the own stream, session replacement (new session of the same probe closes the old one) | bufconn |
| Integration in-process    | 3 voters (`clusterhost` harness) + 2 probes over real mTLS on `127.0.0.1`: snapshot ≤ 5 s after monitor change, leader kill and kill of the connected voter → switch < 30 s, no gap, identical checksums per `(probe, incarnation)` on all voters (FA-REP-02) | `go test ./internal/clusterhost/...` |
| FA-PRB-07 | 3 voters + 5 probes: stop 2 voters → quorum gone, despite probes. Stop all probes → leader, quorum and command level unchanged. Raft configuration never contains a probe | Integration |
| **AS-08 shortened** (CI)  | `scheduler.Options.Unit = 10 ms`, `PROBE_ACK_RETAIN`/limits scaled. "1 h offline" = 360 intervals with 1 s-interval monitors. Separation via a closable listener or dialer fault injection. Checks: all seq 1..N on all voters, `COUNT = MAX(seq)` per stream, no gap, no duplicates, `dropped_total = 0`. Additional overflow case: limit small → `lost_below` raises the position, no endless resend | `go test -run AS08` |
| AS-08 full (chaos)        | Probe container in its own network behind a NAT container (iptables `MASQUERADE`, `nf_conntrack_tcp_timeout_established=120`). Keepalive 30 s must keep the connection for 24 h (no reconnects except `MaxConnectionAge`). 1 h `iptables DROP` at the NAT → redelivery, comparison of heartbeat sets via the voter APIs. CI short run 15 min with 2 min disconnect, 24 h as a manual/nightly run | `test/chaos` (new scenario `as08`) |

## Consequences

- **Positive:**
    - Hardly any new mechanics: buffer, deduplication, gap semantics and replication follow the voter model. No new
      dependency.
    - NAT-compatible under known timeouts. Failure detection decoupled from the ping interval.
    - Failover without central coordination. Distribution of probes via randomness and `MaxConnectionAge`.
    - Probes affect neither quorum nor command level.
- **Negative / risks:**
    - The probe's SQLite memory must be demonstrated for NFA-PERF-02. The fallback would be 3B, with its own code.
    - Acknowledged-but-not-replicated data followed by permanent loss of the voter loses data after the protection period (10 min) has
      expired. This is very unlikely, because push runs immediately and anti-entropy every 30 s.
    - If the stream on one voter stays stuck at a gap that only a permanently dead voter could fill, this ends
      only with retention. This is visible as replication lag.
    - After a buffer overflow, heartbeats are lost (deliberately limited). Visible via `dropped_total`.
    - Redelivered heartbeats do not change evaluated consensus slots. With > 1 h delay, they are missing from the
      hourly rollups of the probe series (F3).
    - New command and migration: level 10, feature gate under ADR 0018. Probes work fully only after all
      voters have been updated.
    - Plain-text secrets go to public probes. This is the trust level "platform node". Private probes: ADR
      0035.
- **Follow-up work:**
    - Requirements specification: PF-30 is missing from the risk table 12.x (referenced only from FA-PRB-04). Add:
      "NAT/firewall idle timeouts silently cut long streams; gRPC keepalive vs. server enforcement
      (`too_many_pings`)".
    - New variables in 9.5: `PROBE_BUFFER_MAX_AGE`, `PROBE_BUFFER_MAX_BYTES`, `PROBE_ACK_RETAIN`.
    - Add the 5 s tick to FA-PRB-04.
    - Compose example `deploy/probe` (NFA-PORT-02). Operations documentation "probe behind NAT".
    - Admin UI: probes with version, session (voter), buffer state, health.

### Open questions for the project owner

- **F1 – Public probes in `all`:** According to concept 7.1, public probes automatically take part in all `all` monitors
  of all tenants. This changes reporters and consensus of existing monitors as soon as a probe joins. Proposal: keep
  it this way (concept). Alternative: probes only via `count`/`nodes`, or from P6 onward via labels.
- **F2 – Failure detection:** Is the 5 s tick / 15 s timeout sufficient, or should the tick be configurable
  (`PROBE_SESSION_TIMEOUT`)?
- **F3 – Late probe heartbeats and rollups:** Accept (raw data complete, hourly rollup of the probe series
  incomplete with > 1 h delay), or recalculate "dirty hours" (own change to the uptime job, own
  ADR)? Proposal: accept and document. Acceptance AS-08 concerns heartbeats, not rollups.
- **F4 – Protection period `PROBE_ACK_RETAIN` = 10 min:** agreed?
- **F5 – Probe HTTP:** Only `/healthz`/`/readyz` on `HTTP_ADDR` (default `:8080`), or off by default so that a
  probe opens no port at all?

## Approval

| Date       | Status   | By     | Note |
|------------|----------|--------|------------------------------------------|
| 2026-11-19 | Proposed | Claude | Preparation AP-5.1; open questions F1–F5 |
| 2026-11-20 | Accepted | Project owner | in chat; 1A confirmed, open questions as proposed |
