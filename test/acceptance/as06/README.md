# Acceptance scenario AS-06 (automated driver)

Automates scenario AS-06 from `docs/requirements.md`, section 13.2:

> Two tenants via Zitadel. Tenant A tries to read or change a monitor of tenant B (ID manipulation) → 404, no data leak in the API and WebSocket.

The driver checks that tenant B cannot read or change the objects of tenant A through the REST API, and that B's lists and live stream show none of them.

The node is started separately (Zitadel development environment plus a node with OIDC).
The driver `as06` then runs against the node's base URL.

## Prerequisites

1. **Zitadel locally** (development only): `deploy/oidc-dev/zitadel`. The script `setup.sh`
   needs `podman-compose`, `curl`, `jq` and `openssl`. It creates the organizations
   `acme` and `globex`, plus the machine users `acme-admin-bot` and
   `globex-admin-bot` with the role `tenant-admin`. The environment for the node ends up
   in `deploy/oidc-dev/zitadel/.generated/pulsequorum.env` (mode `oidc`, profile
   `zitadel`, tenancy `multi`).

2. **Start the node with this environment.** The variables must be in the process:

   ```bash
   set -a; source deploy/oidc-dev/zitadel/.generated/pulsequorum.env; set +a
   make run   # or the built binary with the same variables
   ```

3. **The tenants `acme` and `globex` must exist.** The environment file does not set
   `OIDC_AUTO_PROVISION`. There are two ways (see `docs/operations/oidc.md`, sections 5
   and 9):
   - **Automatic creation:** Set `OIDC_AUTO_PROVISION=true` and `OIDC_AUTO_PROVISION_PLAN`
     before the start. The first login of each organization then creates the tenant.
   - **By a platform administrator:** With `platform-admin-bot`, create the tenants
     `acme` and `globex` via `POST /api/v1/admin/tenants`.

   Without one of these two ways, the node rejects the bots' login with 403. The driver
   then aborts at the step "Tenants of A and B".

4. **Obtain access tokens.** The tokens are valid only briefly. Write them into a
   directory with mode `700` directly before the run, from the repository root:

   ```bash
   dir="$(mktemp -d)"
   chmod 700 "$dir"
   deploy/oidc-dev/zitadel/token.sh acme-admin-bot > "$dir/a.tok"
   deploy/oidc-dev/zitadel/token.sh globex-admin-bot > "$dir/b.tok"
   chmod 600 "$dir/a.tok" "$dir/b.tok"
   ```

   `token.sh` prints only the token to stdout. Errors go to stderr, without secrets. The
   files each contain a bearer token of a `tenant-admin` in one of the two tenants.

## Invocation

```bash
go run ./test/acceptance/as06 \
  -base http://127.0.0.1:8080 \
  -token-a-file "$dir/a.tok" \
  -token-b-file "$dir/b.tok"
```

| Flag | Default | Meaning |
|------|---------|---------|
| `-base` | `http://127.0.0.1:8080` | Base URL of the node (the `/api/v1` prefix is added) |
| `-token-a-file` | empty, required | File with the token of the `tenant-admin` of tenant A |
| `-token-b-file` | empty, required | File with the token of the `tenant-admin` of tenant B |
| `-event-wait` | `90` | Seconds to wait in A's stream for an event of A's monitor (10 to 600) |

The tokens are read with `os.ReadFile` and trimmed. They are never printed,
not even in error messages. Everything the driver prints is first cleaned of the
token values.

The result is a Markdown table on stdout (step, expected, measured, result)
with the overall verdict `AS-06 overall: PASS` or `FAIL`. The exit status is 1 if
a step fails. An abort caused by an error in the run also sets the status to 1; the
lines collected up to that point are kept. Exit status 2 means wrong invocation parameters.

## Procedure

1. **Tenants:** `GET /tenant` with A and B. Both responses must be 200 and return
   different tenant IDs. Otherwise the run aborts, because the setup is wrong.
