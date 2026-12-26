# Local OIDC test environments

Local identity providers for the manual end-to-end check of Pulsequorum's OIDC sign-in (see [docs/operations/oidc.md](../../docs/operations/oidc.md)).

> **Development only.** The instances run without TLS in `start-dev` mode, bind only to `127.0.0.1` and contain fixed test roles. They are not intended for production operation.

## Keycloak

Directory: `keycloak/`. Image: `quay.io/keycloak/keycloak:26.8.2`. The instance listens on `http://localhost:8081`, realm `uptime`.

### Prerequisites

- Podman (rootless, on macOS with `podman machine`), `podman compose` (delegates to `podman-compose`), `curl`, `openssl`, `python3`.

### Usage

```bash
cd deploy/oidc-dev/keycloak
./setup.sh                     # start, create test users, write cluster environment (idempotent)
./token.sh admin@example.test  # access token to stdout (password from .generated/credentials.env)
./down.sh                      # remove containers and volumes
```

The scripts create `.generated/` (directory `chmod 700`) with:

- `credentials.env` (`chmod 600`): Keycloak admin access and passwords of the test users. Created only on the first run and not overwritten afterwards. The file is excluded via `.gitignore`.
- `pulsequorum.env`: environment variables for the cluster in OIDC mode. `OIDC_ISSUER` matches the `issuer` from the discovery document exactly.

Passwords are never printed.

### Test users

| User | Realm role | Expectation in the cluster |
| --- | --- | --- |
| `admin@example.test` | `platform-admin` | Full access |
| `editor@example.test` | `tenant-editor` | Editing within the tenant |
| `nobody@example.test` | `staff` | Token is issued, the cluster rejects the request with `403` (no valid role) |

### Clients

- `pulsequorum-spa`: public client, only Authorization Code with PKCE (`S256`). Redirect `http://localhost:8080/auth/callback`, post-logout `http://localhost:8080/login`, web origin `http://localhost:8080`. `offline_access` is allowed as an optional scope.
- `pulsequorum-cli`: public client with direct access grants (password grant). It is used only to fetch tokens in development scripts (`token.sh`).
- Both clients contain an audience mapper that sets `aud` = `pulsequorum-api`.
- Access token lifetime in the realm: 900 s.

Users are not contained in `realm.json`; `setup.sh` creates them via the admin REST API.

### Notes

- `realm.json` is imported only when an empty container starts for the first time. Changes to it take effect only after `./down.sh` and `./setup.sh`.
- The issuer URL is `http://localhost:8081/realms/uptime`. The cluster requires `OIDC_INSECURE_HTTP=true`; `setup.sh` sets this variable in `pulsequorum.env`.
- To load the variables into the cluster, use `set -a; source deploy/oidc-dev/keycloak/.generated/pulsequorum.env; set +a`.

## Zitadel

Directory: `zitadel/`. Images (pinned): `ghcr.io/zitadel/zitadel:v4.20.3` (latest stable v4 release), `ghcr.io/zitadel/zitadel-login:v4.20.3` (Login V2) and `postgres:17.12-bookworm`. Zitadel runs at `http://localhost:8082` (`ExternalDomain` `localhost`, `ExternalPort` 8082, no TLS), the console at `http://localhost:8082/ui/console`.

Login V2 is mandatory in Zitadel v4 and does not serve the sign-in page itself. Therefore it runs as a separate container at `http://localhost:3000/ui/v2/login/`. There is no reverse proxy, so the sign-in is on port 3000 and not under `/ui/v2/login` on port 8082. The base URL is set in `compose.yaml`.

### Prerequisites

- Podman (rootless, on macOS with `podman machine`), `podman-compose`, `curl`, `jq`, `openssl`.

### Usage

