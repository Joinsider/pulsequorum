# ADR 0036: External Frontend and Client Failover

|                 |                                                                                                                                                                                                                                        |
|-----------------|----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| **Status** | Accepted |
| **Date**        | 2026-11-19                                                                                                                                                                                                                             |
| **Decider**     | Project owner                                                                                                                                                                                                                          |
| **References**  | FA-UI-02, FA-UI-03, FA-API-05, FA-API-07, FA-AUTH-03, FA-AUTH-11, FA-CLU-06, NFA-SEC-04, NFA-SEC-05, PF-34, O-04, E15, Z7, ADR 0001, ADR 0002, ADR 0003, ADR 0007, ADR 0008, ADR 0012 (A8, A9), ADR 0018, ADR 0027, ADR 0028, ADR 0031 |

## Context

AP-5.3 is to deliver two things:

- **FA-UI-02 (external):** The SPA also runs outside the voters, as a static bundle with its own `config.json`.
- **FA-UI-03:** On startup, the SPA checks all nodes, selects the fastest healthy one, switches on errors and
  re-fetches the node list from `/api/v1/cluster/nodes`. Acceptance: E2E test with a stopped voter.

**State in the code (branch `master`, after AP-4.6):**

- `ConfigService` loads `/config.json` from the origin of the page. `apiBaseUrl()` always takes `nodes[0]`. There is no
  health check, no selection and no switching.
- The voter generates `/config.json` dynamically, but only with its own `PUBLIC_URL` (or empty = same origin).
  It does not know the `PUBLIC_URL` of the other voters. The node registry in the Raft state (`NodeInfo`) only has
  `advertise_addr`, the internal mTLS address.
- `/api/v1/cluster/nodes` does not exist. There is `/api/v1/admin/nodes`, only for `platform-admin`, with many internal
  fields. It is not suitable for node selection before login.
- `authInterceptor` attaches the bearer token only to relative `/api/` URLs; afterward `apiBaseUrlInterceptor` puts the base
  in front of it. This order is the safeguard against token leakage to foreign hosts.
- CORS (`internal/server/security.go`): exact allow list from the `PUBLIC_URL` origin and `CORS_ORIGINS`, `Vary: Origin`,
  never `*`, `Allow-Credentials: true` on **all** API paths, preflight cache 600 s.
- CSP of the SPA: `connect-src 'self'` (plus issuer origin with OIDC). **As a result, the browser today blocks every failover
  of the embedded SPA to another voter.**
- Refresh cookie (ADR 0008): `HttpOnly; Secure; SameSite=Strict; Path=/api/v1/auth`, domain from `AUTH_COOKIE_DOMAIN`
  (empty = host cookie). Refresh tokens are rotated. Reuse revokes the family (FA-AUTH-03). The state
  lives in Raft, so it applies on all voters.
- WebSocket tickets (FA-AUTH-11) apply only on the issuing node.
- Idempotency: The FSM remembers request IDs for 24 h cluster-wide (`dedupRetention`). 8 of 39 write operations
  accept an `Idempotency-Key`, including creating a monitor, cloning and bulk actions. ADR 0012 A8: on 503 "result
  unknown", a retry with the same key is safe.
- `/api/v1/health` is public, lies under `/api` (therefore with CORS headers) and reports `degraded`. `/readyz` lies
  outside `/api`, gets no CORS headers and cannot be read cross-origin in the browser.
- Release image: `gcr.io/distroless/static-debian12:nonroot`, one binary with subcommands (`version`, `healthcheck`,
  `admin`).

**Research results (state 2026-11):**

- **Site and origin:** Cookies with `SameSite=Strict` are also sent on cross-origin fetches as long as both sides are
  *same-site*, that is, they share the same registrable domain (eTLD+1 per the Public Suffix List) and the same scheme.
  Ports do not count. `status.example.com` → `mon1.example.com` is same-site. `*.pages.dev`, `*.github.io` and
  `*.netlify.app` are on the PSL: every project is its own site, so it is always cross-site to the voters.
- **Third-party cookies:** In April 2025, Chrome cancelled its plan to phase out third-party cookies, and in October 2025 it discontinued
  most Privacy Sandbox APIs. CHIPS (`Partitioned`) remains. Safari (ITP) blocks third-party cookies
  completely, Firefox partitions them by default. Cross-site cookies are therefore not reliable across browsers.
  Independently of this, `SameSite=Strict` prevents them anyway.
