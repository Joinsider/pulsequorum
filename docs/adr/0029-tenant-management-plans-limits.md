# ADR 0029: Tenant management, plans, limits and auto-provisioning

|                 |                                                                                                     |
|-----------------|-----------------------------------------------------------------------------------------------------|
| **Status**      | Accepted                                                                                            |
| **Date**        | 2026-11-17                                                                                          |
| **Decider**     | Project owner                                                                                       |
| **References**  | FA-TEN-01..05, NFA-SEC-02, AS-06, Concept ch. 12.5 and E21, ADR 0004, 0011, 0016, 0018, 0025, 0027 |

## Context

With AP-4.1 (ADR 0027) there are several tenants in profile `zitadel` with `OIDC_TENANCY=multi`. However, tenants cannot be managed yet:

- **FA-TEN-03:** A `platform-admin` creates, suspends and deletes tenants (with data deletion) and sets plan and limits. At the first login of a new Zitadel organization, the tenant is created automatically. This can be switched off and applies only to `zitadel` with `multi`.
- **FA-TEN-04:** Limits per plan for monitors, shortest interval, status pages, private probes and channels. Exceeding a limit results in `403` with an understandable message.

What exists today:

- Table `tenants` with `plan`, `limits_json` and `suspended` since the first migration. Of these, only `suspended` is evaluated (OIDC verifier and WebSocket).
- Tenants are created only via `PutEntity` (bootstrap of `default` and `_system`). `PutEntity` does not check the org ID the way `BindTenantOrg` does, and it overwrites `created_ms` on every call.
- `Zitadel.Map` responds with `403` "organization is not provisioned" for an unknown organization. `Map` runs on every node in the request path. Write commands of a follower are forwarded by `Node.Apply` to the leader.
- `state.db` is replicated via Raft. Almost all tenant-related tables depend on `tenants` via `ON DELETE CASCADE`. `metrics.db` is node-local (ADR 0016) and has no deletion per tenant. Data of deleted monitors ages out there today via the retention period.
- Status pages and private probes do not exist yet (P5/P6).
- After a snapshot, Raft keeps `TrailingLogs` = 20,000 entries.

Constraints: `Apply` is deterministic (no clock, no randomness, no I/O except `state.db`). New commands need a command version with a feature gate (ADR 0018). The tenants `_system` and `default` must never be deleted, suspended or rebound.

## Options

### Question 1: Where do the plans live?

- **1A: in the Raft state.** Plans are entities. A `platform-admin` maintains them via API and UI.
    - Pros: The same on all nodes, so the FSM may check limits. Changes without a release.
    - Cons: New table, new commands, admin UI for plans.
- **1B: fixed in code.** A few fixed plans, plus overrides per tenant.
    - Pros: Simplest.
    - Cons: A new plan requires a release. With mixed versions, nodes see different plans.
- **1C: configuration file per node.**
    - Pros: Flexible without UI.
    - Cons: Nodes can drift apart. The FSM must not rely on this, so only the API check applies.

### Question 2: Where are limits enforced?

- **2A: only in the API** before writing.
    - Pros: Simple, best error messages.
    - Cons: Parallel requests across several nodes exceed the limit (counting and writing are separate).
- **2B: in the FSM**, plus a pre-check in the API.
    - Pros: Binding even with parallel requests, cloning and bulk actions. Deterministic, because plans lie in the Raft state (1A).
    - Cons: Counting in `Apply` costs one query per creation.

### Question 3: What happens with a smaller plan if the existing stock is already above it?

- **3A:** The existing stock remains, new items are rejected.
- **3B:** Automatically pause excess monitors.
- **3C:** Reject the plan change until the stock fits.

### Question 4: Auto-provisioning on or off by default?

- **4A: off**, the operator switches it on deliberately.
- **4B: on**, can be switched off.

### Question 5: Deletion in one or several steps?

- **5A: one FSM command** deletes everything in `state.db`. Each node then cleans up `metrics.db` itself.
- **5B: FSM commands in batches** (monitor by monitor), tenant last.
    - Cons: Intermediate states across many Raft entries, restart across several commands.

