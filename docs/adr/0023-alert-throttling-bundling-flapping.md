# ADR 0023: Alert Throttling, Bundling, Permanent Errors and Flapping

|                 |                                                                           |
|-----------------|---------------------------------------------------------------------------|
| **Status**      | Accepted                                                                  |
| **Date**        | 2026-11-16                                                                |
| **Decider**     | Project owner                                                                  |
| **References**  | FA-ALR-04/05/06, PF-25, PF-26, ADR 0014 (outbox), 0018 (command versions) |

## Context

The outbox from ADR 0014 dispatches each transition individually, with backoff 30 s · 2ⁿ. For P3, the following are missing:

- **FA-ALR-04:** Rate limit per target (token bucket), handling of HTTP 429 with `Retry-After`, bundling of simultaneous
  changes of a tenant (30 s, can be switched off).
- **FA-ALR-05:** Permanent errors already stop and set the channel to `disabled`. The UI already shows this. What is missing
  is informing the `tenant-admin` about another channel.
- **FA-ALR-06:** More than N transitions in T (6 in 30 min) → “flapping”, individual alerts suppressed, one summary.

Boundary condition: What the FSM does must be the same on all voters. New FSM behavior therefore needs the feature gate from
ADR 0018. What only the dispatcher on the leader does does not need it.

## Options

### Option A: Everything in the dispatcher on the leader

- Pros: No FSM change.
- Cons: The flapping state and suppression would be lost on a leader change; the “flapping” status would not be replicated
  state.

### Option B: Throttling and bundling in the dispatcher, flapping and channel-failure alert in the FSM

- Pros: What may be transient (tokens, bundling window) stays in memory. What must be permanent and visible to everyone
  (flapping, failure alert) lies in the Raft state.
- Cons: Command version 4 and a migration.

### Option C: Bundling also in the FSM (collective outbox entries)

- Pros: Bundles survive leader changes.
- Cons: The FSM would need time windows. Bundles are a convenience; a leader change within the window produces at worst
  individual messages.

## Decision

**Option B.**

**1. Rate limit (dispatcher, in memory).**

- A token bucket per channel: 1 message/s, burst 5, the same for all types. Telegram groups allow 20/min; burst and bundling
  are sufficient for this.
- Without a token, the entry remains due and is sent in a later run. This does not count as an attempt.
- A new leader starts with full buckets.

**2. HTTP 429.**

- Webhook: `Retry-After` in seconds or as an HTTP date, limited to 1 h.
- Shoutrrr: The library does not deliver the header. `429` is recognized in the error text; then 60 s apply.
- The attempt is recorded like any temporary error with `AckAlertDelivery`, but with
  `next_attempt_ms = max(Backoff, Retry-After)`. This does not change the FSM.
- Additionally, the dispatcher blocks the channel in memory until then, so that other entries of the same channel also wait.

**3. Bundling (dispatcher, in memory, only Shoutrrr channels).**

- Controlled via `ALERT_BUNDLE_WINDOW` (default 30 s, `0` = off). A setting per tenant follows with P4.
- Procedure per channel: The first due entry is sent immediately. The dispatcher collects further entries that become due
  within the window after this dispatch. At the end of the window it sends them as **one** message (“3 status changes: …”,
  one line per monitor, status, time) and acknowledges each entry individually via `AckAlertDelivery`.
- A bundle consisting of only one entry is formatted normally. Webhooks are not bundled: machines expect one event per call
  and deduplicate via `alertId`.

**4. Flapping (FSM, from command version 4).**

- `SetMonitorState` counts the transitions between UP, DOWN, DEGRADED and PARTIAL in `status_history` of the last 30 min
  (time from `issued_at_ms`).
- If the count, including the new transition, reaches **6**, the FSM sets `flapping = true` and `flapping_since_ms`. It
  creates **one** outbox entry with event `flapping` (`alert_key = <monitor>:<since>:FLAPPING`).
- As long as `flapping` applies, it creates no outbox entries for transitions of this monitor. The status itself continues
  to be written; UI and uptime remain correct.
- End: The leader proposes `ClearMonitorFlapping{monitor_id, expected_since_ms}` as soon as no transition has occurred for 30
  min. The FSM then creates a summary (event `flapping`, text “stable since …, current status X, n transitions”).
- The thresholds are constants for the time being (6 / 30 min), so that all voters compute the same. They become adjustable
  per monitor in P6.
- Below level 4, the FSM behaves as before.

**5. Channel failed (FA-ALR-05, FSM, from command version 4).**

- If `AckAlertDelivery` sets a channel to `disabled` or it switches to `failing`, the FSM creates for each **other** active
  default channel (`is_default`) of the tenant an entry with event `channel_failed` (channel name, reason without secrets,
  same masking as `last_error`).
- If there is no such channel, the display in the UI remains.

**Data model.**

- Migration: `monitor_state.flapping`, `monitor_state.flapping_since_ms`.
- Events `flapping` and `channel_failed` in the channel event filter. Existing channels receive both; new ones receive them by
  default as well.
- API: `MonitorState.flapping` (additive), badge in dashboard and monitor detail.
- New command `ClearMonitorFlapping`; the new FSM paths are bound to `command_level ≥ 4`.

## Consequences

- Positive: Blocked platform IPs and alert floods become less likely (PF-25/26). Flapping and channel failure are replicated
  state and survive leader changes. Rate limit and bundling need no FSM change.
- Negative / risks:
    - A leader change within the bundling window sends the open entries individually (at least once is preserved).
    - The fixed flapping thresholds do not suit every monitor; a monitor with a short interval reaches them faster. (Perhaps
      flapping at short intervals should be higher?)
    - 429 counts as an attempt. With very long `Retry-After` and `ALERT_MAX_ATTEMPTS` 10, an entry can become `failed` after
      more than 10 h.
- Follow-up work: thresholds and bundling per tenant/monitor (P4/P6). System channel for platform admins (AP-3.6). Tests:
  token bucket, 429 per sender type, bundle incl. leader change, FSM table test flapping (limit 5/6, end, level 3 vs. 4),
  channel-failure alert.

## Approval

| Date       | Status   | By       | Note                                                      |
|------------|----------|----------|-----------------------------------------------------------|
| 2026-11-16 | Proposed | Claude   |                                                           |
| 2026-11-16 | Accepted | Project owner | accepted in chat (“Implement”), entered by Claude |