- **Local Network Access (Chrome ≥ 142):** If a page on a public address calls targets in the private network or
  on loopback (fetch, subresources, according to the vendor later also WebSocket and WebRTC), Chrome asks
  the user for permission. A publicly hosted frontend with voters under private IPs triggers this prompt. Without
  permission, the calls fail.
- **CORS:** Common recommendation (OWASP, MDN, Fetch standard): mirror the origin exactly from an allow list, `Vary: Origin`,
  never `*` together with credentials, never allow `null`, credentials only where cookies are needed. Every
  request with `Authorization` triggers a preflight. The preflight cache applies per URL, method and header. Chrome
  caps `Access-Control-Max-Age` at 7200 s, Firefox at 86400 s.
- **OIDC:** The access token is bound to the issuer and the audience, not to a voter. Every voter with
  the same `OIDC_*` configuration checks it identically (ADR 0027). The SPA performs the refresh directly at the IdP. A
  redirect URI is tied to the **origin of the SPA**, not to the API node. Redirect URIs and CORS origins are separate
  settings at most IdPs. Keycloak calls them "Web Origins". According to community reports, Zitadel responds on its
  OIDC endpoints with wildcard CORS. The official documentation does not confirm this, so it is not verified.
- **Retry:** According to RFC 9110 §9.2.2, GET, HEAD, OPTIONS, PUT and DELETE are idempotent; POST and PATCH are not. Common
  clients (gRPC retry policies, AWS SDKs, Stripe) automatically retry only idempotent calls or those with an
  Idempotency-Key. The IETF draft `draft-ietf-httpapi-idempotency-key-header` describes exactly the pattern we already have
  with `Idempotency-Key`.
- **Static hosts and headers:** GitHub Pages does not allow custom response headers. Cloudflare Pages and Netlify
  allow them via a `_headers` file. A CSP via `<meta http-equiv>` does not know `frame-ancestors`, `report-uri` and
  `sandbox`. `X-Frame-Options` also does not work via a meta tag, so protection against clickjacking works only with real headers.

## Options

### Question 1: Where does the node list come from, and whom does the SPA trust?

The node list determines where the SPA sends the bearer token. It is therefore security-relevant.

**Option 1A: only static from `config.json`.**

- Pros: Simple. The only trust source is the configuration of the frontend.
- Cons: New or replaced voters only appear after a change to `config.json`. FA-UI-03 ("re-fetch") is
  not met. In the embedded variant, each voter would have to know the others via an environment variable.

**Option 1B: `config.json` is the allow list; re-fetching only sorts and filters.**

- Each voter enters its `PUBLIC_URL` in the node registry (`RegisterNode`, new field). A new public
  endpoint `GET /api/v1/cluster/nodes` returns only `{id, url, healthy, voter}`.
- The embedded `config.json` adds these voter URLs to the list. Because the serving voter also delivers
  the JavaScript, this does not add a new trust source.
- The external SPA takes from the re-fetched list only origins that already appear in its own `config.json`
  (intersection). New entries are ignored and logged once.
- Pros: A compromised or misconfigured voter cannot direct the external SPA to a foreign host. The CSP (`connect-src`) enforces
  the same boundary in the browser.
- Cons: New voters still need an entry in `config.json` externally. Re-fetching mainly brings health and order there.

**Option 1C: the re-fetched list replaces the configuration.**

- Pros: New voters are immediately usable.
- Cons: Whoever can manipulate `/cluster/nodes` (compromised voter, wrongly set `PUBLIC_URL`, DNS) directs
  tokens to a foreign host. The CSP would have to be wide open for this anyway (`connect-src https:`). Rejected.

### Question 2: Node selection and switching

**Option 2A: first reachable node in the configuration order.**

- Pros: Deterministic, easy to test.
- Cons: Not "fastest", as FA-UI-03 requires. Slow start if the first node hangs.

**Option 2B: parallel health check, fastest healthy node, then sticky.**

- On startup, parallel `GET {node}/api/v1/health` with `credentials: 'omit'`, `cache: 'no-store'` and a 2 s timeout.
  The time is measured with `performance.now()`.
- Healthy means a node with status 200, `degraded=false` and (new, see below) `stale=false`. The node with the shortest
  response time is selected. If the difference is less than 20 %, the order of the configuration decides.
