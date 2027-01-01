# Single-node operation with Docker Compose

This document describes how to set up a single voter with local users using [deploy/compose.single.yaml](../../deploy/compose.single.yaml) (requirements specification NFA-USE-01: set up in under 5 minutes). The configuration corresponds to `internal/config/config.go`; default values and the meaning of the variables are listed in the table below.

## Prerequisites

- Docker Compose v2 or `podman-compose` (see the Podman section)
- A host with access to port 8080 (TCP)
- For ICMP monitors: `net.ipv4.ping_group_range` allowed in the container (set in the Compose file, see [icmp.md](icmp.md))
- Outbound network access to the monitored targets

## Quick start

1. Get the repository and start the image (built from the source code; a prebuilt image is available at `ghcr.io/joinsider/pulsequorum:<version>`, for example `:0.0`; the tag `latest` only exists from version 1.0.0 onward):

   ```bash
   docker compose -f deploy/compose.single.yaml up -d --build
   ```

2. Get the one-time setup token from the log:

   ```bash
   docker compose -f deploy/compose.single.yaml logs uptime | grep setup_token
   ```

   In text format, the line reads `no user exists yet: create the first admin within 1 hour via POST /api/v1/auth/setup (or the web UI) with this one-time token` with the field `setup_token=…`. With `LOG_FORMAT=json` (default), the line contains `"setup_token":"…"`.

3. Open `http://localhost:8080/setup` in the browser and enter the token, user name, and password. The first user is a platform administrator. After that, the token is used up and setup is no longer possible.

4. Create the first monitor (monitor editor, for example type HTTP) and check the check with the test function or the live status.

5. Create a notification channel. The type `shoutrrr` takes a Shoutrrr URL, for example for ntfy `ntfy://ntfy.sh/<topic>` (own server: `ntfy://<host>/<topic>`). Alternatively, a webhook is possible. Assign the channel to the monitor; the channel test function lets you verify delivery.

## Configuration

All variables are read at startup. Invalid values abort startup with an error message that names all errors at once.