```bash
cd deploy/oidc-dev/zitadel
./setup.sh                 # start, provision, write environment (idempotent)
./token.sh platform-bot    # access token of the bot (client credentials) to stdout
./token.sh acme-bot
./token.sh platform-admin-bot
./token.sh acme-admin-bot
./token.sh globex-admin-bot
./token.sh initech-bot     # without project role (negative test)
./down.sh                  # remove containers and volumes; .generated/ remains
```

`setup.sh` creates the following in `.generated/` (directory `chmod 700`, files `chmod 600`):

- `compose.env`: master key, database, admin and cookie secrets. Created only on the first run. The master key must match the database, so do not change it by hand.
- `bootstrap/`: PAT of the IAM admin (`iam-admin.pat`) and login client PAT (`login-client.pat`), written by the Zitadel start.
- `ids.env`: `PROJECT_ID`, `SPA_CLIENT_ID`, `PLATFORM_ORG_ID`, `ACME_ORG_ID`, `GLOBEX_ORG_ID`, `INITECH_ORG_ID`.
- `bots.env`: client IDs and client secrets of the bots. Regenerated on every run.
- `users.env`: passwords of the test users. Reset on every run.
- `pulsequorum.env`: environment for the cluster (`AUTH_MODE=oidc`, `OIDC_PROFILE=zitadel`, `OIDC_TENANCY=multi`, issuer, audience, client IDs, platform organization).

Passwords and secrets are never printed. To load the variables into the cluster, use `set -a; source deploy/oidc-dev/zitadel/.generated/pulsequorum.env; set +a`.

### Structure

| Object | Value |
| --- | --- |
| Platform organization | `platform` (default organization of the instance) |
| Further organizations | `acme` (customer), `globex` (customer, with grant), `initech` (without grant, negative test) |
| Project | `pulsequorum`, "Assert Roles on Authentication" enabled |
| Project roles | `platform-admin`, `tenant-admin`, `tenant-editor`, `tenant-viewer` |
| Project grant to `acme` and `globex` | `tenant-admin`, `tenant-editor`, `tenant-viewer` (without `platform-admin`) |
| No project grant to `initech` | Tokens of the organization carry no project roles |
| Application `pulsequorum-spa` | public (`USER_AGENT`), `AUTH_METHOD_NONE` (PKCE), code flow with refresh token, JWT access token with role assertion, dev mode. Redirect `http://localhost:8080/auth/callback`, post-logout `http://localhost:8080/login` |
| Instance | Access token lifetime 900 s (15 min) |

Test users and bots:

| Name | Organization | Permission |
| --- | --- | --- |
| `admin@platform.example.test` | `platform` | `platform-admin` |
| `editor@acme.example.test` | `acme` | `tenant-editor` |
| `platform-bot` (machine user) | `platform` | `tenant-admin` |
| `acme-bot` (machine user) | `acme` | `tenant-viewer` |
| `platform-admin-bot` (machine user) | `platform` | `platform-admin` |
| `acme-admin-bot` (machine user) | `acme` | `tenant-admin` |
| `globex-admin-bot` (machine user) | `globex` | `tenant-admin` |
| `initech-bot` (machine user) | `initech` | none (token without project role, negative test) |

In addition, there is the admin `zitadel-admin` in `platform` (password: `DEV_ADMIN_PASSWORD` in `compose.env`). It is used only for the console.

### Notes

- For machine users, Zitadel uses the user name as client ID (`platform-bot`, `acme-bot`), not the user ID. Their tokens contain **no** `azp`, only `client_id` (RFC 9068). Since ADR 0028, `client_id` counts as `azp`, so the default `OIDC_REQUIRE_AZP=true` remains correct. The client IDs of the bots are listed in `OIDC_CLIENT_IDS`.
- `setup.sh` is idempotent and leaves resources in place. Passwords and bot secrets are regenerated every time.
- After `./down.sh` the database is empty. A new `./setup.sh` creates the instance anew and overwrites the bootstrap files.
- Development only: HTTP, loopback ports, passwords in files under `.generated/`.
