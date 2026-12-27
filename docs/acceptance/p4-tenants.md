# Acceptance P4 – Tenants (AP-4.6)

**As of:** 2026-11-19, measured on `7d88107` (branch `feat/AP4.6`).

**Measurement environment:**
- Apple M4 Pro (laptop), Podman 6.2 rootless in a VM with 4 CPUs and 7.5 GB, Go 1.27.4.
- **AS-06:** one voter (`bin/pulsequorum`, mode `oidc`, profile `zitadel`, `OIDC_TENANCY=multi`, `OIDC_AUTO_PROVISION=true`) directly on the host, against Zitadel v4.20.3 from `deploy/oidc-dev/zitadel`. Tenant A is the organization `acme`, tenant B is `globex`; both sign in via their machine users `acme-admin-bot` and `globex-admin-bot` (role `tenant-admin`, client credentials).
- **AS-07:** the environment `deploy/ssrf-dev` (one voter in the Podman network, its own DNS server, an internal canary, network `203.0.113.0/24` as "internet"), see [docs/operations/ssrf.md](../operations/ssrf.md).

**Invocation:**

```bash
# AS-06 (instructions: test/acceptance/as06/README.md)
deploy/oidc-dev/zitadel/setup.sh
set -a; source deploy/oidc-dev/zitadel/.generated/pulsequorum.env; set +a
OIDC_AUTO_PROVISION=true DATA_DIR=… bin/pulsequorum &
deploy/oidc-dev/zitadel/token.sh acme-admin-bot   > "$dir/a.tok"
deploy/oidc-dev/zitadel/token.sh globex-admin-bot > "$dir/b.tok"
go run ./test/acceptance/as06 -base http://127.0.0.1:8080 -token-a-file "$dir/a.tok" -token-b-file "$dir/b.tok"

# AS-07
deploy/ssrf-dev/setup.sh on  && deploy/ssrf-dev/check.sh on
deploy/ssrf-dev/setup.sh off && deploy/ssrf-dev/check.sh off
deploy/ssrf-dev/down.sh
```

## Result

| ID | Criterion | Measured | Result |
|----|-----------|----------|--------|
| AS-06 | Two tenants via Zitadel; A tries to read or change a monitor of B (ID manipulation): 404, no data leak in API and WebSocket | Driver `test/acceptance/as06`, 2 runs, all rows passed (first run 44, second with counter-check 49 rows). With the IDs of the other tenant, read, change, delete, pause, resume, clone, and test of the monitor, heartbeats and uptime, channel (read, change, test, delete), maintenance window (read, change, delete), and revocation of the API token all answer with `404`. Incidents of the foreign monitor: `200` without entries. Bulk action with a foreign ID: `422` (contract: unknown ID with position). No response contains names, IDs, or the tenant ID of the other tenant. Lists (monitors, channels, maintenance, incidents, API tokens, audit log) show only own data. The objects of the attacked tenant are unchanged afterward. WebSocket: the attacking tenant received 3 messages about its own monitor (counter-check) and none with data of the other | met |
| AS-07 | HTTP monitor on `http://169.254.169.254/` or, via DNS rebinding, to 127.0.0.1: rejected, or DOWN with error class `ssrf_blocked` | `check.sh on`: 24/24 passed. IP literal `169.254.169.254` on save: `422` with field `/config/url`; name resolving to `127.0.0.1`, and redirects to the metadata IP and `127.0.0.1:8080`: DOWN `ssrf_blocked`; DNS rebinding (alternating public and internal): 10 results, 5 UP, 5 `ssrf_blocked`, no hit on the internal canary. Counter-check `check.sh off`: 22/22, the same targets are reachable | met (limitation 2) |
| FA-UI-05 | Admin area with route guard: cluster, join tokens, tenants, system alerts | Pages cluster, tenants, plans, system channels since AP-2.x/4.2; new: the platform audit log `/admin/audit`. Additionally for tenant admins: API tokens `/api-tokens`, audit log `/audit`, bulk actions in the dashboard. Visual check in the browser (local voter, mode `local`), see below | met (limitation 3) |

### Visual check of the new interfaces

Local voter in mode `local`, four monitors, browser at 1400 × 900 pixels:

- **Bulk actions:** two monitors selected; "Select all visible" shows the intermediate state. "Pause" sets both to `Paused`, message "2 monitor(s) paused", selection empty afterward.
- **API tokens:** dialog with name, role, and validity. The secret appears once with a copy button and a notice. Afterward, `localStorage`, `sessionStorage`, and the URL contain no `uct_`.
- **Audit log:** entries for `monitor.create`, `monitor.pause` (both with the same request ID), and `api_token.create`. The platform view additionally shows the tenant column.

## Findings and corrections

1. **Shortened request IDs were useless:** bulk actions carry IDs like `api:default:<uuid>`. The table showed the first eight characters, i.e. `api:defa` for all. Now the part after the last colon is shortened (`49c59c9`).
2. **Counter-check for the stream was missing:** the first run of AS-06 passed with 0 messages in the attacker's stream. It would also have passed with a broken stream. The driver now additionally checks that the attacker receives events of its own monitor.

## Limitations

1. **Bulk action with a foreign ID answers 422, not 404.** This matches the contract (`/monitors/bulk`: unknown ID with position) and reveals nothing, because a foreign ID is treated like a nonexistent one. The response contains no data of the other tenant.
2. **Rebinding to an internal network, not to 127.0.0.1:** the zone in `deploy/ssrf-dev` alternates between a public and an internal address (`10.99.0.10`). 127.0.0.1 is tested via a fixed name and a redirect (cases e and f4). The filter treats both ranges the same (ADR 0030).
3. **Visual check only in mode `local`:** the new pages were not checked in the browser with an OIDC sign-in. The endpoints behind them are covered by AS-06 with Zitadel tokens.
4. **Actor of the initial setup:** the entry `user.create` of the initial setup shows the actor "Unknown". This is known (AP-4.4: commands before level 9 and during bootstrap) and does not affect the acceptance.
5. **Single measurements:** AS-06 ran twice; AS-07 ran once each with and without protection.
