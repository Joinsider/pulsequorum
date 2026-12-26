# ADR 0026: DOWN Alerts Are Not Held Back by Bundling

|                 |                                                                                                            |
|-----------------|------------------------------------------------------------------------------------------------------------|
| **Status**      | Accepted                                                                                                   |
| **Date**        | 2026-11-17                                                                                                 |
| **Decider**     | Project owner                                                                                                   |
| **References**  | NFA-REL-03, FA-ALR-04, ADR 0023 (point 3, bundling), ADR 0024 (local dispatcher), acceptance P3 (finding 1) |

## Context

According to ADR 0023, the first due alert of a Shoutrrr channel goes out immediately. All further alerts that become due
within `ALERT_BUNDLE_WINDOW` (default 30 s) are held back by the dispatcher until the end of the window and then sent as
one message.

During the acceptance of P3 (AS-04), the DOWN of a second monitor, which failed shortly after the first, therefore arrived
after 75–86 s. NFA-REL-03 requires at most (retries + 1) × interval + 30 s, which in the test means 70 s. Without bundling it
was at most 61 s.

The project owner decided in the chat: DOWN alerts are never held back.

## Options

### Option A: DOWN alerts immediately, other events still bundled

- Pros: NFA-REL-03 holds regardless of bundling. Recovery notices and hints continue to be collected.
- Cons: In a mass outage, more individual messages arrive.

### Option B: Extend NFA-REL-03 by the bundling window

- Pros: No code change.
- Cons: Detection of an outage becomes up to 30 s slower for channels with bundling. This is particularly unfavorable for chat
  channels such as Telegram, which are used because of the fast notification.

## Decision

**Option A.** This decision changes point 3 of ADR 0023.

- **No holding back:** If an entry with event `down` becomes due within a running bundling window, the dispatcher immediately
  sends all due entries of the channel. With one entry it goes out individually, with several as one bundle message, as before
  at the end of the window. Held-back entries of other events go along with it.
- **Window remains:** The running window is neither extended nor restarted. Entries of other events that become due later
  continue to wait until its end.
- **Rate limit still applies:** Without a token, a DOWN also waits for the next token. At 1/s and burst 5, this takes at most a
  few seconds. A `Retry-After` block (429) continues to apply to all entries of the channel.
- **Same rule in the local dispatcher:** It also applies to the dispatcher of the degraded mode (ADR 0024) with unconfirmed
  DOWN alerts.
- **Webhooks:** They continue never to be bundled; nothing changes for them.
- **Other events:** `up`, `degraded`, `partial`, `flapping`, `channel_failed` and `system` continue to be bundled.
  Likewise corrections according to ADR 0024 that carry the event of the original alert.

## Consequences

- **Positive:** NFA-REL-03 also holds with bundling. Bundling continues to reduce recovery notices and hints.
- **Negative / risks:** In a mass outage, a chat channel receives up to 5 messages immediately and then one per second. If
  several DOWNs are due at the time of sending, they go out as one bundle. Telegram groups with 20 messages per minute can
  return a 429 when more than about 20 monitors fail at the same time; this is handled according to ADR 0023.
- **Follow-up work:**
    - Tests: DOWN within the running window goes out immediately, together with the held-back entries; an UP within the window
      continues to wait; the window is not extended; the same cases in the local dispatcher.
    - Re-measure AS-04 with bundling and update the report of the acceptance of P3.

## Approval

| Date       | Status   | By       | Note                                                                |
|------------|----------|----------|---------------------------------------------------------------------|
| 2026-11-17 | Proposed | Claude   | Direction chosen in the chat by the project owner (“never hold back DOWN”)     |
| 2026-11-17 | Accepted | Project owner | accepted in chat (“Accept, implement”), entered by Claude |
