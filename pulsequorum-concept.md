# Pulsequorum – Concept (v0.3)

> Highly available, multi-tenant, self-hostable uptime monitor in the style of Uptime Kuma. Runs as a cluster of 1…N Docker containers on different hosts.
> Status v0.3: All fundamental decisions have been made. Next steps are in chapter 21.

---

## 0. Decision log

| # | Topic | Decision |
|---|-------|--------------|
| E1 | Distribution of checks | Selectable per monitor: all nodes, k nodes (automatically distributed) or specific nodes |
| E2 | DOWN rule | Selectable per monitor: majority (default selection), one node, all nodes |
| E3 | Monitor types MVP | HTTP(S), TCP, ICMP, DNS. Push follows later |
| E4 | Scale | up to ~1,000 monitors |
| E5 | Shortest interval | 20 seconds |
| E6 | Retention | raw data 30 days, hourly rollups 1 year, daily rollups unlimited |
| E7 | Notifications | Shoutrrr-compatible URLs (email, Telegram, Discord, ntfy, Gotify and many more) + generic webhook with JSON template |
| E8 | Without quorum | Alerts continue to be sent, but are marked as “unconfirmed – cluster degraded” |
| E9 | Inter-node communication | Built-in mTLS with a cluster-specific CA |
| E10 | Data storage | Standard self-contained (SQLite + Raft); optionally external PostgreSQL |
| E11 | Locations | Nodes at different providers/regions; internal services must be checkable via bound nodes |
| E12 | Cluster size | 3–5 voters + any number of probe nodes |
| E13 | Users & tenants | Multi-tenant via **Zitadel** as IdP; Zitadel is optional (without it: local users, one tenant) |
| E14 | Status pages | Yes, in a later phase, per tenant |
| E15 | Frontend access | SPA contacts all nodes directly, failover in the client |
| E16 | Backend language | **Go** (ch. 18) |
| E17 | Project scope | Own use + open source + commercial product |
| E18 | License | **AGPLv3 + commercial license** (dual licensing, ch. 19) |
| E19 | Raw data compaction | **on** by default (after 48 h), can be disabled |
| E20 | Project name | Working title **Pulsequorum** stays for now |
| E21 | Platform admin UI | In the same frontend, visible only to `platform-admin` |

---

## 1. Goals

| # | Goal |
|---|------|
| Z1 | Monitoring of services (HTTP(S), TCP, ICMP, DNS; more later) with configurable expectations. |
| Z2 | Uptime (24 h / 7 d / 30 d / 365 d), response times and incidents per monitor and per measurement location. |
| Z3 | **High availability:** if a host fails, the remaining hosts keep monitoring and alerting; the data remains consistent. |
| Z4 | **One image for all modes:** single node = cluster with one member, expandable at any time without migration. |
| Z5 | **Extensible:** new monitor types via a plugin interface, notifications via URL schemes. |
| Z6 | **Multi-tenant:** strict separation of the data per tenant, identities via Zitadel. |
| Z7 | **Frontend independent of individual nodes:** embedded in every node and optionally hosted statically externally. |
| Z8 | **Lean to operate:** runs without external dependencies; PostgreSQL and Zitadel are optional expansion stages. |

### Non-goals (for now)
- No APM, no metrics/log platform.
- No import from Uptime Kuma (can follow later as a community feature).

---

## 2. Terms

| Term | Meaning |
|---------|-----------|
| **Node** | Running instance of the container. Role: *voter* or *probe*. |
| **Voter** | Full node with voting rights in the Raft consensus. Provides API/UI, checks, stores all data. Recommended: 1, 3 or 5. |
| **Probe** | Lightweight measurement node without voting rights and without API/UI. Connects **outbound** to the cluster; therefore also works behind NAT, e.g. in a home network or a customer network. |
| **Leader** | Currently elected Raft leader among the voters. Accepts configuration changes and sends alerts. |
| **Tenant** | Closed area with its own monitors, channels, status pages and users. Corresponds to an *organization* in Zitadel. |
| **Monitor** | Configured check (type, target, expectations, interval, assignment, DOWN rule). |
| **Heartbeat** | Single check result of a node for a monitor. |
| **Consensus status** | Overall status derived from the heartbeats of the responsible nodes. |

---

## 3. Operating modes