## Decision

Set in the chat: **1A, 3A, 4A**. Proposed: **2B, 5A**. In addition, the following rules.

### Data model

**New table `plans`** in `state.db` (migration):

```
plans(id TEXT PRIMARY KEY, name TEXT NOT NULL, limits_json TEXT NOT NULL,
      created_ms INTEGER NOT NULL, updated_ms INTEGER NOT NULL)
```

**Limits** (`limits_json`), all optional. If a field is missing or `null`, it counts as unlimited.

| Field                | Meaning                        | Enforced from           |
|----------------------|--------------------------------|-------------------------|
| `maxMonitors`        | number of monitors             | AP-4.2                  |
| `minIntervalSeconds` | shortest check interval        | AP-4.2                  |
| `maxChannels`        | number of notification channels | AP-4.2                 |
| `maxStatusPages`     | number of status pages         | with the feature (P5/P6) |
| `maxPrivateProbes`   | number of private probes       | with the feature (P5)   |

- Values are integers ≥ 0 (`minIntervalSeconds` ≥ 1). Unknown fields are rejected, so that typos do not silently mean "unlimited".
- **Tenants:** `tenants.plan` refers to `plans.id`. `tenants.limits_json` contains overrides per tenant with the same fields.
- **Effective limits:** field-wise override before plan. An override of `null` lifts the limit for the tenant.
- **Shipped plans:** The migration creates `default` (without limits) and `system` (for `_system`). Both cannot be deleted; `system` also cannot be changed and cannot be assigned to any other tenant.
- **New columns in `tenants`:** `source` (`admin` | `auto` | `bootstrap`) for the maximum number of auto-provisioned tenants.

**New table `deleted_tenants`** (tombstones):

```
deleted_tenants(id TEXT PRIMARY KEY, deleted_ms INTEGER NOT NULL)
```

A deleted tenant ID is never issued again. The org binding is released on deletion.

### FSM commands (command version 8)

New constant `TenantAdminCommandLevel = 8`. `CommandVersion` rises to 8. Each new command runs only once all voters can handle version 8 (ADR 0018).

| Command              | Content                                                                             | Rules                                                                                                                                                                                 |
|----------------------|-------------------------------------------------------------------------------------|---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| `CreateTenant`       | `tenant_id`, `name`, `plan_id`, `org_id?`, `limits?`, `source`                      | ID new and not in `deleted_tenants`; name 1–100 characters without control characters; plan exists and is not `system`; org ID per `validOrgID` and free; for `source=auto` see below |
| `UpdateTenant`       | `tenant_id`, fields as optional changes: `name`, `plan_id`, `limits`, `org_id`      | not `_system`; for `default` only `name`, `plan_id`, `limits`; org ID as above; rebinding is allowed here (open point from ADR 0027)                                                 |
| `SetTenantSuspended` | `tenant_id`, `suspended`                                                            | not `_system`, not `default`                                                                                                                                                          |
| `DeleteTenant`       | `tenant_id`                                                                         | not `_system`, not `default`; tenant must be suspended                                                                                                                                |
| `PutPlan`            | `plan_id`, `name`, `limits`                                                         | not `system`; limits validated                                                                                                                                                        |
| `DeletePlan`         | `plan_id`                                                                           | not `default`, not `system`; no tenant uses it                                                                                                                                        |

- Times come from `issued_at_ms` of the command. `UpdateTenant` leaves `created_ms` unchanged.
- **`PutEntity` for tenants** remains only for the bootstrap with `Actor_KIND_SYSTEM` and checks the org ID with the same rules as `BindTenantOrg` (valid, unique, never for `_system`). For other actors it is rejected. `created_ms` of an existing tenant is preserved.
- The check rules for org IDs live in one shared function, which `BindTenantOrg`, `CreateTenant`, `UpdateTenant` and `PutEntity` call.

### Authorization

