# Spike AP-0.14: Raft, FSM, heartbeat replication

> **Throwaway prototype.** Code from this directory is **never** taken over into the product code (CLAUDE.md, rule 2).
> Own `go.mod`, so that the main module does not inherit any dependencies.

Goal: check the riskiest assumptions from [ADR 0005](../../docs/adr/0005-consensus-raft.md) and [ADR 0006](../../docs/adr/0006-inter-node-communication.md) with three voters in containers, before the ADRs are decided. The ADRs themselves were **not** changed; the recommendations are listed below in [Recommendations](#recommendations-for-the-adrs).

## Short summary

- All seven checkpoints are confirmed. Both measurement runs (Raft timeouts 1000 ms and 500 ms) ran through without errors.
- New leader after `kill -9` of the leader:
  - **1.8–2.5 s** with the default timeouts (1000 ms),
  - **1.1–1.7 s** with 500 ms,
  - **0.2–0.4 s** for an orderly stop with leadership transfer.
  - NFA-REL-02 (< 10 s) and FA-NODE-04 (< 5 s) are clearly met.
- `hashicorp/raft` **v1.8.0** (latest version) contains the fix for the membership bug from the raft-dev thread of 2015 (details in [checkpoint 7](#checkpoint-7-membership-bug-across-term-boundaries)).
- ALPN multiplexing (`uc-raft/1` and `h2` on one TLS port with mTLS) works without anomalies.
- Most important corrections to the ADRs (all points under [Recommendations](#recommendations-for-the-adrs)):
  1. **Class A data in its own SQLite file.** `VACUUM INTO` always copies the whole database, not individual tables.
  2. **Tighten the promotion criterion.** "Index distance < 100" promotes an empty node to voter immediately.
  3. **Deleted node under the same address:** Raft rejects duplicate addresses. The old ID must be removed first; this requires a documented procedure.
  4. **The heartbeat high-water mark must mean "gap-free up to"**, not `max(seq)`.
  5. **Raft replication backoff:** After a network partition, a follower catches up on the log only up to about 10 s later, although it already sees the leader again. This must be visible in the health status.

## Structure

| File | Content |
|------|---------|
| `main.go` | Configuration via env, node ID, bootstrap/join decision, Raft setup, observer, shutdown with leadership transfer |
| `tlsmux.go` | Spike CA (`spike pki`), TLS 1.3 listener with mTLS, ALPN dispatch, `raft.StreamLayer`, HTTP/2 client |
| `fsm.go` | Deterministic FSM on SQLite (`state.db`): request dedup, applied index in the same transaction, snapshot via `VACUUM INTO`, restore via file swap |
| `heartbeat.go` | Heartbeats in `hb.db`; push per peer with a bounded buffer; anti-entropy (watermarks + FetchRange) |
| `api.go` | Write forwarding, join workflow (nonvoter → catch up → voter, serialized by a mutex), admin API for the script |
| `bench.go` | `spike vacuumbench`: cost of `VACUUM INTO` when heartbeats are in the same file |
| `compose.yml`, `Dockerfile` | 3 voters; image `FROM scratch` with a static binary |
| `scenarios.sh` | Builds everything, starts the cluster and runs scenarios S0–S6 |
| `results/run-*.txt` | Output of the two measurement runs. Container logs are in `results/logs/` and are not checked in. |

### Topology

- Three containers `spike-n1..3` in two networks:
  - `raftspike-cluster`: inter-node traffic only, alias `raft-nX`, port 9443. The advertise address is stable via DNS.
  - `raftspike-mgmt`: admin HTTP, published as `localhost:1800X`.
- Network partition via `podman network disconnect raftspike-cluster spike-nX`. The node remains observable via the admin network during this.
- Inter-node traffic runs over **one** TLS port with ALPN:
  - `uc-raft/1` → `raft.NetworkTransport` with its own `StreamLayer`,
  - `h2` → `net/http` with HTTP/2, JSON instead of gRPC (sufficient for the spike). Forwarding, join, push, watermarks and fetch run over this.
- Data directory per node:
  - `node_id`,
  - `raft.db` (raft-boltdb/v2: log and stable store),
  - `snapshots/`,
  - `state.db` (class A),
  - `hb.db` (class B, with incarnation in `hb_meta`).

### Running

```bash
cd spikes/raft
./scenarios.sh                    # default: RAFT_TIMEOUT_MS=1000
RAFT_TIMEOUT_MS=500 ./scenarios.sh
KEEP=1 ./scenarios.sh             # leave the cluster running afterwards
```

Prerequisites: Go, `podman` + `podman-compose` (or `CTR=docker COMPOSE="docker compose"`), `jq`, `curl`, `perl`.

Deliberately set spike parameters in the script:
- `RAFT_TRAILING_LOGS=5`: After a snapshot, logs are truncated immediately. A rejoining node must therefore catch up via **InstallSnapshot**.
- `JOIN_HOLD_MS=1500`: The leader holds the membership mutex for at least 1.5 s during catch-up. Only this way can overlapping concurrent joins be demonstrated.
- Heartbeat every 100 ms, anti-entropy every 2 s.

### Measurement environment

| | |
|---|---|
| Host | macOS, arm64 |
| Containers | Podman 6.1.4 (applehv VM), podman-compose 1.6.0 |
| Go | 1.27.2 |
| Libraries | `hashicorp/raft` v1.8.0, `raft-boltdb/v2` v2.4.2, `modernc.org/sqlite` v1.60.1, `google/uuid` v1.6.0 |

All three containers run on the same host. There is no artificial latency. The figures are therefore lower bounds for real networks.

## Results per scenario

Values from `results/run-20261019-075848-t1000.txt` (T=1000 ms) and `results/run-20261019-080129-t500.txt` (T=500 ms). "T" is `HeartbeatTimeout = ElectionTimeout`, `LeaderLeaseTimeout = T/2`.

### S0: Bootstrap, bulk data, concurrent join (checkpoints 1–3)

- n1 starts without `CLUSTER_JOIN` and without state and bootstraps alone → leader.
- A bulk command with 10,000 configuration rows (about 6 MB) is then applied: 60–75 ms as **one** log entry.
- Snapshot of n1 (`VACUUM INTO`, 6.07 MB): 21–39 ms.
- n2 and n3 start at the same time with `CLUSTER_JOIN=raft-n1:9443`:
  - n2: nonvoter after 1–3 ms, voter after catching up.
  - n3: **waited 1,342–1,357 ms for the membership mutex** and was only admitted as a nonvoter after that.
  - The joins therefore ran strictly one after another (FA-CLU-04).
- Afterwards the FSM fingerprints (SHA-256 over all rows) match on all three nodes.

### S1: Bootstrap detection from persisted state (checkpoint 1)

| Action | Decision | Result |
|--------|----------|--------|
| n1 (bootstrap node) recreated with `CLUSTER_JOIN=raft-n2:9443` | `resume (existing raft state; CLUSTER_JOIN and bootstrap ignored)` | one cluster, 3 voters |
| n2 recreated **without** `CLUSTER_JOIN` | `resume …` | no second cluster, 3/3/3 voters, one leader |

`raft.HasExistingState` (checks term, log and snapshots) is sufficient as the criterion. PF-01 is therefore covered.

### S2: Write forwarding and request dedup (checkpoints 3 and 4)

- A `PUT` to a follower is forwarded to the leader (`forwarded:true, applied_by:<leader>`).
- The same `X-Request-ID` via another follower yields `deduped:true` with the **same** `version_id` (UUIDv7 from the original leader).
- All nodes then read the same value and the same version.
- Latency (curl, mean over 20 writes): leader 22–26 ms, via follower 22–28 ms. Forwarding therefore costs only about 1–2 ms locally.

### S3: `kill -9` of the leader, 5 rounds (checkpoint 6)

| Round | T=1000: election / first write | T=500: election / first write |
|-------|--------------------------------|-------------------------------|
| 1 | 2164 / 2198 ms | 1425 / 1461 ms |
| 2 | 2518 / 2551 ms | 1198 / 1233 ms |
| 3 | 2399 / 2433 ms | 1650 / 1685 ms |
| 4 | 2356 / 2391 ms | 1201 / 1238 ms |
| 5 | 1825 / 1917 ms | 1118 / 1178 ms |
| **Range** | **1.8–2.5 s** | **1.1–1.7 s** |

- "Election": time until both survivors report the same new leader.
- "First write": time until the first successful `PUT`.
- **Dedup after leader change:** In all 10 rounds a retry with the same request ID at the new leader returned `deduped:true` and the same `version_id`. No duplicate was created (FA-CLU-06, PF-04).
- The killed node was a follower with an identical FSM again 0.25–0.6 s after `podman start`.
- **Orderly stop (SIGTERM):** `LeadershipTransfer` took 3–134 ms. New leader after **195–385 ms**.

### S4: Network partition 2|1 with the leader in the minority (checkpoint 6)

| Measure | T=1000 | T=500 |
|---------|--------|-------|
| Majority elects new leader | 2543 ms | 1047 ms |
| Old leader steps down (per log after `LeaderLeaseTimeout`) | about 0.5–0.6 s after the cut | about 0.3 s |
| Write on the minority | immediately 503 "no leader" (19–21 ms) | same |
| Read on the minority | 200, stale data (intended) | same |
| Minority term after 15 s | **unchanged at 12** (Pre-Vote) | same |
| After healing, the node follows the new leader | 843 ms | 310 ms |
| Minority FSM converges | **5.8 s** after healing | **9.1 s** after healing |
| Heartbeat gap closed (per log, anti-entropy) | < 1 s after healing | < 0.5 s (334 resp. 157 rows in 2–3 ms) |

- The majority keeps writing. The minority only reads.
- Thanks to **Pre-Vote** (enabled by default since v1.7.0), the isolated node does not increase its term. After healing, the leader rejects its pre-vote ("rejecting pre-vote request since we have a leader"). There is no disruptive re-election.
- **Surprise:** Raft heartbeats resume immediately after healing, so the node reports the correct leader straight away. However, **log replication** to it only resumes 5–9 s later.
  - Cause: after errors, `replicateTo` waits `backoff(10ms, failures, 12)`, i.e. up to **10.24 s** (`replication.go`, `util.go`).
  - Only the heartbeat backoff is capped at `HeartbeatTimeout/2`.
- The "hb gap closed 6.5/9.4 s" in the run output is a measurement artifact: the script checks only after FSM convergence. According to the container log, anti-entropy closes the gap a few hundred milliseconds after healing.
- **Push path:** A push to the disconnected peer hangs until the HTTP/2 ping timeout takes effect. This was about 8 s (`SendPingTimeout` 5 s + `PingTimeout` 3 s). Afterwards batches are discarded; anti-entropy fills them in.

### S4b: Network partition 2|1 with a follower in the minority

- Leader and majority continue writing undisturbed (20/20 writes).
- A write to the isolated follower took **about 7–8 s** until `http2: client connection lost` came (→ 503 `result_unknown`).
  - The follower still knew the leader and forwarded the request.
  - The request then hung until the HTTP/2 ping timeout.
- After healing, the follower had an identical FSM again after 2.8–3.0 s.

### S5: Deleting a node's data directory (checkpoints 5 and 6)

1. Volume of n2 deleted, then 10 writes and a snapshot on the leader.
2. n2 starts again with a **new node ID and new incarnation**.
3. Join attempt → **409**: "address already used by another server id". Raft rejects duplicate addresses in `checkConfiguration`. The spike deliberately does not remove automatically (FA-CLU-08).
4. The cluster remains writable with 2/3 voters.
5. The operator removes the old ID (`RemoveServer`). Then join as nonvoter, catch-up via **InstallSnapshot** (6.09 MB, restore in **12–27 ms**), promotion to voter. Total duration 3.4–3.5 s, of which 1.5 s is the artificial `JOIN_HOLD_MS`.
6. Result:
   - FSM identical.
   - The heartbeat stream of the **old** incarnation is fully preserved on the other nodes (716/716 resp. 693/693).
   - The new n2 has received it back completely via anti-entropy.
   - There is no data loss (FA-REP-06, PF-12).

### S6: Restart of all nodes (checkpoint 6)

| Variant | T=1000: leader / first write | T=500: leader / first write |
|---------|------------------------------|-----------------------------|
| `kill` all three, then start | 1835 / 1872 ms | 2252 / 2288 ms |
| `stop` (SIGTERM) all three, then start | 1485 / 1521 ms | 901 / 940 ms |

The times include the container start.

- All nodes: `has_existing_state=true` → `resume`.
- `NoSnapshotRestoreOnStart=true`, because `state.db` is at least as current as the newest snapshot.
- On start, Raft replays the log from its own last snapshot. The FSM skips these entries based on the stored index (`skipped_on_replay` = 89–90 on n1, 1–2 on the others).
- Afterwards the FSM fingerprints match on all nodes. The row count grew by exactly the one test write.
- The heartbeat streams are complete, and `seq` continues in the same incarnation.

### Additional measurement: `VACUUM INTO` with heartbeats in the same file

`spike vacuumbench`, host SSD:

| Content | Duration of `VACUUM INTO` | Snapshot size |
|---------|---------------------------|---------------|
| 10k configuration rows | 11–14 ms | 5.3 MB |
| + 1 million heartbeats | 130 ms | 24.3 MB |
| + 5 million heartbeats | 663 ms | 106.4 MB |

Extrapolation for 100 monitors × 1/min × 3 voters × 90 days ≈ 39 million rows: about 5 s and about 0.8 GB **per snapshot**. Every InstallSnapshot would transfer this amount. With a separate `state.db`, the snapshot stays at about 6 MB.

## Checkpoint 7: membership bug across term boundaries

This concerns the raft-dev thread from 2015 (Ongaro): single-server changes are unsafe if a new leader introduces a configuration change before it has committed an entry from its own term.

Finding for **v1.8.0**. This is the current version; `go list -m -versions` shows no newer 1.8.x.

- `raft.go`, `configurationChangeChIfStable()`: configuration changes are accepted only when
  1. the last configuration is committed **and**
  2. `getCommitIndex() >= leaderState.commitment.startIndex`, i.e. the leader has committed its no-op from the current term.
- The code explicitly refers to the raft-dev thread (`groups.google.com/forum/#!msg/raft-dev/t4xj6dJTP6E/...`).
- Additionally in `runLeader`: every new leader first writes a `LogNoop`. At most **one** uncommitted configuration exists in the log.
- `nextConfiguration()` supports optimistic concurrency via `prevIndex`.
- There is no separate entry for it in `CHANGELOG.md`. The fix most likely belongs to the rework `library-v2-stage-one`, which was released as v1.0.0 (server IDs, versioned protocol). This cannot be read unambiguously from the changelog alone; the code finding above is authoritative.

**Result:** The check named in ADR 0005 is done; the fix is included. The library already serializes individual configuration changes itself. The mutex on the leader is needed only for **multi-step** procedures (nonvoter → catch up → voter; remove → add).

## Surprises and findings

1. **`VACUUM INTO` has no table selection.** ADR 0005 says "`VACUUM INTO` of a copy of the class A tables". This works only if class A lies in its **own file** (measurement above).
2. **"Fuzzy" snapshot is safe and does not block `Apply`.**
   - `Snapshot()` returns immediately. The actual `VACUUM INTO` runs in `Persist` in parallel with further `Apply` calls.
   - The copy can therefore be newer than the snapshot index. This does no harm: `raft_meta.applied_index` is in the copy, and `Apply` skips everything up to this index.
   - Prerequisite: **all** FSM state, including the dedup table and the applied index, lies in the same file and is written in **one** transaction per entry.
3. **Fast restart works:**
   - `NoSnapshotRestoreOnStart` may be set only if `state.db.applied_index >= latestSnapshot.Index`. Otherwise (e.g. `state.db` lost, `raft.db` still present), Raft must apply the snapshot.
   - On start, Raft still replays the log from its own last snapshot. The FSM must skip these entries cheaply.
4. **The promotion criterion "distance < 100 entries" is deceptive.**
   - With a short log (fresh cluster), an empty joiner passes the check immediately.
   - The same applies if a single entry carries large data or an InstallSnapshot is still running.
   - The spike additionally requires: the joiner has applied **at least the index of its own `AddNonvoter` entry**.
   - `hashicorp/raft` does not expose the match index per follower publicly. The leader must query the joiner for its `AppliedIndex` via RPC.
5. **Deleted node at the same address.** `checkConfiguration` forbids duplicate addresses. A newly set up node with the same DNS address can join only after the old ID is removed. With 3 voters there is no failure reserve during this window (2 of 2).
6. **Replication backoff after network partition up to 10.24 s** (see S4). The node appears "healthy" (it has a leader), but until then it delivers stale read data.
7. **Write forwarding can hang until the transport timeout** if the follower is cut off from the leader but still knows it (S4b: 7–8 s).
8. **High-water mark = gap-free, not `max(seq)`.** The push path can deliver `seq` 200 while 150–199 were discarded. A `max` mark would never request the gap. The spike computes `contig` (all `seq` in 1..contig present) via SQL.
9. **The incarnation belongs in the heartbeat database itself.** If it lies in a separate file, `hb.db` can be lost while the incarnation remains. Then `seq` starts again at 1 under a known incarnation (PF-12). The spike stores it in `hb_meta`.
10. **`net/http` selects HTTP/2 only for `*tls.Conn`.** A conn handed from the mux to `http.Server.Serve` must not be wrapped. Otherwise the server falls back to HTTP/1.1, or ALPN `h2` does not match. The same applies to gRPC; see recommendation 0006-1.
11. **Own errors while building the FSM:** A passed-through `sql.ErrNoRows` from the dedup check made the first bulk command fail on every node in the same way. That was deterministic, but wrong. It was found only by comparing fingerprints and counting rows. This confirms FA-CLU-07 (determinism test). In addition, an `Apply` error must not be silently returned as a result; see recommendation 0005-7.

## Recommendations for the ADRs

The ADRs were not changed. The following points are proposals for review by the project owner.

### ADR 0005 (consensus/FSM)

1. **Refine point 4 (snapshots):** Class A data lies in its **own SQLite file** (`state.db`), class B (heartbeats, aggregates) in a second file. Joins across both files run via `ATTACH` where needed.
   - Snapshot = `VACUUM INTO` of `state.db` in `Persist`. A "fuzzy" snapshot is allowed, see finding 2.
   - Restore = file swap under a write lock, followed by reopening.
   - This also affects ADR 0004 (persistence).
2. **Extend point 2:** Compute `NoSnapshotRestoreOnStart = (state.applied_index >= latestSnapshot.Index)` at startup. The FSM skips entries `<= applied_index`. This must be documented and tested.
3. **Change point 7 (promotion):** Promote when the joiner has **applied at least the index of its `AddNonvoter` entry** and its distance to `LastIndex` is < N.
   - This requires an RPC `ClusterService.GetStatus` (`applied_index`). The match index is not public in `hashicorp/raft`.
   - Overall timeout (e.g. 10 min for large snapshots) with abort: the node remains a nonvoter, and a system alert is raised.
4. **Refine point 7 (serialization):**
   - The library already serializes individual changes (`configurationChangeChIfStable`, at most one uncommitted configuration).
   - The leader mutex secures the multi-step procedures.
   - The mutex is leader-local. After a leader change, the join handler must continue idempotently: if the node is already a nonvoter, go directly to promotion; the spike does it this way.
   - Additionally use `prevIndex` from `GetConfiguration()`.
5. **New point "replace node"** (affects FA-CLU-08/-10):
   - A join with a new ID under an address already in use is rejected with **409 + old ID**.
   - The UI/CLI offers "replace node": `platform-admin` confirms, then Remove(old) and Join(new) follow, serialized.
   - The runbook states: during the replacement, a 3-node cluster has no failure reserve. Anyone who wants to avoid this temporarily uses a **different** advertise address for the new node (4 voters, quorum 3) and removes the old one only afterwards.
6. **Timeouts:**
   - Keep `HeartbeatTimeout = ElectionTimeout = 1000 ms` (library default) as the default. Measured: 1.8–2.5 s failover without network latency, so a large margin to NFA-REL-02 (< 10 s) with up to 100 ms latency.
   - 500 ms brings about 0.8 s, but is more prone to GC pauses and jitter. It is therefore configurable, but not the default.
   - Explicitly keep **Pre-Vote** enabled (default since v1.7.0) and mention it in the ADR.
7. **`Apply` errors:** An SQL error in `Apply` must halt the node (readiness false, process exit). A silent error return would lead to diverging FSMs. Determinism test (FA-CLU-07) plus fingerprint comparison of the class A tables between voters as self-monitoring (P3).
8. **Pin the error mapping (FA-CLU-06):**
   - `ErrNotLeader`/`ErrEnqueueTimeout` → nothing in the log, safe to retry.
   - `ErrLeadershipLost`/`ErrRaftShutdown`/forwarding transport errors → 503 "result unknown".
   - Confirmed in the spike in 10/10 rounds.
9. **Health/readiness:** "has a leader" is not enough. After a network partition, a follower lags behind because of the replication backoff (up to 10.24 s, not configurable).
   - Health should show `applied_index` against the leader's commit index (via status RPC), or `LastContact`.
   - This fits FA-NODE-05 and NFA-PERF-05.

### ADR 0006 (inter-node, replication)

1. **Option A (one port, ALPN) is confirmed.** Raft over `NetworkTransport` with its own `StreamLayer` and TLS 1.3/mTLS ran in all scenarios without anomalies. For gRPC as the `h2` branch:
   - Hand the already handshaked `*tls.Conn` to `grpc.Server.Serve`, with TransportCredentials that provide the existing TLS state as `AuthInfo` (no second handshake),
   - or alternatively place the mux in the `tls.Config.GetConfigForClient`/ALPN path.
   - This is work for AP-0.13 resp. P2. The spike used `net/http` with HTTP/2 instead.
2. **Define the high-water mark** as "the highest `seq` up to which everything is present without gaps", not `max(seq)`.
   - With retention, the definition needs a lower bound: gap-free from the retention horizon.
   - Alternatively, time-based bucket checksums. This should be set in the ADR or the proto contract before P2.
3. **Push is "best effort", anti-entropy is the truth.** Failed push batches are discarded instead of being resent. This is simpler and correct in the spike (gaps were closed in each case in < 1 s after reconnection). Anti-entropy pulls **all** streams the peer knows, including those of third parties.
4. **Store the incarnation in the heartbeat database** (finding 9), not only "in the data directory".
5. **Specify keepalive/timeouts.** A dead HTTP/2 stream was detected only after about 8 s (ping 5 s + 3 s). With the gRPC keepalives named in the ADR (15 s for voters) it would be 15–20 s.
   - For heartbeats this is not critical: a buffer of 256 at 100 ms corresponds to about 25 s, after which anti-entropy takes over.
   - **Write forwarding**, on the other hand, needs its own short deadline budget (≤ 3 s).
   - In addition, send 503 immediately if `LastContact` to the leader is older than about 2 × `HeartbeatTimeout` (finding 7).
6. **Trigger anti-entropy also on Raft events** (observer `PeerObservation`/`ResumedHeartbeatObservation`), not only after a successful push following errors. This way the gap also closes quickly when the push path is still hanging on a dead stream.

## Limits of the spike

- All containers run on one host without artificial latency or packet loss. NFA-REL-02 (≤ 100 ms latency) is not measured directly.
- Partitions via `network disconnect`: new connections fail immediately on DNS ("no such host"). Existing connections become dead TCP streams. Asymmetric partitions and pure packet loss (`tc netem`) are not tested.
- Not covered:
  - gRPC (only HTTP/2 + JSON), probes, CA rotation, join token,
  - clock skew, full disk,
  - 5-voter cluster, load with many monitors,
  - snapshot loops (PF-08) with large snapshots under write load.
- Join identity in the spike: cert CN = node name (n1..n3). In the product the certificate is bound to the node ID and issued via a join token.
- `JOIN_HOLD_MS` and `RAFT_TRAILING_LOGS=5` are artificial spike settings (see [Running](#running)).