| Mode | Setup | Fault tolerance |
|-------|--------|-------------------|
| **Single** | 1 voter, local users, one tenant | none |
| **Cluster** | 3 voters (recommended) | 1 voter may fail |
| **Large cluster** | 5 voters | 2 voters may fail |
| **+ Probes** | additionally any number of probes | Probes increase measurement coverage, not the quorum |
| **+ PostgreSQL** | voters share one external DB instead of their own replication | depends on the HA of the database |
| **+ Zitadel** | multi-tenancy, SSO | Zitadel outage only blocks new logins (see 12.4) |

Even voter counts (2, 4) bring no gain in fault tolerance; the UI warns about this.

---

## 4. Architecture overview

```mermaid
flowchart LR
    subgraph Clients
        SPA[Angular SPA<br/>embedded or Cloudflare Pages]
        Status[Status pages<br/>later phase]
    end

    Zitadel[(Zitadel<br/>optional)]

    subgraph Core[Voters – different providers/regions]
        N1[Voter 1<br/>Hetzner]
        N2[Voter 2<br/>Netcup]
        N3[Voter 3<br/>OVH]
    end

    subgraph Probes[Probes – optional]
        P1[Probe home network<br/>behind NAT]
        P2[Probe customer network]
    end

    N1 <-->|Raft + replication, mTLS| N2
    N2 <-->|mTLS| N3
    N1 <-->|mTLS| N3

    P1 -->|outbound, mTLS| N1 & N2 & N3
    P2 -->|outbound, mTLS| N1 & N2 & N3

    SPA -->|HTTPS/WSS, client failover| N1 & N2 & N3
    SPA -->|OIDC login| Zitadel
    N1 & N2 & N3 -.->|JWKS, cached| Zitadel

    N1 & N2 & N3 & P1 & P2 -->|Checks| Targets[(Monitored services)]
    N1 -.->|Alerts only via leader| Notify[Shoutrrr / webhook]
```

All voters are identical and equal. There is no fixed “master host”, only a dynamically elected leader.

---

## 5. Components

### 5.1 Voter

```
┌──────────────────────────────────────────────────────────┐
│ Voter                                                    │
│  HTTP API (REST) │ WebSocket live feed │ embedded SPA    │
│  ─────────────────────────────────────────────────────── │
│  Auth (OIDC/Zitadel or local) + tenant context           │
│  ─────────────────────────────────────────────────────── │
│  Service layer: monitors, uptime, incidents, channels    │
│  ─────────────────────────────────────────────────────── │
│  Scheduler + checker plugins │ Aggregator │ Alert mgr    │
│  ─────────────────────────────────────────────────────── │
│  Cluster layer: Raft │ heartbeat replication │ probe GW  │
│  ─────────────────────────────────────────────────────── │
│  Storage abstraction: SQLite (default) │ PostgreSQL      │
└──────────────────────────────────────────────────────────┘
```

| Component | Task |
|------------|---------|
| **HTTP API** | REST for frontend and automation. Write requests are internally forwarded to the leader. |
| **WebSocket** | Live events (heartbeats, status changes, node status), filtered by tenant. |
| **Auth** | Validates OIDC tokens (Zitadel) or local sessions; derives tenant and role from them. |
| **Scheduler** | Plans the checks this node is responsible for (see ch. 7), with jitter. |
| **Checker plugins** | Execute the checks. |
| **Aggregator** | Calculates consensus status and uptime rollups. |
| **Alert manager** | Detects status changes, deduplicates, sends. Active only on the leader (or in degraded mode, see 9.3). |
| **Probe gateway** | gRPC endpoint through which probes subscribe to configuration and upload heartbeats. |
| **Storage abstraction** | Repository layer with two implementations (ch. 6). |

### 5.2 Probe
Lean process (same image, `NODE_ROLE=probe`), consisting only of scheduler, checker plugins and a gRPC client:
- establishes an outbound mTLS connection to any voter (failover across the voter list),
- subscribes to the monitors assigned to it,
- uploads heartbeats; on connection loss it buffers locally and uploads later.

Probes are deliberately **not Raft members**. As a result they work behind NAT, do not affect the quorum, and can be scaled arbitrarily.

---

## 6. Data storage & synchronization

### 6.1 Two data classes

| Class | Examples | Mechanism (embedded) | Consistency | Without quorum |
|--------|-----------|------------------------|------------|-------------|
| **A – Configuration & state** | Tenants, monitors, channels, local users, maintenance windows, nodes, alert state, keys | Raft log → local SQLite | strong | read-only |
| **B – Measurement data** | Heartbeats | append-only per node, asynchronously replicated to all voters | eventual, conflict-free | still writable |

