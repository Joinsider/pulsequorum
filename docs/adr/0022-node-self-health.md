# ADR 0022: Node Self-Health (Connectivity) and Exclusion from the Evaluation

|                 |                                                                                                                                          |
|-----------------|------------------------------------------------------------------------------------------------------------------------------------------|
| **Status**      | Accepted                                                                                                                                 |
| **Date**        | 2026-11-16                                                                                                                               |
| **Decider**     | Project owner                                                                                                                                 |
| **References**  | FA-CON-04, AS-05, PF-19, ADR 0017 (node health), 0018 (command versions), 0020 (`GetStatus` query), 0021 (reporter filter `Exclude`) |

## Context

A node with disturbed egress sees all targets as DOWN (PF-19). FA-CON-04 requires: if configurable reference targets fail
**or** the share of failed checks exceeds a threshold while the peers are healthy, the node becomes `unhealthy` and is taken
out of the evaluation. AS-05 expects in this case no DOWN alarm and a system alert “Node unhealthy”.

Status quo:

- `healthy` in the node registry (ADR 0017) only means “reachable for the leader via Raft”. A node without internet but with
  cluster network remains healthy.
- The leader queries all peers every 15 s via `GetStatus` (clock offset, ADR 0020).
- The leader holds the heartbeats of all nodes (ADR 0021), and the aggregator has the filter `Exclude`.

## Options

### Option A: Each node evaluates itself and writes the result via Raft

- Pros: Simple, the node knows its reference targets.
- Cons: A node without egress does not see whether the peers have the same problem. If the target is really gone, all nodes
  exclude themselves. Writes from every node.

### Option B: The leader decides only from the heartbeats

- Pros: No new data path, comparison with the peers directly possible.
- Cons: No reference targets (FA-CON-04 requires them), slower with few monitors.

### Option C: The leader decides from both signals and writes the change via Raft

- Each node checks its reference targets locally and reports the result in `GetStatus`. The leader combines this with the
  deviation ratio from the heartbeats and writes only changes into the log.
- Pros: Comparison with the peers for both signals, one decision point as with `SetNodeHealth`, visible in registry, admin
  API and system alert.
- Cons: New Raft command (command version 3) and new column.

## Decision

**Option C.** Connectivity is a separate dimension next to `healthy`; it changes nothing about the Raft health.

**Reference targets.** `SELF_CHECK_TARGETS` (comma-separated, `host:port` for TCP or `https://…` for HTTP HEAD). Default:
empty, then the signal is off. Each node checks them every 30 s via the normal checker dialer (timeout 5 s). Signal
“reference failed”: **all** reference targets fail. `GetStatusResponse` receives the additive fields
`self_check_configured`, `self_check_failed` and `self_check_at_ms`. Older nodes deliver nothing, which counts as “no
signal”.

**Deviation ratio.** The leader computes the ratio from the heartbeats it holds anyway. Counted are the slots of the last 5 min
in which the node reported and at least one other node reported UP or DEGRADED for the same monitor. The ratio is the share of
these slots in which the node reported DOWN. Signal “deviation”: ratio ≥ `SELF_HEALTH_FAIL_RATIO` (default 0.5) with at
least 10 such slots.

**Condition “healthy peers”.** A node is excluded only if at least half of the other registered voters are neither excluded
nor show a signal themselves. If more nodes show a signal, the problem probably lies with the target or the internet, and no
one is excluded. A single voter is therefore never excluded.

**Hysteresis.** The leader evaluates every 15 s (with the `GetStatus` round):

- `impaired` after 2 consecutive evaluations with a signal (≈ 30 s).
- `ok` again after 2 min without a signal.
- After a leader change, re-evaluation takes place only after a complete round. Until then, the state from the registry
  applies.

**Data model.** New command `SetNodeConnectivity{node_id, impaired, reason}`, only from the leader and only on changes
(command version 3, feature gate according to ADR 0018; before that nothing is written, the exclusion then applies only in
the leader's memory). The new columns `connectivity_impaired`, `connectivity_reason` and `connectivity_changed_ms` in `nodes`
come via an additive migration; they enter the fingerprint. The admin API and the cluster view show the state with reason
(`reference` | `deviation`).

**Effect.**

- The aggregator excludes `impaired` nodes via `Exclude` (ADR 0021).
- `count` assignments skip them like unhealthy nodes; `all`/`nodes` continue to check and deliver data for the return.
- For the system alert “Node unhealthy” (AS-05), an event is generated; the dispatch comes with AP-3.6.

## Consequences

- Positive: A node without egress does not generate false alarms; a real failure of the target excludes no one. Both signals
  from FA-CON-04 work without additional Raft load per check.
- Negative / risks: Until exclusion about 30 s pass; with the deviation ratio, more (≥ 10 slots). During this time, a false DOWN
  can arise with `any`; with `majority` it remains PARTIAL. With 2 voters the condition “healthy peers” is weak (1 of 1); this
  setup is in any case warned about. New command and new migration in the rolling-update path.
- Follow-up work: system alert and metrics (AP-3.6). Acceptance of AS-05 in the chaos harness (AP-3.7, iptables egress block
  only for targets). Describe reference targets in the operations documentation (recommendation: 2–3 independent targets).

## Approval

| Date       | Status   | By       | Note                                         |
|------------|----------|----------|----------------------------------------------|
| 2026-11-16 | Proposed | Claude   |                                              |
| 2026-11-16 | Accepted | Project owner | accepted in chat, entered by Claude |
