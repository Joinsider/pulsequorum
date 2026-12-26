# ADR 0012: Clarifications from the spikes (Raft, SQLite)

|                 |                                                                                                                                                                                                                         |
|-----------------|-------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| **Status**      | Accepted                                                                                                                                                                                                                |
| **Date**        | 2026-10-19                                                                                                                                                                                                              |
| **Decider**     | Project owner                                                                                                                                                                                                                |
| **References**  | Supplements (does not replace) ADR 0004, 0005, 0006 · Spikes [AP-0.14](../../spikes/raft/README.md), [AP-0.15](../../spikes/sqlite/README.md) · FA-CLU-03/04/06/08/10, FA-NODE-05, FA-REP-01/03/04, PF-01, PF-04, PF-12, PF-24 |

## Context

The spikes AP-0.14 (Raft with 3 voters) and AP-0.15 (SQLite benchmark) have essentially confirmed the accepted
ADRs 0004–0006:

- Bootstrap detection, non-voter join, write forwarding, request dedup, snapshot/restore and heartbeat replication with
  incarnation work as planned.
- Failover after `kill -9` of the leader takes 1.8–2.5 s, with leadership transfer 0.2–0.4 s (NFA-REL-02 requires < 10 s).
- `hashicorp/raft` v1.8.0 contains the fix for the membership bug across term boundaries (open check point from ADR
  0005).
- A TLS port with ALPN (`uc-raft/1` and `h2`) runs without anomalies.

However, gaps and inaccuracies have come to light. Because they change the behavior of accepted ADRs, they are decided
together here (CLAUDE.md, Rule 2). The original ADRs remain valid; in case of contradiction, this ADR applies.

## Decision

### A. Consensus and FSM (supplements ADR 0005)

**A1 – Snapshot only from `state.db`.** `VACUUM INTO` always copies the entire database, not individual tables. The
wording "copy of the class-A tables" in ADR 0005 is replaced by:

- Class A lives exclusively in `state.db` (as already foreseen in ADR 0004), class B never.
- Snapshot = `VACUUM INTO` of `state.db` in `FSMSnapshot.Persist`. A "fuzzy" snapshot (copy newer than the snapshot
  index) is allowed, because the applied index is contained in the copy and `Apply` skips older entries.
- Prerequisite: **all** FSM state, including the dedup table and the applied index, lies in `state.db` and is written in
  **one** transaction per log entry.
- Restore = file swap under write lock, followed by reopening.
- Measurement: with 5 million heartbeats in the same file, the snapshot would be 106 MB instead of 6 MB.

**A2 – Fast restart.** On startup, `NoSnapshotRestoreOnStart = (state.applied_index >= latestSnapshot.Index)` applies.
If `state.db` is missing or older, Raft installs the snapshot. The FSM skips all entries `<= applied_index` without side
effects. Both are tested.

**A3 – Promotion to voter.** "Index gap < 100" alone is not sufficient: an empty joiner passes the check immediately if
the log is short. New criterion:

- The joiner has **at least applied the index of its own `AddNonvoter` entry** **and** its gap to `LastIndex` is < 100.
- Because `hashicorp/raft` does not expose the match index per follower publicly, the leader asks the joiner via a new RPC
  **`ClusterService.GetStatus`** (including `applied_index`, `last_contact`).
- Overall timeout 10 min (large snapshots). If it is exceeded, the node remains a non-voter and a system alert is raised.

**A4 – Serialization of membership changes.** The library already allows at most one uncommitted configuration
(`configurationChangeChIfStable`). The leader mutex from ADR 0005 only secures **multi-step** procedures
(non-voter → catch up → voter; remove → add). Because the mutex is local to the leader, the join handler continues
idempotently after a leader change: if the node is already a non-voter, promotion follows directly. Changes use
`prevIndex` from `GetConfiguration()`.

**A5 – Replacing a node.** Raft forbids duplicate addresses. A join with a new node ID under an address that is already
taken is rejected with **HTTP 409 and the old node ID**. Nothing is ever removed automatically (FA-CLU-08).

- UI and CLI offer "Replace node": the `platform-admin` confirms, then removal (old) and join (new) follow serialized.
- The runbook points out that a 3-voter cluster has no failure reserve during the replacement. Alternative without this
  window: the new node temporarily joins under a different advertise address (4 voters), after which the old one is
  removed.

**A6 – Timeouts.** Default `HeartbeatTimeout = ElectionTimeout = 1000 ms` (library default), configurable. 500 ms yields
about 0.8 s faster failover, but is more susceptible to GC pauses and jitter. **Pre-Vote** (default since v1.7.0)
explicitly remains enabled.

