# ADR 0031: API tokens, audit log and bulk actions

|                 |                                                                                                                                                                |
|-----------------|----------------------------------------------------------------------------------------------------------------------------------------------------------------|
| **Status**      | Accepted                                                                                                                                                       |
| **Date**        | 2026-11-18                                                                                                                                                     |
| **Decider**     | Project owner                                                                                                                                                  |
| **References**  | FA-AUTH-10, FA-DAT-01, FA-MON-06, FA-MON-07, FA-TEN-02, FA-CLU-09; ADR 0008 (local auth), ADR 0018 (command versions), ADR 0019 (recovery CLI), ADR 0027–0029 |

## Context

AP-4.4 comprises three requirements:

- **FA-AUTH-10:** API tokens, long-lived, bound to tenant and role, revocable, stored only hashed. Endpoint `CRUD /api/v1/api-tokens`.
- **FA-DAT-01:** All write actions go into the audit log (data class A): who, when, tenant, object, action, without secrets. Viewable for `tenant-admin` and `platform-admin`, endpoint `GET /api/v1/audit`, retention 1 year, configurable (requirements specification 7.3).
- **FA-MON-06:** Bulk actions via the API: pause, resume, delete, tags.

What already exists:

- `pb.Actor` with the kinds `USER`, `API_TOKEN` and `SYSTEM` is in every command. Since P1 it has been intended "for the audit log", but it is not evaluated so far.
- `auth.NewOpaqueToken` returns 256 random bits, `auth.HashToken` the SHA-256 of them (ADR 0008, for refresh and setup tokens).
- The middleware accepts bearer tokens: in local mode its own JWTs, in OIDC mode the JWTs of the IdP. It rejects opaque tokens with `ErrOpaqueToken`.
- ADR 0029 allows commands of tenant management only from `USER` and `SYSTEM`, never from API tokens, "until AP-4.4 defines token rights".
- Monitors are JSON documents (`PutEntity`/`DeleteEntity` with `expected_revision`) and have `tags` (at most 20).
- The FSM is deterministic. New behavior needs a command level (ADR 0018). Currently `CommandVersion` 8 applies.

The direction questions were decided in the chat on 2026-11-18: **1A, 2A, 3C, 4A**. For question 2, the project owner named a goal: later a separate frontend or backend should create tenants automatically, for companies as well as for individuals. A separate ADR covers that. This ADR only keeps the model open for it.

## Options

### Question 1: What does a token belong to?

**1A Service token of the tenant.** The token belongs to the tenant, not to a person. A `tenant-admin` creates it with a fixed role. It remains valid if the creator leaves the tenant. ← chosen

- Pros: Fits CI and automation. Works the same in all auth modes, also with OIDC, where user roles exist only in the IdP and Pulsequorum does not know them between two logins.
- Cons: A token outlives its creator. The mandatory expiry (question 3) and the token list with the creator help against this.

**1B Personal token.** Belongs to a user, has at most that user's role, and expires with them.

- Cons: In OIDC mode it cannot be checked whether the user still has their role. There the token would be either unsafe or useless.

**1C Both.** Duplicate rules, tests and interface for little gain.

### Question 2: Platform rights for tokens

**2A Only tenant roles, provisioning later.** ← chosen

- Tokens carry `tenant-viewer`, `tenant-editor` or `tenant-admin`, never `platform-admin`.
- The data model gets a field `scope` with the only value `tenant`. This way a later ADR can add a narrow scope `provisioning` without a migration: create tenants, set plans, suspend, but no access to the cluster, join tokens or the CA.
- Until then the Zitadel profile covers companies and individuals. A backend creates an organization with a user via the Zitadel API. Pulsequorum creates the tenant at the first login (auto-provisioning, ADR 0029). A tenant with only one user is not a special case here.
- Pros: A leaked token endangers at most one tenant.
- Cons: Automation at platform level works for now only via Zitadel or interactive logins.

**2B platform-admin tokens:** In case of a leak, the whole platform is affected. **2C Provisioning token now:** sensible, but without a concrete backend it cannot yet be sized.

### Question 3: Expiry and use

**3A** Mandatory expiry, "last used" roughly via Raft. **3B** Expiry optional. **3C Mandatory expiry, without last-used time.** ← chosen

- Pros of 3C: Tokens cause no additional Raft writes. Every token expires after at most one year.
- Cons: Unused tokens are noticeable only through their expiry date and creator.

### Question 4: Scope of the audit log

**4A Actions of users and tokens, plus administrative system commands, without content.** ← chosen

- The FSM writes the entry in the same `Apply` as the change. This way it is identical on all voters and is never missing.
- Pros: Complete for everything humans and automation do. The log stays small.
- Cons: An entry does not show which fields changed.

**4B All commands:** Every state change and every alert delivery would be added; the log and snapshots would grow strongly.
**4C With change details:** would need redaction per object type and is not required for P4.