- The selected node stays active until an error occurs (question 3). It is then blocked for 30 s (doubling up to 5
  min, with jitter), and the next-best healthy node takes over.
- In the background, the SPA checks every 60 s while the tab is visible. It does not switch automatically back to a faster
  node, only after an error.
- Pros: Fulfills FA-UI-03. No flapping. Few additional requests.
- Cons: Some state in the SPA (block list, backoff).

**Option 2C: load balancing per request or hedging (simultaneously to two nodes).**

- Pros: Best possible latency.
- Cons: WebSocket tickets apply only on one node, reads on different followers see
  different states (no read-your-writes), duplicate write accesses need idempotency everywhere.
  Disproportionate.

### Question 3: Which requests are automatically retried on another node?

Triggers for a switch are: network errors (status 0, which also includes a CORS rejection), timeout, 502, 503 and
504. Status codes 4xx never trigger a switch, including 401 and 403. For 503 with `Retry-After`, the system waits at most
up to this deadline.

**Option 3A: retry everything once.**

- Cons: A POST without Idempotency-Key can be executed twice (ADR 0012 A8: outcome unknown). Rejected.

**Option 3B: retry only safe requests.**

- Automatically retried on the next node:
    - GET and HEAD,
    - PUT and DELETE (idempotent according to RFC 9110; a DELETE can return 404 the second time, which the SPA
      treats as success),
    - POST and PATCH only with `Idempotency-Key`, and always with the **same** key.
- `POST /auth/refresh` is never automatically retried (see question 4). The other auth endpoints are not retried
  on another node.
- `POST /stream/ticket` is retried, but the WebSocket then goes to the same node as the ticket retrieval.
- At most one switch per request, and at most as many attempts as there are healthy nodes.
- Everything else: The SPA switches the node for **future** requests, but passes the error on to the caller. The
  message reads "Result unknown, please check".
- Pros: No duplicate objects. Follows RFC 9110 and the existing deduplication in the FSM.
- Cons: POST and PATCH operations without a key are not retried. Some operations thus remain visibly
  failed until the user retries.

**Option 3C: never retry automatically, only switch the node.**

- Pros: Simplest.
- Cons: Every failure appears as an error in the interface, even when reading. This hardly fulfills the purpose of FA-UI-03.

### Question 4: Local sign-in across several nodes and with an external frontend

The access token (JWT, 15 min) applies on all voters. Only the refresh cookie is problematic.

**Option 4A: Keep ADR 0008, external frontend in `local` mode only same-site.**

- Recommended setup: frontend and voters under their own subdomain, e.g. `uptime.example.com` (SPA) and
  `n1.uptime.example.com` … `n3.uptime.example.com`, with `AUTH_COOKIE_DOMAIN=uptime.example.com`. Then every voter can
  refresh.
- Without a shared cookie domain, the cookie applies only to the voter that set it. After a failover, the
  next refresh does not work. The SPA must then go to login, at the latest after the access token expires.
- On startup, each voter checks with `golang.org/x/net/publicsuffix` (already present in the module) whether each entry in
  `CORS_ORIGINS` is same-site to `PUBLIC_URL`. If it is cross-site and `AUTH_MODE=local`, there is a warning in the log:
  local sign-in from this origin is not possible.
- Pros: No change to the security model, OWASP-compliant, nothing new in JavaScript memory.
- Cons: Cloudflare Pages, GitHub Pages and Netlify under their own domains do not work in `local` mode. There
  a dedicated domain or OIDC is needed. A domain cookie goes to all hosts under this domain (only for the path
  `/api/v1/auth`), which is why the recommendation is a dedicated subdomain.

**Option 4B: For cross-site, a partitioned cookie (`SameSite=None; Partitioned`, CHIPS).**

- Pros: Works in current browsers even cross-site, partitioned by the site of the frontend.
- Cons: `SameSite=None` opens the refresh endpoint to cross-site requests. Protection then remains only via CORS and
  the `X-Requested-With` header. The behavior differs between browsers and is hard to test.
  Deviates from ADR 0008.

**Option 4C: Refresh token in the SPA's memory for cross-site.**

- Pros: Failover everywhere.
- Cons: New sign-in on every reload. XSS can read the refresh token as long as the tab is open. Deviates from ADR
  0008 Option A.

**Option 4D: Backend-for-frontend, the frontend host forwards `/api` to the voters.**

