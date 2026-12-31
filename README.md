<p align="center"><img src="docs/assets/pulsequorum-mark.svg" alt="Pulsequorum" width="160"></p>

<h1 align="center">Pulsequorum</h1>

<p align="center">Highly available, multi-tenant, self-hosted uptime monitor</p>

> **Under construction.** Pulsequorum is not yet approved for production use. `v0.*` versions are pre-releases. Supported versions and security reports: see [SECURITY.md](SECURITY.md).

## What is Pulsequorum?

Pulsequorum checks the availability of services from multiple nodes. The nodes form a Raft cluster: a monitor is only considered down once a quorum agrees. Network problems at a single location therefore do not cause a false alarm, and the failure of one node does not interrupt monitoring.

- **Monitor types:** HTTP(S) (also with client certificate/mTLS), TCP, DNS and ICMP, plus push monitors for cron jobs
- **Consensus status:** heartbeats are replicated between the nodes; status changes and incidents run through Raft
- **Alerts:** notification channels (Shoutrrr URLs, webhooks) with bundling, rate limits and maintenance windows
- **Uptime:** rollups, latencies per node and retention periods
- **Tenants:** roles, limits, sign-in locally or via OIDC (e.g. Zitadel), API tokens and audit log
- **Security:** SSRF protection for all outgoing checks and notifications, encrypted secrets that are masked in the API
- **Operations:** Prometheus metrics, self-monitoring of the cluster, one binary with an embedded web interface

**In progress / planned (P5):** probes behind NAT, external frontend with failover, PostgreSQL backend (initially preparatory work), backup and restore. Further monitor types and status pages follow in P6.

## Status

| Phase | Content | Status |
|-------|---------|--------|
| P0 – Foundation | Basic structure, architecture decisions, spikes | ✅ completed |
| P1 – Core | Single voter with checks, uptime, alerts, local users | ✅ accepted |
| P2 – Cluster | Join/leave, mTLS, heartbeat replication | ✅ accepted |
| P3 – HA logic | Consensus status, leader alerts, degraded mode, self-monitoring | ✅ accepted |
| P4 – Tenants | OIDC, roles, limits, SSRF enforcement, admin UI | ✅ accepted |
| P5 – Reach | Probes, external frontend, backup; release 1.0 | 🔄 in progress |
| P6 – Expansion | Status pages, push monitors, further types, node labels | ⬜ planned |

Details and acceptance reports: [docs/roadmap.md](docs/roadmap.md), [docs/acceptance/](docs/acceptance/).

## Quick start

One node with Docker or Podman Compose, instructions in [docs/operations/compose.md](docs/operations/compose.md):

```bash
docker compose -f deploy/compose.single.yaml up -d --build
docker compose -f deploy/compose.single.yaml logs uptime | grep setup_token
```

Then open `http://localhost:8080/setup` and create the first administrator.

## Documentation

| Document | Content |
|----------|---------|
| [Concept](pulsequorum-concept.md) | Original concept v0.3 |
| [Requirements specification](docs/requirements.md) | Binding requirements and acceptance criteria |
| [Roadmap](docs/roadmap.md) | Phases, work packages and current status |
| [ADRs](docs/adr/README.md) | Architecture decisions |
| [Acceptance reports](docs/acceptance/) | Evidence per phase |
| [Single node with Compose](docs/operations/compose.md) | Single-node operation and configuration |
| [Extending and shrinking the cluster](docs/operations/cluster.md) | Add, remove and replace voters |
| [Sign-in via OIDC](docs/operations/oidc.md) | Zitadel and other OIDC providers |
| [External frontend and client failover](docs/operations/frontend.md) | Delivering the SPA, domains, cookies, failover |
| [API tokens, audit log](docs/operations/api-tokens.md) | Tokens, log and bulk actions |
| [Recovery](docs/operations/recovery.md) | Loss of quorum and admin password |
| [CA rotation](docs/operations/ca-rotation.md) | Replace the cluster CA, regular and in an emergency |
| [SSRF protection](docs/operations/ssrf.md) | Target checks and exceptions |
| [ICMP in containers](docs/operations/icmp.md) | Ping monitors in containers |
| [Push monitors](docs/operations/push-monitors.md) | Cron jobs and systems that report on their own |
| [Status pages](docs/operations/status-pages.md) | Public pages, rights, reverse proxy |
| [Client certificates (mTLS)](docs/operations/mtls-monitors.md) | HTTP monitors for targets with mTLS |
| [Secret placeholders](docs/operations/secret-placeholders.md) | `${{Name}}` in request bodies and webhook templates |
| [Key rotation](docs/operations/key-rotation.md) | Replacing the master key and the data keys |
| [Release](docs/operations/release.md) | Process, verification and failure cases |

## Development

Prerequisites: Go 1.27, Node.js 24.15+ or 26, npm.

```bash
make help        # all targets
make build       # build the SPA and embed it into the binary → bin/pulsequorum
make test        # Go and frontend tests
make lint        # go vet, gofmt, golangci-lint, Prettier
make run         # local single voter on http://localhost:8080
make web-dev     # Angular dev server on :4200 (API proxy on :8080)
```

Container: `docker compose -f deploy/compose.single.yaml up --build`

## License

[AGPL-3.0-only](LICENSE) + commercial license, see [LICENSING.md](LICENSING.md). External contributions are currently not yet accepted, see [CONTRIBUTING.md](CONTRIBUTING.md).