### Question 5: Bulk actions (decided without a follow-up question, proposal)

**5A One batch command, all or nothing.** The API reads the monitors, builds the changed documents and sends **one** command `Batch` with up to 500 `PutEntity`/`DeleteEntity`, each with `expected_revision`. The FSM applies all of them or none. ← proposed

- Pros: The FSM stays generic, without JSON changes in `Apply`. There are no partial results. Conflicts from concurrent changes are detected by `expected_revision`.
- Cons: A single conflict makes the whole action fail. The client must retry (409 with the list of affected IDs).

**5B The API sends one command per monitor.** Delivers partial results per ID, but is slow with 500 monitors (500 Raft rounds) and leaves unclear intermediate states on a leader change.

## Decision

### 1. API tokens (FA-AUTH-10)

**Data model** (`state.db`, class A, new table `api_tokens`):

| Column                           | Content                                                                                     |
|----------------------------------|---------------------------------------------------------------------------------------------|
| `id`                             | public ID, `tok_` + 16 random characters (base32), used in the API for revocation          |
| `tenant_id`                      | tenant, never `_system`                                                                     |
| `scope`                          | `tenant`; other values are rejected by the FSM until a later ADR                            |
| `name`                           | display name, 1–64 characters, unique per tenant                                            |
| `role`                           | `tenant-viewer`, `tenant-editor` or `tenant-admin`                                          |
| `secret_hash`                    | SHA-256 (hex) of the secret, unique index                                                   |
| `created_at_ms`, `expires_at_ms` | from the command (`issued_at_ms`), expiry mandatory                                         |
| `created_by`                     | actor who created the token (kind, ID, name)                                                |

**Format:** `uct_` + `NewOpaqueToken()`, i.e. 256 bits base64url. The prefix lets secret scanners recognize tokens and lets the middleware tell them apart from JWTs. Only `HashToken(secret)` is stored. With 256 bits of entropy SHA-256 suffices; a slow hash would be unnecessary (as in ADR 0008). The secret appears exactly once, in the response to the creation, with `Cache-Control: no-store`, and never in logs, audit or the Raft log. The command contains only the hash.

**Rules:**

- Creating, listing and revoking may only be done by an **interactively signed-in** `tenant-admin` or `platform-admin`, for their own tenant. Tokens do not manage tokens or users. Otherwise a leaked token could extend itself or create users.
- The role is at most `tenant-admin`. A `platform-admin` creates tokens only for their own tenant (question 2).
- Expiry: mandatory, 1 hour to 366 days. The FSM checks this against `issued_at_ms` of the command. Expired tokens remain visible for 30 days and are then removed by the cleanup command (section 2).
- At most 50 tokens per tenant (fixed limit in the FSM, not a plan limit).
- Revocation deletes the row. The audit entry remains.
- Tenant suspended: tokens are rejected with 403, like logins. Tenant deleted: tokens go with the tenant (`DeleteTenant` deletes all tables with `tenant_id`).

**Check on request** (main agent, `internal/auth`):

1. If the bearer value starts with `uct_`, the middleware looks up the hash in the local `state.db`, in every auth mode and on every voter. Otherwise the existing JWT check runs.
2. Unknown or expired yields 401 with a uniform message, without a hint which case applies. A suspended tenant yields 403.
3. The principal gets `UserID = tok_…`, the tenant and role of the token, and a marker `ViaToken`. Commands carry `Actor{KIND_API_TOKEN, tok_…}`.
4. A revocation takes effect on a follower only once the command is applied there, usually within milliseconds. In degraded mode without quorum, the last known state applies.
5. `/admin/*`, user management, `/api-tokens`, `/auth/*` and the tenant commands from ADR 0029 reject `ViaToken` with 403. The FSM additionally rejects `KIND_API_TOKEN` for token, user and tenant commands.
6. WebSocket tickets (FA-AUTH-11) may fetch tokens. The connection ends when the token expires.

**API:** `GET/POST /api/v1/api-tokens`, `DELETE /api/v1/api-tokens/{id}`. The list shows name, role, creator, creation and expiry, never hash or secret.

### 2. Audit log (FA-DAT-01)

**Data model** (`state.db`, new table `audit_log`):

| Column                                 | Content                                                                                                                            |
|----------------------------------------|------------------------------------------------------------------------------------------------------------------------------------|
| `seq`                                  | Raft index of the command, supplemented by a running number for batches. Sequential and the same on all voters.                   |
| `at_ms`                                | `issued_at_ms` of the command, never the clock in `Apply`                                                                          |
| `tenant_id`                            | affected tenant; platform actions (tenants, plans, nodes, certificates) under `_system`                                            |
| `actor_kind`, `actor_id`, `actor_name` | from `pb.Actor`; new field `Actor.name = 3` with the display name at the time of the action                                        |
| `action`                               | e.g. `monitor.create`, `monitor.update`, `monitor.delete`, `monitor.pause`, `channel.update`, `api_token.create`, `tenant.suspend` |
| `object_kind`, `object_id`             | e.g. `monitor`, `mon_…`                                                                                                            |
| `request_id`                           | request ID of the command; links the entries of a batch                                                                            |