- Pros: Same origin, no CORS and cookie problems.
- Cons: The proxy becomes a single point of failure. This contradicts E15 and Z7 ("failover in the client"). The proxy
  would have to perform failover itself.

**Addendum (applies to all options): race during rotation.** If a refresh reaches the server but the response with the new cookie
is lost due to an outage, the browser still has the old cookie. Every further refresh, regardless of
which voter, then counts as reuse and revokes the family (FA-AUTH-03). Consequence: new sign-in. This is
rare and safe, but annoying. A remedy would be a short grace period, see open question O3.

### Question 5: OIDC

The token is bound to the issuer. With identical `OIDC_*` configuration on all voters, it is valid everywhere. The
SPA performs the refresh at the IdP, independent of the voter. Failover between API nodes therefore does not affect OIDC. Open is
only under which origins the SPA itself runs.

**Option 5A: Every origin under which the SPA is reachable is entered as redirect URI and post-logout URI at the IdP**
(all voter URLs for the embedded SPA, plus the external frontend).

- Pros: Users can open any voter URL.
- Cons: More maintenance. Every forgotten URI leads to a sign-in error on that node.

**Option 5B: one canonical origin.** With `FRONTEND_URL` set, voters redirect `/` and all SPA routes with a 302 to the
external frontend; `/api` remains.

- Pros: One redirect URI, one origin for cookies, CORS and CSP.
- Cons: If the host of the external frontend fails, the SPA is no longer reachable even via the voters. Therefore
  opt-in.

### Question 6: Delivery of the external frontend and CSP

**Option 6A: only a release asset** `pulsequorum-web-<version>.tar.gz` (content of `web/dist` plus
`config.example.json` and a generated `_headers` template).

- Pros: Runs on any static host, no runtime component of ours.
- Cons: CSP and `frame-ancestors` depend on the host. GitHub Pages lacks them.

**Option 6B: own image based on `nginxinc/nginx-unprivileged`**, with `config.json` and CSP via `envsubst` from
environment variables.

- Pros: Well-known tool.
- Cons: Second image with its own package base (Debian or Alpine), its own CVE maintenance, duplicated header logic (Go and
  nginx configuration), license check for another image.

**Option 6C: subcommand `pulsequorum frontend` in the existing binary and image (distroless).**

- Delivers only the embedded SPA, a `config.json` generated from environment variables, and the same security headers as
  the voter (`internal/webui` and `securityHeaders` are reused). No Raft, no data directory, no
  API.
- Pros: One image for all roles (CLAUDE.md), same CSP logic, no new dependency, distroless and nonroot.
- Cons: The binary is larger than strictly needed for pure delivery. Because it is a subcommand, `NODE_ROLE`
  remains unchanged (FA-NODE-01).

**CSP (for all options):**

- **Embedded:** `connect-src 'self'` plus the origins of all nodes from the `config.json` of the same voter, each as
  `https://…` and `wss://…`, plus the issuer. Today this is missing, and the failover is therefore blocked.
- **External:** the same rule, computed from the `config.json` of the frontend. With 6C the server does this. With 6A a script
  generates a `_headers` file from `config.json`. For hosts without header support there is only a meta CSP,
  without `frame-ancestors`. This is documented as "not recommended".

## Decision

Decision: **1B, 2B, 3B, 4A, 5A (5B as opt-in), 6A + 6B + 6C.** (6B at the request of the project owner, 2026-11-20)

**Rationale:**

- **1B:** The node list directs bearer tokens. Therefore the `config.json` controlled by the operator remains the only
  trust source of the external frontend. The CSP enforces the same boundary in the browser. In the embedded variant,
  the delivering voter is fully trusted anyway, so there the list may come from the registry.
- **2B:** Fulfills FA-UI-03 literally and avoids flapping. The binding to one node fits the WebSocket tickets and
  reading on a follower.
- **3B:** Retries only what is safe under HTTP semantics or thanks to FSM deduplication. Follow-up work: `Idempotency-Key` for all
  remaining creating POSTs in the contract (backward compatible, because optional).
- **4A:** Does not change the security model from ADR 0008. External hosts under a foreign domain use OIDC or a
  dedicated domain. 4B remains open as a later extension.
- **5A:** Default without dependency on the frontend host. 5B only for those who explicitly want a canonical origin.
- **6A + 6B + 6C:** The asset covers CDN hosts, the subcommand covers self-operation in the existing image. In addition,
  there is a dedicated nginx image for operators who want to run the frontend separately from the backend with a standard web server.

