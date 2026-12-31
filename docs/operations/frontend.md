# External frontend and client failover

This document describes how the user interface (SPA) is delivered separately from the voters, and how the browser switches to another voter when one fails. It is based on [ADR 0036](../adr/0036-external-frontend-and-client-failover.md) (FA-UI-02, FA-UI-03), [ADR 0008](../adr/0008-local-authentication.md) (cookies, refresh) and [ADR 0027](../adr/0027-oidc-integration.md) (OIDC). The variables correspond to `internal/frontendcfg/frontendcfg.go` and `internal/config/config.go`.

Related documents: [compose.md](compose.md) (single node), [cluster.md](cluster.md) (voters, update, command levels), [oidc.md](oidc.md) (providers and redirect URIs), [release.md](release.md) (artifacts).

## 1. Overview

There are two ways to deliver the SPA:

- **Embedded:** Each voter delivers the SPA itself (`internal/webui`). The SPA is therefore reachable at the address of every voter.
- **External:** The SPA runs on its own host (container, CDN or static web server). The list of voters is in its own `config.json`. This way the operator determines which voters the SPA may contact at all.

**What client failover does:**

- At startup the SPA checks all configured voters in parallel via `GET /api/v1/health` (timeout 2 s) and selects the fastest healthy node. Healthy means: HTTP 200, not `degraded` and not `stale`.
- On a network error, a timeout, or the responses 502, 503 and 504, the SPA blocks the node for 30 s. Each further block doubles the duration, up to at most 5 min, with ±20 % jitter. Afterwards it switches to the next healthy node.
- Nodes whose response time is at most 20 % above that of the fastest node count as equally fast. In that case the order in the list decides.
- Every 60 s, while the tab is visible, it checks again. It switches only if the current node is unhealthy. It does not switch to a faster node on its own; it switches only after an error (ADR 0036, 2B).
- It retries only requests that are safe (section 7).
- It loads the node list after the selection and every 5 min thereafter from `GET /api/v1/cluster/nodes`. Reloading can only narrow the list (section 7).

**What client failover does not do:**

- **No proxy.** The browser talks to the voters directly. There is no load balancing per request.
- **No guarantee for fresh reads.** A follower may briefly lag behind the leader on reads. The health check reports `stale: true` if the last contact with the leader was more than 10 s ago, if the voter knows no leader, or if more than 1,000 committed entries are not yet applied (`internal/cluster/stale.go`). The SPA avoids such nodes. This mitigates the problem but does not prevent it.
- **No silent retry of unsafe writes** and **no retry of the sign-in** (section 7).
- **No binding of the sign-in to a node.** The access token is valid on all voters. The refresh cookie (section 5) determines whether a switch survives the session.
- **WebSocket connections** remain bound to the node on which the ticket was issued. A ticket is valid only there.

## 2. Prerequisites on the cluster

### 2.1 PUBLIC_URL per voter

Each voter sets `PUBLIC_URL` to the address under which browsers reach it, for example `https://n1.example.com`. The voter writes this address into the node register, and the other voters add it to their failover list.

Rules (`internal/publicorigin/publicorigin.go`; the same rules apply to `FRONTEND_NODES`):

- absolute URL with scheme `https`, or `http` only for `localhost`, `127.0.0.1` and `[::1]`;
- no user name, no path (a single `/` is allowed), no query, no fragment, not even an empty one (`?` or `#`);
- port 1 to 65535, at most 256 characters, only printable ASCII without spaces.

The normalized origin is stored: lowercase, default port removed. Example: `HTTPS://N1.example.com:443/` becomes `https://n1.example.com`.

If the address does not meet the rules, the voter starts anyway. It writes the warning `PUBLIC_URL is not a plain origin; client failover will not list this voter` to the log (`internal/clusterhost/clusterhost.go`). The register does not accept the address. The voter is then missing from the failover list of the other voters, and from the list of an external frontend that reloads its list.

Without a valid own `PUBLIC_URL`, a voter also delivers an empty node list in its `config.json`. Its embedded SPA then stays on the origin of the page and does not switch (ADR 0036, 1B). The CORS approval for the other voters still applies.

### 2.2 Command level 11

