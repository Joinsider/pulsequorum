# ADR 0024: Degraded Mode, Sender View and Correction After Return of Quorum

|                 |                                                                                                                                                                                              |
|-----------------|----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| **Status**      | Accepted                                                                                                                                                                                     |
| **Date**        | 2026-11-16                                                                                                                                                                                   |
| **Decider**     | Project owner                                                                                                                                                                                     |
| **References**  | FA-ALR-10/11, FA-UPT-07, NFA-REL-06, AS-04, PF-28, Concept 9.3 (E8), ADR 0014 (outbox), 0018 (command versions), 0021 (evaluation on the leader), 0022 (self-health), 0023 (throttling) |

## Context

Without quorum there is no leader. Since ADR 0021, only the leader evaluates and alerts, so a partition without quorum is
silent. Required is:

- **FA-ALR-10 (E8):** For each minority partition, the reachable voter with the smallest ID sends the alerts, marked with
  “⚠ unconfirmed – cluster degraded (x/n nodes)”. It keeps a local dispatch log. After the return of quorum, a reconciliation
  and, if necessary, a correction follow (“false alarm” or “confirmed”).
- **FA-ALR-11:** Every alert contains the view of the sender, that is, the number of reachable voters and the reporting
  nodes.
- **FA-UPT-07:** Unconfirmed status changes from the degraded mode are re-evaluated after the return of quorum.
- **NFA-REL-06:** In case of loss of quorum, measurement, reading and unconfirmed alerting continue. After the return, the
  cluster converges without manual intervention.
- **AS-04:** In a 2|1 partition with a failed target, the majority alerts confirmed and the minority unconfirmed. After the
  healing, a correction or confirmation follows, and the data are identical.

What already exists:

- Without quorum, every voter can read class A data: monitors, channels, maintenance windows, status. With the local keyring
  it can also decrypt channel secrets.
- Heartbeats (class B) continue to be replicated between the reachable nodes.
- The aggregator (ADR 0021) evaluates slots via a replaceable `Cluster` interface.
- `SetMonitorState.confirmed` already exists and has so far always been `true`.
- `monitor_status_history` is the source of the consensus uptime.
- `GetStatus` between voters returns `leader_id` and the self-test result.

Two cases must be distinguished:

- **Partial partition (e.g., 2|1):** The majority still has a leader. Its history has no gap. Only the minority is in the
  degraded mode.
- **Complete loss (e.g., 1|1|1 or 2 of 3 nodes out):** Nobody has a leader, and for the duration of the outage no confirmed
  history arises.

## Options

### Option A: Minority remains silent

- Pros: No duplicates, nothing to correct.
- Cons: Contradicts E8 and FA-ALR-10. If two of three nodes fail, real outages go unnoticed.

### Option B: Local sender, local log, reconciliation via Raft after the return

- The sender evaluates with the existing aggregator. Instead of writing via Raft, it writes into a local log and sends
  directly.
- After the return, it reports its log via Raft. The leader issues a verdict for each unconfirmed alert and closes gaps in the
  history from the heartbeats.
- Pros: Reuses aggregator, sender and throttling. Verdict and correction are replicated state. The FSM remains deterministic,
  because the verdict is in the command.
- Cons: Two new commands, an extended message, command version 5. With asymmetric partitions, several senders are possible.

### Option C: Shadow FSM per partition, merged after healing

- Pros: Full history even during the partition.
- Cons: This is conflict resolution between divergent states, exactly what Raft avoids. High effort and hard to test.

## Decision

**Option B.**

**1. Detection.**

- A voter is **degraded** if it has known no leader for `DEGRADED_AFTER` (default 15 s).
- The state ends as soon as a leader is known and the node has applied its commit index.
- Probes (P5) have no degraded mode.

**2. Reachability and sender selection.**

- A degraded voter queries every registered voter from the local registry every 5 s via `GetStatus` (timeout 2 s, mTLS as
  before).