Rationale: configuration must be identical everywhere and changes rarely → Raft. Heartbeats arise in massive numbers and must not block when the quorum is lost → conflict-free replication.

### 6.2 Heartbeat replication
- Key `(node_id, seq)`. Two nodes never write the same record → no merge, no conflicts.
- Each voter streams new heartbeats to all other voters; a voter accepts probe heartbeats and distributes them further.
- **Anti-entropy:** After an outage or network partition, a node asks: “everything from node X from sequence N onward”. Gaps close automatically.
- As a result, each voter has all heartbeats and can answer any read request on its own.

### 6.3 Storage backends

| | **embedded** (default) | **postgres** (optional) |
|---|---|---|
| Configuration | Raft + SQLite per voter | shared tables in PostgreSQL |
| Heartbeats | local SQLite, replicated | directly in PostgreSQL |
| Leader election | Raft | Lease via PostgreSQL (advisory lock or lease table) |
| Data HA | by the app | by PostgreSQL (e.g. Patroni, managed DB) |
| When useful | 1–5 voters, no DB operation desired | commercial hosting, very many monitors, existing DB infrastructure |

The business logic works only against the repository interface; the backend is selected via `STORAGE_BACKEND=embedded|postgres`. An export/import tool allows switching later.

### 6.4 Time
NTP is mandatory. Nodes exchange their clock time; if the deviation exceeds 2 s, the UI shows a warning.

### 6.5 Data model (simplified)

```
Tenant(id, name, zitadel_org_id?, plan, limits_json)
Monitor(id, tenant_id, type, name, config_json, interval_s, timeout_s, retries,
        assignment_json, consensus_policy, tags, paused)
Heartbeat(node_id, seq, tenant_id, monitor_id, ts, status, latency_ms, message, details_json)
MonitorState(monitor_id, consensus_status, confirmed, since)
Incident(id, tenant_id, monitor_id, started_at, resolved_at, cause)
NotificationChannel(id, tenant_id, kind[shoutrrr|webhook], url_enc, template?)
MaintenanceWindow(id, tenant_id, monitor_ids, start, end, recurrence)
LocalUser(id, name, password_hash, role)          -- only without Zitadel
Node(id, name, role[voter|probe], region, owner_tenant_id?, last_seen)
UptimeRollup(monitor_id, node_id?, bucket[1h|1d], start, up_s, down_s, maint_s, unknown_s, lat_avg, lat_p95)
```

`tenant_id` is present on all tenant-related data; every query is mandatorily filtered by it in the repository layer.

### 6.6 Storage requirements (estimate)

Assumptions: 1,000 monitors, 3 voters, ~100 bytes per heartbeat including index, raw data 30 days.

| Avg. interval | Heartbeats/day | Raw data 30 days per voter |
|-------------|----------------|----------------------------|
| 60 s | ~4.3 million | ~13 GB |
| 20 s (all) | ~13 million | ~39 GB |

Replication traffic at 60 s: roughly 150–300 MB per day and connection, i.e. not critical.

**Compaction (E19, on by default):** heartbeats older than 48 h are compacted:
- **Status changes** are kept exactly (time, node, message) → uptime and incidents remain accurate to the second.
- **Latencies** are aggregated into per-minute values per node and monitor (min/avg/max/p95, count of OK/errors).
- Result: roughly ~1–4 GB instead of 13–39 GB per voter for 30 days.
- Can be disabled (`RAW_COMPACTION=false`), in which case the full raw data is kept for 30 days. Compaction runs deterministically on every voter; nothing additional is replicated.

---

## 7. Assignment & consensus status

### 7.1 Assignment (per monitor, E1/E11)

| Mode | Behavior | Typical use |
|-------|-----------|-------------------|
| `all` (default selection in the form) | all voters and all public probes check | public websites, multi-location measurement |
| `count: k` | k nodes, distributed via consistent hashing; if one fails, the next one takes over automatically | load distribution |
| `nodes: [...]` | only selected nodes | **internal services** that only certain nodes/probes can reach |

Later: assignment via node labels (e.g. `region=eu`).

**Private probes (commercially interesting):** A tenant can register its own probes (`owner_tenant_id`). These check only monitors of this tenant, e.g. services in its internal network.