A voter stores `PUBLIC_URL` in the register only from command level 11 onward (`internal/cluster/nodes.go`). As long as the cluster is below that level, the address is silently not adopted. No error message is shown.

- The leader raises the command level as soon as all voters report a version with level 11. The sequence of an update is described in [cluster.md](cluster.md).
- Until then, an external frontend works with its own `config.json` anyway. Only the reloading of the list is missing, because the older voters do not have the endpoint `/api/v1/cluster/nodes`. The SPA then keeps the configured list.
- Failover between voters via the register is only complete after the level has been raised.

### 2.3 CORS

A voter answers CORS requests only for origins on its approval list. This list consists of three sources (`internal/server/security.go`, ADR 0036):

- `CORS_ORIGINS` of the voter's own configuration,
- the voter's own `PUBLIC_URL`,
- the `PUBLIC_URL` of all other voters from the register. This approval applies automatically; the voters do not have to maintain it themselves.

For external frontends the following applies:

- **`CORS_ORIGINS` on every voter** must contain the origin of every external frontend, i.e. scheme, host and port, without path. Example: `CORS_ORIGINS=https://uptime.example.com`. `*` and `null` are not allowed.
- Without this entry, `/api/v1/health` and `/api/v1/cluster/nodes` fail in the browser. The health check then reports status 0, and the SPA finds no node.
- The approval applies to bearer requests. Cookies are sent only to `/api/v1/auth/*` and `/api/v1/me/password` (section 5).
- A change to `CORS_ORIGINS` takes effect only after a restart of the voter.

## 3. Delivery variants

| Variant | What runs | Configuration | Suitable for |
| --- | --- | --- | --- |
| Embedded in the voter | the voter's SPA (`internal/webui`) | `PUBLIC_URL` per voter, register | Standard operation, one host per voter |
| `pulsequorum frontend` | subcommand in the image `ghcr.io/joinsider/pulsequorum:<version>` (distroless, nonroot) | environment variables | Frontend separate from the voters, without its own web server |
| nginx image `pulsequorum-web` | `ghcr.io/joinsider/pulsequorum-web:<version>` (official nginx, UID 101, port 8080) | environment variables, generated at startup | Container operation with a standard web server |
| Static archive `pulsequorum-web_<version>.tar.gz` | files only, for a CDN or static host | `config.json` by hand, `_headers` via command | Hosts without containers, for example Cloudflare Pages or Netlify |

The images are multi-architecture (`linux/amd64`, `linux/arm64`). A local variant of the nginx image is built with `make docker-web` as `pulsequorum-web:dev`.

### 3.1 pulsequorum frontend

The image `ghcr.io/joinsider/pulsequorum` starts with `/pulsequorum` as its entrypoint. The subcommand `frontend` delivers the SPA, a `config.json` generated from the environment variables, and the security headers. It does not contact any API and has no Raft state.

```sh
docker run --rm -p 8080:8080 \
  -e FRONTEND_NODES=https://n1.example.com,https://n2.example.com,https://n3.example.com \
  -e AUTH_MODE=local \
  ghcr.io/joinsider/pulsequorum:<version> frontend
```

The health check of the image calls `pulsequorum healthcheck`. It reads `HTTP_ADDR` (default `:8080`) and queries `/healthz` there. If you change `FRONTEND_LISTEN`, set `HTTP_ADDR` to the same value; otherwise Docker reports the container as unhealthy.

### 3.2 nginx image pulsequorum-web

The image is based on the official `nginx` (Alpine, digest-pinned, Alpine updates applied at build time). It runs as UID 101 and contains the SPA, the helper `pulsequorum-webconfig` and `deploy/web/nginx.conf`. At startup the script `10-pulsequorum-webconfig.sh` writes the `config.json` and the header file to `/tmp/pulsequorum`. Invalid environment variables make the startup fail.

- `/api/` responds with 404. nginx never forwards requests to the voters.
- `index.html` and `config.json` are `no-store`; hashed bundles are `immutable`.
- `/healthz` serves the container health check.

The image is intended for a read-only root filesystem. The container writes only to `/tmp`:

```sh
docker run --rm -p 8080:8080 \
  --read-only --tmpfs /tmp --cap-drop ALL --security-opt no-new-privileges:true \
  -e FRONTEND_NODES=https://n1.example.com,https://n2.example.com \
  -e AUTH_MODE=local \
  ghcr.io/joinsider/pulsequorum-web:<version>
```