### nginx image (6B)

- Name `ghcr.io/<owner>/pulsequorum-web:<version>`, built and signed in the same release as the main image
  (ADR 0040), multi-arch `linux/amd64` and `linux/arm64`.
- Base `nginxinc/nginx-unprivileged` (Alpine variant, nginx BSD-2-Clause), **pinned by digest** and updated by Dependabot.
  Runs as UID 101 on port 8080 and is suitable for `read_only: true` with `tmpfs` for `/tmp`.
- **No duplicated header logic:** A small static Go program `uc-webconfig` (same code as `internal/webui`
  and `securityHeaders`, own `cmd/` entry) runs at container start and generates from environment variables the
  `config.json` and a `headers.conf` with CSP, `frame-ancestors`, HSTS and the other security headers. nginx includes
  the file via `include`. No `envsubst` with freely inserted values.
- Invalid or missing node origins make startup fail (same URL normalization as in the backend).
- nginx serves only static files: `try_files $uri /index.html`, no proxy to the API, `server_tokens off`,
  `index.html` and `config.json` with `Cache-Control: no-store`, hashed bundles with `immutable`.
- CI scans the image before the push (Trivy or Grype, failure from `HIGH` onward with time-limited exceptions as for npm).

### Contract and backend

- **Node registry:** `NodeInfo.public_url` (new proto field) and a column in the registry. `RegisterNode` sets the field
  only from command level **11** (feature gate under ADR 0018; assignment of the P5 levels see roadmap P5). Older voters would
  not store the field, and the fingerprint would differ.
- **Check of `public_url` in the FSM:** absolute URL, `https` (or `http` only for loopback), without path, query, fragment
  and userinfo, at most 256 characters. The normalized origin is stored.
- **`GET /api/v1/cluster/nodes`:** public (`security: []`), rate limit as for `/health`. Response
  `{nodes: [{id, url, voter, healthy}]}`, only voters with `public_url`. No names, versions or addresses.
  `/admin/nodes` remains unchanged.
- **`Health`:** new optional field `stale` (ADR 0012 A9), additive.
- **Embedded `config.json`:** own `PUBLIC_URL` first, then the `public_url` of the other voters from the
  registry. Without `PUBLIC_URL`, the list remains empty (same origin, no failover). `Cache-Control: no-cache` remains
  (ADR 0001).
- **CSP of the SPA:** `connect-src` is calculated per response from the same node list as `config.json` (https and wss per
  origin, plus the issuer). The values are checked against header injection, as `spaCSP` does today.
- **CORS:**
    - `Access-Control-Allow-Credentials: true` only on `/api/v1/auth/*`. Bearer requests run without credentials
      (`withCredentials: false`).
    - `Access-Control-Max-Age` rises to 7200 s.
    - `Origin: null` is never mirrored (test).
    - Allow list, exact mirroring and `Vary` remain.
    - `Idempotency-Key` is already allowed. `Retry-After` and `Location` remain the exposed headers.
- **Startup check:** Warning for cross-site entries in `CORS_ORIGINS` in `local` mode (4A). Note in the log if
  `CORS_ORIGINS` is empty although other voters have a `public_url`. Then, after failover, the embedded SPA
  has no CORS access, unless every voter origin is in `CORS_ORIGINS` of all voters.
- **CORS between voters:** The embedded SPA on `n1` calls `n2` cross-origin. The origins of all voters must
  therefore be in the allow list of all voters. Proposal: each voter automatically adds the `public_url` of the voters from the
  registry to its CORS allow list. The content of the registry is protected by mTLS and Raft, so no new
  trust source arises (see O2).

### SPA

- **`NodeOrigins` (helper function, security code):** normalizes and checks origins (only `https`, `http` only for
  `localhost`/`127.0.0.1`/`[::1]`; no path, no userinfo) and forms the intersection with the list from the
  configuration. Invalid entries are discarded.
- **`NodeSelector`:** health check, selection, block list with backoff, background check every 60 s while the tab is visible,
  re-fetching `/cluster/nodes` after selection and every 5 min. State in signals.
- **`apiBaseUrlInterceptor`** takes the base URL from the `NodeSelector`. The order `authInterceptor` before
  `apiBaseUrlInterceptor` remains; it is the safeguard against token leakage.