- All commands above except auto-provisioning are triggered only by a `platform-admin`, via `/api/v1/admin/tenants` and `/api/v1/admin/plans`. The API checks the role, because `pb.Actor` carries no roles. The FSM allows these commands only from actors of kind `USER` or `SYSTEM`, never from API tokens (until AP-4.4 defines token rights).
- `tenant-admin` and below see only their own tenant via `GET /api/v1/tenant`, with effective limits and usage, without org ID and without foreign plans.
- The `platform-admin` acts across tenants in the admin API via the path ID. This is the only place where a tenant ID comes from the URL (FA-TEN-02 concerns tenant data, not platform administration). Monitors, channels and other data of foreign tenants remain invisible to them as well.

### Suspension

- Suspended tenant: sign-in and API respond with `403` "tenant is suspended", in both auth modes. Local refresh sessions of the tenant are revoked on suspension. Open WebSocket connections are closed by the existing revalidation.
- Checks and alerts of the tenant rest while it is suspended. The scheduler skips its monitors, the alert engine discards its outputs. Data is preserved.
- Resuming restores everything; monitors start in state `pending`.

### Deletion with data erasure (5A)

Order: **suspend → delete → clean up.**

1. **Suspend** with `SetTenantSuspended` (a separate step, so that nothing is in flight and a mis-click has no consequences).
2. **`DELETE /admin/tenants/{id}`** requires the tenant name in the body as confirmation (`confirmName`). Then `DeleteTenant` in **one** `Apply`, i.e. in one SQLite transaction:
    - delete all rows of the tenant in `state.db` (via `ON DELETE CASCADE`, and explicitly for tables without foreign keys, e.g. probe tokens in `join_tokens`, `alert_outbox`, status history);
    - remove the tenant from `tenants` (this releases the org binding);
    - insert into `deleted_tenants`.
    - An abort in the middle of the `Apply` leaves nothing half-done, thanks to the transaction. After a restart the command is applied again from the log.
3. **Clean up `metrics.db` on each node:** A job finds tombstones not yet processed locally (local table `purged_tenants` in `metrics.db`) and deletes the series, heartbeats, minute latencies, rollups and degraded entries of the tenant in batches. After a restart it continues where it stopped. Ingest discards heartbeats for tenants with a tombstone.
4. **In memory:** scheduler, alert engine and stream discard everything for the tenant as soon as the command is applied.
5. **Secrets:** Secrets are stored encrypted in the rows of monitors and channels (ADR 0011, 0015) and disappear with them. The DEKs (data encryption keys) are not tenant-specific and remain.
6. **Limit:** The Raft log and older snapshots still contain the deleted configurations until they are overwritten (up to 20,000 entries after the next snapshot), and backups until their retention ends. After `DeleteTenant`, every node triggers a snapshot. The operations documentation names this limit explicitly.

### Auto-provisioning (4A)

- **Only** with `OIDC_PROFILE=zitadel`, `OIDC_TENANCY=multi` and `OIDC_AUTO_PROVISION=true`. The default is `false`.
- **When:** `Zitadel.Map` finds no tenant for an organization. At that point the token is fully verified (signature, issuer, audience, `azp`, lifetime).
- **Prerequisite:** The token carries at least one valid project role **in this organization**. Roles in an organization arise only if the Zitadel operator grants the project a permission for them (project grant). A self-registration in Zitadel alone therefore does not create a tenant. `platform-admin` from a customer organization remains rejected (ADR 0027).
- **Flow:** The node generates a new tenant ID (UUID) and sends `CreateTenant{source=auto, plan_id=OIDC_AUTO_PROVISION_PLAN}` via `Node.Apply` (followers forward to the leader). The name comes from the claim `urn:zitadel:iam:user:resourceowner:name`, cleaned up and shortened, otherwise the org ID.
- **Idempotency:** request ID `provision-org:<org_id>`. If the organization is already bound at `Apply`, the FSM returns the existing tenant as the result instead of an error. Parallel first logins across several nodes thus end at the same tenant.
- **Abuse protection:**
    - Maximum `OIDC_AUTO_PROVISION_MAX` (default 100) automatically created tenants, counted in the FSM via `source=auto` and thus binding across the cluster.
    - Rate limit per node (default 10 creations per minute) and a negative block per organization for 60 s after a rejection.
    - On rejection the response remains `403` "organization is not provisioned". The log states the reason.
