# ADR 0005: Consensus with hashicorp/raft and FSM design

|                 |                                                                   |
|-----------------|-------------------------------------------------------------------|
| **Status**      | Accepted                                                          |
| **Date**        | 2026-10-19                                                        |
| **Decider**     | Project owner                                                          |
| **References**  | FA-CLU-01..12, FA-NODE-03, PF-01..09, O-01, Concept 6.1, E10, E12 |

## Context

Configuration and state (data class A) must be strongly consistent on all voters; a single node must grow into a cluster
without migration. Researched pitfalls: one-time bootstrap, unsafe parallel membership changes, address changes in
containers, unclear results on loss of leadership, snapshot loops with too small a `TrailingLogs`, determinism of the FSM.

## Options

### Option A: `hashicorp/raft` (MPL-2.0, v1.8.x) + `raft-boltdb/v2` as log/stable store

- Pros: Proven in production (Consul, Nomad, Vault), leadership transfer, non-voters, `ReloadConfig`; boltdb store
  mature.
- Cons: Network transport of its own design (see ADR 0006); boltdb file grows without compaction.

### Option B: `hashicorp/raft` + `raft-wal`

- Pros: Better write performance, no growth like with bolt.
- Cons: According to the README still experimental; migration paths in Vault/Consul are complex.

### Option C: `etcd-io/raft`

- Pros: Very robust, maintained by the etcd team.
- Cons: Only the algorithm – transport, storage, snapshots and the membership workflow must be built yourself; considerably
  more effort.

### Option D: Embed rqlite/dqlite

- Cons: rqlite is intended as its own process; dqlite requires CGO. Both contradict E10 / a static binary.

## Decision

**Option A**; a switch to `raft-wal` later via ADR is possible (the store is replaceable, but never mixed within a
cluster).

FSM design:

1. **Commands** are versioned Protobuf messages
   (`Command{ version, request_id, issued_at_ms, actor, tenant_id, oneof payload }`). The leader sets timestamps and new
   IDs (UUIDv7) **before** `Apply`; the FSM never reads the clock or randomness (FA-CLU-07).
2. **Materialization** into the local SQLite database (class-A tables) within one transaction per log entry;
   the applied Raft index is stored in the same transaction. On startup, only entries after this index are applied again
   (fast restart instead of replay).
3. **Request dedup**: table `request_dedup(request_id, applied_index, result)` with retention of 24 h (based on
   `issued_at_ms` of the commands, deterministic) (FA-CLU-06).
4. **Snapshots**: `VACUUM INTO` a copy of the class-A tables into a temporary file; restore replaces these tables
   atomically. Class-B data (heartbeats) is never part of the snapshot.
5. **Parameters**: `SnapshotThreshold` 8192, `TrailingLogs` 20,000, `SnapshotInterval` 2 min; changeable via configuration.
6. **Bootstrap detection**: `raft.HasExistingState` decides; only a node without state **and** without `CLUSTER_JOIN`
   bootstraps (FA-CLU-02).
7. **Membership**: joining as a non-voter (`AddNonvoter`), promotion to voter after catching up (index gap < 100).
   A mutex on the leader serializes changes and waits for the commit (FA-CLU-04). No automatic removal
   (FA-CLU-08).
8. **Feature gates**: each node reports its supported command version; new command versions are only used once all
   voters support them (FA-CLU-12).
9. **Node identity**: Raft `ServerID` = persistent random node ID; `ServerAddress` = stable advertise address
   (DNS).

## Consequences

- Positive: Proven library, small snapshots, fast restart, determinism testable.
- Negative: MPL-2.0 dependency (file-level copyleft, compatible with AGPL and commercial use, since used unchanged);
  own work for the transport (ADR 0006).
- Risks: Verify that v1.8.x contains the fix for membership changes across term boundaries (Raft spike
  AP-0.14).
- Follow-up work: Raft spike validates bootstrap detection, non-voter promotion and snapshot/restore.

## Approval

| Date       | Status   | By       | Note                                      |
|------------|----------|----------|-------------------------------------------|
| 2026-10-19 | Proposed | Claude   |                                           |
| 2026-10-19 | Accepted | Project owner | confirmed in chat for all ADRs 0001–0011 |