### 7.2 DOWN rule (per monitor, E2)

| Policy | DOWN when … |
|--------|--------------|
| `majority` (default selection) | more than half of the reporting nodes report DOWN |
| `any` | at least one node reports DOWN |
| `all` | all reporting nodes report DOWN |

With `nodes: [x]` and only one node, the rule naturally coincides with that node's result.

Additional status **PARTIAL**: Some of the nodes report DOWN, but the rule is not met → indication of a regional problem.

A node that can no longer reach anything itself (its own network outage: all its checks suddenly fail at the same time, and it is missing from the cluster) is automatically removed from the evaluation.

---

## 8. Failure and partition scenarios (3 voters)

| Scenario | Checks | Change configuration | Alerts | UI |
|----------|--------|---------------|--------|----|
| All online | all | yes | leader, confirmed | every voter |
| 1 voter offline | 2 voters + probes | yes | leader (possibly newly elected), confirmed | the remaining voters |
| 2 voters offline | 1 voter + probes | no | **unconfirmed** (E8) | remaining voter, read-only |
| Split 2 \| 1 | all keep measuring | only on the majority side | majority: confirmed; minority: unconfirmed | both sides readable |
| Voter returns | — | — | — | fetches Raft log and heartbeats automatically |
| Probe offline | rest | yes | self-monitoring alert | — |

---

## 9. Alerting

### 9.1 Flow (with quorum)
1. The aggregator detects a change of the consensus status (taking `retries` into account).
2. The leader writes `MonitorState` and, if applicable, `Incident` via Raft.
3. After the commit, the leader sends the notification via the channels of the tenant.

### 9.2 Deduplication
The alert state lives in the Raft log; a new leader knows what has already been reported. Delivery: *at least once*, no alert gets lost.

### 9.3 Degraded mode (E8)
Without quorum there is no leader. So that exactly one node still alerts, the node with the smallest ID in each minority partition sends the alerts:
- Marking in the text/title: **“⚠ unconfirmed – cluster degraded (1/3 nodes)”**,
- local log of the alerts sent,
- after the quorum is restored, the leader reconciles the state and sends a correction if needed (“false alarm” or “confirmed”).

### 9.4 Self-monitoring
System alerts to a platform-wide admin channel: voter/probe offline, quorum lost/restored, replication lag, clock skew, low disk space.

### 9.5 Channels (E7)
- **Shoutrrr URLs** cover, among others, email (SMTP), Telegram, Discord, Slack, Teams, Matrix, ntfy, Gotify and Pushover. Examples:
  ```
  telegram://<token>@telegram?chats=@meinkanal
  discord://<token>@<webhook-id>
  ntfy://user:pass@ntfy.sh/mein-topic
  gotify://gotify.example.com/<token>
  smtp://user:pass@mail.example.com:587/?from=alert@example.com&to=ops@example.com
  ```
  The frontend provides small forms for the common services that generate the URL; experts can enter the URL directly.
- **Generic webhook** with a freely definable JSON template (placeholders such as `{{monitor.name}}`, `{{status}}`, `{{confirmed}}`).
- Implementation with the library `nicholas-fedor/shoutrrr` (maintained fork of the original Shoutrrr), version pinned.
- URLs contain secrets → stored encrypted, masked in the UI.

---

## 10. Uptime calculation

- The basis is the time series of the **consensus status**; additionally, uptime is shown **per node** (comparison between locations).
- `Uptime % = Time_UP / (Total time − maintenance − unknown) × 100`
- PARTIAL counts as UP by default (configurable per tenant).
- Periods without data (entire cluster offline) count as “unknown”, not as DOWN.
- Unconfirmed status changes from degraded mode are re-evaluated after restoration.

**Retention (E6, E19):** raw data 48 h in full, then compacted up to 30 days · hourly rollups 1 year · daily rollups unlimited. Rollups are calculated deterministically on each voter from the same data.

---

## 11. Monitor types & plugin interface

### 11.1 MVP (E3)

| Type | Checks |
|-----|-----------|
| **HTTP(S)** | method, headers, body, auth (Basic/Bearer), expected status codes (e.g. `200-299,301`), keyword present/absent, JSON path = value, max. response time, redirects, TLS valid + expiry warning (days configurable) |
| **TCP** | port reachable, connection time |
| **ICMP** | reachability, packet loss, RTT (container requires `NET_RAW`) |
| **DNS** | record type (A, AAAA, CNAME, MX, TXT, NS …), expected value, own resolver |

