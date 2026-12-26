# ADR 0014: Notifications – Channels, Outbox and Delivery

|                 |                                                                                           |
|-----------------|-------------------------------------------------------------------------------------------|
| **Status**      | Accepted                                                                                  |
| **Date**        | 2026-10-19                                                                                |
| **Decider**     | Project owner                                                                                  |
| **References**  | FA-ALR-01..03/05/07..09/12/13, NFA-REL-03, Concept E7/E8 and ch. 9, ADR 0005, 0011, 0012 |

## Context

AP-1.10 introduces notifications. Three things are relevant to the architecture:

1. **Delivery library:** The concept (E7) names Shoutrrr URLs and `nicholas-fedor/shoutrrr`; an ADR for this is missing. The
   library is a new dependency with many services (SMTP, Telegram, Discord, ntfy, …) and therefore an attack surface, a
   license topic and a maintenance topic.
2. **Delivery guarantee (FA-ALR-03):** Alerts shall be delivered *at least once*, also across restarts and (from P3)
   leader changes. The alert state therefore belongs in the Raft state. The protobuf draft contains `EnqueueAlert` and
   `AckAlertDelivery`; the interaction with `SetMonitorState` is open.
3. **Webhook templates (FA-ALR-07, PF-27):** Templates must always produce valid JSON, even if monitor names contain `"`,
   `\` or line breaks.

Boundary conditions: FSM `Apply` is deterministic (no clock, no randomness, no I/O). Secrets in channel URLs and webhook
headers are encrypted according to ADR 0011 and never logged. Licenses according to ADR 0010.

## Options

### 1. Delivery Library

**A: `github.com/nicholas-fedor/shoutrrr`, version pinned, behind its own interface.**
Research (Haiku agent) and local check on 2026-10-19:

- Currently v0.22.0 (2026-10-13), MIT, releases every 1–3 weeks; `go 1.27`.
- `SendContext(ctx, …)` with context (cancellation, deadline), default budget 10 s per send.
- `CreateSenderWithOptions(types.SenderOptions{HTTPClient, DialContext}, …)` passes a custom HTTP client or dialer to all
  services that support it (`HTTPClientSetter`, `DialContextSetter`) – this way the central SSRF dialer (FA-ALR-12) applies.
  To be checked per service used, by test.
- According to the changelog, since v0.22.0 errors and logs no longer contain service URLs/credentials; errors are
  `*types.TargetError`. Logging via a global logger (`SetLogger`).
- Dependencies in the build (measured locally with `go list -deps`): 13 modules – `eclipse/paho.golang` (MQTT),
  `gorilla/websocket`, `mellium.im/xmpp` among others (BSD-2-Clause), `mattn/go-colorable`/`go-isatty` (MIT), `golang.org/x/*`
  (BSD). `eclipse/paho.golang` is **dual-licensed EPL-2.0 or EDL-1.0**; EDL-1.0 is a BSD-3-Clause license.
- Pros: Shoutrrr URL compatibility (E7) for ~20 services without our own code; active maintenance; client injection for
  SSRF protection and proxies.
- Cons: Third-party code for many protocols (MQTT, XMPP, SMTP) in the binary; a single fork maintainer; `SendContext` is
  new (v0.22.0), the API may still change; no built-in retries/429 handling (we do it ourselves).

**B: Our own implementation of a few services (ntfy, Telegram, Discord, Gotify, SMTP).**

- Pros: Full control over HTTP client, timeouts, SSRF dialer and error messages; no external dependency.
- Cons: Significantly more code and maintenance; users lose Shoutrrr URL compatibility (E7), which is widespread in Uptime
  Kuma, Watchtower and others.

**C: The original `containrrr/shoutrrr`.**

- Con: barely maintained anymore; the fork is the active branch.

### 2. Creation of Alerts

**A: The FSM creates outbox entries when applying `SetMonitorState`** (in the same transaction step as the status change
and the incident).

- Pros: Status change and alert are atomic – no change without an alert, no alert without a change, even if the leader
  crashes directly after the commit. Deterministic, because all inputs (channel assignment, event filter, time from the
  command) are replicated.
- Cons: The FSM knows channel assignment and event filter (somewhat more logic in `Apply`).

**B: After the status change, the leader proposes a separate `EnqueueAlert` command.**

- Con: The leader can fail between the two commands → lost alert, exactly the case FA-ALR-03 is meant to rule out.

### 3. Webhook Templates

**A: JSON tree substitution:** The template is itself JSON; placeholders `{{monitor.name}}` appear only in string literals.
A string consisting only of a placeholder is replaced by the JSON value (also number/bool/null); placeholders within longer
strings are inserted as text and escaped by the JSON encoder. Fixed variable list, no functions.

- Pros: The result is valid JSON by construction; validation on save = parse JSON + reject unknown placeholders. No template
  interpreter with loops or function calls.
- Cons: No conditions/loops in the template.

**B: `text/template` with a `json` function.**

- Cons: Invalid JSON remains possible (forgotten function, commas in ranges); validation only at execution; powerful
  language for tenant-supplied input.

## Decision

**1A, 2A, 3A.**

**Library.** `nicholas-fedor/shoutrrr` in a fixed version, addressed exclusively through the package `internal/alert`
(interface `Sender`), so that it remains replaceable. Sending always via `CreateSenderWithOptions` with our own HTTP client
and dialer, `SendContext` with a 10-s deadline, Shoutrrr logger redirected to `slog` (level debug). Error messages are
additionally cleaned up by us (see masking), independent of the library's promise.

**License exception (ADR 0010):** `github.com/eclipse/paho.golang` is used under the **Eclipse Distribution License 1.0 (
BSD-3-Clause)**, not under EPL-2.0. `make licenses` receives a documented exception for exactly this module;
`NOTICE`/third-party licenses list the EDL-1.0.

**Data model (data class A, via Raft):**

-
`notification_channels(tenant_id, id, name, kind, url_enc, webhook_json, events, is_default, state, last_error, created_ms, updated_ms)`
as `PutEntity`/`DeleteEntity` with `ENTITY_KIND_NOTIFICATION_CHANNEL`. URL and webhook headers are **encrypted by the leader
before the proposal** (ADR 0011, AAD `notification_channels/<id>/url` or `…/header/<name>`); the FSM sees only ciphertext.
- `monitor_channels(tenant_id, monitor_id, channel_id)` – n:m assignment, maintained via the new field
  `notificationChannelIds` in the monitor document. The API, not the FSM, applies default channels (`is_default`) when a
  monitor is created.
-
`alert_outbox(tenant_id, alert_key, channel_id, monitor_id, payload_json, attempts, next_attempt_ms, state, last_error, created_ms)`
with `state ∈ {pending, delivered, failed}`.

**Procedure:**

1. `SetMonitorState` (AP-1.8) creates, in the same transaction, an outbox entry for each assigned channel whose event
   filter covers the transition (`down`, `up`, `degraded`, `partial`). `alert_key = <monitor>:<since_ms>:<status>`; unique
   together with the channel (deduplication according to FA-ALR-03). The payload (monitor name, status, previous status,
   time, cause, incident ID) is stored as a JSON snapshot so that later renames do not change the alert. No alert for
   PENDING, PAUSED and (from AP-1.11) MAINTENANCE; UP only after a DOWN (recovery), not after the initial PENDING.
2. A **dispatcher on the leader** reads due entries from `state.db`, decrypts the channel URL, sends (timeout 10 s) and
   proposes `AckAlertDelivery`: delivered, or failed with `next_attempt_ms` (exponential backoff 30 s · 2ⁿ, max. 1 h, ±20%
   jitter – computed by the leader so that the FSM remains deterministic), or permanently failed (FA-ALR-05: HTTP 401/403/404,
   invalid URL → channel `disabled`).
3. After `ALERT_MAX_ATTEMPTS` (default 10), an entry becomes `failed`; the channel switches to `failing`.
4. A crash between send and ack leads to a new send (*at least once*); recipients can deduplicate via the stable alert ID
   (webhook field `alertId`).
5. The FSM deletes completed entries deterministically after 7 days (time from the command, as with request deduplication).
6. Repetition during ongoing DOWN (`resendIntervalMinutes`, FA-ALR-02): the dispatcher proposes `EnqueueAlert` with
   `alert_key = <monitor>:<since_ms>:DOWN:reminder:<n>`; the FSM creates the entry only if the monitor is still in the same
   DOWN state.

**Test send** (`POST /notifications/{id}/test`) goes directly, without outbox, with the same error masking.

**Masking:** Shoutrrr URLs are reduced for display and logs to scheme, host and non-critical query parameters
(`telegram://***@telegram?chats=@ops`). Error messages from the library are cleaned of all parts of the URL (user info,
path, query values) before being stored or logged.

**SSRF:** Webhook and Shoutrrr use the central `checker.Dialer` with the same policy as checks (`SSRF_PROTECTION`). A
Shoutrrr service that accepts neither HTTP client nor dialer is rejected when the channel is saved, if SSRF protection is
active (tests per supported service).

## Consequences

- Positive: No status change without an alert; alerts survive restarts and (from P3) leader changes; webhook JSON is always
  valid; secrets are only stored encrypted in the Raft state.
- Negative / risks: The FSM grows by outbox logic; the Raft log contains at least two entries per alert (status change,
  ack). Unproblematic at nominal load (rare status changes). Shoutrrr brings MQTT, XMPP and SMTP code into the binary;
  updates to the library are checked like all dependencies via Dependabot and CI (ADR 0009) and, in case of API breaks,
  absorbed behind `internal/alert`.
- Follow-up work: rate limit per target, bundling and 429 handling (FA-ALR-04, P3); flapping (FA-ALR-06, P3); degraded
  mode (FA-ALR-10, P3); maintenance suppression with AP-1.11 (FA-ALR-13); re-encryption during DEK rotation
  (AP-1.3 follow-up work) covers the channel secrets.

## Approval

| Date       | Status   | By       | Note             |
|------------|----------|----------|------------------|
| 2026-10-19 | Proposed | Claude   |                  |
| 2026-10-19 | Accepted | Project owner | Approval in chat |
