# ADR 0032: Migration from `local` to `oidc`

|                 |                                                                           |
|-----------------|---------------------------------------------------------------------------|
| **Status**      | Accepted                                                                  |
| **Date**        | 2026-11-18                                                                |
| **Decider**     | Project owner                                                             |
| **References**  | FA-AUTH-08, FA-AUTH-10, FA-DAT-01, ADR 0019, ADR 0027, ADR 0029, ADR 0031 |

## Context

FA-AUTH-08 requires: When switching from `AUTH_MODE=local` to `oidc`, the data of the tenant `default` is preserved. In profile `zitadel`, `default` is assigned to the platform organization. ADR 0027 postponed the takeover of local accounts to AP-4.5.

**Status (review of 2026-11-18):**

- **Data:** Monitors, channels, maintenance windows, incidents and heartbeats depend only on the tenant, not on a user. There is no column `created_by` on tenant data. A change of auth mode does not change them. The mode itself is nowhere in the state, only in the configuration.
- **Binding of `default`:** In profile `zitadel`, the leader binds `default` at startup to `ZITADEL_PLATFORM_ORG_ID` (`bindPlatformOrg` in `cmd/pulsequorum/oidc.go`). With `OIDC_TENANCY=single` the platform organization ends up in `default` anyway. In profile `generic`, every user ends up in `default`. The core of FA-AUTH-08 is thus built, but not tested: there is no test for a switch on an existing database and none for `tryBindPlatformOrg`.
- **Local accounts (`users`):** remain in mode `oidc` and are ignored. Sign-in, refresh and user management respond 409. The accounts serve as emergency access via the recovery CLI (ADR 0019, `docs/operations/recovery.md`).
- **Refresh sessions (`refresh_sessions`):** are not revoked on the switch. They run with a sliding expiry of up to 14 days. If the system is later switched back to `local` for an emergency, refresh cookies from before the migration apply again. A person whose access was removed in the IdP would thus get back in via an old cookie.
- **Identity:** Locally the actor is the UUID from `users.id`; in mode `oidc` it is the `sub`. The audit log (`audit_log.actor_*`) and API tokens (`api_tokens.created_by_*`) store kind, ID and name. The same person has a different ID after the switch.
- **API tokens (`uct_…`):** belong to the tenant (ADR 0031) and apply in every auth mode. Whether the user who created them still exists is not checked.
- **Further tenants from local mode** (created via `/admin/tenants`): With `zitadel`/`single` and with `generic` they are no longer reachable. With `zitadel`/`multi`, a `platform-admin` can bind them to an organization via `PATCH /admin/tenants/{id}` with `orgId`.
- **Wrongly bound `default`:** If `default` is already bound to another organization, the leader logs a warning and gives up. The FSM and the admin API reject rebinding `default` ("set by the server configuration"). The only way back is the old `ZITADEL_PLATFORM_ORG_ID`.

It must be decided how to handle accounts, sessions, tokens, audit identities and binding errors, and what AP-4.5 delivers.

## Options

### Question 1: Local accounts and sessions

**1A: Status quo.** Accounts and sessions remain unchanged.

- Pros: No code.
- Cons: After a switch back to `local`, old refresh cookies remain valid for up to 14 days. The switch back is the documented emergency access, so this is not an exotic case.

**1B: Keep accounts, revoke sessions (recommendation).** If the leader runs in mode `oidc`, it revokes all still-active refresh sessions. It checks this at startup and every 30 s afterwards, so that sessions created during a mixed rolling restart on voters in mode `local` are also caught. For this it uses the existing FSM command `RevokeSessions` with `user_id` (`NewRevokeUserSessions`), once per affected user, as system actor.

- Pros: No new FSM command, no new command level. After a switch back, every local user needs a password; an old cookie is not enough. Emergency access via `reset-password` remains.
- Cons: A switch back signs out all local users (intended). During the rolling restart there is a short window with mixed modes.

**1C: Delete accounts.**

- Pros: No legacy.
- Cons: Emergency access via the recovery CLI is gone. A way back would only be possible via a backup. Irreversible.

### Question 2: Identity in the audit log

**2A: No linking (recommendation).** Old entries keep UUID and user name; new ones carry the `sub`. The operations documentation names this.

- Pros: The audit log remains unchanged and append-only.
- Cons: One person has two actor IDs. Searches across the time of the switch go via the name.

**2B: Mapping table local ID → `sub`,** maintained by a `platform-admin`.

- Pros: Continuous identity.
- Cons: New FSM command, new level, a maintenance task for operators. A wrong mapping falsifies traceability. The benefit is small.

### Question 3: API tokens of local users

**3A: Keep valid (recommendation).** Tokens belong to the tenant (ADR 0031), not to the person. At startup in mode `oidc` the leader logs once the number of active tokens created by a local user. A `tenant-admin` can revoke them via `/api-tokens`.

- Pros: Automations keep running during the migration. It fits the model from ADR 0031.
- Cons: A token of a person who does not exist in the IdP remains valid until expiry (at most 366 days).

**3B: Revoke on switch.**