**Later:** push/heartbeat, certificate and domain expiry as separate types, gRPC health, SMTP/IMAP, databases, MQTT, group/combination monitors.

### 11.2 Interface (Go)

```go
type Checker interface {
    Type() string                                   // "http", "tcp", …
    ConfigSchema() json.RawMessage                  // JSON Schema: validation + dynamic form
    Validate(cfg json.RawMessage) error
    Check(ctx context.Context, cfg json.RawMessage) Result
}

type Result struct {
    Status    Status         // UP | DOWN | DEGRADED
    LatencyMs int
    Message   string
    Details   map[string]any // e.g. status code, TLS expiry date
}

// Registration at startup:
func init() { checker.Register(&httpChecker{}) }
```

The `configSchema` is delivered via the API; the frontend renders forms for new types without any change of its own. Probes and voters use the same plugins.

---

## 12. Tenants & authentication (E13)

### 12.1 Two modes

| | **local** (without Zitadel) | **Zitadel** |
|---|---|---|
| Tenants | exactly one (`default`) | any number, 1 Zitadel organization = 1 tenant |
| Users | local accounts (Argon2id) | in Zitadel, incl. SSO, MFA, invitations |
| Token | cluster-signed JWT (key in the Raft store) | Zitadel access token (OIDC) |
| Switch | local → Zitadel via migration: tenant `default` is assigned to an organization | — |

### 12.2 Roles
| Role | Rights |
|-------|-------|
| `platform-admin` | cluster, nodes, tenants, limits, system alerts |
| `tenant-admin` | everything within the own tenant, including channels and private probes |
| `tenant-editor` | create/edit monitors |
| `tenant-viewer` | read only |

Modeled in Zitadel as project roles; organization and roles arrive as claims in the token.

### 12.3 Flow (Zitadel)
- The SPA runs the OIDC authorization code flow with PKCE directly against Zitadel.
- Each voter validates tokens independently via the cached JWKS keys – no dependency on the leader.
- New tenants: create an organization in Zitadel → the first login creates the tenant automatically (or provisioning by `platform-admin`).

### 12.4 Availability
If Zitadel is unreachable, checks, alerts and existing sessions continue (cached keys). Only new logins fail. Recommendation for production operation: run Zitadel itself highly available or use Zitadel Cloud.

### 12.5 Limits per tenant (commercial)
Maximum number of monitors, shortest permitted interval, number of status pages, private probes – stored in the tenant plan.

---

## 13. Frontend (E15)

- **Angular SPA**, one build artifact.
- **Hosting:** embedded in every voter; optionally additionally on Cloudflare Pages / GitHub Pages.
- **Runtime configuration** `config.json`:
  ```json
  {
    "nodes": ["https://mon1.example.com", "https://mon2.example.com", "https://mon3.example.com"],
    "auth": { "mode": "zitadel", "issuer": "https://auth.example.com", "clientId": "…" }
  }
  ```
- **Client failover:** On start, health check of all nodes, selection of the fastest healthy one, automatic switch on errors; the current node list is additionally reloaded from `/api/v1/cluster/nodes`.
- **Writing:** to any voter, which forwards internally to the leader.
- **CORS:** allow list of the frontend origins; with Zitadel, all origins must be registered as redirect URIs.
- **Views (tenant):** dashboard · monitor detail (consensus + status/latency per node) · monitor editor (dynamic from schema) · notifications · maintenance windows · incidents · tenant settings · private probes.
- **Platform admin (E21):** separate area `/admin` in the same frontend, via a lazy-loaded Angular module and route guard, visible only to `platform-admin`: cluster (nodes, leader, quorum, replication lag, time), join tokens, tenants & plans/limits, system alerts. The actual protection is enforced server-side via the role in the token; hiding the area in the UI is only a convenience.
- **Later:** public status pages per tenant with their own domain (E14).

---

## 14. API (overview)