- **`failoverInterceptor`** (after the base-URL interceptor): detects errors per question 3, reports them to the `NodeSelector`
  and retries only what `isRetrySafe(req)` allows. The function is security code: auth paths are excluded.
  An `HttpContextToken` limits it to one switch. Retries use a relative URL, so that token and base are set anew.
- **Auth `local`:** A failed refresh is not retried on another node. On a network error,
  the `NodeSelector` switches the node. The **next** refresh occasion (timer or 401) tries there. Without a
  shared cookie domain, the session then ends with a note.
- **WebSocket:** Ticket retrieval and connection run through the same node, held when the attempt starts. On
  abort or close code ≠ 4001/4003, the SPA reports the error to the `NodeSelector`, and the reconnect selects anew. The
  resynchronization (FA-UI-06) remains unchanged.
- **Version check:** `/health.version` of the selected node is compared with the build version of the SPA. On a different
  major or minor version, the SPA shows a note (external frontend and rolling update, ADR 0018).
- **Display:** A small status icon in the header shows the current node and the switch (convenience, i18n).

### Delivery

- **Release asset** `pulsequorum-web-<version>.tar.gz` via GoReleaser. Content: SPA, `config.example.json`, script
  `pulsequorum frontend headers --config config.json > _headers` (Go subcommand, so the CSP logic exists only once).
- **Subcommand `pulsequorum frontend`:** reads `FRONTEND_NODES`, `AUTH_MODE` and the `OIDC_*` values for the SPA,
  `FRONTEND_LISTEN` (default `:8080`) and optionally TLS files. Serves the SPA with `config.json` and security headers
  like the voter, `/healthz` for the container healthcheck. Same image, different `CMD`.
- **Documentation `docs/operations/frontend.md`:** "Domains and cookies" (follow-up work from ADR 0008), matrix host × auth mode,
  redirect URIs at the IdP, note on Chrome Local Network Access, example Compose with three voters and frontend.

## Consequences

- **Positive:**
    - The SPA survives the failure of individual voters without errors when reading and without duplicates when writing.
    - The external frontend is fully usable for OIDC and same-site `local`.
    - The security boundaries (allow list in `config.json`, CSP, CORS, interceptor order) are explicitly defined and testable.
    - No new image, no new dependency.
- **Negative / risks:**
    - New command level for `public_url`. Until the level is released, there is no failover via the registry.
    - `local` on foreign hosts (`*.pages.dev` and similar) does not work. Users must know this; documentation and startup warning are
      mandatory.
    - Domain cookies widen the attack surface to all hosts under the cookie domain (only path `/api/v1/auth`).
      Recommendation: dedicated subdomain.
    - Lost refresh response during failover → revocation of the family → new sign-in (O3).
    - Reading on a follower may be briefly stale. `stale` in the health check mitigates this but does not prevent it.
    - Public frontend with private voter addresses: Chrome asks for access to the local network. Without consent,
      there is no access.
    - The public endpoint `/cluster/nodes` makes the list of voter URLs visible. These are public anyway;
      names and internal addresses remain hidden.
    - Additional preflights with an external frontend (per URL, mitigated by the 7200 s cache).
- **Follow-up work:**
    - Optional `Idempotency-Key` for the remaining creating POSTs (contract, backward compatible).
    - E2E test with three voters and a stopped voter (acceptance FA-UI-03), plus an E2E test of the external frontend on another
      port (same-site `localhost`).
    - Documentation `docs/operations/frontend.md`, STRIDE addition for node list and CORS.
    - Requirements specification: `/api/v1/cluster/nodes` as a public endpoint, `FRONTEND_*` variables, subcommand `frontend`.

### Open questions for the project owner

- **O1 – New voters in the external frontend:** Is the strict intersection (1B) sufficient, or should `config.json` additionally allow a suffix pattern
  (e.g. `nodeOriginSuffix: ".uptime.example.com"`), so that new voters can be used without a configuration change? The pattern would then also have to appear in the CSP (`https://*.uptime.example.com`).
- **O2 – Automatic CORS approval of the voter origins from the registry:** agreed, or should operators maintain
  `CORS_ORIGINS` on each voter themselves?
- **O3 – Grace period for refresh rotation:** Should a just-rotated refresh token still be accepted for 10–30 s and return the same successor token,
  instead of revoking the family (as with Auth0 and Okta)? This
  changes FA-AUTH-03 and would need its own small ADR. Without a grace period, a new sign-in remains necessary in this rare
  case.