**What is recorded:** every successfully applied command with actor `USER` or `API_TOKEN`. Also commands with actor `SYSTEM` that are an administrative action: recovery CLI (ADR 0019), auto-provisioning, binding of `default`, join-token redemption, revocation of nodes and certificates. **Not** recorded are operational commands: `SetMonitorState`, alert delivery, history, node health, checkpoints, incarnations, system alerts. The assignment is a table per payload type in the code. A test ensures that every new payload type must be entered there.

**Content:** no documents, no field values, no secrets, no IP addresses (data minimization, requirements specification 11). Rejected commands do not end up in the audit log, but as before in `slog`. Logins and logouts (session commands) are not object changes and stay out of scope for P4.

**Retention:** `AUDIT_RETENTION` (default `8760h`, at least `24h`). The leader sends a command `PruneAudit{before_ms}` every hour. The time is in the command. The same command removes API tokens that have been expired for 30 days. On `DeleteTenant` the tenant's entries go too (requirements specification 11). The deletion itself is recorded under `_system`.

**Reading:** `GET /api/v1/audit` shows a `tenant-admin` their own tenant. `GET /api/v1/admin/audit` shows a `platform-admin` all tenants and `_system`, with a filter by tenant. Both filter by time range, action, object and actor, and page via cursor over `seq`, newest first, at most 200 per page. Tokens can read the audit log with the role `tenant-admin`.

### 3. Bulk actions (FA-MON-06)

- `POST /api/v1/monitors/bulk` with `{action: pause|resume|delete|addTags|removeTags, ids: [...] (1–500), tags: [...]}`.
- The API checks each monitor and builds the documents. For tags the same rules apply as for the single update (at most 20, 64 characters each). An error yields 422 with the field pointer `/ids/N`. Then **one** command `Batch` goes to the FSM (option 5A).
- The FSM allows in `Batch` for now only `PutEntity` and `DeleteEntity` for monitors of a tenant. Each partial operation goes through the same checks as individually, including limits and revisions. If one fails, nothing is applied. The API then responds 409 with the IDs that trigger the conflict.
- Deletion follows FA-MON-07: the configuration is gone immediately; heartbeats and rollups are removed asynchronously by the existing job.
- Each partial operation gets its own audit entry with a shared `request_id`.

### 4. Command level

- `CommandVersion` becomes **9** (`AuditCommandLevel`). New commands are `CreateAPIToken`, `RevokeAPIToken`, `PruneAudit` and `Batch`, plus the field `Actor.name`.
- The FSM writes audit entries only from level 9. Before that, different states would arise on mixed voters.
- `api_tokens` and `audit_log` enter the state fingerprint only from level 9 (as with ADR 0029).
- The middleware accepts `uct_` tokens only once the cluster has reached level 9. Before that, `POST /api-tokens` responds with 409 and a note about the pending update.

## Consequences

- Positive:
    - Automation without a user account, the same in all auth modes.
    - A leaked token affects at most one tenant and expires after one year at the latest.
    - The audit log is identical on all voters and cannot be missing, because it is created in the same `Apply`.
    - Bulk actions are atomic.
- Negative / risks:
    - **Size:** The audit log lies in class A and thus in every snapshot. Roughly estimated at 1,000 tenants with 20 changes each per day: 7.3 million entries per year, about 1.5 GB. For large installations `AUDIT_RETENTION` must become shorter, or a later ADR moves older entries to an archive. The operations documentation names the calculation.
    - Without a last-used time (3C), forgotten tokens are noticeable only through their expiry.
    - A revocation takes effect on followers with replication lag; in degraded mode only after the quorum returns.
    - A batch fails as a whole on a single conflict.
    - `actor_name` is personal data. It stays stored until the end of the retention period, also after the user is deleted. The operations documentation must state this.
- Follow-up work:
    - Own ADR for provisioning tokens (`scope = provisioning`) once the backend is concrete.
    - Login and logout events in the audit, if desired.
    - Interface: token management and audit view (AP-4.6), bulk actions in the monitor list.
    - STRIDE supplement for tokens.

## Approval

| Date       | Status   | By             | Note                                                                                                                 |
|------------|----------|----------------|----------------------------------------------------------------------------------------------------------------------|
| 2026-11-18 | Proposed | Claude         | direction questions decided in the chat: 1A, 2A, 3C, 4A. Question 5 (bulk actions) is a proposal without a follow-up question. |
| 2026-11-18 | Accepted | Project owner  | accepted in the chat ("Accept ADR 31"), entered by Claude                                                            |