- Pros: After the switch there are only access rights from the IdP.
- Cons: All automations break at once. The revocation is irreversible. Whoever wants that can do it selectively themselves with 3A.

### Question 4: `default` is bound to a different organization

**4A: Status quo, reported more clearly (recommendation for AP-4.5).** The leader logs the error as `error` instead of `warn` and names the remedy (old `ZITADEL_PLATFORM_ORG_ID`). `/health/ready` remains untouched. The operations documentation describes the case. Rebinding `default` to a new platform organization remains outside FA-AUTH-08.

- Pros: No change to a security boundary.
- Cons: An operator who wants to change the platform organization cannot do so.

**4B: Opt-in to rebinding.** With `ZITADEL_REBIND_DEFAULT=true`, the leader rebinds `default` once to the configured organization, as system actor and with an audit entry. This requires a new FSM rule and thus level 10.

- Pros: A change of platform organization becomes possible.
- Cons: Larger attack surface. Whoever can change the configuration of a voter can grant the platform rights to another organization (although today they can also do that via `ZITADEL_PLATFORM_ORG_ID` with an unbound `default`). If voters have different values, the binding can change with the leader. That belongs in its own ADR once the need is concrete.

### Question 5: Further tenants from local mode

**5A: Document and warn (recommendation).** At startup in mode `oidc`, the leader logs once the tenants without organization, except `default` and `_system`. With `zitadel`/`multi`, the message names `PATCH /admin/tenants/{id}` with `orgId`; with `single` and `generic` it says that these tenants are not reachable. The data remains unchanged.

- Pros: No new path; uses the admin API from ADR 0029.
- Cons: Local users of these tenants are not taken over. Their accounts in Zitadel are created by the operator themselves.

**5B: Assistant in the SPA** that lists local users per tenant and creates organizations in Zitadel.

- Pros: More convenient.
- Cons: It would need write rights in Zitadel's management API. That is a new integration with its own security model and clearly exceeds AP-4.5.

## Decision

Proposed: **1B, 2A, 3A, 4A, 5A.**

Rationale: FA-AUTH-08 is essentially built and mainly needs tests and a guide. The only change with a security effect is 1B. It closes the path through which old refresh cookies apply again after a switch back, and it needs neither a new command nor a new level. The other points remain with the existing model (tokens belong to the tenant, the audit log is append-only, the binding of `default` comes from the configuration) and are made visible rather than changed.

**Scope of AP-4.5:**

1. **Session revocation (1B):** loop on the leader in mode `oidc`, at startup and every 30 s. A store query delivers the pairs (tenant, user) with an active session. For each pair, `NewRevokeUserSessions` goes through the FSM with a stable request ID. The main agent writes this (sessions are auth code).
2. **Notes at startup (3A, 4A, 5A):** The leader logs once the number of active tokens of local users and the unbound tenants. For a wrongly bound `default`, an error message with the remedy.
3. **Tests:**
    - Unit tests for `tryBindPlatformOrg` (unbound, same, bound to another organization, organization already assigned, command level too low, no leader). For this the function moves from `cmd/` into a testable package.
    - Integration test: store with data in `default`, local users, sessions and a token. A node starts in mode `oidc` with the fake IdP (`internal/auth/oidctest`). Checked: data visible unchanged, `default` bound, sessions revoked, token valid, local access token and refresh cookie rejected. Then back to `local`: old cookie rejected, sign-in with password possible.
    - End to end against `deploy/oidc-dev/zitadel` (`single` and `multi`) and `deploy/oidc-dev/keycloak` (`generic`), log in `docs/operations/oidc.md`.
4. **Documentation:** new section "Switching from `local` to `oidc`" in `docs/operations/oidc.md` with the procedure (backup, switch all voters, rolling restart, verify), the consequences for accounts, sessions, tokens and the audit log, the way back, and the case "`default` bound to a foreign organization". Reference from `recovery.md`.

## Consequences

- **Positive:**
    - FA-AUTH-08 is proven by tests, including the way back.
    - A switch back to `local` no longer opens old sessions.
    - No new FSM command; `CommandVersion` stays 9.
- **Negative / risks:**
    - After a switch back, all local users are signed out.
    - During a rolling restart a voter in mode `local` can still briefly issue sessions. They are revoked at the latest 30 s after a leader in mode `oidc` is running. If the leader is still in mode `local`, the revocation waits until the leader switches.
    - API tokens of former local users remain valid until a `tenant-admin` revokes them or they expire.
    - The audit identity of a person breaks at the switch.
    - The platform organization still cannot be changed (4B remains open).
- **Follow-up work:**
    - Interface for unbound tenants and tokens of local users in AP-4.6.
    - Own ADR for 4B if changing the platform organization is needed.

## Approval

| Date       | Status   | By             | Note                                                                                  |
|------------|----------|----------------|---------------------------------------------------------------------------------------|
| 2026-11-18 | Proposed | Claude         |                                                                                       |
| 2026-11-18 | Accepted | Project owner  | accepted in the chat ("Yes, so accept": 1B, 2A, 3A, 4A, 5A), entered by Claude        |