| Variable                               | Default                               | Meaning                                                                                                                                                                                                                                                               |
| -------------------------------------- | ------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `NODE_NAME`                            | Container hostname                    | Name of the node. Set in the Compose file (`vps1`).                                                                                                                                                                                                                   |
| `NODE_ROLE`                            | `voter`                               | `voter` (Raft participant) or `probe` (checks only; not yet implemented).                                                                                                                                                                                             |
| `AUTH_MODE`                            | `local`                               | Sign-in with local users, or `oidc` for an external OIDC provider (Keycloak, Authentik, Entra ID, Zitadel, among others). Details: [oidc.md](oidc.md).                                                                                                              |
| `OIDC_*`, `ZITADEL_PLATFORM_ORG_ID`    | empty                                 | Only with `AUTH_MODE=oidc` (or the alias `zitadel`): issuer, audience, client IDs, role claim, tenant mode, among others. Complete list with default values: [oidc.md](oidc.md#3-variables).                                                                          |
| `DATA_DIR`                             | `/data`                               | Data directory (volume). The image already sets this value.                                                                                                                                                                                                           |
| `HTTP_ADDR`                            | `:8080`                               | Listen address for the API and the UI.                                                                                                                                                                                                                                |
| `CLUSTER_ADDR`                         | `:9443`                               | Listen address for cluster communication (only needed with additional voters).                                                                                                                                                                                        |
| `CLUSTER_ADVERTISE`                    | `<NODE_NAME>:<port from CLUSTER_ADDR>` | Other nodes reach this node at this address.                                                                                                                                                                                                                          |
| `RAFT_TIMEOUT`                         | `1s`                                  | Heartbeat and election timeout of Raft; minimum `100ms`.                                                                                                                                                                                                              |
| `PUBLIC_URL`                           | empty                                 | Public URL, for example `https://mon1.example.com` (scheme and host only, no path). Also allowed as a CORS origin.                                                                                                                                                    |
| `CORS_ORIGINS`                         | empty                                 | Additional origins of external frontends, separated by commas; each only `scheme://host[:port]`.                                                                                                                                                                      |
| `MASTER_KEY`                           | empty                                 | Master key (Base64) for encrypting secrets. Not together with `MASTER_KEY_FILE`.                                                                                                                                                                                      |
| `MASTER_KEY_FILE`                      | empty                                 | Path to a file with the master key (Base64 or 32 raw bytes). Recommended, see Data storage.                                                                                                                                                                           |
| `MASTER_KEY_PREVIOUS`, `MASTER_KEY_PREVIOUS_FILE` | empty | Only during a rotation of the master key: the key that is being replaced. See [key-rotation.md](key-rotation.md). |
| `ICMP_MODE`                            | `auto`                                | `auto`, `privileged`, `unprivileged`, or `off`. Details: [icmp.md](icmp.md).                                                                                                                                                                                          |
| `SSRF_PROTECTION`                      | `auto`                                | `auto`, `on`, or `off`. `auto` is **off** in local mode and on in Zitadel mode. `on` blocks check targets and notification targets in private networks. Details: [ssrf.md](ssrf.md).                                                                                  |
| `DNS_PUBLIC_RESOLVER`                  | `https://cloudflare-dns.com/dns-query,https://dns.google/dns-query,1.1.1.1,8.8.8.8` | Public resolvers for DNS monitors with record types other than A and AAAA while the SSRF protection is on, tried in order. Set `off` to disable built-in public resolvers. Details: [ssrf.md](ssrf.md#4-dns-checks-with-active-protection). |
| `RAW_COMPACTION`                       | `true`                                | Compacts heartbeats older than 48 h.                                                                                                                                                                                                                                  |
| `RETENTION_RAW_DAYS`                   | `30`                                  | Retention of raw data in days; minimum `3`.                                                                                                                                                                                                                           |
| `RETENTION_HOURLY_DAYS`                | `365`                                 | Retention of hourly aggregates in days; minimum `1`.                                                                                                                                                                                                                  |
| `RETENTION_DAILY_DAYS`                 | `0`                                   | Retention of daily aggregates in days; `0` = unlimited.                                                                                                                                                                                                               |
| `RETENTION_INCIDENTS_DAYS`             | `0`                                   | Retention of resolved incidents in days; `0` = unlimited time retention. At command level 17 the FSM also keeps at most 1,000 resolved incidents per monitor (open incidents are never removed).                                                                       |
| `AUDIT_RETENTION`                      | `8760h`                               | Retention of the audit log (write actions, FA-DAT-01) as a duration, at least `24h`. The leader removes older entries hourly and expired API tokens 30 days after their expiry. The audit log lives in the state and grows with the retention: roughly 1.5 GB per year for 1,000 tenants with 20 changes per day each. The user name stays in the log until the retention expires, even after the user is deleted. Details: [api-tokens.md](api-tokens.md). |
| `AUTH_COOKIE_DOMAIN`                   | empty                                 | `Domain` of the refresh cookie. Empty = only for the host called. Only needed for subdomain setups.                                                                                                                                                                   |
| `ALERT_MAX_ATTEMPTS`                   | `10`                                  | Delivery attempts per alert and channel, from 1 to 100.                                                                                                                                                                                                               |
| `ALERT_BUNDLE_WINDOW`                  | `30s`                                 | Bundling window per Shoutrrr channel: alerts that fall due within this window are sent as one message. `0` turns bundling off. Webhooks are never bundled.                                                                                                           |
| `SELF_CHECK_TARGETS`                   | empty                                 | Reference targets for the node's self-check, comma-separated: `host:port` (TCP) or `https://…` (HTTP HEAD; any response counts). If all of them fail, the node is considered impaired, provided the other nodes are healthy. Recommendation: 2 to 3 independent targets. Empty = off. |
| `SELF_HEALTH_FAIL_RATIO`               | `0.5`                                 | Share of failed checks from which a node is considered impaired (value above 0 up to 1).                                                                                                                                                                              |
| `DEGRADED_AFTER`                       | `15s`                                 | Duration without a known leader after which a voter without quorum raises an unconfirmed alert. `0` turns this off.                                                                                                                                                  |
| `LOG_LEVEL`                            | `info`                                | `debug`, `info`, `warn`, or `error`.                                                                                                                                                                                                                                  |
| `LOG_FORMAT`                           | `json`                                | `json` or `text`.                                                                                                                                                                                                                                                     |
| `SHUTDOWN_TIMEOUT`                     | `10s`                                 | Wait time during shutdown for ongoing background work.                                                                                                                                                                                                                |
| `METRICS_ADDR`                         | empty                                 | Listen address `host:port` for Prometheus at `/metrics`, own port, only this route. Empty = off.                                                                                                                                                                      |
| `METRICS_TOKEN` / `METRICS_TOKEN_FILE` | empty                                 | Bearer token for `/metrics`. Do not set both together. Without a token, secure it only via the network.                                                                                                                                                               |

The time zone does not matter: internally, UTC is used, and `TZ` does not need to be set. Maintenance windows with their own time zone are evaluated independently of this.

The Compose file contains all important optional variables, commented out. To activate them, remove the comment characters and run `docker compose … up -d` again.

## Data storage

All data lives in the volume `uptime-data`, which is mounted at `/data`:

- `state.db`: state of the cluster (monitors, users, channels, maintenance windows, encrypted secrets). Schema migrations run automatically at startup.
- `metrics.db`: heartbeats and availability aggregates.
- `master.key`: master key, if neither `MASTER_KEY` nor `MASTER_KEY_FILE` is set. It is created at first start with mode 0600 (ADR 0011).

**Backup:** Back up the volume regularly, including `master.key`. If the master key is lost, the stored secrets (channel URLs, webhook headers) can no longer be read; recovery is then impossible. A backup without the corresponding key therefore does not help for secrets.

**Recommendation: external master key.** If the key is not in the volume, stolen volume or database backups alone do not disclose any secrets (ADR 0011, option A). To do so, mount it as a Compose secret:

```bash
mkdir -p secrets
openssl rand -base64 32 > secrets/master.key
chmod 600 secrets/master.key
```

In `deploy/compose.single.yaml` (or a separate override file), activate the commented-out sections:

```yaml
services:
  uptime:
    environment:
      MASTER_KEY_FILE: /run/secrets/master_key
    secrets:
      - master_key
secrets:
  master_key:
    file: ./secrets/master.key
```

The key must be kept and backed up outside the repository. Switching to a different key after data exists causes an error at startup (the fingerprint of the key is stored in the state); the previous key must then be used again.

## Behind a reverse proxy

For operation with HTTPS, a reverse proxy is placed in front. In this case:

- Set `PUBLIC_URL` to the public address, for example `PUBLIC_URL: https://mon1.example.com`.
- Port 8080 should then only be reachable locally: `"127.0.0.1:8080:8080"` in the Compose file.
- The refresh token is in a cookie with the attributes `HttpOnly`, `Secure`, and `SameSite=Strict` (path `/api/v1/auth`). Browsers only send `Secure` cookies over HTTPS or on `localhost`. Without HTTPS, you stay signed out after reloading the page.
- The live status uses a WebSocket connection at `/api/v1/stream`. The proxy must pass through the upgrade header.

Example for Caddy (handles HTTPS and the WebSocket upgrade automatically):

```caddyfile
mon1.example.com {
    reverse_proxy 127.0.0.1:8080
}
```

Example for nginx (with HTTPS configuration and certificates; only the relevant part shown):

```nginx
map $http_upgrade $connection_upgrade {
    default upgrade;
    ""      close;
}

server {
    listen 443 ssl;
    server_name mon1.example.com;
    # enter ssl_certificate / ssl_certificate_key here

    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection $connection_upgrade;
        proxy_read_timeout 3600s;
    }
}
```

By default, the application does not evaluate `X-Forwarded-*` headers, so the client IP for throttling is the TCP address of the proxy. Set `TRUSTED_PROXIES` to a comma-separated list of reverse proxy IP addresses or CIDRs (for example `TRUSTED_PROXIES=127.0.0.1,::1`) to read the client IP from `X-Forwarded-For` when the request arrives from a trusted proxy. IPv6 addresses are rate-limited per `/64` prefix.

## Update

```bash
docker compose -f deploy/compose.single.yaml pull
docker compose -f deploy/compose.single.yaml up -d --build
```

With a self-built image, `pull` is skipped; `--build` then rebuilds. The data remains in the volume; schema migrations run automatically at startup. Before an update, a backup of the volume is recommended.

## Podman

`podman-compose` reads the same file:

```bash
podman-compose -f deploy/compose.single.yaml up -d --build
```

- Ports 8080 and 9443 pose no problem in rootless operation. Ports below 1024 require `net.ipv4.ip_unprivileged_port_start`.
- By default, Podman builds OCI images, which discard the `HEALTHCHECK` from the Dockerfile. The Compose file therefore sets its own `healthcheck` at service level; it works the same in Docker and Podman.
- Podman sets `net.ipv4.ping_group_range` to `0 0` by default. The entry in the Compose file overrides this; details and a `podman run` example are in [icmp.md](icmp.md). Whether the setting takes effect everywhere in rootless operation has not yet been verified in practice (AP-1.5).

## Troubleshooting

**Setup token expired or invalid.** The token is valid for one hour as long as no user exists yet. After that, it is invalid. A restart creates a new token, which appears in the log:

```bash
docker compose -f deploy/compose.single.yaml restart uptime
docker compose -f deploy/compose.single.yaml logs uptime | grep setup_token
```

**No token in the log.** It is only created as long as no user exists. If the admin has already been created, this is expected.

**Check status.** `GET /healthz` responds as soon as the process is running (liveness). `GET /readyz` responds with `200` only when the node is ready, and otherwise with `503` and a reason:

```bash
curl -s http://localhost:8080/healthz
curl -s -w '\n%{http_code}\n' http://localhost:8080/readyz
```

The container health check calls the same local liveness endpoint via `/pulsequorum healthcheck`. A status of `unhealthy` indicates a process that does not start; the cause is in the log.

**Error message at startup (`invalid configuration`).** The message names each invalid variable with the expected value. The table above shows the permitted values.

**Secrets no longer readable.** The master key does not match the stored data. Restore the original key from the backup (see Data storage).

**ICMP monitors report DOWN.** See [icmp.md](icmp.md), section "Verification".

## Request and login logs

A voter writes one `http request` line per request with method, path, status, duration, client IP and, for authenticated
requests, user name, user ID and tenant. Query strings, headers and bodies are never logged, and push tokens are masked.
Successful health checks and successful requests for the files of the web application are left out. `ACCESS_LOG=false`
turns these lines off.

With local authentication, every login also writes `login succeeded` or `login failed` (with `reason`:
`invalid_credentials`, `throttled`, `tenant_suspended` or `error`). These lines are written regardless of `ACCESS_LOG`.
With OIDC, logins happen at the identity provider and are logged there.

Client IPs and user names are personal data: set the retention of your log store accordingly and mention them in your
privacy notice. Behind a reverse proxy, set `TRUSTED_PROXIES`, otherwise every line shows the address of the proxy.
