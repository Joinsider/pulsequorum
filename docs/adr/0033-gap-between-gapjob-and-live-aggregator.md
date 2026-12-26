# ADR 0033: Gapless Handover from the GapJob to the Live Aggregator

|                 |                                                                                                                                                                                               |
|-----------------|-----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| **Status**      | Accepted                                                                                                                                                                                      |
| **Date**        | 2026-11-18                                                                                                                                                                                    |
| **Decider**     | Project owner                                                                                                                                                                                 |
| **References**  | FA-UPT-07, FA-ALR-10, NFA-REL-03; ADR 0018 (command levels), ADR 0021 (evaluation on the leader, rebuild), ADR 0024 Section 7 (re-evaluation of gaps), ADR 0025 Section 5 (quorum alert) |

## Context

`TestDegradedModeAlertsAndCorrects` (`internal/clusterhost/degraded_cluster_test.go`) fails locally about once in eight
runs, most recently in the CI of PR #28. The judge then rules `false_alarm` instead of `confirmed`.

### Examined suspicion: `last_issued_at` (not confirmed)

The suspicion was: every applied command sets `last_issued_at` (`recordIssuedAt`). A `ReportDegradedAlerts` shortly
before the first run of the GapJob hides the gap, or `gapStart` lies after the degraded DOWN.

This was checked with temporary debug logs in the GapJob, the judge and the FSM `Apply`, and with the test running in a loop. The
failure was captured; the log is attached to the session notes. Result:

- The gap is detected. The last command was 14.2 s old at the first run of the GapJob (`gapMinAge` = 5 s),
  `suspects=true`.
- `gapStart` is the last command before the outage. It lies before the degraded DOWN.
- In all runs, the remaining voter became leader again. As leader, its GapJob takes no new samples;
  `ReportDegradedAlerts` comes afterwards.

The suspicion therefore does not explain the failure. A residual risk remains (see question 2).

### Actual mechanism: a handover window that nobody evaluates

For each monitor, the GapJob evaluates the slots whose start lies before `liveStart = now_G − (L+1)·I`. Here `L` is the
look-back window in slots (`max(retries+1, recovery)+2`) and `I` is the interval. It leaves the rest to the live
aggregator (`reconcile.go`, `reevaluate`).

The live aggregator only evaluates after `gap.Done()` and the `LeaderGrace`. Its rebuild starts at
`max(cur.SinceMs, start(slotOf(now_A) − L))` (`aggregator.go`, `rebuild`). Here
`now_A ≥ now_G + LeaderGrace + δ`. `δ` is the remaining runtime of the GapJob after this monitor plus one aggregator tick.

Nobody evaluates the slots in between. If the DOWN starts in this window, the GapJob finds nothing (`changes=[]`). The
rebuild then starts at the current status UP and only sets DOWN on the first slot it replays. The DOWN in
the history is therefore too late.

The capture of the failure (times relative to the run of the GapJob, t = 0):

| Time      | Event                                                                 |
|-----------|-----------------------------------------------------------------------|
| −14.2 s   | last command before the outage (`gapStart`)                           |
| −4.0 s    | `liveStart` of the GapJob; until here: no change                      |
| −2.14 s   | DOWN according to the degraded sender (`since` of the unconfirmed alert) |
| −0.14 s   | DOWN according to the live rebuild (`since` in `monitor_status_history`) |

The judge searches in the window `[since − 2·I, since + (retries+2)·I)` = `[−4.14 s, −0.14 s)`. The DOWN at −0.14 s lies
exactly on the open upper bound (`StatusHistory` reads `[from, to)`). The verdict is `false_alarm`.

In the successful run, the DOWN began 0.2 s before `liveStart`. The GapJob found it itself and set it on the correct
slot.

### Why the test hits so often

The GapJob and the judge calculate the interval in real seconds (`time.Duration(m.IntervalSeconds) * time.Second` and
`IntervalSeconds*1000`). The aggregator calculates in `Unit`, which is 500 ms in the test.