### 3.3 Static archive

The archive `pulsequorum-web_<version>.tar.gz` (GoReleaser, `.goreleaser.yaml`) contains the SPA under a directory `pulsequorum-web/`, plus `config.example.json`, `LICENSE` and `THIRD_PARTY_NOTICES.md`. The operator must create the `config.json` and the headers themselves:

1. Copy `config.example.json` to `config.json` and adapt the list `nodes` and `auth` (section 4.2).
2. Generate the header file with the same command and the same environment variables that also match the list:

   ```sh
   docker run --rm \
     -e FRONTEND_NODES=https://n1.example.com,https://n2.example.com \
     -e AUTH_MODE=local \
     ghcr.io/joinsider/pulsequorum:<version> frontend headers --format netlify > _headers
   ```

   The file `_headers` applies to Cloudflare Pages and Netlify. With `--format nginx`, an `include` file for nginx is created instead.

The `config.json` and the CSP in `_headers` must contain the same node list. Otherwise the browser either blocks the failover, or the CSP allows more than the SPA uses. When the list is changed, both files are regenerated.

On hosts without header support the headers are missing. GitHub Pages does not allow custom response headers. There, `frame-ancestors` (protection against embedding), `X-Frame-Options` and HSTS are therefore missing. The project does not generate a `<meta>` substitute for the CSP. For production operation, a host with header support is preferable.

## 4. Configuration

### 4.1 Environment variables

These variables apply to `pulsequorum frontend`, `pulsequorum frontend headers` and the nginx image. All values are checked at startup. All errors appear together, introduced by `invalid configuration:`.

