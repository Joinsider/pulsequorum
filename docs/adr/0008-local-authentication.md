# ADR 0008: Local authentication and token handling in the SPA

|                 |                                                                                  |
|-----------------|----------------------------------------------------------------------------------|
| **Status**      | Accepted                                                                         |
| **Date**        | 2026-10-19                                                                       |
| **Decider**     | Project owner                                                                         |
| **References**  | FA-AUTH-01..04, FA-AUTH-09, FA-AUTH-11, NFA-SEC-03/04, PF-32..34, O-04, E13, E15 |

> [ADR 0050](0050-quantum-safe-access-tokens.md) replaces the signing algorithm of the access tokens: HMAC-SHA-256 instead of Ed25519.

## Context

In mode `local`, the cluster itself issues tokens. The SPA contacts any voter and switches on errors
(client failover). Cookies are bound to hosts and survive a change of voter only with a shared
parent domain; tokens in `localStorage` are vulnerable to XSS. WebSockets do not allow an `Authorization` header in the browser.

## Options (refresh strategy)

### Option A: Access token in memory, refresh token as HttpOnly cookie with configurable cookie domain

- Access token (bearer) works against all voters. Refresh cookie
  (`HttpOnly; Secure; SameSite=Strict; Path=/api/v1/auth`) applies to the configured domain (e.g. `example.com` for
  `mon1/mon2/mon3.example.com`) – so every voter can refresh. Without a shared domain: host cookie; after failover a
  refresh is only possible at the original voter, otherwise a new login is required after the access token expires.
- Pros: No token in JavaScript-accessible storage except the short-lived access token; reload without re-login.
- Cons: External hosting on a foreign domain (Cloudflare Pages) would be cross-site → third-party cookies, which
  browsers increasingly block. Solution there: SPA under its own subdomain of the same site (e.g. `status.example.com`).

### Option B: Refresh token in `sessionStorage`

- Pros: Failover possible everywhere.
- Cons: XSS can steal the refresh token (OWASP advises against it).

### Option C: Access token in memory only, no refresh

- Cons: Re-login on every reload – poor usability.

## Decision

**Option A.**

- **Passwords:** Argon2id (`golang.org/x/crypto/argon2`), m=19 MiB, t=2, p=1, 16-byte salt, parameters stored in the hash
  string (PHC format) for later increases.
- **Access token:** JWT, EdDSA (Ed25519), `kid`, lifetime 15 min, claims `sub`, `tid` (tenant), `roles`, `iss` =
  cluster ID, `aud` = `pulsequorum`.
- **Signing key:** in the Raft state, private part encrypted (ADR 0011); rotation every 30 days, the old key remains
  valid for verification for 1 day.
- **Refresh token:** opaque, 256 bits, only the hash is stored (Raft), lifetime 14 days sliding, rotation on every use,
  reuse → revocation of the family (FA-AUTH-03). The refresh endpoint additionally requires the header
  `X-Requested-With: pulsequorum` (CSRF protection in addition to `SameSite=Strict`).
- **Configuration:** `AUTH_COOKIE_DOMAIN` (empty = host cookie).
- **Initial setup:** without users, the leader creates a one-time setup token (log output, valid for 1 h);
  `POST /api/v1/auth/setup` creates the first `platform-admin`.
- **Throttling:** per account (5 failed attempts → progressive delay up to 15 min) and per IP; uniform
  error message.
- **WebSocket:** `POST /api/v1/stream/ticket` returns a one-time ticket (30 s), passed as the query parameter
  `ticket`; the connection is not terminated immediately when the underlying access token expires, but is closed after
  the session (refresh family) expires.
- Zitadel mode (P4) gets its own ADR; the SPA interface `AuthService` is designed so that both modes sit behind it.

## Consequences

- Positive: OWASP-compliant, failover for the recommended setup (shared domain) without re-login.
- Negative: External hosting only makes sense on the same site; requires documentation.
- Follow-up work: Documentation "Domains and cookies" (P5), permission matrix tests (P1).

## Approval

| Date       | Status   | By       | Note                                      |
|------------|----------|----------|-------------------------------------------|
| 2026-10-19 | Proposed | Claude   |                                           |
| 2026-10-19 | Accepted | Project owner | confirmed in chat for all ADRs 0001–0011 |
