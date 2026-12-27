# SSRF test environment (AS-07, ADR 0030)

Reproducible, local end-to-end environment for the acceptance of the SSRF protection (requirements specification FA-SEC-SSRF, AS-07; decision in [ADR 0030](../../docs/adr/0030-ssrf-enforcement.md); operation in [docs/operations/ssrf.md](../../docs/operations/ssrf.md)).

A real Pulsequorum node runs in a Podman network. Without an internet service, it shows that the protection blocks internal targets, including via DNS names, redirects and DNS rebinding.

> **Development and acceptance only.** The environment uses fixed test names, creates an admin with a random password and has no connection to any production system.

## Idea

The filter (`checker.BlockPrivate`, `internal/checker/dialer.go`) does not block addresses from the documentation range `203.0.113.0/24` (TEST-NET-3). The network `ssrf-pub` with this subnet therefore acts like the public internet. Internal targets are in the network `ssrf-int` (`10.99.0.0/24`), which the filter blocks.

## Topology

| Container | `ssrf-pub` (203.0.113.0/24) | `ssrf-int` (10.99.0.0/24) | Role |
| --- | --- | --- | --- |
| `ssrf-dns` | 203.0.113.53 | – | Authoritative DNS for the zone `ssrf.test.` on UDP and TCP port 53 |
| `ssrf-redirect` | 203.0.113.10 | – | "Public" HTTP server with redirects to internal targets, `/hit` answers 200 |
| `ssrf-target` | – | 10.99.0.10 | Internal canary: answers every request with 200 and logs it |
| `ssrf-node` | 203.0.113.20 | 10.99.0.20 | Pulsequorum as a single voter, `127.0.0.1:18080` on the host |

The node uses `ssrf-dns` as its only resolver (`--dns 203.0.113.53`). The DNS server answers names outside `ssrf.test.` with REFUSED, and unknown names inside it with NXDOMAIN.

### DNS zone `ssrf.test.`

| Name | Answer |
| --- | --- |
| `public.ssrf.test` | A 203.0.113.10 |
| `internal.ssrf.test` | A 10.99.0.10 |
| `loop.ssrf.test` | A 127.0.0.1 |
| `meta.ssrf.test` | A 169.254.169.254 |
| `v6loop.ssrf.test` | AAAA ::1 |
| `rebind.ssrf.test` | A with TTL 0, alternates between 203.0.113.10 and 10.99.0.10 with each A query |

Every query is logged by `ssrfenv` on the standard output of the DNS container (`podman logs ssrf-dns`).

## Prerequisites

- Podman (rootless, on macOS with a running `podman machine`); `podman info` must work.
- `go` (version as in `go.mod`), `curl`, `jq`, `openssl`.
- Internet access for the one-time pull of `docker.io/library/alpine:3.20`.

The scripts use plain `podman` commands, not Compose.

## Usage

From the repository root or from this directory:

```bash
deploy/ssrf-dev/setup.sh on     # build binaries, create networks and containers, create admin (default: on)
deploy/ssrf-dev/check.sh on     # run all cases, PASS/FAIL table, exit code 1 on errors

deploy/ssrf-dev/setup.sh off    # same environment with SSRF_PROTECTION=off
deploy/ssrf-dev/check.sh off

deploy/ssrf-dev/down.sh         # remove everything
```

`setup.sh` builds `ssrfenv` (test services) and `pulsequorum` for `linux/<host architecture>` with `CGO_ENABLED=0` into `.generated/bin/`. The node starts fresh every time (`--tmpfs /data`), so that the canary log and monitors start from zero on every run. The admin is created from the one-time setup token right after the start. The user is `admin`; the password is in `.generated/admin.env` (`chmod 600`) and is never printed.

`check.sh` first checks whether the running node was started with the given mode, and aborts otherwise.

A run of `check.sh` takes several minutes because of the rebinding case (10 planned checks at 20-second intervals).

## What each case proves

