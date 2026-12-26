# ADR 0045: Push Monitors (Heartbeat Monitors)

|                 |                                                             |
|-----------------|-------------------------------------------------------------|
| **Status**      | Accepted                                                    |
| **Date**        | 2026-12-26                                                  |
| **Decider**     | Project owner                                               |
| **References**  | Z-K-02, AP-6.2, FA-CHK-01, FA-CON-01/05, FA-API-07, E3, ADR 0004, ADR 0015, ADR 0017, ADR 0018, ADR 0021, ADR 0031, ADR 0038 |

## Context

With a push monitor, the monitored system reports on its own, for example a cron job after a backup. If the
report ("ping") does not arrive, the monitor counts as DOWN. Until now, all monitor types have actively checked a target.

Three properties of the cluster make this type harder than for a single server:

- A ping arrives at **one** voter, usually via a load balancer. However, all voters evaluate.
- Missing reports from a node never count as DOWN (FA-CON-05). For a push monitor, precisely the absence is the signal.
- A failure of the cluster must not look like a failure of all senders (comparable to PF-19).

The expected interval can be one minute or one week. The check interval of a monitor is not suitable for this.

## Options

### Question 1: How do all voters learn about a ping?

**1A Ping as an ordinary heartbeat of the receiving voter**

- Pros: No Raft write, existing replication.
- Cons: The evaluation on the leader (ADR 0021) needs a special path, because here a single node is enough and
  absence counts as DOWN. Replication is best effort (FA-REP-07); a delayed ping produces a false alarm. There are no heartbeats for the downtime, so the uptime calculation would also need a special path.

**1B Last ping per monitor in the Raft state; each voter checks it with a normal checker**

- Pros: Scheduler, consensus, retries, uptime, history, and alerts remain unchanged. All voters see the same
  state, including after a restart and leader change.
- Cons: Raft writes for pings. Must be limited.

**1C Additional broadcast among the voters without Raft**

- Pros: No Raft log.
- Cons: New protocol with its own consistency, its own catch-up, and its own persistence.

### Question 2: Behavior without quorum

**2A Reject the ping with 503**

- Pros: Simple and honest.
- Cons: A cron job rarely retries. The ping is lost and the monitor wrongly goes DOWN after the outage.

**2B Accept the ping, hold it in memory, and write it after the quorum returns**

- Pros: A brief leader election or loss of quorum costs no ping.
- Cons: If the node restarts beforehand, the ping is lost.

### Question 3: Address and secret

**3A Token in the path (`/api/v1/push/<token>`)**

- Pros: Works with every `curl`, `wget`, and every device that can only call a URL.
- Cons: The URL is the secret and may appear in proxy logs.

**3B Token only in the `Authorization` header**

- Pros: Does not appear in logs.
- Cons: Many devices and simple scripts cannot do this.

### Question 4: Storage of the token

**4A Only the SHA-256; plaintext shown once after creation** (like API tokens, ADR 0031)

- Pros: Whoever reads `state.db` or a backup cannot forge pings.
- Cons: If lost, a new token must be created and entered on the sender.

**4B Stored encrypted and displayable at any time**

- Pros: More convenient.
- Cons: Anyone with read permission could see it, or an additional permission check is needed.

## Decision

Proposed: **1B, 2B, 3A, 4A.**

**Why 1B and not 1C?** The only advantage of 1C is the saved Raft write. Through batching
(point 5), this is anyway limited to one command per second and voter, regardless of how many pings arrive. For this, 1C would
have to rebuild what Raft already provides:

- **Catch-up:** A voter that restarts or is disconnected during the ping misses the broadcast. It would then consider the monitor DOWN while the others report UP.
- **Persistence:** After a restart of all voters, the last ping would be gone. For a weekly cron job, it would be missing for up to seven days.
- **Ordering and deletion:** Outdated pings, replaced tokens, and deleted monitors would need their own rules. In the FSM, this follows from the log order.

1C would be worthwhile only if more than 500 different monitors per second and voter were permanently pinging.

1. **Type `push`** as a checker plugin with the configuration
   - `periodSeconds`: expected interval of the pings, 30 to 2,678,400 (31 days), default 3600;
   - `graceSeconds`: grace period, 0 to 86,400, default 300.

   The monitor's interval only determines how often the voters look.