- `OIDC_AUTO_PROVISION_PLAN` (default `default`) must exist at startup, otherwise creation fails with a clear message.

### Enforce limits (2B, 3A)

- **In the FSM**, on `PutEntity` for monitors and channels:
    - Creation: the number of monitors or channels of the tenant must be below `maxMonitors` or `maxChannels`.
    - Creation and change: interval ≥ `minIntervalSeconds`. A change that leaves the interval unchanged is allowed, even if after a plan change it is below the minimum (3A).
    - Error: new code `CodeLimitExceeded`; the API responds `403` as problem detail with limit, value and plan, e.g. "monitor limit reached: plan 'starter' allows 10 monitors".
- **In the API:** the same check beforehand, so that forms can show field errors. The FSM remains binding.
- **Cloning, import and bulk actions** run through the same commands and thus the same check.
- **Smaller plan (3A):** The stock remains and continues to run. New items are rejected. `GET /tenant` and the admin view show usage and overrun.
- `_system` is exempt from limits.

### API (OpenAPI, added in a backward-compatible way)

- `GET/POST /admin/plans`, `GET/PUT/DELETE /admin/plans/{planId}`
- `GET/POST /admin/tenants`, `GET/PATCH/DELETE /admin/tenants/{tenantId}`, `POST /admin/tenants/{tenantId}/suspend`, `POST /admin/tenants/{tenantId}/resume`
- `GET /tenant` for the own tenant
- Responses contain plan, overrides, effective limits and usage (number of monitors, channels, shortest interval).

## Consequences

- **Positive:**
    - FA-TEN-03 and FA-TEN-04 are fulfilled. Limits apply binding across the cluster, also under parallel requests.
    - Deletion is atomic in `state.db` and restartable in `metrics.db`.
    - Auto-provisioning is off by default and additionally depends on a project permission in Zitadel.
    - The open point from AP-4.1 (`PutEntity` does not check the org ID) is closed.
- **Negative / risks:**
    - Deleted data remains in the Raft log and in backups until it is overwritten. This is documented, not technically prevented.
    - A large tenant produces a long transaction on each voter during deletion. For the target size (ADR 0004) this is manageable. If it is not sufficient, a new ADR for option 5B comes.
    - Limits for status pages and private probes are stored but enforced only with the features.
    - Counting in `Apply` costs one query per creation.
- **Follow-up work:**
    - Migration (`plans`, `deleted_tenants`, `tenants.source`), store methods with isolation tests, `metrics.db` table `purged_tenants` and the deletion job.
    - FSM commands with table tests, feature gate and determinism test.
    - Admin API, `GET /tenant`, admin UI "Tenants & plans", display of limits for tenants.
    - Auto-provisioning in profile `zitadel`, end to end against `deploy/oidc-dev/zitadel` (org `acme`).
    - Test that after `DeleteTenant` no row of the tenant remains in any table of `state.db` and `metrics.db`.
    - Isolation test with two tenants in preparation for AS-06.
    - Operations documentation: suspension, deletion with its limits, auto-provisioning, configuration.
    - Describe the configuration `OIDC_AUTO_PROVISION`, `OIDC_AUTO_PROVISION_PLAN` and `OIDC_AUTO_PROVISION_MAX` in `docs/operations/oidc.md` (the OIDC variables are documented there, not in the configuration table of the requirements specification).

## Approval

| Date       | Status   | By             | Note                                                                 |
|------------|----------|----------------|----------------------------------------------------------------------|
| 2026-11-17 | Proposed | Claude         | direction 1A, 3A, 4A set in the chat; 2B and 5A proposed             |
| 2026-11-17 | Accepted | Project owner  | accepted in the chat ("Yes, accept ADR 29"), entered by Claude       |