All cases create a monitor or channel, wait for the first planned result (not for the test button) and then delete it again. The "Expected" column in the table applies to `on`; for `off`, the deviation is stated in the table.

| Case | Target | With protection (`on`) | Without protection (`off`) | What is proven |
| --- | --- | --- | --- | --- |
| a | HTTP `http://169.254.169.254/` | 422 at field `/config/url` | 201 | Metadata address is rejected on save |
| b | HTTP `http://10.99.0.10/hit` | 422 at field `/config/url` | 201 | Private address is rejected on save |
| c | HTTP `http://0x7f.1/` | 422 at field `/config/url` | 422 | Non-canonical notation is always rejected |
| d | HTTP `http://internal.ssrf.test/hit` | DOWN `ssrf_blocked`, no canary hit | UP, canary hit | A name that resolves to an internal address is blocked at connection setup |
| e | HTTP `http://loop.ssrf.test:8080/` | DOWN `ssrf_blocked` | no `ssrf_blocked` | Name resolving to loopback; the node itself is also blocked |
| f1 | HTTP `public.ssrf.test/to-internal` | DOWN `ssrf_blocked` | UP, canary hit | Redirect to an IP in the internal network |
| f2 | HTTP `public.ssrf.test/to-internal-name` | DOWN `ssrf_blocked` | UP, canary hit | Redirect to an internal name |
| f3 | HTTP `public.ssrf.test/to-metadata` | DOWN `ssrf_blocked` | no `ssrf_blocked` | Redirect to the metadata address |
| f4 | HTTP `public.ssrf.test/to-loop` | DOWN `ssrf_blocked` | no `ssrf_blocked` | Redirect to `127.0.0.1:8080` |
| g | HTTP `public.ssrf.test/ok` | UP | UP | Positive control: the "public" network is reachable |
| h | HTTP `rebind.ssrf.test/hit`, 10 planned checks | UP and DOWN `ssrf_blocked` mixed, no canary hit | UP, no block | DNS rebinding: the check runs on every connection setup, not only on the first resolution |
| i | DNS `internal.ssrf.test`, system resolver | DOWN `ssrf_blocked`; message and details without `10.99`; `details.resolver` = `system` | UP | DNS check reveals no internal addresses (ADR 0030, question 3) |
| j | DNS `public.ssrf.test` | UP | UP | Positive control for the DNS check |
| k | TCP `internal.ssrf.test:80` | DOWN `ssrf_blocked` | UP | The protection also applies to TCP checks |
| l1 | Webhook `http://10.99.0.10/hook` | 422 at a URL field | 201 | Webhook to an internal IP is rejected on save |
| l2 | Webhook `http://internal.ssrf.test/hook`, test dispatch | saved, delivery failed, no canary hit | saved, delivery successful, canary hit | Notifications are subject to the same protection (FA-ALR-12) |
| m | Canary log at the end | 0 lines | at least 1 line | Overall balance: no access to internal targets when the protection is on |

The cases `d/canary`, `f1/canary`, `f2/canary` and `l2/canary` count the canary hits during the respective case. With protection, each value must be 0; without protection, at least 1. The node itself never reports canary hits, because it only goes through the dialer.

## Cleanup

`down.sh` removes the containers `ssrf-node`, `ssrf-target`, `ssrf-redirect` and `ssrf-dns`, the networks `ssrf-pub` and `ssrf-int`, and the directory `.generated/` (binaries and admin access). Other containers and networks remain untouched.

The directory `.generated/` is excluded via `.gitignore` in this directory.

## Files

| File | Purpose |
| --- | --- |
| `setup.sh` | Builds, starts, creates the admin |
| `check.sh` | Runs the cases and prints the PASS/FAIL table |
| `down.sh` | Removes containers, networks and `.generated/` |
| `.gitignore` | Excludes `.generated/` |
| `../../test/ssrfenv/cmd/ssrfenv/` | Test services: DNS, redirect and canary |
