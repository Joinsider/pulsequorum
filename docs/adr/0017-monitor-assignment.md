# ADR 0017: Assignment of Monitors to Nodes, Node Registry and Node Health

|                 |                                                                             |
|-----------------|-----------------------------------------------------------------------------|
| **Status**      | Accepted                                                                    |
| **Date**        | 2026-10-23                                                                  |
| **Decider**     | Project owner                                                                    |
| **References**  | FA-SCH-01/02/06, FA-CHK-31, FA-CLU-07/12, E1, E11, ADR 0005, ADR 0012 A3/A9 |

## Context

Since AP-2.2 there are clusters with several voters, but every voter checks every monitor (`Reconcile` ignores
`assignment`). AP-2.5 is to implement the modes from E1:

- `all`: all capable nodes,
- `count: k`: k nodes via consistent hashing across the **healthy, capable** nodes; if one fails, the next one takes over
  deterministically, within 2 intervals (FA-SCH-02),
- `nodes: [...]`: only the named nodes.

Two things are missing for this in the replicated state:

1. **Capabilities.** A node without working ICMP must not receive ICMP monitors (FA-CHK-31). Each node determines the
   capability itself at startup; the other nodes have not known it so far. The protocol contract contains
   `RegisterNode`/`NodeInfo` with `capabilities`, but the FSM does not yet apply the command.
2. **Health.** For `count: k` to be deterministic, all nodes must see the same set of healthy nodes. If the views differ,
   too many or too few nodes check a monitor for a while.

Boundary conditions: `Apply` is deterministic (FA-CLU-07). A binary that receives an unknown payload currently rejects it
with `unsupported`; a newer binary applies it: the states would diverge. Feature gates for mixed versions only come with
AP-2.6.

## Options (Health for `count: k`)

### Option A: The leader writes health into the Raft state

- The leader observes the followers via Raft (`FailedHeartbeatObservation`/`ResumedHeartbeatObservation`, `LastContact`
  per follower) and writes state changes as a `SetNodeHealth` command into the log. All nodes compute the assignment from
  the same state.
- Pros: All nodes have the same view, the assignment is identical everywhere. Changes are traceable in the log (audit,
  admin UI). No additional network traffic.
- Cons: Health means “reachable for the leader”, not “has internet” (that is FA-CON-04, P3). Writes only on changes, but
  needs hysteresis against flapping. Without quorum nothing changes anymore – then the checks continue with the last
  assignment, which is intended.

### Option B: Each node evaluates its peers itself

- For example via the recency of the replicated heartbeat streams or own pings.
- Pros: No Raft writes, works without quorum.
- Cons: Views diverge during partial partitions, so `count: k` is then checked twice or not at all. Not deterministic, hard
  to test.

### Option C: Only Raft membership counts

- Pros: Simplest.
- Cons: A failed voter remains a member (FA-CLU-08: never remove automatically). Its monitors would never be taken over.
  Misses FA-SCH-02.

## Decision

**Option A**, with the following decisions:

**Node registry (Raft, data class A)**

- New table `nodes` in `state.db`: node ID, name, role, capabilities, labels, region, version, `max_command_version`,
  `healthy`, `health_changed_ms`. Part of the snapshot.
- `RegisterNode` is applied (upsert). Each voter registers after startup and again whenever its data changes (version,
  capabilities). The node sends the command itself; as a follower it forwards it to the leader (AP-2.3). There is no check
  that the node ID matches the sender: only voters may forward, and a voter may propose any command anyway.
- Capabilities in P2: `icmp`, if the ICMP self-test at startup succeeds (FA-CHK-31). Others (e.g., `ipv6`) come with their
  checkers.
- Removing a node (`RevokeNode`) also deletes its registry entry.

**Health**

- New command `SetNodeHealth{node_id, healthy}`, which only the leader proposes, and only on changes. The timestamp comes,
  as usual, from `issued_at_ms`.
- Unhealthy: the leader has had no successful contact with the follower for **10 s** (= 10 × `HeartbeatTimeout` by default).
  Healthy again: the follower has responded without interruption for **10 s**. The hysteresis prevents flapping on short
  interruptions.
- After an election, a new leader reconciles once: it marks itself as healthy and sets followers, with which it has or
  has no contact, according to the same deadlines.
- A newly registered node counts as healthy.

**Assignment (package `scheduler`, purely functional and deterministic)**

- Candidates are the voters from the registry (probes follow in P5), filtered by the capability required by the monitor
  type (`checker.CapabilityRequirer`).
- `all`: all capable candidates, regardless of health. An unhealthy node keeps checking; whether its results count is
  decided by consensus evaluation (P3).
- `count: k`: **rendezvous hashing** (highest random weight) across the healthy, capable candidates. Weight = first 8 bytes
  of SHA-256 (`monitor_id` + `\x00` + `node_id`); the k highest weights win; in case of a tie, the node ID decides. If there
  are fewer than k healthy candidates, all healthy nodes check. Rendezvous instead of a ring, because without virtual nodes
  it distributes evenly and, when a node fails, moves only its monitors.
- `nodes: [...]`: the named nodes, if they are capable, regardless of health (the user has bound them deliberately, E11).
- Each node computes the assignment at every `Reconcile` from the local `state.db` and schedules only the monitors assigned
  to it. If the registry or health changes, the FSM signals as with every state change, so the assignment takes effect after
  the entry has been applied (FA-SCH-06).
- A single-voter cluster without a registry entry (before the first `RegisterNode`) schedules everything as before.

**Time budget for takeover (FA-SCH-02):** detection 10 s + commit + reconcile < 15 s, after which the taking-over node starts
the monitor with its normal jitter within one interval. For every interval ≥ 20 s, this lies within 2 intervals.

**Command version:** `RegisterNode` and `SetNodeHealth` carry `version = 2`; `CommandVersion` rises to 2. An older binary
stops in a controlled manner at the first such entry (existing FSM behavior) instead of silently diverging. Until the feature
gates from AP-2.6 are in place, all voters must be updated to the same version; there is no release with mixed versions
before 1.0.

**API:** The node list (`GET /api/v1/cluster/nodes`) additionally shows capabilities, health and version (optional fields,
backward compatible). When creating or changing a monitor with `nodes: [...]`, the API rejects node IDs that are not in the
registry with 422.

## Consequences

- Positive: Deterministic assignment that is identical everywhere; takeover without manual intervention; ICMP monitors land
  only on capable nodes; health changes are visible in the log and in the admin UI.
- Negative / risks: “Healthy” in P2 only means “reachable for the leader”. A node with disturbed internet access remains
  healthy until FA-CON-04 (P3) excludes it. Writes to the Raft log on every health change (rare, due to hysteresis). A node
  that is only cut off from the leader counts as unhealthy, although it reaches the targets – its `count` monitors migrate
  away, `all`/`nodes` continue to run.
- Scope: This ADR only defines **who** checks. How the results of several nodes become one status remains consensus
  evaluation (AP-3.1). Until then, each node continues to evaluate its own results.
- Follow-up work: feature gates (AP-2.6) will in future check `max_command_version` from the registry; probes in the registry
  (P5); assignment via labels (P6); system alert for an unhealthy node (AP-3.6).

## Approval

| Date       | Status   | By       | Note              |
|------------|----------|----------|-------------------|
| 2026-10-23 | Proposed | Claude   |                   |
| 2026-10-23 | Accepted | Project owner | confirmed in chat |