2. **Check.** With `last ping + periodSeconds + graceSeconds` as the deadline, the following applies:

   | Situation | Result |
   |------|----------|
   | no ping yet | no result, the monitor remains PENDING |
   | node knows no leader, or only for less than `min(graceSeconds, 60 s)`, at least 15 s | no result |
   | last ping reports `down` | DOWN, error class `assertion`, with the sender's message |
   | deadline exceeded | DOWN, error class `timeout`, "no push received for …" |
   | otherwise | UP |

   "No result" is new: the checker returns `checker.StatusNone`; the scheduler then writes no heartbeat.
   According to FA-CON-05, this results in UNKNOWN and never DOWN.
3. **Assignment.** Only voters know the Raft state. The type therefore requires the capability `push-monitor`, which only
   voters report. Probes never receive such monitors. The capability also serves as the gate for the rolling update
   (mechanism from ADR 0042).
4. **Reception:** `GET` and `POST /api/v1/push/{token}`, without authentication, query parameter `status` (`up` default, `down`)
   and `msg` (at most 250 characters, control characters removed).

   | Response | Meaning |
   |---------|-----------|
   | 204 | stored in the cluster |
   | 202 | accepted; will be stored after the quorum returns |
   | 404 | token unknown, tenant locked or deleted (not distinguishable) |
   | 429 | too many requests from this address |

   Paused monitors accept pings, so that they are not immediately DOWN after resuming.
5. **Batched writes.** Each voter collects pings in memory and keeps the newest one per monitor. It writes at most once per second a command `RecordPushes` with at most 500 entries and waits for it. The load on Raft thus does not depend on the number of pings. The timestamp is that of reception. The FSM accepts only entries that are newer than the stored one and skips deleted monitors.
6. **Token** following the scheme of ADR 0031 with its own prefix `ucp_` and 256 random bits. The SHA-256 is stored.
   `POST /api/v1/monitors/{id}/push-token` creates or replaces it and returns the plaintext once. The right to do so
   corresponds to editing the monitor. A new token immediately invalidates the old one. Application logs and
   error messages of the endpoint do not contain the path.
7. **Data model.** Table `push_monitors` (monitor, tenant, token hash, last ping with status and message).
   Migration `00023_push_monitors`, **command level 14** with `SetPushToken` (audit `monitor.push_token`) and
   `RecordPushes` (no audit). The row disappears with the monitor and the tenant. From level 14 onward it is included in the fingerprint.
8. **Backup.** Token hash and last ping are exported, so that senders continue reporting after a restore without change. A new record type increases the `format_version` (ADR 0038). On restore, the backup's `cutoff_ms` does not count as a ping; monitors whose last ping is old report DOWN until the sender reports again.
9. **Rate limit** per address, as for the other public endpoints (10/s, burst 50).

### Open Questions for the Project Owner

- **F1:** Is showing the token only once (proposal) sufficient, or should the URL be visible at any time as in Uptime Kuma (4B)?
- **F2:** Prefix `ucp_`: API tokens have been named `uct_` since before the rename. Keep (proposal), or switch both to `pq…` before `v0.0.1`?
- **F3:** Should a sender also be able to send a runtime (`ping` in ms)? Proposal: only when needed.

## Consequences

- Positive: Cron jobs and systems without a reachable port can be monitored. Evaluation, uptime, and alerts remain
  unchanged. No ping is lost through a leader election.
- Negative / risks: After a failure of the entire cluster lasting beyond a deadline, a monitor reports DOWN even though the sender tried. Only a retry on the sender helps against this (`curl --retry`); the docs name it. The push URL is a secret and may appear in the logs of an upstream proxy; whoever knows it can forge pings but cannot read anything. Deviating clocks of the voters shift the deadline by the offset (ADR 0020).
- Follow-up work:
  - Main agent: token, reception, rate limit, permission check, FSM commands.
  - Haiku agents: checker, store and migration, backup record, Angular (push URL with copy function and example, "new token"), docs `docs/operations/push-monitors.md`, requirements specification FA-CHK-50 to FA-CHK-53.

## Approval

| Date       | Status   | By     | Note |
|------------|----------|--------|-----------|
| 2026-12-26 | Proposed | Claude | Done overnight on the project owner's instruction; implementation lies in its own top branch of the stack |
| 2026-12-26 | Consent | Project owner | in chat: agreed to the decisions including 1B; status not yet set |
| 2026-12-26 | Accepted | Project owner | in chat; open questions as proposed |