```
GET    /api/v1/health                          # role, leader, quorum, version
POST   /api/v1/auth/login | /refresh           # local mode only
GET    /api/v1/me                              # user, tenant, roles

GET    /api/v1/monitors                        # incl. consensus status
POST   /api/v1/monitors
GET    /api/v1/monitors/{id}
PUT    /api/v1/monitors/{id}
DELETE /api/v1/monitors/{id}
POST   /api/v1/monitors/{id}/pause | /resume
GET    /api/v1/monitors/{id}/heartbeats?from&to&node
GET    /api/v1/monitors/{id}/uptime?range=24h|7d|30d|365d&node
GET    /api/v1/monitor-types                   # incl. configSchema

CRUD   /api/v1/notifications
POST   /api/v1/notifications/{id}/test
CRUD   /api/v1/maintenance
GET    /api/v1/incidents

GET    /api/v1/cluster/nodes
POST   /api/v1/cluster/join-tokens             # voter | probe [, tenant]
DELETE /api/v1/cluster/nodes/{id}

CRUD   /api/v1/admin/tenants                   # platform-admin

WS     /api/v1/stream                          # live events, filtered by tenant
gRPC   ProbeService (Subscribe, UploadHeartbeats)   # cluster port
```

The tenant context is derived exclusively from the token, never from URL parameters.

---

## 15. Security

- **mTLS** between all nodes with a cluster-specific CA (E9). The CA is created at bootstrap; new nodes receive their certificate via a one-time, time-limited join token.
- Open the cluster port in the firewall only for voter IPs; probes connect outbound.
- Secrets (channel URLs, webhook tokens) stored encrypted in the store; key rotation via Raft.
- Strict tenant separation in the repository layer, secured by automated tests.
- Rate limiting on login and public endpoints; configurable SSRF protection (e.g. blocking private IP ranges for tenant monitors on public nodes – important in commercial operation).

---

## 16. Deployment

### 16.1 Single node (local, without Zitadel)
```yaml
services:
  uptime:
    image: ghcr.io/<org>/pulsequorum:latest
    restart: unless-stopped
    environment:
      NODE_NAME: vps1
      NODE_ROLE: voter
      PUBLIC_URL: https://mon1.example.com
      AUTH_MODE: local
      STORAGE_BACKEND: embedded
    volumes:
      - ./data:/data
    ports:
      - "8080:8080"   # API + UI
      - "9443:9443"   # cluster (for a later join)
    cap_add:
      - NET_RAW       # ICMP
```

### 16.2 Adding a further voter
```yaml
    environment:
      NODE_NAME: vps2
      NODE_ROLE: voter
      PUBLIC_URL: https://mon2.example.com
      CLUSTER_JOIN: https://mon1.example.com:9443
      CLUSTER_JOIN_TOKEN: <token>
```

### 16.3 Probe (e.g. in a home network)
```yaml
    environment:
      NODE_NAME: home-probe
      NODE_ROLE: probe
      CLUSTER_SEEDS: https://mon1.example.com:9443,https://mon2.example.com:9443
      CLUSTER_JOIN_TOKEN: <token>
    # no inbound ports needed
```

### 16.4 With Zitadel / PostgreSQL
```yaml
      AUTH_MODE: zitadel
      ZITADEL_ISSUER: https://auth.example.com
      ZITADEL_AUDIENCE: <project-id>
      STORAGE_BACKEND: postgres
      DATABASE_URL: postgres://…
```

---

## 17. Scaling

| Goal | Measure |
|------|----------|
| More fault tolerance | 3 → 5 voters |
| More measurement locations / internal networks | Probes (public or private per tenant) |
| More monitors | `count: k` instead of `all`; probes take over load; from several thousand monitors, PostgreSQL backend |
| More read load | every voter answers read requests locally |

---

## 18. Tech stack (E16: Go)

### 18.1 Components

| Area | Choice |
|---------|---------|
| Language | Go (current stable version) |
| HTTP/API | `net/http` + `chi` (router), OpenAPI specification as the contract with the frontend |
| WebSocket | `coder/websocket` |
| Raft | `hashicorp/raft` + `raft-boltdb` (log store) |
| SQLite | `modernc.org/sqlite` (pure Go, no CGO → simple multi-arch builds) |
| PostgreSQL | `pgx` |
| SQL | `sqlc` (type-safe queries from SQL), migrations with `goose` |
| Inter-node | `grpc-go` over mTLS, protobuf definitions in `proto/` |
| OIDC/Zitadel | `coreos/go-oidc` (token validation via JWKS) |
| Notifications | `nicholas-fedor/shoutrrr` |
| ICMP / DNS | `prometheus-community/pro-bing` / `miekg/dns` |
| Logging / metrics | `log/slog` (standard library), optionally `/metrics` in Prometheus format |
| Frontend | Angular, charts with ECharts, embedded into the binary via `go:embed` |
| Build | GitHub Actions → multi-arch image (amd64/arm64) in GHCR, base `distroless/static` |