**A7 – Errors in `Apply`.** An error when applying a log entry (e.g. SQL error) **halts the node**: readiness becomes
false, the process exits with an error. A silent error return would lead to diverging FSMs. In addition, from P3 the
voters regularly compare a fingerprint of the class-A tables (system alert on deviation).

**A8 – Error mapping for write accesses** (specifies FA-CLU-06):

| Raft error                                                              | Meaning              | API response                                                              |
|-------------------------------------------------------------------------|----------------------|---------------------------------------------------------------------------|
| `ErrNotLeader`, `ErrEnqueueTimeout`                                     | Entry not in log     | retry internally or forward; otherwise 503 with `Retry-After`             |
| `ErrLeadershipLost`, `ErrRaftShutdown`, transport error during forwarding | Outcome unknown      | 503 "Result unknown"; retrying with the same request ID is safe           |

Confirmed in the spike in 10 of 10 leader changes: the retry returned the original result, no duplicate.

**A9 – Health shows the replication state.** After a network partition, a follower immediately recognizes the leader
again, but log replication only starts later due to an internal backoff (up to 10.24 s, not configurable). "Has a
leader" is therefore not sufficient as a health criterion. Health and the admin UI show `applied_index` compared with
the leader's commit index, as well as `LastContact`. If the lag exceeds a threshold, the node reports the state `stale`
(FA-NODE-05, NFA-PERF-05).

### B. Inter-node communication and replication (supplements ADR 0006)

**B1 – gRPC in the `h2` branch of the ALPN mux.** Option A from ADR 0006 is confirmed. The mux passes the already
handshaked `*tls.Conn` unchanged to the gRPC server. The transport credentials provide the existing TLS state as
`AuthInfo`, without a second handshake. Connections must not be wrapped, otherwise HTTP/2 does not take effect.

**B2 – High-water mark.** `StreamPosition.seq` means "highest `seq` up to which everything is present **without gaps**",
counted from the retention horizon, not `max(seq)`. Otherwise a gap before the highest received `seq` would never be
requested again. The comment in the proto contract is adjusted accordingly.

**B3 – Push is best effort, anti-entropy is authoritative.** Failed push batches are discarded, not resent. Anti-entropy
closes the gap (in the spike in each case in < 1 s after reconnection). It pulls **all** streams the peer knows, including
those of third nodes.

**B4 – Incarnation in the heartbeat database.** The incarnation is stored in a meta table of `metrics.db`, not only as a
file in the data directory. If `metrics.db` is missing, a new incarnation is always created, even if the node ID is
retained (PF-12).

**B5 – Short time budget for write forwarding.** In the spike, a follower separated from the leader hung for 7–8 s on the
transport timeout. Forwarding therefore receives its own deadline of **≤ 3 s**. If `LastContact` to the leader is older
than 2 × `HeartbeatTimeout`, the follower responds immediately with 503. For heartbeat streams the keepalives from ADR 0006
remain unchanged (buffer plus anti-entropy cover the detection time).

**B6 – Anti-entropy also on Raft events.** In addition to the 30-s interval and the reconnect of the push stream, a
reconciliation is triggered on Raft observer events (peer reachable again, heartbeats resumed). This way, a gap closes
quickly even if the push path is still hanging on a dead stream.

### C. Persistence (supplements ADR 0004)

The results of the SQLite spike (AP-0.15) are decided separately in [ADR 0013](0013-persistence-sqlite-spike-results.md),
because this ADR was accepted before they were completed.

## Consequences

- Positive: The known pitfalls from the spikes are decided before implementation (P1/P2); the basic architecture
  remains unchanged.
- Follow-up work after acceptance:
    - Proto: add `ClusterService.GetStatus` (backward compatible), specify the comment on `StreamPosition` (B2).
    - Requirements specification: adjust FA-CLU-03 (promotion criterion), FA-CLU-08/10 ("Replace node"), FA-NODE-05 (replication state),
      FA-CLU-06 (error mapping).
    - Roadmap: A1/A2/A7/A8 in AP-1.2, A3–A5/A9 and B1–B6 in AP-2.2–AP-2.4, runbook in AP-2.7.
- Not covered by the spikes (remains the task of the chaos tests in AP-2.9): real network latency, packet loss and
  asymmetric partitions, clock skew, 5 voters, snapshot loops under load, gRPC, probes, join token and
  CA rotation.

## Approval

| Date       | Status   | By       | Note                                          |
|------------|----------|----------|-----------------------------------------------|
| 2026-10-19 | Proposed | Claude   | Part C follows after AP-0.15                  |
| 2026-10-19 | Accepted | Project owner | Parts A and B; part C moved to ADR 0013 |