- **O4 – Cross-site with `local` (4B, CHIPS):** discard now or note for later?
- **O5 – Canonical origin (5B, `FRONTEND_URL` redirect):** include in AP-5.3 or later?
- **O6 – Delivery:** decided on 2026-11-20: additionally nginx image (6B).

### Addendum 2026-11-28: Deviations in the implementation (AP-5.3)

The decision remains unchanged. During implementation, names and details changed compared to the text above:

- **Config writer:** is called `pulsequorum-webconfig` (`cmd/pulsequorum-webconfig`) instead of `uc-webconfig`, in line with the
  renaming under ADR 0041.
- **Release asset:** is called `pulsequorum-web_<version>.tar.gz` (underscore as with the other GoReleaser archives)
  instead of `pulsequorum-web-<version>.tar.gz`.
- **Header subcommand:** `pulsequorum frontend headers [--format netlify|nginx]` reads the same environment variables
  as `pulsequorum frontend` (`FRONTEND_NODES`, `AUTH_MODE`, `OIDC_*`) instead of `--config config.json`. This way there is only
  one configuration path, and `config.json` and headers are created from the same values.
- **Image scan:** Grype instead of Trivy. The Trivy actions (`aquasecurity/trivy-action`, `setup-trivy`) were compromised in March 2026
  (tags rewritten). Grype comes from Anchore, like the already used `syft`. The gate
  `.github/scripts/image-scan.sh` fails from `High` onward. Exceptions are in `.github/image-scan-exceptions.json`, following the
  same rules as for npm (justification, expiry date, expired and no longer reported exceptions fail). Before the GoReleaser run, a locally built `Dockerfile.web` (`linux/amd64`, never pushed) is scanned. Its
  runtime stage has the same digest-pinned base and the same files as `Dockerfile.web.release`. Go and
  npm dependencies are covered by `govulncheck` and `npm audit` in the release gates. The same scan runs in `ci.yml`, so that
  new findings and base updates are noticed already in the pull request.
- **Base image: official `nginx` instead of `nginxinc/nginx-unprivileged`** (approved by the project owner in chat on
  2026-11-28). `nginx-unprivileged` had been stuck at 1.30.6 since 2026-10-19, while nginx 1.30.7 and 1.30.8 fixed several
  critical vulnerabilities in nginx itself. The official image (Docker Official Image) was already at
  1.30.8 on 2026-11-25. The base is now `nginx:<version>-alpine3.24`, still the stable line, pinned by digest and
  updated by Dependabot. Runtime behavior remains the same: the Dockerfile sets `USER 101` (user `nginx` of the image), and
  `deploy/web/nginx.conf` replaces the main configuration, listens on 8080, does not include `conf.d` and places pid and
  temp paths under `/tmp/pulsequorum`. A read-only root file system with `tmpfs` for `/tmp` works as before.
  Difference: non-root is no longer the default of the base image, but depends solely on `USER 101`. The
  `image-scan` jobs therefore check that the image runs as UID 101 and that `Dockerfile.web.release` ends with `USER 101`.
  The helper scripts of the base image under `/docker-entrypoint.d` and `conf.d/default.conf` are removed during the build.
  They are not needed and, as UID 101, only reported "can not modify" at startup. Only
  `10-pulsequorum-webconfig.sh` remains.
- **Alpine updates in the image:** Both web Dockerfiles run `apk upgrade` on top of the digest-pinned base, so that
  Alpine fixes do not have to wait for the next upstream build. The first scan found fixed critical and high vulnerabilities in
  curl, OpenSSL and libxslt this way. A version check aborts the build if `apk upgrade` swaps the nginx from nginx.org for the
  Alpine package. Because the release Dockerfile thereby has a `RUN` step, the release workflow emulates
  arm64 with QEMU (`docker/setup-qemu-action`, binfmt image pinned by digest, without Actions cache).
- **Signature and provenance:** The web image is signed like the other two images (`docker_signs`), given build
  provenance and checked in the release workflow via `cosign verify` and `gh attestation verify`.

## Approval

| Date       | Status   | By     | Note                                     |
|------------|----------|--------|------------------------------------------|
| 2026-11-19 | Proposed | Claude | Preparation AP-5.3; open questions O1–O6 |
| 2026-11-20 | Accepted | Project owner | in chat; additionally nginx image (6B); O1–O5 as proposed |
