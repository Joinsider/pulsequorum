# Sign-in via an OIDC provider

This document describes how the cluster delegates sign-in to an external OpenID Connect provider (IdP): PocketID, Keycloak, Authentik, Entra ID, Zitadel or another provider with JWT access tokens. It is based on ADR 0027 (FA-AUTH-05 to FA-AUTH-07, FA-TEN-02/03, NFA-SEC-04/05) and ADR 0028 (roles from `/userinfo`, `client_id`). The variables correspond to `internal/config/config.go`.

The basic configuration of a single node is described in [compose.md](compose.md). Emergency access in case of an IdP outage is described in [recovery.md](recovery.md).

## 1. Overview

Sign-in is selected via `AUTH_MODE`. In mode `oidc`, `OIDC_PROFILE` selects the claim mapping, and for Zitadel `OIDC_TENANCY` selects the number of tenants:

| `AUTH_MODE` | `OIDC_PROFILE` | `OIDC_TENANCY` | Tenants | Role source |
| --- | --- | --- | --- | --- |
| `local` (default) | – | – | one (`default`) | local users |
| `oidc` | `generic` (default) | – | one (`default`) | configurable claim, e.g. `groups`, `roles`, `realm_access.roles`, from the access token or from `/userinfo` (`OIDC_ROLES_SOURCE`) |
| `oidc` | `zitadel` | `single` (default) | one (`default`), bound to the platform organization | Zitadel project roles |
| `oidc` | `zitadel` | `multi` | one per organization | Zitadel project roles |

- `AUTH_MODE=zitadel` is an alias for `AUTH_MODE=oidc` with `OIDC_PROFILE=zitadel`. Startup logs a note about this.
- A cluster trusts exactly one issuer.
- Multiple tenants exist only with the profile `zitadel` and `OIDC_TENANCY=multi`.

**What stays local:** In mode `oidc` there is no local sign-in any more. Sign-in with a password, password change, token renewal via the local path and user management respond with `409 Conflict` and the message "users are managed by the identity provider".

**Emergency access:** If the IdP is permanently unreachable, only the recovery CLI remains (ADR 0019). For this, `AUTH_MODE` is temporarily set to `local`. `reset-password` requires `AUTH_MODE=local`. The procedure is described in [recovery.md](recovery.md).

## 2. Prerequisites at the IdP

These points apply to every provider:

- **JWT access tokens.** The cluster checks access tokens locally with the signing keys of the IdP. Opaque tokens are rejected with `401` and the message `opaque access tokens are not supported; configure the identity provider to issue JWT access tokens`.
- **Authorization code flow with PKCE** for the SPA as a public client (without client secret). The method `S256` must be used.
- **Redirect URI:** `https://<host>/auth/callback`.
- **Post-logout URI:** `https://<host>/login`.
- **Refresh tokens** via the scope `offline_access`. The SPA renews tokens with it without an iframe.
- **Audience:** The access token contains in the claim `aud` the value from `OIDC_AUDIENCE`. Tokens for other applications are rejected.
- **Client identifier (`azp` or `client_id`):** The cluster checks the client identifier of the token. It reads the claim `azp`, and if that is missing, the claim `client_id` (RFC 9068). Both count equally. The value must be in `OIDC_CLIENT_IDS`. If both claims are present, they must be equal; otherwise the token is rejected. If both are missing, the token is accepted only with `OIDC_REQUIRE_AZP=false`. PocketID and Zitadel set only `client_id` and therefore need no exception.
- **ID tokens** are not accepted as access tokens.
- **Lifetime of the access token:** **15 min** is recommended. A token whose lifetime (`exp` minus `iat`) exceeds `OIDC_MAX_TOKEN_TTL` (default 1 h) is rejected. If a role revocation takes effect at the IdP, it takes effect only when the token expires.
- **CORS:** The token endpoint of the IdP must allow the origin of the SPA (`https://<host>`).
- **Discovery:** The value `issuer` in the document `/.well-known/openid-configuration` must match `OIDC_ISSUER` exactly. The signing keys are loaded via the `jwks_uri` named there.
- **Signing algorithm:** The default is `RS256`. Via `OIDC_ALGORITHMS`, `ES256`, `EdDSA`, `ML-DSA-65` and `ML-DSA-87` are also possible (ADR 0050). The algorithm must match the key in the JWKS. ML-DSA-44 is not accepted. The ID token must stay classical, because the SPA cannot verify ML-DSA signatures. Only the access token may use ML-DSA, see [oidc-pocketid-mldsa.md](oidc-pocketid-mldsa.md) for the setup with Pocket ID.

## 3. Variables

All variables are read at startup. Invalid or contradictory values abort the startup, and the message names all errors at once. Boolean values are only `true` or `false`.