In the test, the window of the GapJob therefore ends 4 s back, but the rebuild only starts 1.5 s back. The window is thus
at least 2.5 s + `LeaderGrace` + δ wide. The judge tolerates 2 s. Whether the test fails depends on how long the restart
takes after the DOWN.

### Effect in production

In production, `Unit` = 1 s, `LeaderGrace` = 10 s and `I` ≥ 20 s apply. After a gap, every takeover loses
`slotOf(now_A) − slotOf(now_G)` slots per monitor, usually zero or one. The probability of a lost
slot is about `(LeaderGrace + δ)/I`, that is around 50 % at 20 s and around 17 % at 60 s.

δ grows with the number of monitors, because `liveStart` is calculated for each monitor before the other monitors. The consequences:

- A change in a lost slot appears up to one slot (more if δ is large) too late in the history (FA-UPT-07).
- A short outage that falls entirely into the lost slots is missing from the history.
- The judge tolerates `(retries+2)·I`, so in production it usually rules correctly. With a large δ or a higher `LeaderGrace`,
  however, it can rule `false_alarm`.

### Side finding: `GapOptions.Degraded` in the test

The test does not set `GapOptions.Degraded`, but `cmd/pulsequorum/main.go` does. As a result, `afterDegraded` remains
`false` in the test, and `announceRestored` (ADR 0025, Section 5) never runs. This has no effect on the verdict. The test does
not cover a production path, however.

## Options

### Question 1: Handover between the GapJob and the live aggregator

**1A Handover point in the process.** The GapJob reports to the aggregator, for each monitor, the end of its window, for example
`HandOver(tenantID, monitorID, toMs)` on the aggregator. The aggregator is already its `Reevaluator`. At the next
rebuild within the same leadership, the aggregator starts at `max(cur.SinceMs, min(floor, handover point))` and replays
from there with the same rules. The handover point applies once and expires with the leadership (`dropAll`). If it is
missing, everything stays as it is today. ← recommended

- Pros: Closes the window exactly, independent of `LeaderGrace`, δ and `Unit`. No change to FSM, proto,
  fingerprint or command level.
- Cons: A new coupling between the GapJob and the aggregator. The first rebuild replays `(LeaderGrace + δ)/I` slots
  more, which is cheap.

**1B The GapJob estimates the start of the aggregator.** `liveStart` is calculated from `now + LeaderGrace + reserve`.

- Pros: Only one place changes.
- Cons: δ is unknown (number of monitors, Raft latency). A reserve that is too short leaves the window open. One that is too
  long evaluates slots whose heartbeats may still arrive. This is fragile.

**1C Rebuild looks back from the beginning of its own leadership.** The floor of the first rebuild refers to
`leaderSince` instead of `now`, and the GapJob uses the same calculation.

- Pros: Removes the share of `LeaderGrace`.
- Cons: The share δ remains. The gap only gets smaller, not closed.

**1D Make the judge more tolerant.** The window is extended by `LeaderGrace + I`.

- Pros: The test becomes stable.
- Cons: Only hides the symptom. The history remains wrong (FA-UPT-07), and real false alarms are more likely to be
  confirmed. Rejected.

### Question 2: Reference time of the gap (the original suspicion)

Every command shifts `last_issued_at`. This is harmless as long as the first leader after the return of the quorum
took its last sample before this return.

A risk window only exists if a node becomes leader before `GapJob.Run` takes its first sample, and a command has already
been committed before that. In the test, the stack starts after `launch`. In production, `main.go` starts `gapJob.Run`
after `clusterhost.Start`. This has not been observed.

**2A First sample before the Raft start.** The GapJob takes its first sample before the node starts Raft. In `main.go`,
`NewGapJob` then comes before `clusterhost.Start`, or an explicit `Sample` method is placed before it; the test does the same. No
change to the FSM semantics. ← recommended

- Pros: Closes the window without a new command level.
- Cons: The order in `main.go` becomes a condition. A test must enforce it.

