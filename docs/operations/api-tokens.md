# API tokens, audit log and bulk actions

This is based on [ADR 0031](../adr/0031-api-tokens-audit-bulk-actions.md) (FA-AUTH-10, FA-DAT-01, FA-MON-06). All three features only become available once all voters run a version with command level 9 and the cluster has reached that level. Until then, `POST /api/v1/api-tokens` responds with 409, and tokens are not accepted.

## 1. API tokens

An API token belongs to a tenant, not to a person. It is intended for CI, scripts, and automation. It works in every auth mode (local and OIDC) and on every voter.

**Creating:** A `tenant-admin` or `platform-admin` creates tokens for their own tenant, and only while signed in interactively, never with another token:

```bash
curl -X POST https://uptime.example/api/v1/api-tokens \
  -H "Authorization: Bearer $ACCESS_TOKEN" -H 'Content-Type: application/json' \
  -d '{"name":"ci","role":"tenant-editor","expiresAt":"2027-06-30T00:00:00Z"}'
```

- **Role:** `tenant-viewer`, `tenant-editor`, or `tenant-admin`. `platform-admin` is not possible for tokens.
- **Expiry:** Required, at least 1 hour and at most 366 days from now.
- **Name:** 1–64 characters, unique within the tenant.
- **Count:** At most 50 tokens per tenant.
- **Secret:** The response contains it under `token` **exactly once**, with `Cache-Control: no-store`. It begins with `uct_` so that secret scanners (for example GitHub Secret Scanning with its own pattern) can find leaked tokens. Only the SHA-256 hash is stored and distributed over Raft. A lost secret cannot be recovered: revoke the token and create a new one.
- **Repetition:** Creating a token deliberately has no `Idempotency-Key`. A repeated request creates a second token. If you get a 503 "Result Unknown" response, check the list first.

**Using:** `Authorization: Bearer uct_…`, just like an access token.

**What a token may do:** Monitors (including bulk actions), notification channels, maintenance windows, incidents, uptime, the live stream, the tenant view `/tenant` and, with the role `tenant-admin`, the audit log `/audit`. The server answers everything else with 403:

- `/auth/*`, `/me`
- User management
- `/api-tokens`
- `/status-pages` (see [status-pages.md](status-pages.md))
- `/admin/*`, cluster and tenant management

The FSM additionally rejects token commands on users, tenants, and cluster objects.

**Errors:** Unknown, expired, and revoked tokens uniformly receive 401 "invalid or expired API token". For a suspended tenant, the response is 403.

**Revoking:** `DELETE /api/v1/api-tokens/{id}`. On the voter that answers the request, this takes effect immediately; on the other voters, it takes effect after replication, usually within milliseconds. In degraded mode without quorum, revoking is not possible, and all voters check against the last known state.

**Cleanup:** The leader removes tokens 30 days after they expire. Until then, the list shows them as `expired`. The last-used time is deliberately not recorded (ADR 0031, option 3C). You can identify forgotten tokens by their expiry date and creator.

## 2. Audit log

The FSM writes an entry in the same step as the change. The entry is therefore identical on all voters and cannot be missing.

**What is recorded:**
- Every applied change by users and tokens: monitors, channels, maintenance windows, users, tokens.
- Administrative commands: tenants, plans, join tokens, revocation of nodes and certificates, registration of nodes, raising the command level.

**What is not recorded:**
- Operational commands: status changes, alert delivery, node health, checkpoints.
- Logins and logouts.
- Rejected commands (these are in the voter's log).

**Content:** Time, tenant, actor (type, ID, display name at the time of the action), action (for example `monitor.pause`), object (type, ID), and request ID. Configuration, field values, secrets, and IP addresses are not stored. Entries of one bulk action share the request ID.

**Reading:**
- `GET /api/v1/audit` shows a `tenant-admin` (including a token with this role) their own tenant.
- `GET /api/v1/admin/audit` shows an interactively signed-in `platform-admin` all tenants. With `?tenant=_system`, they see the platform actions: tenants, plans, nodes, certificates, join tokens, and command level are listed under `_system`, not under the affected tenant.
- Filters: `from`, `to`, `action`, `objectKind`, `objectId`, `actor`. The list is sorted newest first, `cursor` pages forward, and `limit` allows at most 200.

**Retention:** `AUDIT_RETENTION`, default `8760h` (1 year), at least `24h`. The leader deletes older entries every hour. When a tenant is deleted, its entries are deleted with it. The deletion itself remains under `_system`.

**Size:** The audit log is stored in `state.db` and therefore in every Raft snapshot. Roughly: 1,000 tenants with 20 changes per day each yield about 7.3 million entries and around 1.5 GB per year. For large installations, shorten `AUDIT_RETENTION`.

**Privacy:** The user's display name remains stored until the end of the retention period, even if the user is deleted. This belongs in the record of processing activities. Actions that ran before level 9 was reached (for example the bootstrap and the first admin) are not in the log.

## 3. Bulk actions

`POST /api/v1/monitors/bulk` with `{"action": "pause|resume|delete|addTags|removeTags", "ids": [...], "tags": [...]}`:

- **Scope:** 1 to 500 monitors. Allowed with the role `tenant-editor` or higher, also via token.
- **All or nothing:** The action is sent as one Raft command. If another client has changed one of the monitors in the meantime, nothing is applied, and the response is 409 with the affected operation. Then reload and retry.
- **Validation up front:** Unknown IDs, duplicate IDs, and more than 20 tags result in 422 with a field pointer (`/ids/N`). The `ids` are UUIDs; other values are rejected with 400 by schema validation.
- **Without change:** Monitors that would not change (already paused, tag already present) are dropped from the command and report their current revision.
- **Deleting:** The configuration disappears immediately; heartbeats and rollups are removed asynchronously (FA-MON-07).

## 4. Test log

**2026-11-18, one local voter** (binary from `feat/AP4.4`, `AUTH_MODE=local`, test user from setup, only `127.0.0.1`, script in the scratchpad, deleted afterwards). 31 checks, all passed:

- **Level:** The new cluster raises the command level from 2 to 9 about 4 s after startup. During this time, `POST /api-tokens` correctly responds with 409.
- **Creating:**
  - The token begins with `uct_`, and the response carries `Cache-Control: no-store`.
  - `platform-admin` is rejected with 422.
  - The list contains neither the secret nor the hash.
  - `state.db` contains only a 64-character hash; the node log contains only the token ID.
- **Using (editor token):** Create and list monitors; bulk actions `pause`, `addTags`, and `delete` (result verified); unknown UUID in `ids` → 422 `/ids/1`, nothing applied.
- **Limits:** The token gets 403 on `/api-tokens`, `/me`, `/users`, `/admin/tenants`, `/admin/audit`, and, with the editor role, on `/audit`.
- **Audit:**
  - The actions appear in this order: `api_token.create` ×2, `monitor.create` ×3, `monitor.pause` ×2, `monitor.tags` ×3, `monitor.delete`.
  - The actor of the token actions is `api_token ci`.
  - No configuration appears in the log.
  - Setup and bootstrap ran before level 9 and, as expected, are not in the log.
- **Revocation:** 204, after which the token gets 401. A made-up `uct_…` also gets 401.