Result: **a single static binary** (voter and probe, controlled via `NODE_ROLE`), image ~20–30 MB.

### 18.2 Repository structure (proposal)

```
pulsequorum/
├── cmd/pulsequorum/        # main – starts voter or probe
├── internal/
│   ├── api/                  # REST handlers, WebSocket, write forwarding
│   ├── auth/                 # local + OIDC/Zitadel, roles, tenant context
│   ├── checker/              # plugin registry + http, tcp, icmp, dns
│   ├── scheduler/            # assignment, jitter, consistent hashing
│   ├── aggregator/           # consensus status, rollups, compaction
│   ├── alert/                # alert manager, Shoutrrr, webhook templates
│   ├── cluster/              # Raft FSM, replication, anti-entropy, probe gateway, PKI
│   ├── store/                # repository interfaces + sqlite/ + postgres/
│   └── tenant/               # tenants, plans, limits
├── proto/                    # gRPC definitions (replication, probe service)
├── api/openapi.yaml          # REST contract
├── web/                      # Angular app
├── deploy/                   # Compose examples (single, cluster, probe)
└── docs/
```

### 18.3 Introduction to Go (for Java background)
- “A Tour of Go” and “Effective Go” (official documentation) as the basis.
- The most important changes compared to Spring: explicit dependencies instead of a DI container, errors as return values, implicit interfaces, goroutines/channels with `context.Context` for cancellation and timeouts.
- Recommendation: First write a single checker (HTTP) including its test to get to know the language on a manageable piece before moving on to the cluster layer.

---

## 19. License and business model (E18: AGPLv3 + commercial license)

### 19.1 Model
- **Open source under AGPLv3:** Everyone may use, modify and self-operate Pulsequorum freely. Anyone who offers a modified version to third parties over a network (e.g. as a hosted service) must disclose the source code of that version.
- **Commercial license:** For companies that do not want or cannot meet the AGPL obligations (e.g. their own proprietary modifications, embedding in a closed product, white-label hosting). Optionally combined with support and an SLA.
- All features are available under both licenses; the difference lies in the obligations, not in the feature set.

### 19.2 Prerequisites
- **CLA (Contributor License Agreement):** Dual licensing only works if you hold the rights to the entire code. External contributions therefore need a CLA, e.g. automated via CLA Assistant in GitHub.
- **License check of dependencies** in CI (e.g. `go-licenses`), so that only licenses that are compatible with both AGPL and the commercial license are included (MIT, BSD, Apache-2.0, MPL-2.0 are unproblematic).
- **Trademark protection:** Check at the latest with the final name; forks may use the code but not the name.
- Clarify the legal design of the commercial license and the CLA with a lawyer.

---

## 20. Implementation phases

| Phase | Content |
|-------|--------|
| **0 – Foundation** | Repo, CI, license + CLA, OpenAPI and proto draft, **technical spike: Raft + heartbeat replication with 3 nodes** (check the largest technical risk early) |
| **1 – Core** | Single voter with cluster-capable architecture (Raft with 1 member), storage abstraction (embedded), HTTP/TCP/ICMP/DNS, uptime + rollups + compaction, Shoutrrr + webhook, local users, Angular UI embedded |
| **2 – Cluster** | Join/leave, mTLS + CA, heartbeat replication + anti-entropy, write forwarding, assignment (`all`, `count`, `nodes`), admin area: cluster view |
| **3 – HA logic** | Consensus status + PARTIAL, leader alerting with deduplication, degraded mode, self-monitoring |
| **4 – Tenants** | Zitadel integration, roles, tenant limits, SSRF protection, admin area: tenants |
| **5 – Reach** | Probes (incl. private probes), external frontend with client failover, PostgreSQL backend |
| **6 – Expansion** | Status pages, push monitors, further types, node labels |

---

## 21. Next steps

1. Develop the **OpenAPI specification** (`api/openapi.yaml`) for the REST API.
2. Design the **protobuf definitions** for replication and the probe service.
3. **Raft spike:** minimal prototype with 3 containers (config via Raft, heartbeats via replication, simulate the failure of a node).
4. Break **phase 1 into work packages/issues**.
5. Settle on the final **project name** (before the first public release, because of domain, GitHub org and trademark).