**2B Only evaluation commands shift the reference time.** `recordIssuedAt` only writes on `SetMonitorState` and
`RecordMonitorHistory`. Degraded, report, register and administration commands no longer count.

- Pros: Robust against any order of the commands after the return.
- Cons:
    - The semantics of `Apply` change for all payloads. Under ADR 0018, this requires a new command level (the next
      free level after 0032), and `recordIssuedAt` must read the level: below it as before, from the level on only
      evaluation commands.
    - `fsm_meta.last_issued_at_ms` is part of the fingerprint. All nodes must therefore switch at the same index, and the gate
      via the level ensures this.
    - If a leader loses its role in the middle of the GapJob, the first corrected monitor shifts the reference time. The
      remaining monitors then stay uncorrected.

**2C Replicated watermark.** The leader proposes a new command, for example `MarkEvaluated{through_ms}`, only after
`gap.Done()` and then periodically. The gap begins at the watermark, and samples are dropped entirely.

- Pros: The most precise statement ("a leader with quorum has evaluated live up to this point").
- Cons:
    - New proto command, new command level (ADR 0018), and a new fingerprint key.
    - Ongoing Raft traffic.
    - An exception in the audit log is required: ADR 0031 records every command from level 9 onward.

### Question 3: Measure in the test

**3A `Unit` for the GapJob and the judge too.** `GapOptions.Unit` and `JudgeOptions.Unit` (default 1 s) are used for all
interval calculations. The test passes `consensusUnit` and sets `GapOptions.Degraded` as `main.go` does. ←
recommended

- Pros: Test and production calculate on the same scale. The test also covers the quorum-restored path.
- Cons: None. Nothing changes in production.

**3B Leave unchanged.** Implement only 1A.

- Cons: The judge in the test continues to measure in seconds, the aggregator in half seconds. Further edge cases
  remain possible.

## Decision

Accepted: **1A + 2A + 3A.**

- 1A fixes the confirmed cause at the point where it arises, without contract and without FSM change.
- 2A closes the theoretical window of the original suspicion with the same property.
- 3A makes the integration test meaningful.

2B or 2C only if a run shows that the reference time itself is wrong.

## Consequences

- Positive:
    - After a gap, exactly one place evaluates each slot: the GapJob up to the handover point, the live aggregator from there on. The
      history after a total outage is accurate to the slot (FA-UPT-07), and the judge rules on it.
    - With 1A + 2A + 3A, FSM, proto and OpenAPI do not change. The fingerprint stays the same, and there is no new
      command level under ADR 0018. A rolling update is possible without a gate, because the handover is local to the leader.
- Negative / risks:
    - The GapJob and the aggregator become more tightly coupled. A test must check the handover point across a leadership change
      (it expires with `dropAll`).
    - 2B or 2C would add a new command level, a changed fingerprint content and, with 2C, a new command with an
      audit exception.
- Follow-up work:
    - Enable the reproducing test `TestGapHandOverLeavesNoRoundUnevaluated` (`internal/aggregator/handover_test.go`, today
      active only with `UC_REPRO_ADR0033=1`) permanently.
    - Acceptance: `TestDegradedModeAlertsAndCorrects` passes locally with `-count=20`.
    - Reference this ADR in ADR 0024 Section 7 (the "look-back window of the aggregator" is now
      the handover point).

## Implementation note

Deviating from 1A, a handover point does not expire when the aggregator loses its leadership. The GapJob of the
next leadership can set its points before the aggregator has noticed the loss; deleting them there would discard them.
The GapJob removes stale points with `ClearHandOvers` when its leadership begins. The aggregator only evaluates once the GapJob
of the same leadership is done, so it only sees that leadership's points.

## Approval

| Date       | Status   | By       | Note                               |
|------------|----------|----------|------------------------------------|
| 2026-11-18 | Proposed | Claude   |                                    |
| 2026-11-18 | Accepted | Project owner | 1A, 2A and 3A accepted (in chat) |
