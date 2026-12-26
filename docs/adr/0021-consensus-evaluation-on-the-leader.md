# ADR 0021: Consensus Evaluation on the Leader in Evaluation Rounds

|                 |                                                                                              |
|-----------------|----------------------------------------------------------------------------------------------|
| **Status**      | Accepted                                                                                     |
| **Date**        | 2026-11-16                                                                                   |
| **Decider**     | Project owner                                                                                     |
| **References**  | FA-CON-01/02/03/05/06, FA-INC-01, NFA-REL-03, Concept 7.2 and 9.1 (E2), ADR 0005, 0006, 0017 |

## Context

Up to P2, each voter evaluates only its own results (`internal/aggregator`) and proposes status changes via
`SetMonitorState`. With several responsible nodes, these proposals contradict each other; the conflict check of the FSM
(`expected_status`) only prevents the worst. FA-CON-06 requires the evaluation on the leader, FA-CON-01/02/05 the consensus
according to `consensusPolicy` (`majority` | `any` | `all`, already present in the data model and in the OpenAPI) with the
statuses PARTIAL and UNKNOWN.

Open is **what an evaluation is**. FA-CON-03 depends on this (“DOWN only after `retries + 1` consecutive negative
evaluations”). Boundary conditions:

- All nodes check a monitor at the same wall-clock time: `Phase(monitorID, interval) + k · interval`
  (`internal/scheduler`). Heartbeats of one run therefore carry almost the same timestamp.
- Foreign heartbeats reach the leader via push (best effort, seconds) or anti-entropy (≤ 30 s); own ones immediately.
- A new leader must be able to reconstruct the counter value (retries) from the replicated heartbeats (NFA-REL-03), without
  additional Raft writes per check.

## Options

### Option A: Evaluation on every incoming heartbeat

- Pros: Simple, minimal latency.
- Cons: With n nodes, retries count n times as fast; the result depends on the order of arrival; a new leader arrives at a
  different counter value; a late heartbeat can overturn an already decided run.

### Option B: Evaluation round per check run (slot)

- The leader evaluates each run k of a monitor exactly once, as soon as all responsible nodes have reported for k, at the
  latest at a deadline.
- Pros: Retries keep their meaning from P1 (number of intervals). The evaluation is a pure function of the heartbeats per
  slot; a new leader recomputes the same thing. No additional Raft writes.
- Cons: Detection waits for the slowest reporter up to the deadline (a few seconds). Slot assignment depends on the phase and
  starts afresh when the interval changes.

### Option C: Each node evaluates locally, the leader combines the proposals

- Pros: Local retries as before.
- Cons: One Raft command per node and change, double hysteresis (local and global), hard to trace; contradicts FA-CON-06.

## Decision

**Option B.**

**Location.** The aggregator runs on every voter and evaluates, but proposes only while the node is leader (like the
dispatcher, ADR 0014). Followers continue to check and write heartbeats, but do not evaluate.

**Input.** The three places that store heartbeats (own writer in the scheduler, replication server, anti-entropy) report
stored heartbeats to an observer. The aggregator keeps, per monitor, the heartbeats of the open slots in memory; it reads
`metrics.db` only when rebuilding. The observer never blocks; a discarded notification is absorbed by the deadline.

**Slot.** `k = floor((ts − phase) / interval)` with `phase = Phase(monitorID, interval)`. Deadline for slot k:
`start(k) + timeout + 5 s`, at most `start(k) + interval`. The slot is evaluated as soon as every responsible node has
delivered a heartbeat for k, otherwise at the deadline. Heartbeats for k that arrive later no longer change the result of k,
but count as the latest report of the node for k + 1.

**Reporters.** The responsible nodes are the nodes of the current assignment (`scheduler.Assigner`, ADR 0017), from AP-3.2
minus those excluded as `unhealthy` (FA-CON-04; interface intended as a filter). For each responsible node, its most recent
heartbeat counts with `ts ≤ end of slot k` and `ts > start(k) − 2 · interval`; older or missing ones count as missing
(FA-CON-05). Heartbeats of non-responsible nodes do not count.

**Consensus** across the n reporting nodes, d of which report DOWN, g of which report DEGRADED:

| Result             | Condition                                         |
|--------------------|---------------------------------------------------|
| no report          | n = 0                                             |
| negative           | `majority`: d > n/2 · `any`: d ≥ 1 · `all`: d = n |
| PARTIAL (positive) | rule not met, d ≥ 1                               |
| DEGRADED (positive) | d = 0, same rule met on g instead of d           |
| UP (positive)      | otherwise                                         |

With `majority` and 2 reporters and 1 DOWN, the result is therefore PARTIAL.

**Status changes** as in P1 (`tracker.next`), only with the slot result instead of the node's own result: `retries + 1`
negative slots → DOWN (before that PENDING), `recoveryThreshold` positive slots end DOWN; PARTIAL, DEGRADED and UP are
positive results and switch immediately from UP/PENDING.

- **UNKNOWN:** n = 0 sets UNKNOWN without retries (the 2-interval deadline is already the hysteresis). **Exception:** From DOWN
  and PENDING the status remains; missing reports count neither as DOWN nor as recovery; the incident remains open. This way
  the FSM does not change (it closes the incident whenever DOWN is left) and no recovery alert arises without a measurement.
- **Incident:** `AffectedNodes` = the nodes that reported DOWN in the triggering slot; cause and error class from the first of
  them by node ID (deterministic).
- Maintenance, pause and `expected_status` as before.

**Leader change.** A new leader evaluates only after a grace period of 10 s (as with health in ADR 0017), so that the
anti-entropy triggered by Raft events can deliver the missing data. Afterwards it rebuilds the streaks per monitor from the
heartbeats of all nodes since `since` of the current status, slot by slot with the same rules. If it lacks heartbeats that
the old leader had, its counter value may be lower – this at most delays a change, but does not produce a wrong one.

**Without quorum** nobody evaluates; this is governed by AP-3.5 (degraded mode, FA-ALR-10).

## Consequences

- Positive: One change per monitor and transition, independent of the number of nodes; retries remain understandable; leader
  change without loss of state and without new Raft commands; command version and FSM remain unchanged.
- Negative / risks: Detection waits until the deadline for slow reporters (with the standard timeout ≈ timeout + 5 s after
  check start). If the push fails, only the anti-entropy delivers (≤ 30 s); until then the node counts as missing or with its
  previous report. Load on the leader: one evaluation per monitor and interval in memory. A status can remain DOWN for a long
  time if reports are permanently missing – visible via self-monitoring (AP-3.6).
- Follow-up work: AP-3.2 sets the reporter filter (self-health). AP-3.5 uses the same slot evaluation for the re-evaluation
  after return of quorum (FA-UPT-07). The reporting nodes per change need the alerts for FA-ALR-11 (AP-3.5). Tests: table test
  of all rule combinations (FA-CON-01/02/05), slot assignment incl. late arrival, rebuild after leader change, integration
  test with 3 voters (target blocked for one node → PARTIAL, for all → exactly one DOWN).

## Approval

| Date       | Status   | By       | Note                                         |
|------------|----------|----------|----------------------------------------------|
| 2026-11-16 | Proposed | Claude   |                                              |
| 2026-11-16 | Accepted | Project owner | accepted in chat, entered by Claude |