- **Reachable** is a peer that has responded within the last 15 s.
- **Partition** is the node itself plus the reachable peers that likewise report no leader (`leader_id` empty).
- **Sender** is the node with the smallest ID in the partition. Nodes with a failed self-test (`self_check_failed`, ADR 0022)
  are skipped, unless all have failed it.
- Each node computes the choice itself; there is no vote. If two nodes see asymmetric views, two senders are possible. The
  sender view (point 5) makes this classifiable for recipients.

**3. Evaluation and dispatch in the degraded mode.**

- Only the sender evaluates. It uses the aggregator from ADR 0021 with the same slot rules, retries and recovery thresholds,
  and with `Exclude` from ADR 0022.
- The starting point is the last confirmed status from the local state.
- Reporters are only the nodes of the partition whose heartbeats it receives anyway via replication.
- Instead of `SetMonitorState` via Raft, it creates an entry in the **local log** and sends it directly. For this it uses the
  channels, event filters and maintenance windows from the local state, as well as sender, rate limit and bundling from ADR
  0023.
- Monitors that are `flapping` in the confirmed state remain suppressed. The degraded mode does not detect new flapping.
- Marking: title with the prefix “⚠ unconfirmed – cluster degraded (x/n nodes)”, where x is the size of the partition and n
  is the number of registered voters. The payload contains `confirmed: false`. The `alertId` has its own namespace
  (`degraded:<node>:<monitor>:<since>:<status>`).
- **Protection against alert floods (PF-28):**
    - If the node's own self-test fails, the sender sends no monitor alerts.
    - If more than 50% of a tenant's monitors (at least 5) switch to DOWN within a bundling window, a collective message is
      sent instead of the individual alerts (“node-c sees n monitors DOWN, probably its own network problem”). The entries
      nevertheless remain in the log.
- Delivery: retry with the backoff from ADR 0014, in memory only and only as long as the node remains sender. *At least once*
  does not apply in the degraded mode.

**4. Local log.**

- New node-local table `degraded_alerts` in `metrics.db`. It is not replicated and does not enter the fingerprint.
- Columns: `id`, `tenant_id`, `monitor_id`, `channel_id`, `status`, `since_ms`, `sent_ms`, `outcome`, `reachable`,
  `total`, `reporters` (JSON) and `reported`.
- Retention 30 days.
- A sender that loses its role keeps its entries. A new sender starts again from the confirmed status. A change that has
  already been reported may therefore be reported a second time. We accept this risk.

**5. Sender view in every alert (FA-ALR-11, from command version 5).**

- `AlertPayload` receives `sender: {node_id, reachable_voters, total_voters, reporters[], confirmed}`. Shoutrrr texts end with a
  line such as “View: node-a · 3/3 voters · reported by node-a, node-b, node-c”.
- For confirmed alerts, `reachable_voters` counts the healthy voters in the registry (ADR 0017). `reporters` are the nodes that
  reported in the decisive slot.
- For this, `SetMonitorState` receives the additive field `reporters` (set by the leader). The FSM takes it over unchanged into
  the outbox entry.
- Below level 5, `reporters` is missing; the view then contains only the sender and the voter count.

**6. Reconciliation after the return (FA-ALR-10, from command version 5).**

- As soon as a node is no longer degraded, it sends its unreported entries via write forwarding as
  `ReportDegradedAlerts{node_id, entries[]}`. It sends them in blocks of 100 and then sets `reported`.
- The FSM stores them in the new replicated table `unconfirmed_alerts`, idempotent via `(node_id, local_id)`.
- The leader issues the verdict as soon as the affected period has confirmed history, that is, after point 7.
    - **Confirmed** if `monitor_status_history` for the monitor shows the same status in the window
      `[since − 2·interval, since + (retries + 2)·interval]`.
    - Otherwise **false alarm**.
    - Entries of the same monitor and channel are judged as an episode: a false alarm for DOWN makes the following UP
      wrong, too.
- It proposes `ResolveUnconfirmedAlerts{entries[]: {id, verdict}}`. The FSM stores the verdict and creates outbox entries.
  These entries go to the same channel and pass through throttling and bundling.
    - A **false alarm** is always reported: “False alarm: X was not DOWN (view of node-c, 1/3 voters)”.
    - **Confirmed** is only reported if the same channel has not yet received a confirmed alert for this change. With 2|1, the
      majority has usually already reported the change.