2. **Streams:** B opens a WebSocket stream first, then A. Each obtains a ticket for this
   (`POST /stream/ticket`) and connects to `/api/v1/stream?ticket=…`.
   The messages are collected.
3. **Create objects of A:** webhook channel (`https://target.as06.invalid/hook`), HTTP monitor
   (`https://target.as06.invalid/`, interval 60 s, 0 retries), maintenance window for the
   monitor (one-time, in 24 h) and an API token (role `tenant-viewer`, valid for 2 h).
   Only the ID of the token is kept.
4. **Access by B to the objects of A:** Every request expects a denial:
   - 404 for reading, changing (PUT), deleting, pausing, resuming, cloning, test,
     heartbeats, uptime, channel read/change/delete/test, maintenance window read/change/delete,
     token revocation.
   - Incidents with `monitorId` of A: 404, or 200 with an empty list.
   - Bulk pause `POST /monitors/bulk` with the ID of A: 404 or 422 (unknown IDs).

   For each response the **complete body** is checked. It must not contain the monitor
   name, the channel name, the name of the maintenance window and token, or the
   tenant ID of A.
5. **Lists of B:** monitors, channels, maintenance windows, incidents, API tokens and
   audit log. No list may contain an ID or a name of A. Monitors and
   incidents are read with page limit 500, the other lists with the
   default size of the first page.
6. **Unchanged for A:** The monitor still exists with the same name, is not paused and has
   the same `updatedAt` as after creation. Channel and maintenance window exist with the
   same name, and the window is active. The token is listed and not expired, so not revoked.
7. **Events:**
   - A pauses and resumes the monitor. The driver waits until A's stream contains a
     message with the ID of the monitor (at most `-event-wait`). Line:
     "A's stream shows event of its monitor".
   - **Positive control for B:** B creates its own HTTP monitor (name with random suffix, target
     `https://target.as06.invalid/`, interval 60 s, 0 retries), pauses and resumes it. B's
     stream must contain a message with the ID of this monitor (at most `-event-wait`).
     Lines: "B's own monitor created", "B's own monitor paused" and "resumed",
     "B's stream shows event of its own monitor".
     Without this control, an empty stream of B would pass the leak check trivially.
   - Then a grace period of 5 s, so that a fault in B's stream has time to become visible.
   - Finally, no message in B's stream may contain the ID, the name or the
     tenant ID of A, or the IDs of A's other objects. The line
     "B's stream carries no data of A" states the total number of messages that B
     received (including the events of B's own monitor).
8. **Clean up:** First B's monitor, then maintenance window, monitor, channel and
   API token of A (in this order). Each deletion is its own line. A failed deletion
   appears as `FAIL` in the table, but does not abort the cleanup and does not hide
   earlier results.

## Deviations from the brief and limits

- **Waiting time for events:** Heartbeats arrive per monitor at the interval's pace
  (60 s). A window of "about 5 s" is therefore not enough. The driver waits up to
  `-event-wait` (default 90 s) and then keeps a fixed grace period of 5 s for B.
- **Revision:** The monitor has no `revision` in the API. Immutability is checked via
  `updatedAt`, name and pause state.
- **PATCH:** The API specification has no PATCH for monitors. PUT and
  DELETE are checked.
- **Target host:** Monitor and webhook point to `target.as06.invalid` (RFC 2606, never
  resolvable). The monitor goes DOWN, the webhook fails; no traffic leaves the machine
  to a foreign host. The result does not depend on this.
- **Leak check as text search:** The check searches the response text for the strings of A's
  objects. The names carry a random suffix, the IDs are UUIDs. A very
  short tenant ID could therefore report a false match, which shows up as FAIL.
- The driver also cleans up after an error, as long as objects of A were created.

## Tests

```bash
go test -race ./test/acceptance/as06/... ./test/internal/ucapi/...
```

The unit tests do not need a running node. They check the options (missing and
empty token files, range limits), the verdict on each response (denial, leak, unexpected success), the
removal of token values from the output, the table and the stream client against an `httptest` node.

The procedure itself runs only against a real node.