| Variable | Default | Validation rule |
| --- | --- | --- |
| `FRONTEND_NODES` | – (required) | Comma-separated origins of the voters, at least one. Each entry must meet the rules in section 2.1. Duplicate entries are dropped; the order is kept. |
| `AUTH_MODE` | `local` | `local` or `oidc`. `zitadel` is not available here. |
| `OIDC_ISSUER` | – | Only with `oidc`, required. Absolute `http(s)` URL with a host. Must match the claim `iss` exactly. |
| `OIDC_CLIENT_ID` | – | Only with `oidc`, required. Client ID of the SPA. Must be in `OIDC_CLIENT_IDS` of every voter (section 6). |
| `OIDC_SCOPES` | `openid profile offline_access` | Only with `oidc`. Comma or space as separator. Must contain `openid`. `offline_access` is required for the refresh. For an ML-DSA access token, add the scope of the API (for example `access` in Pocket ID, see [oidc-pocketid-mldsa.md](oidc-pocketid-mldsa.md)). |
| `OIDC_RESOURCE` | empty | Only with `oidc`, optional. Resource indicator (RFC 8707) sent as `resource` with the sign-in request. Absolute URI without fragment, otherwise startup fails. Same value as `OIDC_AUDIENCE` on the voters; see [oidc.md](oidc.md#3-variables). |
| `FRONTEND_LISTEN` | `:8080` | Listen address of the frontend host. |
| `FRONTEND_TLS_CERT` | empty | Certificate file. Only together with `FRONTEND_TLS_KEY`. |
| `FRONTEND_TLS_KEY` | empty | Key file. Only together with `FRONTEND_TLS_CERT`. |
| `FRONTEND_HSTS` | `auto` | `auto` (only with TLS), `on` or `off`. HSTS sets `max-age=31536000`. |

With `AUTH_MODE=local`, `OIDC_ISSUER`, `OIDC_CLIENT_ID`, `OIDC_SCOPES` and `OIDC_RESOURCE` are forbidden if they are set. The message then reads, for example, `OIDC_ISSUER: must be empty when AUTH_MODE is local`.

The nginx image receives the values via the same variables. The helper `pulsequorum-webconfig` terminates with code 1 on an invalid configuration; the container then does not start.

### 4.2 config.json

The `config.json` is the trust boundary of the SPA (section 7). The frontend host generates it from the environment variables. In the static archive, the operator writes it themselves. Example, based on `web/public/config.example.json`:

```json
{
  "nodes": ["https://n1.example.com", "https://n2.example.com", "https://n3.example.com"],
  "auth": {
    "mode": "oidc",
    "issuer": "https://id.example.com",
    "clientId": "pulsequorum-spa",
    "scopes": ["openid", "profile", "email", "offline_access"]
  }
}
```

- `nodes`: The order matters. The first unblocked node is the fallback if no node passes the health check. When switching after an error, the order also applies.
- `auth.mode`: `local` or `oidc`. With `local`, `issuer`, `clientId` and `scopes` are omitted.
- The SPA silently discards invalid entries in `nodes`. It displays no message. Therefore, check the list after every change with the health check (section 9).
- If `/api/v1/cluster/nodes` reports a voter that is not in `nodes`, the SPA ignores it and writes a warning to the browser console once.
- A frontend host reads the file only at startup. After a change to the environment variables, restart the container.

## 5. Domains and cookies

The refresh token is stored as a cookie (`internal/api/auth.go`):

- `HttpOnly; Secure; SameSite=Strict; Path=/api/v1/auth`
- `Domain` from `AUTH_COOKIE_DOMAIN` (default empty: only for the host that set the cookie).

`SameSite=Strict` means: the browser sends the cookie only for requests within the same **site**. Two origins are the same site if they have the same registrable domain (eTLD+1 according to the Public Suffix List) and the same scheme. Ports do not count.

- `status.example.com` and `mon1.example.com` are same-site.
- `https://uptime.example.com` and `http://uptime.example.com` are cross-site, because the scheme differs.
- `*.pages.dev`, `*.github.io` and `*.netlify.app` are on the Public Suffix List. Each project there is its own site. A frontend there is always cross-site with respect to the voters.

**Matrix of host and auth mode:**

| Situation | `AUTH_MODE=local` | `AUTH_MODE=oidc` |
| --- | --- | --- |
| Embedded SPA, voter under its own address | yes. With a shared `AUTH_COOKIE_DOMAIN`, failover without re-login | yes |
| Frontend `uptime.example.com`, voters `n1.uptime.example.com` etc. (same-site) | yes, with `AUTH_COOKIE_DOMAIN=uptime.example.com` on every voter | yes |
| Frontend `status.example.com`, voter `mon1.example.com` (same-site, other subdomain) | yes, as above | yes |
| Frontend `http://localhost:8080`, voters `http://localhost:8081` to `8083` (development) | yes, ports do not count | yes |
| Frontend under a foreign domain (`*.pages.dev`, `*.netlify.app`, other domain) | no. The cookie is not sent, sign-in fails | yes |
| Frontend `https`, voter `http` (scheme differs) | no, cross-site | yes |

**Consequences for failover in `local` mode:**

- **With a shared cookie domain**, every voter can take over the refresh. A switch does not end the session.
- **Without a shared domain**, the cookie applies only to the voter that set it. After a switch, the refresh fails. The SPA tries again at the next opportunity, as long as the access token is still valid. After that the session ends, and the user must sign in again.
- **Lost response during refresh:** The server rotates the refresh token. If the new cookie response does not arrive because of an outage, the browser uses the old token on the next attempt. The server treats this as reuse and revokes the entire session family (FA-AUTH-03). Consequence: a new sign-in is required. A grace period is noted as open question O3 in ADR 0036 and is not implemented.

**Warning in the log.** Every voter with `AUTH_MODE=local` checks each entry in `CORS_ORIGINS` against its own `PUBLIC_URL` at startup. If an entry is cross-site, it writes the warning `CORS origin is cross-site to PUBLIC_URL; local login will not work there`. The check is omitted if `PUBLIC_URL` is empty. A warning therefore indicates that local sign-in does not work from this origin. In this case, set `AUTH_MODE=oidc` or serve the frontend under a domain of the same site.

**Recommendation.** For operation with local sign-in, use a dedicated subdomain for the frontend and a shared domain for all voters, for example `uptime.example.com` for the SPA and `n1.uptime.example.com` through `n3.uptime.example.com` for the voters. Set `AUTH_COOKIE_DOMAIN=uptime.example.com` on every voter. The cookie then applies to all subdomains, but only under `Path=/api/v1/auth`. The attack surface thereby grows to all hosts under this domain.

## 6. OIDC

An access token is bound to issuer and audience. All voters with the same OIDC configuration accept it. The SPA refreshes directly with the identity provider. The failover between voters therefore does not affect sign-in (ADR 0036, question 5). For external frontends, the following also applies:

- **Redirect URIs** are tied to the **origin of the SPA**, not to the voter. At the IdP, enter for every origin under which the SPA runs the redirect URI `https://<host>/auth/callback` and the post-logout URI `https://<host>/login` (see [oidc.md](oidc.md), section 2). An external frontend on `https://uptime.example.com` needs exactly these entries, even if it contacts the voters under other addresses.
- **Web origins at the IdP.** The token endpoint must allow the origin of the SPA for CORS. Keycloak calls this setting "Web Origins". For other providers, check the setting yourself.
- **Issuer in the CSP.** The `connect-src` policy automatically receives the origin of `OIDC_ISSUER` (`webfront.SPACSP`). Manual maintenance is not required.
- **Client ID on the voters.** The `OIDC_CLIENT_ID` of the frontend must appear in `OIDC_CLIENT_IDS` on every voter; otherwise the voter rejects the token (see [oidc.md](oidc.md)).
- **Scopes.** `offline_access` is required for the refresh. Without this scope, the session expires when the access token expires.
- **Resource indicator.** `OIDC_RESOURCE` is optional. Set it only if the provider issues the access token for a specific API (for example ML-DSA in Pocket ID). The same value must be `OIDC_AUDIENCE` on every voter. Tutorial: [oidc-pocketid-mldsa.md](oidc-pocketid-mldsa.md).

## 7. Security

**Trust boundary.** The operator's `config.json` is the only source for the list of voters that an external frontend contacts (ADR 0036, decision 1B). A voter can only narrow the list, never extend it: the SPA takes from `/api/v1/cluster/nodes` only entries that already appear in its own `config.json` (`trustedNodes` in `web/src/app/core/failover/node-origins.ts`). A new voter must therefore be entered in the frontend's `config.json` before the SPA uses it. The list in a response is thus not trustworthy.

**Content Security Policy.** The SPA sets `connect-src 'self'` and extends it by exactly the origins of the list, each as `https://` and `wss://` (for `http` on loopback as `http://` and `ws://`), and by the issuer. A wildcard `*` does not exist. The browser thus enforces the same boundary that the SPA checks in JavaScript. A manipulated voter entry or a manipulated response from `/api/v1/cluster/nodes` cannot direct requests with a bearer token to hosts outside the own `config.json`.

**Credentials.** Cookies are sent only to `/api/v1/auth/*` and `/api/v1/me/password` (`credentials: include` only there). Bearer requests run without cookies. The voters answer `Access-Control-Allow-Credentials` only on these paths.

**Retry.** The SPA retries only what is safe (`web/src/app/core/failover/retry-policy.ts`):

- GET, HEAD, PUT and DELETE, each at most once on a different node;
- POST and PATCH only with an `Idempotency-Key`, and with the same key;
- `POST /api/v1/stream/ticket` even without a key, because a ticket is single-use and short-lived;
- never `/api/v1/auth/*` and never `/api/v1/me/password`, because a repeated refresh could rotate the token and revoke the session;
- never on 4xx. Even 401 and 403 do not trigger a switch.

For an error without safe retry, the SPA reports the outage to the selection mechanism and passes the error on to the caller. The user should then check the operation before retrying it.

**Headers.** Every response of the frontend host carries `X-Content-Type-Options: nosniff`, `Referrer-Policy: no-referrer`, `X-Frame-Options: DENY` and `Cross-Origin-Opener-Policy: same-origin`, as well as the CSP with `frame-ancestors 'none'`. HSTS is sent only with TLS (default `auto`).

**Chrome Local Network Access.** If a publicly delivered SPA calls addresses in the private network or on loopback, Chrome (from version 142, according to the vendor) asks the user for permission. Without consent, the calls fail and the SPA finds no healthy node. Solution: run the voters under public addresses, or deliver the frontend in the same private network.

**No proxy.** The frontend host responds to `/api/` with 404 and forwards nothing. Traffic to the API always goes directly from the browser to the voter.

## 8. Example compose

[deploy/frontend/compose.yaml](../../deploy/frontend/compose.yaml) shows three voters and a frontend on one host. Start from the root directory of the repository:

```sh
docker compose -f deploy/frontend/compose.yaml up -d
```

The file is a local template. The voters are reachable under `localhost`, and `http` is allowed for loopback addresses. For operation, replace the placeholders:

| Placeholder | Replace with |
| --- | --- |
| `PUBLIC_URL` (per voter) | the public `https` address of the voter, without path |
| `CORS_ORIGINS` (per voter) | the origin of the frontend, for example `https://uptime.example.com` |
| `FRONTEND_NODES` (frontend) | the `PUBLIC_URL` addresses of all voters, in the desired order |
| `OIDC_ISSUER` | the issuer URL of the identity provider, exactly as in the claim `iss` |
| `OIDC_CLIENT_IDS` (voter) and `OIDC_CLIENT_ID` (frontend) | the same client ID of the SPA |
| `OIDC_SCOPES` | scopes with `openid` and `offline_access` |
| `FRONTEND_HSTS` | `auto` with `https`, otherwise `off` |

The frontend sets `read_only: true`, `tmpfs: /tmp`, `cap_drop: ALL` and `no-new-privileges`. The voters run as described in [compose.md](compose.md). The voter blocks contain `CLUSTER_JOIN` only for the follower nodes; the first voter bootstraps the cluster.

## 9. Troubleshooting

| Symptom | Cause | Remedy |
| --- | --- | --- |
| The browser console shows "blocked by CORS policy". The SPA switches constantly or finds no node. | The origin of the frontend is missing from `CORS_ORIGINS` on the voter. The response arrives without `Access-Control-Allow-Origin`, and the browser reports status 0. | Enter the origin with scheme and port in `CORS_ORIGINS` of every voter, and restart the voters. |
| After a failover the session ends, although the user was signed in. | The refresh cookie does not apply to the target voter, because `AUTH_COOKIE_DOMAIN` is missing or the frontend is cross-site. Alternatively, the session family was revoked by a lost refresh response. | Set a shared `AUTH_COOKIE_DOMAIN` (section 5) or use `AUTH_MODE=oidc`. After a revocation, sign in again. |
| The warning `CORS origin is cross-site to PUBLIC_URL` appears in the log. | A `CORS_ORIGINS` entry lies on a different site than `PUBLIC_URL`, with `AUTH_MODE=local`. | Place the frontend on a subdomain of the same domain, or use `AUTH_MODE=oidc`. |
| A voter is never selected. | `/api/v1/health` returns `degraded: true` or `stale: true`, or the voter does not respond. | Check the voter's health response in the browser or with `curl https://n1.example.com/api/v1/health`. `stale` indicates a missing leader or lag; see [cluster.md](cluster.md). |
| The container does not start. The log shows `FRONTEND_NODES: node "…": invalid public node URL: …`. | An entry violates the rules in section 2.1, for example `http` for a public address, a path, or port 0. | Correct the entry. The message names the violated rule. |
| The container does not start. The log shows `invalid configuration:` with several lines. | Several variables are invalid, for example `OIDC_CLIENT_ID` is missing with `AUTH_MODE=oidc`, or TLS is only half set. | Check all named variables (section 4.1). |
| The container shows "unhealthy" in Docker status, but the SPA runs. | `FRONTEND_LISTEN` differs from `HTTP_ADDR`; the health check tests the wrong port. | Set `HTTP_ADDR` to the same value as `FRONTEND_LISTEN`. |
| A voter is missing from the failover list. | Its `PUBLIC_URL` is invalid or missing. The command level is still below 11. | Check the log for `PUBLIC_URL is not a plain origin`. At level 11, the cluster may still be in an update; see [cluster.md](cluster.md). |
| The list in the frontend is outdated after a voter has moved. | The frontend's `config.json` still points to the old address. Reloading can only narrow the list. | Adapt `config.json` or `FRONTEND_NODES`, and restart the host. |
| A Chrome prompt about the local network appears on a public page. | The SPA calls voters under private addresses (section 7). | Run the voters under public addresses, or deliver the frontend in the same network. |
| Requests to `/api/...` on the frontend host return 404. | Intended: the frontend host does not forward API requests. | Let the SPA talk directly to the voters. A proxy in the frontend host is not planned. |