| Variable | Default | Meaning |
| --- | --- | --- |
| `AUTH_MODE` | `local` | `local` or `oidc`. `zitadel` is an alias for `oidc` with `OIDC_PROFILE=zitadel`. |
| `OIDC_PROFILE` | `generic` | `generic` or `zitadel`. With `AUTH_MODE=zitadel`, only `zitadel` is allowed. |
| `OIDC_ISSUER` | – (required) | Issuer URL. Must match the claim `iss` **exactly**, including a trailing `/`. Only `https`; `http` only with `OIDC_INSECURE_HTTP=true`. No query and no fragment. |
| `OIDC_AUDIENCE` | – (required) | Value that must be contained in the claim `aud`. For Zitadel, the project ID. With `OIDC_RESOURCE` set, it must be equal to `OIDC_RESOURCE`. |
| `OIDC_RESOURCE` | empty | Optional resource indicator (RFC 8707). The SPA sends it as `resource` with the sign-in request, so that the provider issues an access token for this API. Absolute URI without fragment, for example `https://monitor.example.com/api`. The voters require `OIDC_AUDIENCE` to be the same value. Also read by `pulsequorum frontend` and the nginx image, see [frontend.md](frontend.md#41-environment-variables). Only with `oidc`; forbidden with `local`. |
| `OIDC_CLIENT_IDS` | – (required) | Comma-separated list of the allowed client identifiers (`azp` or `client_id`). The first entry is the client ID of the SPA. Empty and duplicate entries are errors. |
| `OIDC_REQUIRE_AZP` | `true` | `true`: The token needs the claim `azp` or `client_id`. `false`: Tokens without either claim are accepted. If one of the claims is present, its value must still be in `OIDC_CLIENT_IDS`. |
| `OIDC_ALGORITHMS` | `RS256` | Permitted signing algorithms, comma-separated from `RS256`, `ES256`, `EdDSA`, `ML-DSA-65` and `ML-DSA-87`. |
| `OIDC_MAX_TOKEN_TTL` | `1h` | Maximum lifetime of an access token (`exp` minus `iat`). Greater than `0`, at most `12h`. |
| `OIDC_SCOPES` | depends on the profile, see below | Requested scopes, separated by comma or space. Must contain `openid`. |
| `OIDC_INSECURE_HTTP` | `false` | Allows an `http` issuer. Only for development; startup logs a warning. |
| `OIDC_ROLES_CLAIM` | – (required with `generic`) | Claim with the roles as a dot path, e.g. `realm_access.roles`. The value is an array of strings or a single string. With `OIDC_ROLES_SOURCE=access_token` it is read from the access token, with `userinfo` from the response of `/userinfo`. Not allowed with `zitadel`. |
| `OIDC_ROLE_MAP` | empty | Maps values of the IdP to roles, format `idpValue=role,idpValue2=role2`. Only with `generic`. Duplicate IdP values are an error. |
| `OIDC_ROLES_SOURCE` | `access_token` | `access_token`: roles claim from the access token (previous behavior). `userinfo`: roles claim from `/userinfo`, see section 4. Only with `generic`. |
| `OIDC_DEFAULT_ROLE` | empty | Role for a valid token if the chosen role source yields no valid role. Empty, `tenant-admin`, `tenant-editor` or `tenant-viewer`. `platform-admin` is not allowed. Only with `generic`, see section 4. |
| `OIDC_TENANCY` | `single` | `single` or `multi`. Only with `zitadel`; not allowed with `generic`. |
| `ZITADEL_PLATFORM_ORG_ID` | – (required with `zitadel`) | ID of the Zitadel organization of the platform. Only with `zitadel`. |
| `OIDC_AUTO_PROVISION` | `false` | Automatically creates a tenant on the first sign-in of an organization. Only with `zitadel` and `OIDC_TENANCY=multi`, see below. |
| `OIDC_AUTO_PROVISION_PLAN` | `default` | Plan of the automatically created tenants. Must exist. Only together with `OIDC_AUTO_PROVISION=true`. |
| `OIDC_AUTO_PROVISION_MAX` | `100` | Maximum number of automatically created tenants, counted cluster-wide. At least `1`. Only together with `OIDC_AUTO_PROVISION=true`. |

**Default of `OIDC_SCOPES`:**

- Profile `generic`: `openid profile offline_access`
- Profile `zitadel`: `openid profile offline_access urn:zitadel:iam:user:resourceowner urn:zitadel:iam:org:project:id:<OIDC_AUDIENCE>:aud urn:zitadel:iam:org:projects:roles`

Variables of the other profile are a startup error, for example `OIDC_ROLES_CLAIM` with `zitadel` or `OIDC_TENANCY` with `generic`.

**Example for the profile `generic`:**

```bash
AUTH_MODE=oidc
OIDC_PROFILE=generic
OIDC_ISSUER=https://idp.example.com/realms/uptime
OIDC_AUDIENCE=pulsequorum-api
OIDC_CLIENT_IDS=pulsequorum-spa
OIDC_ROLES_CLAIM=roles
```

## 4. Roles

There are four roles. They apply in the cluster regardless of the profile:

| Role | Meaning |
| --- | --- |
| `platform-admin` | Platform administrator, e.g. for join tokens and removing nodes |
| `tenant-admin` | Administrator in the own tenant |
| `tenant-editor` | Editing in the own tenant |
| `tenant-viewer` | Read-only access in the own tenant |

A token without a valid role is rejected with `403` (`the token grants no role for this application`). The exception is `OIDC_DEFAULT_ROLE` in the profile `generic`, see below.

### Profile `generic`

The claim `OIDC_ROLES_CLAIM` is read, and `OIDC_ROLE_MAP` maps its values to roles. Without `OIDC_ROLE_MAP`, only values that exactly match one of the four role names count. Unknown values are ignored. The tenant is always `default`. Tenant claims in the token are ignored.

Example:

```bash
OIDC_ROLE_MAP=uptime-admins=tenant-admin,ops=tenant-editor,staff=tenant-viewer,platform=platform-admin
```

`platform-admin` is possible in this profile, because there is only one tenant and the IdP administrator assigns the role. Errors in the mapping can shift rights. Therefore keep the mapping small and check it with a test user.

#### Roles from `/userinfo` (`OIDC_ROLES_SOURCE=userinfo`)

Some providers do not write groups or roles into the access token, only into the response of the `userinfo_endpoint` (PocketID, see section 6). With `OIDC_ROLES_SOURCE=userinfo`, the voter reads the roles claim from this response:

- **Procedure:** The access token is first fully checked. Only then does the voter call the `userinfo_endpoint` from the discovery with this token. Invalid tokens therefore cause no call to the IdP.
- **Calls:** At most one call per new access token and voter. The result is cached until the token expires (`exp`). Concurrent requests with the same token share one call.
- **Cache:** The cache is in memory and holds at most 10,000 entries. After a restart of the voter it is empty.
- **Checking the response:** The response must be JSON and must have a `sub` that matches the `sub` of the access token. Otherwise the token is rejected.
- **Protection of the call:** As with the JWKS, only HTTPS applies (except with `OIDC_INSECURE_HTTP`), there are no redirects, responses are at most 64 KiB, and the timeout is 5 s.
- **Error mapping:** If the IdP rejects the token (`401` or `403` from `/userinfo`), the cluster responds with `401`. If the IdP is unreachable, it responds with `503`.
- **Outage of the IdP:** Tokens already in the cache keep working. New tokens fail during the outage (`503`). A token that was issued shortly before the outage is the exception, because it is not yet in the cache.
- **Metrics:** `pulsequorum_auth_userinfo_requests_total` counts the calls to `/userinfo`, `pulsequorum_auth_userinfo_failures_total` counts the failed ones. A rise in failures indicates an IdP outage or a wrong `userinfo_endpoint` address.

The roles are mapped with `OIDC_ROLE_MAP` as before.

#### Fixed role (`OIDC_DEFAULT_ROLE`)

If the chosen role source is empty or yields no valid role, every valid token of this client receives the role from `OIDC_DEFAULT_ROLE`. This also applies when the roles claim is present but none of its values can be mapped. Without this variable, the result remains `403`.

> **Caution: Access control then lies entirely with the IdP.** Every user whom the IdP signs in for this client receives the default role, and the cluster no longer checks any group. The client must be restricted at the IdP to the permitted groups (in PocketID: "Allowed user groups"). An error in this restriction opens the cluster with the default role. Set the default role only if the IdP actually controls access.

The default role is never `platform-admin`. Several roles via one client cannot be represented this way.

### Profile `zitadel`

- Only the project roles that are assigned in the **organization of the user** count. A role from a foreign organization has no effect.
- The roles must have the keys `platform-admin`, `tenant-admin`, `tenant-editor` and `tenant-viewer`. Other keys are ignored.
- `platform-admin` is recognized only if the organization of the user equals `ZITADEL_PLATFORM_ORG_ID`. This applies in both tenancy modes.

## 5. Setting up Zitadel

Steps in the Zitadel console:

1. **Create a project.** Note the project ID. It is `OIDC_AUDIENCE`.
2. **Create roles in the project** with the keys `platform-admin`, `tenant-admin`, `tenant-editor` and `tenant-viewer`. The keys must be written exactly like this.
3. **Enable "Assert Roles on Authentication" in the project.** Without this setting, the token contains no roles.
4. **Create an application of type "User Agent"** (SPA with PKCE). Redirect URI `https://<host>/auth/callback`, post-logout URI `https://<host>/login`. Note the client ID. It is the first entry in `OIDC_CLIENT_IDS`.
5. **Set the token type of the application to JWT** (Token Settings → Token Type). The default is opaque, and opaque tokens are rejected.
6. **Check the token lifetime.** It is set instance-wide in the default settings of the instance. Zitadel delivers 12 h by default. For the cluster, set the **access token lifetime to 15 min**. Longer lifetimes are rejected under the default of `OIDC_MAX_TOKEN_TTL` (1 h).
7. **Determine the platform organization.** Its ID is in `ZITADEL_PLATFORM_ORG_ID`. Platform administrators belong to this organization and receive the role `platform-admin`.
8. **Assign roles to users.** The roles apply only in the organization in which they were assigned.

Example for the environment of a single-tenant cluster:

```bash
AUTH_MODE=oidc
OIDC_PROFILE=zitadel
OIDC_ISSUER=<issuer from the discovery file of the instance>
OIDC_AUDIENCE=<project ID>
OIDC_CLIENT_IDS=<client ID of the SPA>
OIDC_TENANCY=single
ZITADEL_PLATFORM_ORG_ID=<ID of the platform organization>
```

### Multiple tenants (`OIDC_TENANCY=multi`)

- **Project grants to customer organizations.** The owner of the project grants the project to each customer organization and selects the roles that it may assign. According to Zitadel documentation, administrators of a customer organization can assign only these granted roles. This behavior has not been verified independently.
- **Default tenant.** If the tenant `default` is not yet bound to an organization, the leader binds it to `ZITADEL_PLATFORM_ORG_ID` at startup. This allows the first platform administrator to sign in. A change from `single` to `multi` leaves the data in `default` unchanged. The data then belongs to the platform organization.
- **New organizations.** An organization without tenants is rejected with `403` (`organization is not provisioned`) as long as automatic provisioning is off. See the next section.

### Automatic provisioning of tenants (ADR 0029)

With `OIDC_AUTO_PROVISION=true`, the cluster creates a tenant on the first sign-in of an organization that has no tenant. The name comes from the organization, the plan from `OIDC_AUTO_PROVISION_PLAN`. Provisioning is off by default.

- **Requirement at the IdP:** The token must carry at least one project role in this organization. For this, the operator of Zitadel must give the project a project grant with roles in the organization. Pure self-registration therefore does not create a tenant. `platform-admin` from a customer organization is still rejected.
- **Limit:** `OIDC_AUTO_PROVISION_MAX` (default `100`) limits the number of automatically created tenants across the whole cluster. The count runs via the Raft state, not per node.
- **Abuse protection per node:** At most 10 creations per minute. If the cluster rejects an organization, it is not retried for 60 s. The response remains `403` (`organization is not provisioned`). The reason is in the log of the node.
- **Plan check:** At startup, the node logs an error as long as the plan is missing, and it continues to check. If the plan is missing, all creations fail until it exists.
- **Concurrent first sign-ins** across several nodes end at the same tenant.
- **The rate limit counts attempts:** Even concurrent first sign-ins of the same organization each consume one of the 10 attempts per minute, although only one tenant is created.

### Suspending and deleting tenants (ADR 0029)

- **Suspending:** Users of the tenant receive `403` (`tenant is suspended`), also in local mode. Open live connections are closed by the server within one minute at the latest (`4003`). Checks and evaluation pause; the data remains. Alerts that were pending at the time of suspension are still sent after the tenant is unsuspended.
- **Deleting** is possible only for a suspended tenant and requires its name as confirmation. `default` and `_system` cannot be deleted. All replicated data disappears in one step; each node then deletes the measurement data of the tenant itself (cycle 30 s). The organization becomes free: if it signs in again, a new, empty tenant with a new ID is created (if automatic provisioning is enabled).
- **Boundary:** The Raft log, older snapshots and backups still contain the configuration of the deleted tenant until they are overwritten. The node triggers a snapshot after deletion; after that, up to `TrailingLogs` (20000) entries remain in the log. Whoever needs provable deletion must also handle the backups accordingly.

### Findings from the test with Zitadel v4.20.3

Measured with Zitadel v4.20.3 and Login V2 (environment under `deploy/oidc-dev/zitadel`):

- **Client identifier:** The tokens carry `client_id`, not `azp`. This has been valid since ADR 0028, because `client_id` is checked like `azp`.
- **Login V2 is required** in Zitadel v4 and runs as its own container. The sign-in page is not served by Zitadel itself.
- **Reload without a Zitadel session:** With Login V2, `prompt=none` without an existing session shows Zitadel's sign-in form instead of returning `login_required`. After a reload of the SPA, users without a Zitadel session therefore land directly on Zitadel's sign-in page. This has no effect on security.
- **Machine user:** Zitadel uses the user name as client ID, not the user ID. The token type of the application must be JWT.

### End-to-end test of tenant management (AP-4.2, 2026-11-17)

A voter with `OIDC_TENANCY=multi` and `OIDC_AUTO_PROVISION=true` against Zitadel v4.20.3 (`deploy/oidc-dev/zitadel`, bots via client credentials, platform admin in the browser):

| Check | Result |
| --- | --- |
| Organization `initech` without project grant | `403 organization is not provisioned`, no tenant |
| First sign-in of `acme` and `globex` | one tenant each, name from `urn:zitadel:iam:user:resourceowner:name`; further sign-ins land on the same tenant |
| Six concurrent first sign-ins | one tenant; five times "provisioned concurrently" in the log |
| `globex` accesses a monitor of `acme` (read, change, delete, pause, clone, test, heartbeats, uptime) | each `404`; lists and incidents show only own data |
| Live connections of both tenants | `acme` receives its events, `globex` none |
| Plan with `maxMonitors` 2 and `minIntervalSeconds` 60 | third monitor `403` with message; existing 20-s interval remains changeable, shortening it `403`; override `null` lifts the limit; plan in use cannot be deleted |
| Suspending and unsuspending | `403` for all users, stream closed after ~60 s, no heartbeats; afterwards everything runs again |
| Deleting | not suspended `409`, wrong name `422`, `default` `422`, `_system` `404`, `tenant-admin` `403`; afterwards no row with the tenant ID in `state.db`, tombstone present, `metrics.db` empty after ~13 s, snapshot triggered |
| SPA as platform admin | pages "Tenants" and "Plans", deletion only for suspended tenants; after login and reloads no token in `localStorage`, `sessionStorage` or IndexedDB |

Finding: The unit "s" also appeared after "–" and "unlimited"; fixed. Translation files are cached for one hour without a content hash, so after an update the SPA may show old texts for up to an hour (open, not part of AP-4.2).

## 6. PocketID

Checked end-to-end on 2026-11-17 against a publicly reachable PocketID instance: passkey sign-in in the SPA, roles from `/userinfo`, display name, multiple reloads without renewed sign-in, browser storage without tokens and profile data, 401 without a token and for opaque tokens.

PocketID is a lean, self-hostable provider with passkeys. The details are based on the source code of PocketID v2.19.3 (fork `pocket-id/fosite` v1.4.3):

- **Access token:** A JWT according to RFC 9068 (`typ: at+jwt`), by default with RS256. Other algorithms are possible only via the CLI `pocket-id key-rotate --alg`.
- **Claims in the access token:** `iss`, `sub`, `aud` (client ID and `APP_URL`), `client_id`, `exp`, `iat`, `jti`, `scope`. No `azp`.
- **No groups in the access token.** The claim `groups` appears only in the ID token and under `/userinfo`. It is an array of group **names** and appears only when the scope `groups` is requested.
- **Consequence:** With the profile `generic`, `OIDC_ROLES_SOURCE=userinfo` is needed so that the roles come from `groups`.

### Environment

```bash
AUTH_MODE=oidc
OIDC_PROFILE=generic
OIDC_ISSUER=https://id.example.com
OIDC_AUDIENCE=<client ID>
OIDC_CLIENT_IDS=<client ID>
OIDC_ROLES_SOURCE=userinfo
OIDC_ROLES_CLAIM=groups
OIDC_SCOPES="openid profile email groups offline_access"
OIDC_ROLE_MAP=pulsequorum_admins=tenant-admin,pulsequorum_editors=tenant-editor,pulsequorum_viewers=tenant-viewer
```

- `OIDC_ISSUER` is the `APP_URL` of PocketID without a trailing `/`. The value must match the `issuer` of the discovery exactly.
- `OIDC_AUDIENCE` and `OIDC_CLIENT_IDS` are the client ID. The claim `aud` contains it, and `client_id` is the claim that the cluster checks.
- `OIDC_SCOPES`: The scope `groups` is needed for the roles claim. According to the source code, `offline_access` is not strictly necessary for refresh tokens if the client allows the refresh grant. It does no harm and corresponds to the default, so it stays in the list.
- `OIDC_ROLE_MAP` is an example. You choose the group names and roles yourself; the mapping lives only in this variable. Decisive is the field **Name** of the group in PocketID, not the display name, and it must match character for character (`pulsequorum_admins` is not `pulsequorum-admins`). If a user is in several mapped groups, the user gets all of their roles. If no group matches, the cluster responds with 403 and writes "the token grants no role for this application" to the log.

### Setup in PocketID

1. **Create groups**, for example `pulsequorum_admins`, `pulsequorum_editors` and `pulsequorum_viewers`, and assign the users.
2. **Create an OIDC client:**
   - Enable **Public client**. PKCE is required automatically. PocketID additionally accepts `plain`, but the SPA always sends `S256`.
   - **Callback URL:** `https://<host>/auth/callback`
   - **Logout callback URL:** `https://<host>/login`
   - **Access token lifetime:** 15 min recommended. PocketID's default is 60 min. Such tokens have `exp - iat = 3601 s`; the cluster accepts them with `OIDC_MAX_TOKEN_TTL=1h`, because the lifetime check uses the same 30-s tolerance as for `iat` and `nbf`. Shorter tokens, however, shorten the time in which revoked groups still have an effect.
   - **Allowed user groups:** Restrict to the groups that should have access. Only members of these groups receive a token. This is the access control if `OIDC_DEFAULT_ROLE` is set (see section 4).
   - Note the client ID. It goes into `OIDC_AUDIENCE` and `OIDC_CLIENT_IDS`.
3. **Do not set `INTERNAL_APP_URL`**, or set it to an address that both the voters and the browser can reach. PocketID writes this value into the discovery data, into `jwks_uri` and `token_endpoint`. If it points to an address that is only internal, the browser cannot reach the token endpoint, and the voters fail when retrieving the keys.
4. **Check reachability:** The voters must reach `jwks_uri` and `userinfo_endpoint` from the discovery. The `userinfo_endpoint` is needed for `OIDC_ROLES_SOURCE=userinfo`. The browser needs the `token_endpoint`.
5. **Optional: ML-DSA access tokens.** Pocket ID 3.6.0 or newer can sign the access token with ML-DSA-65 for one API only. The step-by-step guide is [oidc-pocketid-mldsa.md](oidc-pocketid-mldsa.md). It is based on the source code and not yet checked against a running instance.

### Further notes on PocketID

- **CORS:** PocketID answers on the token, userinfo and JWKS endpoints with `Access-Control-Allow-Origin: *`. A CORS entry at the IdP is therefore not needed.
- **Sign-in:** Users sign in to PocketID with passkeys. One-time links are available for setup and recovery.

### Findings from the test with PocketID

- **Lifetime 3601 s:** Tokens with the default lifetime were initially rejected ("lifetime 3601s exceeds the maximum 1h0m0s"). Fixed by the tolerance in the lifetime check.
- **Reload:** After a successful silent sign-in (`prompt=none`), the second reload in the same tab showed the sign-in page again. Fixed: each successful sign-in allows the next silent sign-in again; a failed one blocks it further for the tab.
- **Group names:** A typo between `-` and `_` leads to 403. This is expected; see `OIDC_ROLE_MAP` above.
- **Silent sign-in:** PocketID respects `prompt=none`. With an existing PocketID session, neither the sign-in page nor a passkey prompt appears after the reload.

## 7. Examples for other providers

### Keycloak

Checked end-to-end against Keycloak 26.8.2: API with real tokens and sign-in in the SPA.

1. Create a realm. The issuer is `https://kc.example.com/realms/<realm>`.
2. Create the client `pulsequorum-spa`: client type **public**, standard flow enabled, PKCE with code challenge method `S256`. Valid redirect URIs `https://<host>/auth/callback`, valid post-logout redirect URIs `https://<host>/login`, web origins `https://<host>`.
3. Ensure the audience: an audience mapper in the client scope of the SPA client adds the API client `pulsequorum-api` to `aud`. The token's `aud` then additionally contains `account`. This is harmless, because the cluster only requires that `OIDC_AUDIENCE` be contained.
4. Assign the scope `offline_access` to the SPA client.
5. Create the realm roles `platform-admin`, `tenant-admin`, `tenant-editor` and `tenant-viewer`, or map them via your own names. Keycloak puts the realm roles into the token under `realm_access.roles`.
6. Set the access token lifetime in the realm to 15 min.

```bash
AUTH_MODE=oidc
OIDC_PROFILE=generic
OIDC_ISSUER=https://kc.example.com/realms/<realm>
OIDC_AUDIENCE=pulsequorum-api
OIDC_CLIENT_IDS=pulsequorum-spa
OIDC_ROLES_CLAIM=realm_access.roles
```

### Authentik

> **Not checked against a real instance.** The details come from the general documentation of the providers. Names of menus and fields may differ depending on the version.

1. Create an OAuth2/OpenID provider with client type **Public**. Set the redirect URIs as above.
2. Select a **signing key** (RSA), so that access tokens are signed as JWT.
3. Set the validity of the access token to 15 min.
4. Assign to the provider a scope mapping that outputs the groups as the claim `groups`.
5. With Authentik, `aud` is by default the client ID of the provider. In this case `OIDC_AUDIENCE` equals the client ID of the SPA. Check the token's `aud` in advance.
6. The issuer URL of Authentik ends with `/`. Take the value exactly from the discovery file.

```bash
AUTH_MODE=oidc
OIDC_PROFILE=generic
OIDC_ISSUER=https://auth.example.com/application/o/<slug>/
OIDC_AUDIENCE=pulsequorum-spa
OIDC_CLIENT_IDS=pulsequorum-spa
OIDC_ROLES_CLAIM=groups
OIDC_ROLE_MAP=uptime-admins=tenant-admin,ops=tenant-editor,staff=tenant-viewer,platform=platform-admin
```

### Entra ID (Microsoft)

> **Not checked against a real instance.** The details come from the general documentation of the providers. Names of menus and fields may differ depending on the version.

1. Create an app registration for the SPA: platform "Single-page application", redirect URI `https://<host>/auth/callback`, post-logout URI `https://<host>/login`.
2. Create an app registration for the API. Under "Expose an API", set the **Application ID URI** and define a scope, e.g. `access_as_user`.
3. Under "App roles", create the roles `platform-admin`, `tenant-admin`, `tenant-editor` and `tenant-viewer`. They appear in the claim `roles`. Assign the roles to users or groups.
4. In the manifest of the API application, set `requestedAccessTokenVersion` to `2`. The token then has `aud` equal to the application ID of the API and `azp` equal to the client ID of the SPA.
5. Check the access token lifetime. According to Microsoft documentation, Entra usually delivers 60 to 90 min. Such tokens exceed the default of `OIDC_MAX_TOKEN_TTL` (1 h) and are rejected. Either shorten the lifetime via a token lifetime policy or deliberately raise `OIDC_MAX_TOKEN_TTL`.
6. The scope of the API must be in `OIDC_SCOPES`; otherwise the endpoint does not provide an access token for the API.
7. Some Entra configurations deliver neither `azp` nor `client_id`. Then set `OIDC_REQUIRE_AZP=false`, but only if the token really has no client identifier.

```bash
AUTH_MODE=oidc
OIDC_PROFILE=generic
OIDC_ISSUER=https://login.microsoftonline.com/<tenant-id>/v2.0
OIDC_AUDIENCE=<application ID of the API>
OIDC_CLIENT_IDS=<client ID of the SPA>
OIDC_SCOPES=openid,profile,offline_access,api://<application ID of the API>/access_as_user
OIDC_ROLES_CLAIM=roles
```

## 8. Operation and outage

**Key cache.** Each voter stores the discovery data and the signing keys in `<DATA_DIR>/oidc-jwks.json` with the permissions `0600`. The file is written atomically. At startup the voter reads this file first.

**Refresh:**

- The keys are reloaded every 5 min, or earlier if the IdP specifies a shorter `max-age`.
- If a `kid` in a token is unknown, the voter reloads the keys. This happens at most once every 30 s per voter. Parallel requests wait for the same fetch.
- A successfully loaded key set replaces the old one completely. Removed keys are thereby invalidated.

**Outage of the IdP:**

- The checking of access tokens happens locally, without a call to the IdP. Existing sessions therefore continue to work, as long as the role source needs no call.
- With `OIDC_ROLES_SOURCE=userinfo`, every new token needs a call to `/userinfo`. During an outage, new tokens fail with `503`. Tokens already in the cache continue to work (see section 4).
- The last valid keys remain in use, even over a longer period.
- A restart works with the cache file, even if the IdP is unreachable. The cache for `/userinfo`, by contrast, is empty after a restart.
- A failed key load counts toward the metric `pulsequorum_auth_jwks_fetch_failures_total`.
- Checks and alerts continue to run independently of the IdP.
- A voter without a cache file and without a connection to the IdP answers requests with `503` and reports `/readyz` as not ready. The reason is given in the response.
- **Reload of the SPA:** The tokens exist only in memory and are gone after a reload. The SPA then redirects to the IdP with `prompt=none`. For this, the IdP must be reachable. If it returns `login_required`, a normal sign-in follows. For Zitadel with Login V2, see section 5.

**Security of the connection to the IdP:**

- The IdP is contacted only via HTTPS, except with `OIDC_INSECURE_HTTP=true`.
- Responses are limited to 64 KiB. There are timeouts, and redirects are not followed.
- In mode `oidc`, the voter automatically extends the Content-Security-Policy `connect-src` by the origin of the issuer.

## 9. Switching from `local` to `oidc`

This section describes switching a running cluster from `AUTH_MODE=local` to `oidc`. It is based on FA-AUTH-08 and ADR 0032.

### What remains

- **All data remains.** Monitors, channels, maintenance windows, incidents and heartbeats are not changed, neither in the tenant `default` nor in other tenants.
- **Tenant data does not depend on users.** A change of the sign-in mode therefore does not change them. Local accounts are not carried over, which is immaterial for the data.
- **The tenant `default` remains the same.** In the profile `zitadel` it is bound to `ZITADEL_PLATFORM_ORG_ID`.

### Procedure

1. **Backup.** Back up the data directory (`DATA_DIR`) of every voter before the switch. There is no separate guide for this in `docs/betrieb`.
2. **Set up the IdP.** Set up the provider according to sections 2 to 6 (Zitadel: section 5, PocketID: section 6). The variables are in section 3. For `zitadel`, determine the platform organization: its ID goes into `ZITADEL_PLATFORM_ORG_ID`, and `default` is bound to this organization.
3. **Switch the voters.** On every voter, set `AUTH_MODE=oidc` (or `zitadel`), the `OIDC_*` variables and, if needed, `ZITADEL_PLATFORM_ORG_ID`. Then restart the voters one after another, as described under [Update the cluster](cluster.md#updating-the-cluster-rolling-update). During the restart, voters run in mixed modes (see below).
4. **Check.**
   - Sign-in via the IdP works in the browser.
   - Monitors and incidents of the tenant `default` are visible.
   - A sign-in with a password responds with `409 Conflict`.
   - The log of the leader contains the messages from the sections below. An error about `default` does not appear.

### What happens to existing data

| Existing data | Behavior in mode `oidc` |
| --- | --- |
| **Local accounts** (`users`) | Remain in the database and are ignored. Sign-in, token renewal and user management respond with `409`. They remain the emergency access (see fallback). |
| **Refresh sessions** | The leader revokes the sessions of local users every 30 s, the first time at the latest 30 s after its election. Log: `revoked local refresh sessions after the switch to oidc`, with the number of users (`users`). |
| **Local access tokens** | Are rejected in mode `oidc`. After a switch back to `local`, tokens that have not yet expired remain valid for up to 15 min. |
| **API tokens** (`uct_…`) | Remain valid, because they belong to the tenant. The leader logs once per tenant the number of tokens that local users created (`API tokens created by local users stay valid …`). Revoke with `DELETE /api/v1/api-tokens/{id}`. |
| **Audit log** | Old entries show the local UUID and the user name, new ones the `sub`. The two are not linked. A person is found via the name. |
| **Tenant `default`** | In the profile `zitadel`, the leader binds `default` to `ZITADEL_PLATFORM_ORG_ID` at startup and retries every 30 s until it succeeds. With `single`, the platform organization ends up in `default`. With `generic`, every user ends up in `default`. |
| **Further tenants** | Data remains unchanged. The leader warns once at startup that the tenants have no organization. With `zitadel` and `multi`, a `platform-admin` binds them with `PATCH /api/v1/admin/tenants/{tenantId}` and `orgId`. With `single` and `generic` they are not reachable; a binding via `PATCH` is stored, but does not make them reachable. |

### Rolling restart

During the restart, voters run in mixed modes:

- A voter in mode `local` can briefly issue refresh sessions.
- The leader in mode `oidc` revokes them at the latest 30 s after it starts. If the leader is still in mode `local`, the revocation waits until it switches.
- The binding of `default` is also taken over only by a leader in mode `oidc`.

### Fallback to `local` (emergency access)

If the IdP is permanently unreachable, all voters are reset to `AUTH_MODE=local` and restarted.

- All local users are signed out. They sign in again with their password; old refresh cookies no longer apply.
- A password is reset with `reset-password`; see [recovery.md](recovery.md#reset-admin-password). The command requires `AUTH_MODE=local`.
- The binding of `default` to an organization (`zitadel_org_id`) remains set. In mode `local` it does no harm.

### Case: `default` is bound to another organization

If `default` is already bound to an organization other than `ZITADEL_PLATFORM_ORG_ID`, the leader writes this error to the log (level `ERROR`):

`the default tenant is bound to another organization than ZITADEL_PLATFORM_ORG_ID; set ZITADEL_PLATFORM_ORG_ID back to the bound organization (ADR 0032)`

The fields `bound_org` (the bound organization) and `platform_org` (the configured value) show the difference.

- **Remedy:** Set `ZITADEL_PLATFORM_ORG_ID` to the value of `bound_org` and restart the voters.
- A change of the platform organization is not intended. The FSM and the admin API reject rebinding `default`. The option for this (ADR 0032, option 4B) is open. It would need its own ADR.

### End-to-end test of the migration (AP-4.5, 2026-11-18)

A single voter (state `3296256`) ran in succession in mode `local`, `oidc` and again `local` on the same data directory. In mode `local`, an admin, a monitor, a webhook channel, an API token and a second tenant `legacy` were created.

| Scenario | Checked | Result |
| --- | --- | --- |
| Zitadel v4.20.3, `multi` | Log: sessions revoked (`users=1`), `default` bound, warning about `legacy`, note about 1 API token. `platform-admin-bot` sees monitor and channel. API token 200, password sign-in 409, old local access token 401. `legacy` bound to `globex` with `PATCH`, `globex-admin-bot` sees `legacy`. `acme-admin-bot` 403 ("not provisioned"). Back to `local`: old refresh cookie 401, password sign-in 200, monitor present. | passed |
| Zitadel v4.20.3, `single` | as above, warning "not reachable" for `legacy`, `acme-admin-bot` 403 ("not admitted"), return path as above | passed |
| Keycloak 26.8.2, `generic` | Log: sessions revoked, note about API token, warning for `legacy`, no binding. `admin@example.test` sees monitor and channel, API token 200, password sign-in 409, old access token 401, `nobody@example.test` 403 | passed |

Findings:

- The first revocation and the binding came 42 to 51 s after startup, i.e. about 30 s after the leader election. The first tick at startup falls on a time without a leader.
- Directly after the first setup in mode `local`, `POST /api-tokens` once responded with 409 and `POST /admin/tenants` once with 503; three seconds later both succeeded. Not reproduced; cause open (presumably raising the command level after bootstrap).

## 10. Troubleshooting

The reason for a `401` is not in the response but in the log. The voter writes a line `oidc: token rejected` with the field `reason` for every rejected request.

| Symptom | Cause | Remedy |
| --- | --- | --- |
| `401`, message `opaque access tokens are not supported …` | The IdP issues opaque tokens. | Switch the token type to JWT (Zitadel: token type of the application). |
| `401` without detail, `reason` in the log | A check step has failed. | Evaluate the `reason`, see below. |
| `401`, `reason` with missing client identifier (no `azp` and no `client_id`) | The token contains neither of the two claims. | Check the client ID at the IdP, or set `OIDC_REQUIRE_AZP=false` (only if necessary). |
| `401`, `reason` e.g. `azp is not an allowed client` | The token comes from another client. | Check the client ID of the SPA in `OIDC_CLIENT_IDS`. |
| `401`, `reason` with `lifetime … exceeds the maximum` | The token lives longer than `OIDC_MAX_TOKEN_TTL`. | Set the access token lifetime to 15 min, or raise `OIDC_MAX_TOKEN_TTL` (at most `12h`). |
| `401`, `reason` with `ID token presented as access token` | The SPA sends the ID token instead of the access token. | Send the access token in the client. |
| `401`, `reason` with an issuer, audience or signature error | `OIDC_ISSUER`, `OIDC_AUDIENCE` or the algorithms do not match. | Compare the `iss` and `aud` claims of a token with the configuration. Watch for a trailing `/`. |
| `401` with `OIDC_ROLES_SOURCE=userinfo` | `/userinfo` rejects the token. | Check the validity of the token at the IdP; check the lifetime and scopes (e.g. `groups`). |
| `401` with `OIDC_ROLES_SOURCE=userinfo`, the response of `/userinfo` has no matching `sub` or is not JSON | The response belongs to another user or is unusable. | Check the IdP configuration and the `userinfo_endpoint`. |
| `403`, `the token grants no role for this application` | No valid role in the token or in `/userinfo`, and no `OIDC_DEFAULT_ROLE`. | With `generic`: check `OIDC_ROLES_SOURCE`, `OIDC_ROLES_CLAIM` and `OIDC_ROLE_MAP`; with `userinfo`, the groups of the user. With `zitadel`: "Assert Roles on Authentication", the role keys and the organization of the user. |
| `403`, `organization is not admitted` | `single`: The organization of the user is not `ZITADEL_PLATFORM_ORG_ID`. | Move the user into the platform organization, or switch to `multi`. |
| `403`, `organization is not provisioned` | `multi`: No tenant is assigned to the organization. | Create and bind a tenant (automation and admin API with AP-4.2). |
| `403`, `the token names no organization …` | The scope `urn:zitadel:iam:user:resourceowner` is missing. | Add the scope to `OIDC_SCOPES`. |
| `403`, `tenant does not exist`, `tenant is suspended` | The tenant is missing or suspended. | Check the tenants in the administration. |
| `503` | No signing keys present, or a service is temporarily unreachable. With `userinfo` also: `/userinfo` is unreachable. | Query `/readyz`, check the log, check the metrics `pulsequorum_auth_jwks_fetch_failures_total` and `pulsequorum_auth_userinfo_failures_total`, and check the connection from the voter to the IdP. |
| Start fails with `invalid configuration` | An OIDC variable is invalid or does not match the profile. | Read the error list in the log and compare it with the table in section 3. |
| Browser reports a CORS error at the token endpoint | The IdP does not allow the origin of the SPA. | Add the web origins or CORS settings at the IdP. |
| `409 Conflict`, "users are managed by the identity provider" | In mode `oidc`, local sign-in is disabled. | Expected. Sign in via the IdP. |

## 11. Tests against real providers

For the manual end-to-end check against local instances, there are environments under `deploy/oidc-dev/`: Keycloak 26.8.2 and Zitadel v4.20.3. PocketID was checked against an existing instance (section 6), because passkeys need a real domain with HTTPS. Instructions, test users, clients and starting the containers are described in [deploy/oidc-dev/README.md](../../deploy/oidc-dev/README.md).

## Related documents

- [compose.md](compose.md): basic configuration and environment variables
- [frontend.md](frontend.md): external frontend (`pulsequorum frontend`, nginx image)
- [oidc-pocketid-mldsa.md](oidc-pocketid-mldsa.md): tutorial, ML-DSA-65 access tokens in Pocket ID
- [recovery.md](recovery.md): emergency access and recovery CLI
- [cluster.md](cluster.md): adding and removing voters
- ADR 0027: decision and rationale
- ADR 0028: roles from `/userinfo` and `client_id` as a replacement for `azp`
- ADR 0050: quantum-safe access tokens (ML-DSA with OIDC, HS256 in local mode)