- Entries whose period is older than the raw data retention are closed without a message as “not verifiable”.

**7. Re-evaluation of gaps (FA-UPT-07, from command version 5).**

- **Partial partition:** The history of the majority remains as it is, because it was decided with quorum. Heartbeats of the
  minority that arrive later do not change it.
- **Complete loss:** After the grace period, a new leader checks whether more time has passed since the `issued_at_ms` of the
  last applied command than the lookback window of the aggregator. If so, this is a gap.
    - First it waits for the heartbeat catch-up: anti-entropy completed with all reachable peers, at most 2 min.
    - Then it re-evaluates the slots of the gap (at most 24 h) with the same rules.
    - It writes the result per monitor as `RecordMonitorHistory{monitor_id, from_ms, to_ms, entries[]}`. The FSM replaces the
      history in the interval and creates closed incidents, marked `reevaluated`. It creates **no** outbox entries.
    - The leader then sets the current status normally via `SetMonitorState`. An outage that is still ongoing is thus alerted
      as confirmed.
- The `issued_at_ms` of the last command has so far been missing as a value. It is stored in `fsm_meta` and enters the
  fingerprint.

**Data model and contracts.**

- `metrics.db`: table `degraded_alerts`, local.
- `state.db`: table `unconfirmed_alerts` and `fsm_meta.last_issued_at_ms`; column `incidents.reevaluated`.
- Proto:
    - `SetMonitorState.reporters`
    - new commands `ReportDegradedAlerts`, `ResolveUnconfirmedAlerts` and `RecordMonitorHistory`
    - `GetStatusResponse` remains unchanged (`leader_id` and self-test suffice)
- API (additive):
    - `GET /api/v1/health` receives `degraded`, `degraded_since` and `partition` (node IDs).
    - Incidents receive `reevaluated`.
    - The cluster view shows the degraded state and open unconfirmed alerts.
- Configuration: `DEGRADED_AFTER` (default 15 s, `0` switches off dispatch in the degraded mode).
- Feature gate: command version 5. Below it, the degraded sender still dispatches, because it does not need the FSM.
  Reconciliation, correction, re-evaluation and `reporters` are then missing.

## Consequences

- **Positive:**
    - Alerts go out even without quorum (E8).
    - Recipients see with every alert from which view it comes.
    - False alarms of the minority are reported afterwards as such.
    - After a complete outage, the uptime has no gap but a re-evaluated history.
    - Aggregator, sender and throttling remain one implementation.
- **Negative / risks:**
    - With 2|1, recipients receive a change twice, once confirmed and once unconfirmed. This is intended and marked.
    - Asymmetric partitions and changes of sender can create additional duplicates.
    - If the minority is cut off from the cluster but has internet access, it measures genuinely. Its “false alarm” verdict can
      then be wrong if the majority did not see the target itself. The verdict always follows the confirmed history.
    - The re-evaluation creates incidents without notification. An outage that falls entirely into the gap and was not reported
      by the degraded sender appears only in the UI.
    - Three new commands and two migrations in the rolling-update path.
- **Follow-up work:**
    - System alert “quorum lost/restored” and metrics (AP-3.6).
    - Acceptance of AS-04 in the chaos harness (AP-3.7).
    - Tests:
        - Table test for sender selection (incl. self-test and asymmetric view)
        - Aggregator with local log
        - Flood protection
        - FSM table tests for the three commands, each level 4 against 5
        - Verdict rule (window boundaries, episodes)
        - Cluster test 2|1 and 1|1|1 with healing and identical fingerprints

## Approval

| Date       | Status   | By       | Note                                                                |
|------------|----------|----------|---------------------------------------------------------------------|
| 2026-11-16 | Proposed | Claude   |                                                                     |
| 2026-11-16 | Accepted | Project owner | accepted in chat (“Accept, implement”), entered by Claude |
