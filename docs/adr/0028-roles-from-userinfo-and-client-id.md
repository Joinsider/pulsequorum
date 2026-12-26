# ADR 0028: Roles from `/userinfo` and `client_id` as a replacement for `azp`

|                 |                                                       |
|-----------------|-------------------------------------------------------|
| **Status**      | Accepted                                              |
| **Date**        | 2026-11-17                                            |
| **Decider**     | Project owner                                         |
| **References**  | ADR 0027, FA-AUTH-05..07, FA-AUTH-09, PF-31, RFC 9068 |

## Context

ADR 0027 assumes that every OIDC provider writes roles or groups into the access token and that the token carries an `azp`. The tests against real providers (Keycloak 26.8.2, PocketID v2.19.3) show that this does not hold for everyone.

What PocketID v2.19.3 actually does (source: source code, tag v2.19.3 and fork `pocket-id/fosite` v1.4.3):

- **Format:** Access tokens are JWTs according to RFC 9068 (`typ: at+jwt`, RS256).
- **Claims:** The token contains `iss`, `sub`, `aud` (client ID and APP_URL), `client_id`, `exp`, `iat`, `jti`, `scope` and `scp`.
- **No `azp`:** Instead, PocketID sets `client_id`, the claim that RFC 9068 provides for this purpose.
- **No groups and no custom claims in the access token:** `groups` appears only in the ID token and under `/userinfo`.
- **Group restriction:** A client can be restricted to groups ("Allowed user groups"). PocketID checks this when issuing the token.

Consequences for ADR 0027:

- With the default `OIDC_REQUIRE_AZP=true`, every PocketID token is rejected. With `false`, no client is checked at all.
- The profile `generic` finds no role claim. Every user therefore gets 403.

Zitadel v4.20.3 likewise sets only `client_id` and no `azp` for machine and SPA tokens (measured in the test under `deploy/oidc-dev/zitadel`). Other common providers behave similarly. Roles only in the ID token or under `/userinfo` are common.

## Options

### Question 1: `client_id` (RFC 9068)

**Option 1A:** `client_id` is treated like `azp`. If `azp` is missing, `client_id` must be in `OIDC_CLIENT_IDS`. If both are present and differ, the token is rejected.

- Pros: Corresponds to the standard for JWT access tokens. The client check remains intact for PocketID and other providers according to RFC 9068.
- Cons: None.

**Option 1B:** no change. PocketID would then run only with `OIDC_REQUIRE_AZP=false`, i.e. without any client check at all.

### Question 2: Roles when the access token contains none

**Option 2A: Roles from `/userinfo` (`OIDC_ROLES_SOURCE=userinfo`, opt-in).**

- **Flow:** The token is verified as before. Afterwards the voter calls the `userinfo_endpoint` from the discovery with this token and reads the role claim, e.g. `groups`.
- **Cache:** The result is cached per token hash until `exp`, in memory and with a size limit. Per token there is therefore at most one call per voter.
- **Check:** The `sub` of the response must match the `sub` of the token.
- **Failure:** If the IdP is unreachable and the token is not in the cache, `503` follows.
- Pros: Works with every provider that supplies groups only under `/userinfo`. Roles remain fine-grained. The display name comes along with it.
- Cons: With every new token, a call to the IdP sits in the request path. The mode thus deviates from "no call per request", although only per token. FA-AUTH-07 applies only in a limited way: tokens already in the cache keep working, new tokens during an outage do not. However, the IdP cannot issue new tokens during that time either. The exception is a token issued shortly before the outage. Somewhat more code.

**Option 2B: fixed role (`OIDC_DEFAULT_ROLE`).**

- **Flow:** If the role claim is missing, every valid token of this client gets the configured role. Who may get in at all is decided by the IdP, with PocketID via "Allowed user groups".
- Pros: No call at runtime, very simple, and FA-AUTH-07 applies fully.
- Cons: All users have the same role. For several roles, several clients would be needed, which the SPA does not support. An error in the group restriction at the IdP opens access with this role.

**Option 2C: assign roles in the cluster.**

- **Flow:** Roles are maintained per `sub` in the Raft state. An admin assigns them in the UI.
- Pros: Independent of the IdP.
- Cons: New user management alongside the IdP. Contradicts option 4A from ADR 0027. Considerably more effort, and the question of how the first admin comes into being arises again.

## Decision

Proposal: **1A and 2A, additionally 2B as a simple alternative.**

- **Role source:** `OIDC_ROLES_SOURCE` with `access_token` (default, behavior as before) or `userinfo`.
- **Fixed role:** `OIDC_DEFAULT_ROLE` is optional and applies only if the chosen source delivers no valid role. `platform-admin` is **not** allowed as a fixed role.
- **Rationale:** With 2A, PocketID works with real roles. With 2B, a single operator can start without group maintenance. 1A is the standard according to RFC 9068 and weakens nothing.

**Details for 2A:**

- `userinfo_endpoint` comes from the discovery, which already checks the issuer. The same rules apply as for JWKS: HTTPS only (except with `OIDC_INSECURE_HTTP`), no redirects, responses at most 64 KiB, timeout 5 s.
- The call happens only after the token has been fully verified. Invalid tokens therefore produce no call to the IdP.
- Concurrent requests with the same token share one call. The cache holds at most 10,000 entries.
- If `sub` differs, the token is rejected.
- `401` and `403` from `/userinfo` lead to `401`. Network errors lead to `503`.
- The number of `userinfo` calls and failures is counted as a metric.

**Applies only to profile `generic`.** With Zitadel the roles remain in the access token; this does not change.

## Consequences

- **Positive:**
    - PocketID and similar providers are usable.
    - The client check remains intact for providers according to RFC 9068.
- **Negative / risks:**
    - With `userinfo`, the first request with every new token depends on the IdP.
    - The fixed role shifts access control entirely to the IdP. The documentation must say this clearly.
- **Follow-up work:**
    - Documentation `docs/operations/oidc.md` with a PocketID section that is verified against a real instance.
    - Claim fixture from PocketID.
    - Show the display name in the SPA from the ID token instead of `sub` (finding from the Keycloak test).

## Approval

| Date       | Status   | By             | Note                                                                 |
|------------|----------|----------------|----------------------------------------------------------------------|
| 2026-11-17 | Proposed | Claude         | finding from the test against PocketID v2.19.3 and Keycloak 26.8.2   |
| 2026-11-17 | Accepted | Project owner  | accepted in the chat ("Yes, accept ADR 28"), entered by Claude       |
