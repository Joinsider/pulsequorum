# Requirements Specification – Pulsequorum

| | |
|---|---|
| **Document** | Requirements specification (Software Requirements Specification) |
| **Product** | Pulsequorum (working title, E20) |
| **Version** | 1.9 (draft, depends on ADR 0045) |
| **Status** | Approved (ADRs 0001–0027 Accepted) |
| **Date** | 2026-11-27 |
| **Basis** | [Concept v0.3](../pulsequorum-concept.md), research on pitfalls (chap. 12) |
| **Client / Product owner** | Project owner |
| **Author** | Claude (Opus 5.5) |

### Change History

| Version | Date | Change |
|---------|------|--------|
| 1.0-draft | 2026-10-19 | Initial version from concept v0.3 and pitfall research |
| 1.1 | 2026-10-19 | Refinements from the spikes according to ADR 0012 and 0013 (FA-NODE-03/05/06, FA-CLU-03/06/08/09/10/13, FA-REP-01/03/07, PF-24) |
| 1.2 | 2026-10-22 | Secrets in monitor configurations according to ADR 0015 (FA-SEC-SEC, FA-API-06) |
| 1.3 | 2026-11-15 | Test strategy 13.1: clock skew as an integration test instead of in the container according to ADR 0020 |
| 1.4 | 2026-11-17 | External sign-in via any OIDC provider with the profiles `generic` and `zitadel` according to ADR 0027 (FA-AUTH-05..09, FA-TEN-03, production environment) |
| 1.5 | 2026-11-18 | SSRF protection refined according to ADR 0030: fixed list of ranges, switchable via `SSRF_PROTECTION`, check when saving, DNS responses (FA-SEC-SSRF) |
| 1.6 | 2026-11-22 | Local policy for private probes according to ADR 0044 (FA-PRB-08..10) |
| 1.7 | 2026-11-22 | Optional probe image `pulsequorum-probe` according to ADR 0043 (Z-M-04, FA-NODE-01) |
| 1.8 | 2026-11-27 | External frontend and client failover according to ADR 0036: `public_url` in the node register, `GET /api/v1/cluster/nodes`, `Health.stale`, CORS/CSP from the register, subcommand `pulsequorum frontend`, image `pulsequorum-web`, `FRONTEND_*` (FA-UI-02/03, FA-NODE-05) |
| 1.9 | 2026-12-26 | Draft: push monitors according to ADR 0045 (FA-CHK-50..53); applies only once the ADR is accepted |

---

## Table of Contents

1. [Introduction](#1-introduction)
2. [Objectives](#2-objectives)
3. [Product Use](#3-product-use)
4. [Product Environment](#4-product-environment)
5. [System Overview](#5-system-overview)
6. [Functional Requirements](#6-functional-requirements)
7. [Product Data](#7-product-data)
8. [Non-Functional Requirements](#8-non-functional-requirements)
9. [Interfaces](#9-interfaces)
10. [User Interface](#10-user-interface)
11. [Constraints](#11-constraints)
12. [Risks and Pitfalls](#12-risks-and-pitfalls)
13. [Quality Assurance and Acceptance](#13-quality-assurance-and-acceptance)
14. [Open Points](#14-open-points)
15. [Glossary](#15-glossary)
16. [Sources](#16-sources)

---

## 1. Introduction

### 1.1 Purpose

This requirements specification describes binding **what** Pulsequorum must do. It serves as the basis for architecture decisions (ADRs), implementation planning ([Roadmap](roadmap.md)), tests, and acceptance. The **how** is set out in ADRs; this document only fixes it where a solution is mandatory for functional or security reasons.

### 1.2 Scope

Applies to all components of the product: Go backend (voter and probe roles), Angular SPA, inter-node protocols, container image, deployment examples, and documentation. Not included is the operation of Zitadel and PostgreSQL themselves.

### 1.3 Normative Foundations

- Structure based on **ISO/IEC/IEEE 29148:2018** (requirements engineering) and the classic requirements specification structure according to Balzert.
- Quality characteristics according to **ISO/IEC 25010:2023**.
- Security requirements oriented to **OWASP ASVS 4.x** and the OWASP Cheat Sheets (Password Storage, Authentication, Session Management, SSRF Prevention).

### 1.4 Conventions

**Requirement IDs:** `<Type>-<Area>-<No.>`, e.g. `FA-CHK-03` (functional, checks), `NFA-SEC-05` (non-functional, security), `PF-12` (pitfall). IDs are stable; requirements that are dropped are marked as *struck* and are not assigned a new ID.

**Priority (MoSCoW):**

| Code | Meaning |
|------|---------|
| **M** | Must – without this requirement the respective phase cannot be accepted |
| **S** | Should – important, can be justifiably postponed to a later phase |
| **K** | Could – desirable, only if effort is available |
| **W** | Won't be implemented (in this release cycle) |

**Phase:** Phase of the [Roadmap](roadmap.md) in which the requirement must be fulfilled for the first time (P0–P6).

**Binding force:** “must” = mandatory, “should” = standard case with justified exceptions, “can” = optional.

### 1.5 Relation to the Concept

Decisions E1–E21 of the concept apply as functional specifications. Where this requirements specification refines the concept or adds to it based on research, this is marked with **[new]** or **[refined]**. In case of conflict, the requirements specification applies.

---

## 2. Objectives

### 2.1 Must Criteria (Release 1.0 = Phases 0–5)

| ID | Criterion | Source |
|----|-----------|--------|
| Z-M-01 | Monitoring of HTTP(S), TCP, ICMP, and DNS targets with configurable expectations, interval from 20 s | Z1, E3, E5 |
| Z-M-02 | Uptime (24 h / 7 d / 30 d / 365 d), response times, and incidents per monitor and per measurement site | Z2 |
| Z-M-03 | Operation as a cluster of 1, 3, or 5 voters; failure of ⌊(n−1)/2⌋ voters without loss of function for checks, alerts, and read access | Z3, E12 |
| Z-M-04 | One binary/image (`pulsequorum`) for all roles; additionally a lean, optional probe image (`pulsequorum-probe`, ADR 0043); growth from 1 to n voters without data migration | Z4 |
| Z-M-05 | Notification via Shoutrrr URLs and generic webhooks, exactly one alert per status change (at-least-once, deduplicated) | E7, chap. 9 |
| Z-M-06 | Multi-tenant capability with strict data separation; identities locally or via Zitadel | Z6, E13 |
| Z-M-07 | Angular SPA embedded in every voter, with client failover between voters | Z7, E15 |
| Z-M-08 | Runs without external dependencies (SQLite + Raft) | Z8, E10 |
| Z-M-09 | Probes behind NAT, including private probes per tenant | E11, chap. 7.1 |
| Z-M-10 | Secure for commercial multi-tenant operation (mTLS, SSRF protection, encrypted secrets) | E9, chap. 15 |

### 2.2 Should Criteria

| ID | Criterion |
|----|-----------|
| Z-S-01 | Optional PostgreSQL backend (E10) |
| Z-S-02 | External delivery of the SPA (Cloudflare Pages or similar) |
| Z-S-03 | Prometheus metrics (`/metrics`) |
| Z-S-04 | Export/import of all data (backend change, backup) |

### 2.3 Could Criteria (Phase 6)

| ID | Criterion |
|----|-----------|
| Z-K-01 | Public status pages per tenant with their own domain (E14) |
| Z-K-02 | Push/heartbeat monitors, further types (gRPC health, SMTP/IMAP, DB, MQTT, certificate/domain expiry) |
| Z-K-03 | Assignment via node labels |
| Z-K-04 | Group and combined monitors |

### 2.4 Exclusion Criteria (Non-Goals)

- No APM, no metrics or log platform, no resource monitoring (CPU/RAM) of the targets.
- No import from Uptime Kuma (possibly a community feature later).
- No own identity provider beyond local users (no SSO without Zitadel, no MFA in local mode in 1.0).
- No automatic removal of failed voters (deliberate decision, see FA-CLU-08).
- No operation with more than 5 voters.

---
## 3. Product Use

### 3.1 Areas of Use

- **Self-hosting:** Monitoring of your own services from several sites (VPS at different providers, home network probe).
- **Open-source use:** Single-node operation as an alternative to Uptime Kuma, with a later HA option.
- **Commercial:** Hosted multi-tenant service, private probes in customer networks, commercial license.

### 3.2 Target Groups and Roles

| Role | Description | Technical role |
|------|-------------|----------------|
| Platform operator | Operates the cluster, manages nodes and tenants | `platform-admin` |
| Tenant administrator | Manages monitors, channels, users, and private probes of a tenant | `tenant-admin` |
| Tenant editor | Creates and changes monitors | `tenant-editor` |
| Tenant reader | Views status and history | `tenant-viewer` |
| Automation | Access via the REST API (API token, Phase 4) | depends on token role |
| Status page visitor (P6) | Anonymous, read-only | – |

Assumptions about user skills: Operators are familiar with Docker/Compose, DNS, and basic TLS. Tenant users need no technical knowledge of the cluster.

### 3.3 Operating Conditions

- Continuous operation 24/7, unattended. Updates as a rolling update, voter by voter.
- Nodes in different data centers/providers with latencies of up to ~100 ms between them.
- Probes in networks with NAT, without incoming connections, possibly with unstable connectivity.

---

## 4. Product Environment

### 4.1 Software

| Component | Requirement |
|-----------|-------------|
| Runtime | Linux containers (Docker ≥ 24, Podman ≥ 4, Kubernetes); binary additionally for linux/amd64, linux/arm64 |
| Base image | distroless/static, user `nonroot` |
| Time | NTP/chrony on every host (mandatory) |
| Optional | OIDC provider with JWT access tokens (fully tested: Zitadel, current version), PostgreSQL ≥ 16 |
| Browser | the two most recent major versions each of Chrome, Firefox, Safari, Edge |

### 4.2 Hardware (Minimum Configuration per Voter, 1,000 Monitors at 60 s)

| Resource | Minimum | Recommendation |
|----------|---------|----------------|
| vCPU | 1 | 2 |
| RAM | 512 MB | 1 GB |
| Storage | 10 GB SSD | 20 GB SSD (with compaction disabled: 50 GB) |

Probe: 0.25 vCPU, 128 MB RAM, 1 GB storage (buffer).

### 4.3 Network

| Port | Purpose | Reachability |
|------|---------|--------------|
| 8080/tcp | REST API, WebSocket, SPA | public or behind a reverse proxy (TLS) |
| 9443/tcp | Cluster: Raft, replication, probe gateway (mTLS) | Voter ↔ voter; probes outbound to voters |

### 4.4 Sizing

| Size | Target value 1.0 |
|------|------------------|
| Monitors total | ≤ 1,000 (E4) |
| Shortest interval | 20 s (E5) |
| Voters | 1, 3, or 5 |
| Probes | ≤ 50 |
| Tenants | ≤ 500 |
| Users per tenant | ≤ 100 |
| Concurrent UI sessions (WebSocket) | ≤ 500 per voter |
| Heartbeats/day (1,000 monitors at 60 s, `all` on 3 voters) | ~4.3 million |

---

## 5. System Overview

Architecture according to the concept, chapters 4–6. Summary:

- **Voters** form a Raft cluster. Configuration and state (data class A) are replicated via Raft and materialized in a local SQLite database on each voter.
- **Heartbeats** (data class B) are generated append-only per node and replicated asynchronously to all voters; anti-entropy closes gaps.
- **Probes** connect outbound via gRPC/mTLS to a voter, subscribe to their monitors, and upload heartbeats.
- **Leader** writes status changes via Raft and sends alerts; without a quorum, the degraded mode applies.
- **SPA** connects directly to any voter; write access is internally forwarded to the leader.

```
SPA ──HTTPS/WSS──► Voter 1..n ◄──mTLS (Raft, replication)──► Voter
                       ▲
Probe ──mTLS, outbound┘          Voter/Probe ──Checks──► Targets
Leader ──► Shoutrrr / Webhook
```

---

## 6. Functional Requirements

Columns: **ID** · **Requirement** · **P**riority · **Ph**ase · **Acceptance criterion**.

### 6.1 Node Operation and Configuration (FA-NODE)

| ID | Requirement | P | Ph | Acceptance criterion |
|----|-------------|---|----|----------------------|
| FA-NODE-01 | A single binary (`pulsequorum`) starts the respective role depending on `NODE_ROLE` (`voter`\|`probe`). The probe binary `pulsequorum-probe` (ADR 0043) starts the probe if `NODE_ROLE` is empty or `probe`. | M | P0 | Start with both values succeeds; invalid value → exit code ≠ 0 with an understandable message. `pulsequorum-probe` with a value other than `probe` → exit code ≠ 0 with an understandable message. |
| FA-NODE-02 | Configuration exclusively via environment variables (optionally additionally a file); all options documented with defaults. Invalid configuration aborts the start. | M | P0 | Table of all variables in the documentation; test for validation. |
| FA-NODE-03 **[new]** | On first start, every node generates a **random, persistent node ID** in the data directory and an **incarnation ID**, which is stored in the heartbeat database (`metrics.db`) itself. If `metrics.db` is missing, a new incarnation is always created, even if the node ID is retained (ADR 0012 B4). The node ID is never derived from IP or hostname. | M | P1 | A restart keeps ID and incarnation; deleting `metrics.db` or the data directory creates a new incarnation. (PF-03, PF-07, PF-12) |
| FA-NODE-04 | Graceful shutdown: running checks and write operations are terminated or completed within 10 s; a leader hands over leadership beforehand (leadership transfer). | M | P2 | SIGTERM test: no aborted transactions, new leader < 5 s. |
| FA-NODE-05 | `GET /api/v1/health` returns role, node ID, version, leader, quorum status, Raft replication state (`applied_index` relative to the leader's commit index, `LastContact`; state `stale` from a threshold value, ADR 0012 A9), heartbeat replication backlog, clock deviation, ICMP mode. Liveness and readiness are separate (`/healthz`, `/readyz`). | M | P0 (base), P2 (cluster fields) | Contract test against OpenAPI. `stale`: follower without leader, last contact > 10 s, or > 1,000 committed but unapplied entries (ADR 0036). |
| FA-NODE-06 **[new]** | Startup self-test: checks writability of the data directory, effective SQLite pragmas (`journal_mode`, `busy_timeout`, `synchronous`, `foreign_keys`, `auto_vacuum` on every connection, `journal_size_limit` on the write handle; ADR 0013 C3), available ICMP mode, clock deviation from the peers. Results appear in health and log. | M | P1 | Test with deliberately wrong configuration. (PF-11, PF-17) |
| FA-NODE-07 | Structured logs (JSON or text, selectable) via `log/slog`; a runtime log level change is not needed, it is configurable via variable. No secrets in logs. | M | P0 | Log review test: masked channel URLs. |

### 6.2 Cluster and Consensus (FA-CLU)

| ID | Requirement | P | Ph | Acceptance criterion |
|----|-------------|---|----|----------------------|
| FA-CLU-01 | A voter without join configuration forms a Raft cluster with one member (bootstrap). | M | P1 | Single node starts, is leader, accepts write access. |
| FA-CLU-02 **[refined]** | Bootstrap vs. join is decided **from the persisted state** (existing Raft log/snapshot), not solely from configuration flags. An already initialized node never bootstraps again. | M | P1 | Restarting a cluster with changed env variables does not form a second cluster. (PF-01) |
| FA-CLU-03 | Further voters join via `CLUSTER_JOIN` + a one-time join token; the new voter is first added as a non-voter, catches up on the state, and is promoted to voter as soon as it has **applied at least the index of its own `AddNonvoter` entry** and is less than 100 entries behind (query via `ClusterService.GetStatus`). After 10 min without success it remains a non-voter, and a system alert is raised. After a leader change, the join continues idempotently (ADR 0012 A3/A4). | M | P2 | 1→3 voters without interruption of checks; an empty joiner is never promoted before it has caught up. (PF-02) |
| FA-CLU-04 **[new]** | Membership changes are **serialized**: at most one at a time, the next only after the previous one has been committed. | M | P2 | Parallel join of two nodes is processed one after the other. (PF-02) |
| FA-CLU-05 | Write API requests to a follower are internally forwarded to the leader; the client notices nothing. | M | P2 | Writing via every voter succeeds. |
| FA-CLU-06 **[new]** | Every write Raft command carries a **request ID**; the FSM deduplicates based on a persisted table (part of the snapshot). Error mapping (ADR 0012 A8): `ErrNotLeader`/`ErrEnqueueTimeout` → retry internally or 503 with `Retry-After`; `ErrLeadershipLost`, `ErrRaftShutdown`, and transport errors during forwarding → HTTP 503 "outcome unknown", not "failed". Retrying with the same ID is idempotent. Forwarding has a deadline of ≤ 3 s; if `LastContact` to the leader is older than 2 × `HeartbeatTimeout`, the follower responds immediately with 503 (ADR 0012 B5). | M | P2 | Test: retry after a leader change does not create a duplicate monitor. (PF-04) |
| FA-CLU-07 **[refined]** | The FSM `Apply` function is deterministic: timestamps and IDs are written into the command by the leader; no `time.Now()`, no randomness, no map iteration order in `Apply`. | M | P1 | Determinism test: the same log on two FSMs yields identical database contents. (PF-05) |
| FA-CLU-08 **[new]** | Failed voters are **never** removed automatically. Removal only by `platform-admin` (API/UI), with a warning if the quorum is at risk. A documented recovery procedure (runbook) exists for quorum loss. **Replace node:** A join with a new node ID under an address that is already assigned is rejected with HTTP 409 and the old node ID; UI/CLI offer "Replace node" (confirmation → remove old → join new, serialized), with a note about the missing failure reserve during this time (ADR 0012 A5). | M | P2 | Runbook tested in the chaos test. (PF-06) |
| FA-CLU-09 | Raft snapshots contain only data class A: snapshot = `VACUUM INTO` of the file `state.db` (which contains exclusively class A, including the dedup table and the applied index), never by file copy of a running DB; restore by swapping the file. On startup, a snapshot is only loaded if `state.db` is older than the newest snapshot (ADR 0012 A1/A2). `TrailingLogs` is sized so that a follower can catch up via the log after a snapshot restore. | M | P1 | Restore test with 10,000 monitors. (PF-08) |
| FA-CLU-10 | Changing a voter's address (new IP/DNS) and replacing a node (FA-CLU-08) are possible via a documented procedure without losing the quorum. Nodes are addressed via stable DNS names. | S | P2 | Test: voter with new IP rejoins. (PF-07) |
| FA-CLU-13 **[new]** | An error when applying a log entry in the FSM stops the node (readiness false, process ends with an error); it is never silently skipped. From P3 onward, the voters regularly compare a fingerprint of the class A data (system alert on deviation) (ADR 0012 A7). | M | P1 (stop), P3 (fingerprint) | Test: deliberately failing command terminates the node; fingerprint deviation produces an alert. (PF-05) |
| FA-CLU-11 | UI/health warn about an even number of voters (2, 4) and about > 5 voters. | S | P2 | Display in the admin area. |
| FA-CLU-12 **[new]** | Rolling updates: nodes of different minor versions must be able to run together. New Raft commands/schema features are only activated once all voters report the required version (feature gate via Raft). | M | P2 | Upgrade test n → n+1, voter by voter. (PF-09) |

### 6.3 Inter-Node Security and Join (FA-PKI)

| ID | Requirement | P | Ph | Acceptance criterion |
|----|-------------|---|----|----------------------|
| FA-PKI-01 | At bootstrap, the cluster creates its own CA with ML-DSA-65 (FIPS 204). ECDSA P-256 can be selected via CA rotation. Node certificates use the algorithm of the active CA (ADR 0048). All inter-node connections (Raft, replication, probe gateway) run over mTLS with certificates signed by this CA. | M | P2 | A connection without a valid client certificate is rejected. |
| FA-PKI-02 **[refined]** | Join tokens are single-use, time-limited (default 1 h), role-bound (`voter`\|`probe` [+ tenant]), and stored server-side only as a hash. The token contains the **fingerprint of the cluster CA**; the joining node checks it before it sends any data (no trust-on-first-use). | M | P2 | Test: token with wrong CA fingerprint, expired token, and reused token are rejected. (PF-10) |
| FA-PKI-03 | Node certificates have a limited validity (default 90 days) and are automatically renewed before expiry; `NotBefore` is backdated by 5 min (clock skew). New certificates take effect via `GetCertificate` callbacks on new handshakes; connections have a maximum lifetime so that rotated certificates become effective. | M | P2 | Rotation in the test without interruption. (PF-11) |
| FA-PKI-04 | Certificates of removed nodes are revoked (revocation list in the Raft state, checked on every handshake). | M | P2 | A removed node can no longer connect. |
| FA-PKI-05 | CA rotation with an overlapping trust bundle is possible (documented procedure). | S | P5 | Runbook tested. |
| FA-PKI-06 | Expiry warnings for CA and node certificates as system alerts (30/7/1 days). | M | P3 | System alert in the test. |

### 6.4 Heartbeat Replication (FA-REP)

| ID | Requirement | P | Ph | Acceptance criterion |
|----|-------------|---|----|----------------------|
| FA-REP-01 **[refined]** | Heartbeats are stored with the key **(node_id, incarnation, seq)**; `seq` is strictly monotonic per incarnation. Inserts are idempotent (conflict = ignore). Heartbeat table as a normal rowid table (ADR 0013 C2). | M | P1 (schema), P2 (replication) | Duplicate delivery does not create duplicates. (PF-12) |
| FA-REP-02 | Each voter streams its own heartbeats and those received from probes to all other voters. | M | P2 | After 1 min, all voters have identical heartbeat sets (checksum per node/incarnation). |
| FA-REP-03 | Anti-entropy: voters periodically exchange, after reconnection, and on Raft events (peer reachable again), high-water marks per (node_id, incarnation) – defined as the highest `seq` up to which everything is present without gaps (from the retention horizon), not `max(seq)` (ADR 0012 B2/B6) – and request missing ranges page by page (limited page size, limited parallelism per peer). | M | P2 | After a 1 h network partition, the gap closes completely, without memory peaks > 100 MB. |
| FA-REP-07 **[new]** | The push path is best effort: failed batches are discarded, not resent; anti-entropy is authoritative and pulls all streams the peer knows about, including those of third nodes (ADR 0012 B3). | M | P2 | Test: discarded batches are fully caught up after reconnection. |
| FA-REP-04 | Backpressure: a slow peer slows neither checks nor replication to other peers. | M | P2 | Test with a throttled peer. |
| FA-REP-05 | The replication backlog per peer is measured, displayed in health/admin UI, and reported as a system alert when a threshold (default 5 min) is exceeded. | M | P3 | System alert in the test. |
| FA-REP-06 **[new]** | An unexpected incarnation change of a node (data loss) is detected and reported as a system alert; old incarnations remain valid until the retention period expires. | M | P3 | Test: delete the data directory → alert, no data loss for other nodes. (PF-12) |

### 6.5 Monitor Management (FA-MON)

| ID | Requirement | P | Ph | Acceptance criterion |
|----|-------------|---|----|----------------------|
| FA-MON-01 | CRUD for monitors with name, type, type-specific configuration, interval, timeout, retries, assignment, DOWN rule, tags, description. | M | P1 | API and UI test. |
| FA-MON-02 | Type-specific configuration is validated against the JSON schema of the checker plugin (server **and** client). | M | P1 | Invalid configuration → HTTP 422 with field errors. |
| FA-MON-03 **[refined]** | Interval ≥ 20 s (or the tenant limit); **timeout ≤ 80 % of the interval**; retries 0–10. | M | P1 | Validation in the test. (PF-15) |
| FA-MON-04 | Pause/resume; paused monitors generate no heartbeats and count as "paused" (not DOWN, not part of uptime). | M | P1 | Test. |
| FA-MON-05 | Cloning a monitor. | S | P1 | UI test. |
| FA-MON-06 | Bulk actions (pause, resume, delete, tags) via the API. | S | P4 | API test. |
| FA-MON-07 | Deletion removes the configuration immediately; associated heartbeats/rollups are deleted asynchronously. | M | P1 | Test. |

### 6.6 Checks (FA-CHK)

**General**

| ID | Requirement | P | Ph | Acceptance criterion |
|----|-------------|---|----|----------------------|
| FA-CHK-01 | Plugin interface according to concept 11.2 (`Type`, `ConfigSchema`, `Validate`, `Check`); registration at startup time; voters and probes use the same plugins. | M | P1 | A new type can be integrated without changes to the scheduler/UI (test plugin). |
| FA-CHK-02 | Every check receives a `context.Context` with a deadline; after it expires, the check is aborted and all goroutines end. | M | P1 | Goroutine leak test (`goleak`). (PF-16) |
| FA-CHK-03 **[new]** | Results contain, in addition to status/latency, an **error class** (`dns`, `connect`, `tls`, `timeout`, `http_status`, `assertion`, `internal`) and – where applicable – phase times and the resolved IP. | M | P1 | One test for each error class. (PF-14) |
| FA-CHK-04 **[new]** | All outgoing connections of the checkers run through a central dialer with a hook for SSRF protection (FA-SEC-SSRF) – already from P1, enforcement configurable. | M | P1 | Architecture test: no checker uses its own dialer. |

**HTTP(S)**

| ID | Requirement | P | Ph | Acceptance criterion |
|----|-------------|---|----|----------------------|
| FA-CHK-10 | Method, headers, body, basic/bearer auth, expected status codes as a list/ranges (`200-299,301`), keyword present/absent (optionally case-sensitive), JSON path = value, maximum response time, follow redirects yes/no with a limit (default 10). | M | P1 | Table tests against `httptest.Server`. |
| FA-CHK-11 **[new]** | Every check uses a **fresh connection** (no connection reuse between checks, no shared transports between monitors), so that failures during connection setup are not hidden. | M | P1 | Test: a server that rejects new connections is detected as DOWN. (PF-13) |
| FA-CHK-12 **[new]** | Separate timeouts for DNS/dial, TLS handshake, response header, and total duration; body reading limited to a configurable size (default 1 MiB) for the keyword/JSON check. | M | P1 | Tests for each timeout. (PF-14) |
| FA-CHK-13 **[new]** | Proxy environment variables (`HTTP_PROXY` etc.) are ignored; proxy only explicitly per monitor (S, P6). Fixed, identifiable user agent (`Pulsequorum/<version>`), overridable. | M | P1 | Test with `HTTP_PROXY` set. (PF-13) |
| FA-CHK-14 **[refined]** | TLS: verify the validity of the chain including hostname (SNI); expiry warning N days in advance (default 14) as its own status **DEGRADED**. With "Ignore certificate errors," the chain is nevertheless checked separately and the expiry date is determined. | M | P1 | Tests with expired, self-signed, and nearly expiring certificates. |
| FA-CHK-15 | IPv4/IPv6 selectable (`auto`, `ipv4`, `ipv6`). | S | P1 | Test. |
| FA-CHK-16 | HTTP monitors can send a client certificate (mTLS) if the server requests one; only to the host of the monitor URL; private key encrypted and masked (FA-SEC-SEC). | S | P6 | Tests with a server that requires client certificates; leak test (ADR 0042). |
| FA-CHK-17 **[new]** | `${{Name}}` in the body of an HTTP monitor is replaced with a secret from `bodySecrets` (at most 20, 4096 bytes each); encrypted and masked, bound to the origin of the URL, replaced in a single pass, never sent to another origin. | S | P6 | Tests for redirects, masking, and a server that returns the body (ADR 0049). |

**TCP**

| ID | Requirement | P | Ph | Acceptance criterion |
|----|-------------|---|----|----------------------|
| FA-CHK-20 | Host + port reachable, connection time measured; optionally TLS handshake. | M | P1 | Tests. |

**ICMP**

| ID | Requirement | P | Ph | Acceptance criterion |
|----|-------------|---|----|----------------------|
| FA-CHK-30 | Reachability, packet loss, RTT (min/avg/max) with a configurable packet count (default 3). | M | P1 | Test against localhost. |
| FA-CHK-31 **[new]** | ICMP mode is configurable (`unprivileged` via UDP ICMP socket, `privileged` via raw socket, `auto`) and is checked at startup. A node without working ICMP reports the **capability** `icmp=false`; ICMP monitors are not assigned to it. | M | P1 (mode), P2 (capability assignment) | Test in a container with/without `NET_RAW` or `ping_group_range`. (PF-17) |
| FA-CHK-32 | Documented container configurations for Docker, Podman rootless, Kubernetes. | M | P1 | Documentation present, manually verified. |

**DNS**

| ID | Requirement | P | Ph | Acceptance criterion |
|----|-------------|---|----|----------------------|
| FA-CHK-40 | Record types A, AAAA, CNAME, MX, TXT, NS, SOA, SRV, CAA; expected value; own resolver (IP:port) or system resolver. | M | P1 | Tests against an embedded test DNS server. |
| FA-CHK-41 **[new]** | If a response is truncated (TC bit), an automatic retry over TCP. Comparison of multiple responses is **order-independent** (set comparison), modes "contains" and "equals". | M | P1 | Tests. (PF-18) |
| FA-CHK-42 **[new]** | Own resolver also over DNS over TLS (`dot`) and DNS over HTTPS (`doh`, RFC 8484); certificate always verified, no redirects, answers up to 64 KiB. | S | P6 | Tests with local TLS servers (ADR 0049). |
| FA-CHK-42 | AD bit is shown as a detail; DNSSEC validation is not an error criterion in 1.0. | K | P6 | – |

**Push** (applies once ADR 0045 is accepted)

| ID | Requirement | P | Ph | Acceptance criterion |
|----|-------------|---|----|----------------------|
| FA-CHK-50 | Push monitor: the monitored system reports via a URL; if the report is missing for longer than the interval plus grace period, the result is DOWN. Before the first report, there is no result. | K | P6 | Table test of the deadlines, run with a real voter. |
| FA-CHK-51 | Reports are not lost during a leader election or a brief loss of quorum; a voter without a leader does not evaluate push monitors. | K | P6 | Test with a failing write and test without a leader. |
| FA-CHK-52 | The push token is stored only as a hash, displayed once, is replaceable, and does not appear in logs. All rejections are indistinguishable (404). | K | P6 | API and log test. |
| FA-CHK-53 | The Raft load caused by reports is limited independently of their number (at most one command per voter and second). | K | P6 | Test of the bundling. |

### 6.7 Scheduler and Assignment (FA-SCH)

| ID | Requirement | P | Ph | Acceptance criterion |
|----|-------------|---|----|----------------------|
| FA-SCH-01 | Each node schedules exactly the checks for which it is responsible; assignment modes `all`, `count: k`, `nodes: [...]` (E1). | M | P1 (`all` locally), P2 (all modes) | Tests with 3 nodes. |
| FA-SCH-02 | `count: k` distributes via consistent hashing (rendezvous or ring) across the **healthy, capable** nodes; on failure, the next one takes over deterministically. | M | P2 | Test: node failure → takeover within 2 intervals. |
| FA-SCH-03 **[refined]** | **Jitter also on the first run**: start times are distributed evenly across the interval (derived deterministically from the monitor ID), so that no thundering herd occurs after a start/restart. | M | P1 | Measurement: 1,000 monitors at 60 s → max. 3× average load per second. (PF-15) |
| FA-SCH-04 | A check of a monitor never runs in parallel with itself; overruns are skipped and counted. | M | P1 | Test. |
| FA-SCH-05 | Scheduling accuracy: deviation from the target time ≤ 1 s at nominal load. | M | P1 | Load test. |
| FA-SCH-06 | Configuration changes take effect within 5 s on all responsible nodes. | M | P2 | Test. |
| FA-SCH-07 | Limit of concurrent checks per node (configurable, default 256). | M | P1 | Test. |

### 6.8 Consensus Status (FA-CON)

| ID | Requirement | P | Ph | Acceptance criterion |
|----|-------------|---|----|----------------------|
| FA-CON-01 | Consensus status from the most recent heartbeats of the responsible nodes according to the DOWN rule `majority` (default), `any`, `all` (E2). | M | P3 | Table tests of all combinations. |
| FA-CON-02 | Status **PARTIAL** when some of the nodes report DOWN but the rule is not met. | M | P3 | Test. |
| FA-CON-03 **[refined]** | Retries: a monitor switches to DOWN only after `retries + 1` consecutive negative consensus evaluations (in between PENDING); return to UP after a configurable number of positive evaluations (default 1). | M | P1 (single), P3 (consensus) | Tests. (PF-20) |
| FA-CON-04 **[refined]** | **Node self-health:** A node whose own connectivity is disturbed (configurable reference targets fail, **or** the share of failed checks exceeds a threshold while peers are healthy) is marked as `unhealthy` and excluded from the evaluation. | M | P3 | Test: a node with blocked egress does not generate a DOWN alarm. (PF-19) |
| FA-CON-05 | Heartbeats older than 2 × interval count as missing; missing reports do not count as DOWN. If no responsible node reports, the status is UNKNOWN. | M | P3 | Test. |
| FA-CON-06 | Consensus evaluation takes place on the leader; the resulting `MonitorState` is written via Raft. | M | P3 | Test. |

### 6.9 Uptime, Rollups, and Retention (FA-UPT)

| ID | Requirement | P | Ph | Acceptance criterion |
|----|-------------|---|----|----------------------|
| FA-UPT-01 | Uptime % = time_UP / (total time − maintenance − unknown) × 100 for 24 h / 7 d / 30 d / 365 d, per consensus and per node. PARTIAL counts as UP by default (configurable per tenant). | M | P1 | Reference calculations in the test. |
| FA-UPT-02 **[refined]** | Times are stored as **UTC milliseconds (integer)**. Uptime per node is calculated exclusively from the ordered heartbeat stream of that node; ordering across nodes never relies on time differences between different clocks. | M | P1 | Test with simulated clock skew of 2 s. (PF-21) |
| FA-UPT-03 | Hourly and daily rollups (up/down/maint/unknown seconds, latency avg/p95) are calculated deterministically on every voter from the same data. | M | P1 | Two voters deliver identical rollups (test). |
| FA-UPT-04 | Compaction (E19, on by default, after 48 h): status changes remain exact, latencies are aggregated per minute/node/monitor (min/avg/max/p95, OK/error count). Can be switched off (`RAW_COMPACTION=false`). | M | P1 | Uptime before/after compaction identical (test). |
| FA-UPT-05 | Retention: raw data 30 d (or compacted), hourly rollups 1 year, daily rollups unlimited (E6); values configurable. | M | P1 | Test with simulated time. |
| FA-UPT-06 **[new]** | Deletions for retention run **in small batches** (default ≤ 5,000 rows per transaction) with pauses; free space is reclaimed via incremental vacuum; file size is monitored. | M | P1 | Load test: a retention run never blocks write access for > 200 ms. (PF-23, PF-24) |
| FA-UPT-07 | Unconfirmed status changes from degraded mode are re-evaluated after the quorum is restored. | M | P3 | Test. |

### 6.10 Incidents (FA-INC)

| ID | Requirement | P | Ph | Acceptance criterion |
|----|-------------|---|----|----------------------|
| FA-INC-01 | An incident begins with the switch to DOWN and ends with the return to UP; the cause (error message, affected nodes) is stored. | M | P1 | Test. |
| FA-INC-02 | Incident list per tenant, filterable by monitor and time period. | M | P1 | API/UI test. |
| FA-INC-03 | Incidents can be commented on/acknowledged. | K | P6 | – |

### 6.11 Alerting and Notifications (FA-ALR)

| ID | Requirement | P | Ph | Acceptance criterion |
|----|-------------|---|----|----------------------|
| FA-ALR-01 | Notification channels per tenant: Shoutrrr URL or generic webhook (E7); assignment channel ↔ monitor (n:m) and default channels. | M | P1 | Test. |
| FA-ALR-02 | Alerts **only on status change** (UP↔DOWN, optionally DEGRADED/PARTIAL), optionally repeated every N minutes while DOWN. | M | P1 | Test. (PF-25) |
| FA-ALR-03 **[refined]** | Dispatch via a **persistent outbox** (at-least-once): retry with exponential backoff + jitter, maximum number of attempts configurable; the alert state resides in the Raft log, a new leader continues open deliveries (deduplication via a stable alert ID = monitor + incident + transition). | M | P1 (local), P3 (cluster) | Test: leader change during dispatch → exactly one notification per transition per channel (duplicates only with unconfirmed delivery). |
| FA-ALR-04 **[new]** | Rate limit per target (token bucket); HTTP 429 with `retry_after` is respected; multiple simultaneous status changes of a tenant are bundled into one message (default window 30 s, can be switched off). | M | P3 | Test with simulated 429. (PF-26) |
| FA-ALR-05 **[new]** | Permanent errors (HTTP 401/403/404, invalid URL) are **not** retried; the channel is marked as faulty and the `tenant-admin` is informed (UI + possibly another channel). | M | P3 | Test. (PF-26) |
| FA-ALR-06 **[new]** | Flapping detection: more than N changes within window T (default 6 in 30 min) → status "flapping," individual alerts suppressed, one summary. | S | P3 | Test. |
| FA-ALR-07 **[refined]** | Webhook templates produce **valid JSON**: values are inserted JSON-encoded (no string concatenation); template functions are restricted; an invalid template is rejected when saved. `${{Name}}` inserts a secret from `templateSecrets` under the same rules (ADR 0049). | M | P1 | Test with monitor names containing `"`, `\`, and line breaks. (PF-27) |
| FA-ALR-08 | Test dispatch per channel (`POST /notifications/{id}/test`). | M | P1 | Test. |
| FA-ALR-09 | Channel URLs contain secrets: stored encrypted (FA-SEC-SEC), masked in the UI and in logs. | M | P1 | Test. |
| FA-ALR-10 | Degraded mode (E8): without a quorum, each minority partition has its reachable voter with the lowest ID send the alerts, marked "⚠ unconfirmed – cluster degraded (x/n nodes)"; local dispatch log; after the quorum returns, reconciliation and, if needed, correction ("false alarm"/"confirmed"). | M | P3 | Partition test. (PF-28) |
| FA-ALR-11 **[new]** | Every alert contains the view of the sender (number of reachable voters, reporting nodes), so that recipients can classify duplicates from several partitions. | M | P3 | Test. (PF-28) |
| FA-ALR-12 | Notification targets are subject to the same SSRF protection as checks. | M | P4 | Test. (PF-29) |
| FA-ALR-13 | Maintenance windows suppress alerts of the affected monitors. | M | P1 | Test. |

### 6.12 Maintenance Windows (FA-MNT)

| ID | Requirement | P | Ph | Acceptance criterion |
|----|-------------|---|----|----------------------|
| FA-MNT-01 | One-time and recurring maintenance windows (daily, weekly, monthly, cron expression) per tenant with time zone. | M | P1 | Tests including daylight saving time changes. |
| FA-MNT-02 | During maintenance: status MAINTENANCE, not counted in uptime, no alerts. | M | P1 | Test. |

### 6.13 Authentication and Authorization (FA-AUTH)

| ID | Requirement | P | Ph | Acceptance criterion |
|----|-------------|---|----|----------------------|
| FA-AUTH-01 | Mode `local` (default): local users with password (Argon2id, at least m=19 MiB, t=2, p=1 according to OWASP), one tenant `default`. First start: setup of the first `platform-admin` via a one-time setup link/token in the log. | M | P1 | Test; no default password. |
| FA-AUTH-02 | Local tokens: JWTs authenticated by the cluster (HMAC-SHA-256, `kid`; EdDSA below command level 18, ADR 0050), signing keys in the Raft state (encrypted), key rotation with overlap. Access token lifetime ≤ 15 min. | M | P1 | Test: a token from one voter is accepted by every other voter (P2). |
| FA-AUTH-03 | Refresh tokens are rotated on every use; reuse of an old token revokes the entire token family. | M | P1 | Test. |
| FA-AUTH-04 **[new]** | Login throttling **per account** (and additionally per IP), progressive delay, lockout with expiry; error messages do not reveal whether an account exists. | M | P1 | Test. (PF-33) |
| FA-AUTH-05 | Mode `oidc` (ADR 0027) with the profiles `generic` (any OIDC provider) and `zitadel`: the SPA uses the Authorization Code Flow with PKCE; voters validate **JWT access tokens** locally via a cached JWKS (issuer exact, `aud` = configured audience, for Zitadel the project ID, `azp`, `exp`/`nbf`, maximum lifetime, algorithm fixed; RS256, ES256, EdDSA, ML-DSA-65 or ML-DSA-87). An optional resource indicator (RFC 8707, `OIDC_RESOURCE`) is requested by the SPA (ADR 0050). Opaque tokens are rejected with a clear error message. `AUTH_MODE=zitadel` remains as an alias. | M | P4 | Test against a mock IdP; manually against Zitadel. (PF-31) |
| FA-AUTH-06 | Profile `generic`: one tenant `default`, roles from a configurable claim with optional mapping. Profile `zitadel`: tenant from the organization (`single`: only the platform organization, `multi`: assigned organizations), roles from the project role claim, valid only in the user's organization. **Authorization always checks tenant + role**, never only the audience. | M | P4 | Test: token with foreign audience/missing role/foreign organization → 401/403. (PF-31) |
| FA-AUTH-07 | IdP unreachable → existing sessions, checks, and alerts continue to run (JWKS cache in memory and as a file, refetch on unknown `kid` with rate limit). | M | P4 | Test with the IdP switched off, also after a restart. |
| FA-AUTH-08 | Migration `local` → `oidc`: data of the tenant `default` is retained; in the `zitadel` profile, `default` is assigned to the platform organization. | S | P4 | Test. |
| FA-AUTH-09 | Roles `platform-admin`, `tenant-admin`, `tenant-editor`, `tenant-viewer` (concept 12.2); enforced server-side at every endpoint. | M | P1 (local), P4 (OIDC) | Permission matrix test for all endpoints. |
| FA-AUTH-10 | API tokens (long-lived, bound to tenant and role, revocable, stored only hashed). | S | P4 | Test. |
| FA-AUTH-11 **[new]** | WebSocket authentication via a **short-lived ticket** (≤ 30 s, single use), which is obtained via HTTPS; no long-term token in the URL. Connections are closed when the session expires. | M | P1 | Test. (PF-32) |

### 6.14 Tenants (FA-TEN)

| ID | Requirement | P | Ph | Acceptance criterion |
|----|-------------|---|----|----------------------|
| FA-TEN-01 | `tenant_id` on all tenant-related data **from P1** (also in single-tenant mode). Every repository method receives the tenant ID explicitly and filters by it. | M | P1 | Automated isolation test across all repository methods. |
| FA-TEN-02 | Tenant context comes exclusively from the token, never from URL or body parameters. | M | P1 | Test: manipulated IDs of foreign tenants → 404. |
| FA-TEN-03 | Tenant management by `platform-admin`: create, lock, delete (with data deletion), plan/limits. Automatic creation on the first login of a new Zitadel organization (can be switched off; only profile `zitadel` with `OIDC_TENANCY=multi`). | M | P4 | Test. |
| FA-TEN-04 | Limits per plan: maximum monitors, shortest interval, status pages, private probes, channels; exceeding them → HTTP 403 with an understandable message. | M | P4 | Test. |
| FA-TEN-05 | WebSocket events are strictly filtered by tenant. | M | P1 | Test with two tenants. |

### 6.15 Probes (FA-PRB)

| ID | Requirement | P | Ph | Acceptance criterion |
|----|-------------|---|----|----------------------|
| FA-PRB-01 | A probe connects outbound via gRPC/mTLS to a voter from `CLUSTER_SEEDS`; failover via the voter list with backoff + jitter. | M | P5 | Test: voter failure → probe switches in < 30 s. |
| FA-PRB-02 | The probe subscribes to the monitors assigned to it (stream) and receives changes within 5 s. | M | P5 | Test. |
| FA-PRB-03 | Heartbeats are uploaded; on connection loss they are buffered locally (limited, default 24 h or 100 MB) and delivered later. | M | P5 | Test: 1 h offline → complete delivery afterwards. |
| FA-PRB-04 **[new]** | gRPC keepalive and tick monitoring for NAT paths: client ping every 30–60 s; server allows pings without active calls and with a matching minimum rate; application tick at least every 5 s and automatic failover after `PROBE_SESSION_TIMEOUT` (default 15 s); maximum connection duration limited. | M | P5 | Long-term test behind NAT (24 h). (PF-30) |
| FA-PRB-05 | Private probes (`owner_tenant_id`) check only the monitors of their tenant; registration by `tenant-admin` via join token with tenant binding. | M | P5 | Test. |
| FA-PRB-06 | Probe offline is reported as a system alert (platform) or tenant alert (private probe). | M | P5 | Test. |
| FA-PRB-07 | Probes are not Raft members and do not affect the quorum. | M | P5 | Test. |
| FA-PRB-08 **[new]** | Local target policy `PROBE_ALLOW_TARGETS` (IP/CIDR, optionally port or port range, `any`): the probe establishes connections only to recorded targets, checked against the connected IP and the port. Mandatory for private probes. Loopback, link-local, unspecified addresses, and multicast open only entries within these ranges. The cluster can neither relax the policy nor view it. (ADR 0044) | M | P5 | Tests: port and range limits, redirect and DNS rebinding to a non-recorded target, ICMP, DNS responses, startup abort without policy. |
| FA-PRB-09 **[new]** | Local restriction of HTTP methods (`PROBE_ALLOW_HTTP_METHODS`, default for private probes `GET,HEAD`) and monitor types (`PROBE_ALLOW_MONITOR_TYPES`). A violation does not establish a connection and reports `ssrf_blocked`. (ADR 0044) | M | P5 | Test. |
| FA-PRB-10 **[new]** | `PROBE_RESULT_DETAIL=minimal` reports only status, latency, error class, HTTP status code, DNS rcode, certificate expiry, and time measurements; no read values, DNS responses, certificate names, or addresses. The reduction takes place before the local buffer. (ADR 0044) | S | P5 | Test. |

### 6.16 REST API and Live Feed (FA-API)

| ID | Requirement | P | Ph | Acceptance criterion |
|----|-------------|---|----|----------------------|
| FA-API-01 | REST API according to concept chap. 14, versioned under `/api/v1`, described in `api/openapi.yaml` (OpenAPI 3.x, version according to ADR 0003) as the contract. | M | P0 (draft), P1 | Contract tests: implementation matches the specification. |
| FA-API-02 | Uniform error format (RFC 9457 Problem Details). | M | P1 | Test. |
| FA-API-03 | Pagination (cursor) for lists; time range queries for heartbeats with an upper limit on the result set. | M | P1 | Test. |
| FA-API-04 | WebSocket `/api/v1/stream`: heartbeats, status changes, node status; the client can filter by monitors. | M | P1 | Test. |
| FA-API-05 | CORS with an allow list of the frontend origins (exact origin reflection, `Vary: Origin`, never `*` with credentials). | M | P1 | Test. (PF-34) |
| FA-API-06 | Monitor types including JSON schema via `GET /api/v1/monitor-types`. Fields with `writeOnly` are secrets: responses contain `***`; on updates, `***` or an omitted field keeps the stored value (same type), an empty string removes it (ADR 0015). | M | P1 | Test. |
| FA-API-07 | Rate limiting on login and public endpoints. | M | P1 | Test. |

### 6.17 Frontend (FA-UI)

| ID | Requirement | P | Ph | Acceptance criterion |
|----|-------------|---|----|----------------------|
| FA-UI-01 | Angular SPA, one build artifact, embedded via `go:embed` in every voter. | M | P0 | `make build` produces a binary with the UI. |
| FA-UI-02 | Runtime configuration via `config.json` (node list, auth mode, issuer, client ID); the embedded variant generates it dynamically: its own `PUBLIC_URL` first, then the `public_url` of the other voters from the node register (from command level 11). External frontend via `pulsequorum frontend`, the image `pulsequorum-web`, or the static archive; there, `config.json` (`FRONTEND_NODES`) is the only source of trust (ADR 0036). | M | P0 (base), P5 (external) | Test. |
| FA-UI-03 | Client failover: health check of all nodes at startup (healthy = 200, not `degraded`, not `stale`), selection of the fastest healthy node with 20 % tolerance, switch on network error, timeout, 502/503/504; automatic retry only for GET/HEAD/PUT/DELETE and for POST/PATCH with `Idempotency-Key`, never for auth paths and `/me/password`. Reloading the node list from `/api/v1/cluster/nodes` (public, rate-limited) may only restrict the configured list (ADR 0036). | M | P5 | E2E test with a stopped voter. |
| FA-UI-04 | Tenant views: dashboard, monitor detail (consensus + status/latency per node, uptime bars, charts), monitor editor (dynamically generated from the JSON schema), notifications, maintenance windows, incidents, tenant settings, private probes. | M | P1 (core), P4/P5 (rest) | E2E tests. |
| FA-UI-05 | Platform admin `/admin` as a lazily loaded area with a route guard (convenience only; enforcement is server-side): cluster, join tokens, tenants, system alerts (E21). | M | P2 (cluster), P4 (tenants) | E2E test. |
| FA-UI-06 | Live updates via WebSocket with automatic reconnect (backoff + jitter) and resynchronization. | M | P1 | Test. |
| FA-UI-07 | Forms for common Shoutrrr services (email, Telegram, Discord, Slack, ntfy, Gotify, Teams, Matrix, Pushover), expert input of the URL. | S | P1 | UI test. |
| FA-UI-08 | Light/dark mode, responsive down to 360 px width. | S | P1 | Visual test. |
| FA-UI-09 | Multilingual support prepared (i18n), delivered: German, English. | S | P1 | – |

### 6.18 Self-Monitoring and Operations (FA-OBS)

| ID | Requirement | P | Ph | Acceptance criterion |
|----|-------------|---|----|----------------------|
| FA-OBS-01 | System alerts to the platform-wide admin channel: voter/probe offline, quorum lost/restored, replication backlog, clock deviation > 2 s, disk space low (< 15 %), WAL file > 512 MB, Raft replication state `stale`, certificate expiry, incarnation change, deviating FSM fingerprint. | M | P3 | Test per alarm. |
| FA-OBS-02 | Prometheus metrics under `/metrics` (optional, can be switched off, separately securable): checks/s, check duration, running checks, Raft status, replication backlog, DB/WAL size, outbox length. | S | P3 | Test. |
| FA-OBS-03 | Backup: consistent export (configuration + optionally measurement data with a time window) via the API (platform admin with session only) and CLI, state as of the read index. Format `age(gzip(NDJSON))` with header and footer (sets, SHA-256); encryption is mandatory (age recipient, passphrase only in the CLI); data keys are wrapped with the key of the file; the master key is not needed for the restore. Export and restore are recorded in the audit log. Restore only into a fresh cluster (sole member, no business data, no earlier restore); each voter imports measurement data itself (leader automatically, otherwise `admin restore-metrics`). Runbook `docs/operations/backup.md` (ADR 0038). | S | P5 | Restore test with a multi-node cluster (follower join, fingerprints, restart). |
| FA-OBS-04 | CLI subcommands in the binary (e.g. `pulsequorum admin …`) for recovery tasks (peers override, admin password reset). | S | P2 | Runbook test. |

### 6.19 Status Pages (FA-STP, Phase 6)

| ID | Requirement | P | Ph | Acceptance criterion |
|----|-------------|---|----|----------------------|
| FA-STP-01 | Public status pages per tenant with selection of monitors, groups, incidents, own domain. | K | P6 | – |

---

## 7. Product Data

### 7.1 Data Classes

| Class | Content | Mechanism | Consistency | Without quorum |
|-------|---------|-----------|-------------|----------------|
| A | Tenants, monitors, channels, users, maintenance windows, nodes, MonitorState, incidents, alert outbox state, keys, join tokens, request dedup | Raft → SQLite | strong | read-only |
| B | Heartbeats, compacted latencies, rollups | append-only per node, replicated asynchronously; rollups calculated deterministically locally | eventual, conflict-free | writable |

### 7.2 Data Model (Logical)

Based on concept 6.5, with the following **refinements**:

- `Heartbeat(node_id, incarnation, seq, tenant_id, monitor_id, ts_ms, status, latency_ms, error_class, message, details_json)` – primary key `(node_id, incarnation, seq)`; indexes `(monitor_id, ts_ms)` and `(ts_ms)`.
- `Node(id, name, role, incarnation, region, labels, capabilities_json, owner_tenant_id?, advertise_addr, version, last_seen_ms)`.
- `RequestDedup(request_id, applied_index, result_json)` – part of the FSM.
- `AlertOutbox(id, tenant_id, alert_key, channel_id, payload, attempts, next_attempt_ms, state)`.
- `SigningKey(kid, alg, public_key, private_key_enc, created_ms, retired_ms?)`.
- `SecretKey(key_id, wrapped_dek, created_ms, retired_ms?)` – data key, wrapped with the master key (FA-SEC-SEC).
- `LatencyMinute(monitor_id, node_id, minute_ms, min, avg, max, p95, ok_count, err_count)` – result of the compaction.
- Timestamps everywhere `INTEGER` UTC milliseconds; booleans `INTEGER 0/1`; no engine-specific types in shared paths (portability SQLite/PostgreSQL).

### 7.3 Retention

| Data | Retention | Configurable |
|------|-----------|--------------|
| Raw heartbeats | 48 h in full, then compacted up to 30 d | yes |
| Status changes | 30 d exact (afterwards contained in incidents/rollups) | yes |
| Hourly rollups | 1 year | yes |
| Daily rollups | unlimited | yes |
| Incidents | unlimited | yes |
| Audit log | 1 year | yes |

### 7.4 Audit Log

| ID | Requirement | P | Ph |
|----|-------------|---|----|
| FA-DAT-01 | All write actions (who, when, tenant, object, action, without secrets) are recorded in the audit log (data class A) and viewable for `tenant-admin`/`platform-admin`. | S | P4 |

---

## 8. Non-Functional Requirements

### 8.1 Performance Efficiency

| ID | Requirement | P | Ph |
|----|-------------|---|----|
| NFA-PERF-01 | 1,000 monitors at 60 s (or 300 at 20 s) on one voter with 2 vCPU / 1 GB RAM at < 50 % CPU on average. | M | P1 |
| NFA-PERF-02 | RAM consumption of a voter at nominal load < 512 MB; of a probe with 100 monitors < 64 MB. | M | P1/P5 |
| NFA-PERF-03 | API p95 < 200 ms for the monitor list (1,000 entries incl. status) and uptime queries up to 365 d (from rollups). | M | P1 |
| NFA-PERF-04 | A status change appears in the UI ≤ 2 s after commit. | M | P1 |
| NFA-PERF-05 | Replication backlog in normal operation < 5 s. | M | P2 |
| NFA-PERF-06 | Start of a voter (until ready) < 10 s with 1,000 monitors and 30 d of data. | S | P2 |
| NFA-PERF-07 | Container image < 40 MB, static binary without CGO. | M | P0 |

### 8.2 Reliability and Availability

| ID | Requirement | P | Ph |
|----|-------------|---|----|
| NFA-REL-01 | With n voters, ⌊(n−1)/2⌋ may fail without loss of checks, alerts, read or write access. | M | P2 |
| NFA-REL-02 | New leader after leader failure < 10 s (with latency ≤ 100 ms between voters). | M | P2 |
| NFA-REL-03 | Alert latency: a DOWN alert is sent at the latest `(retries + 1) × interval + 30 s` after the actual outage. | M | P3 |
| NFA-REL-04 | No loss of confirmed configuration changes (Raft commit) when a minority fails. | M | P2 |
| NFA-REL-05 | No loss of heartbeats that at least one surviving voter has received. | M | P2 |
| NFA-REL-06 | Loss of quorum: continue measuring, reading, and sending unconfirmed alerts; automatic convergence after return without manual intervention. | M | P3 |
| NFA-REL-07 | A crash (kill -9) of a node never leads to a damaged database. | M | P1 |

### 8.3 Security

| ID | Requirement | P | Ph |
|----|-------------|---|----|
| NFA-SEC-01 | mTLS for all inter-node communication (FA-PKI); TLS 1.3 with hybrid key exchange (elliptic curve and ML-KEM), without classical fallback (ADR 0048). | M | P2 |
| NFA-SEC-02 | Strict tenant separation (FA-TEN-01/02), secured by automated isolation tests in CI. | M | P1 |
| **FA-SEC-SSRF** **[refined]** | SSRF protection for checks, DNS resolvers, and notification targets: check of the **actually connected IP at dial time** (`net.Dialer.Control`), so that DNS rebinding and redirects are covered. Blocked ranges (fixed list; the protection can be switched via `SSRF_PROTECTION` and is on by default in multi-tenant operation on public nodes, ADR 0030): loopback, RFC 1918, link-local including cloud metadata (169.254.169.254), CGNAT 100.64/10, ULA fc00::/7, unspecified, multicast, broadcast, as well as IPv6 embeddings of IPv4 (`::ffff:0:0/96`, `64:ff9b::/96`, `2002::/16`, `::/96`). Non-canonical IP notations (octal, hex, decimal, abbreviated) and IPv6 zones are always rejected when saving; IP literals in blocked ranges are likewise rejected when the protection is active; names are checked only when the connection is established. DNS checks with A/AAAA responses in blocked ranges fail with `ssrf_blocked` when the protection is active, without showing the responses; other record types then need a public resolver (monitor or `DNS_PUBLIC_RESOLVER`, ADR 0049). Private probes of a tenant are exempt. | M | P4 (enforcement), P1 (hook) |
| **FA-SEC-SEC** **[refined]** | Secrets (channel URLs, webhook headers, signing keys, credentials, and private keys of client certificates in monitor configurations = fields with `writeOnly` in the type schema, ADR 0015) are stored with **envelope encryption**: AES-256-GCM with a random nonce, data key (DEK) per rotation epoch, wrapped with a master key (KEK) that is **not** stored in the database (env/file/KMS). Every ciphertext carries a `key_id`; context (table + object ID) as additional data. Rotation via Raft with background re-encryption. | M | P1 |
| NFA-SEC-03 | Passwords: Argon2id according to OWASP; no plaintext password in logs, API responses, or the Raft log. | M | P1 |
| NFA-SEC-04 | Tokens in the SPA **only in memory**, not in `localStorage`; refresh mechanism according to the ADR. | M | P1 |
| NFA-SEC-05 | Security headers: CSP without `unsafe-eval`, `X-Content-Type-Options`, `Referrer-Policy`, `frame-ancestors 'none'`. | M | P1 |
| NFA-SEC-06 | Dependencies: `govulncheck` and `npm audit` in CI; critical findings block releases. | M | P0 |
| NFA-SEC-07 | The container runs as `nonroot`, read-only root file system possible, only `NET_RAW` as an additional capability (optional). | M | P1 |
| NFA-SEC-08 | Threat model (STRIDE) per phase with security-relevant changes, stored under `docs/security/`. | S | P2 |

### 8.4 Maintainability

| ID | Requirement | P | Ph |
|----|-------------|---|----|
| NFA-MNT-01 | Test coverage Go ≥ 70 % overall, ≥ 85 % for `aggregator`, `cluster`, `auth`, `store`; frontend ≥ 60 %. | M | P1 |
| NFA-MNT-02 | `go vet`, `gofmt`, `golangci-lint`, `eslint`, `prettier` in CI without findings. | M | P0 |
| NFA-MNT-03 | The API contract (OpenAPI) and Protobuf are the only source for interface types; generated code is checked for currency in CI. | M | P1 |
| NFA-MNT-04 | Schema changes only via versioned migrations, expand/contract for rolling updates (no renaming or deletion in the same release). | M | P1 |
| NFA-MNT-05 | Architecture decisions documented as ADRs (see CLAUDE.md). | M | P0 |

### 8.5 Portability and Compatibility

| ID | Requirement | P | Ph |
|----|-------------|---|----|
| NFA-PORT-01 | Multi-architecture image (amd64, arm64) in GHCR. | M | P0 |
| NFA-PORT-02 | Runs under Docker, Podman (rootless), Kubernetes; Compose examples for single, cluster, probe. | M | P1 (single), P2/P5 |
| NFA-PORT-03 | Storage backend exchangeable via the repository interface (`embedded`, `postgres`); shared integration test suite for both. | M | P1 (interface), P5 (Postgres) |
| NFA-PORT-04 | Upgrade path: every minor version can be reached from the previous minor version via rolling update. | M | P2 |

### 8.6 Usability and Accessibility

| ID | Requirement | P | Ph |
|----|-------------|---|----|
| NFA-USE-01 | Single-node setup with one Compose file in < 5 min. | M | P1 |
| NFA-USE-02 | Accessibility according to WCAG 2.2 AA for the tenant views (status never conveyed by color alone). | S | P1 |
| NFA-USE-03 | Understandable error messages with recommended actions (e.g. ICMP mode, Zitadel token type). | M | P1 |

---

## 9. Interfaces

### 9.1 REST API

Contract: `api/openapi.yaml` (OpenAPI 3.x, see ADR 0003). Endpoints according to concept chap. 14, supplemented by:

```
GET    /healthz | /readyz                     # Liveness / Readiness
POST   /api/v1/stream/ticket                  # short-lived WebSocket ticket (FA-AUTH-11)
GET    /api/v1/incidents/{id}
GET    /api/v1/audit                          # P4
CRUD   /api/v1/api-tokens                     # P4
POST   /api/v1/admin/tenants/{id}/suspend     # P4
```

### 9.2 WebSocket

`WS /api/v1/stream?ticket=…` – messages as JSON with `type` (`heartbeat`, `state`, `node`, `incident`) and content filtered by `tenant_id`. Ticket single-use, valid for ≤ 30 s.

### 9.3 Inter-Node (gRPC, Port 9443)

Protobuf definitions in `proto/`:
- `ClusterService` – join, leave, Raft transport (or Raft over its own stream, according to the ADR), write forwarding.
- `ReplicationService` – `StreamHeartbeats`, `GetWatermarks`, `FetchRange`.
- `ProbeService` – `Subscribe` (monitor assignments), `UploadHeartbeats`.

### 9.4 Notifications

- Shoutrrr URLs (library `nicholas-fedor/shoutrrr`, version pinned).
- Generic webhook: HTTP POST, JSON from a template, freely definable headers (encrypted), timeout 10 s.

### 9.5 Configuration (Environment Variables, Excerpt)

| Variable | Default | Meaning |
|----------|---------|---------|
| `NODE_NAME` | hostname | Display name |
| `NODE_ROLE` | `voter` | `voter` \| `probe` |
| `NODE_REGION` | empty | Optional region label (max. 64 bytes, ADR 0034) |
| `NODE_LABELS` | empty | Optional labels `key=value,key2=value2` (max. 32 pairs, ADR 0034) |
| `DATA_DIR` | `/data` | Data directory |
| `HTTP_ADDR` | `:8080` | API/UI (probe: only `/healthz` and `/readyz`) |
| `CLUSTER_ADDR` | `:9443` | Cluster port |
| `PUBLIC_URL` | – | Public URL of the voter; as an origin without path (https, http only for loopback) also an entry in the node register for client failover (ADR 0036) |
| `CLUSTER_ADVERTISE` | `<NODE_NAME>:<cluster port>` | Stable cluster address (DNS:port) |
| `RAFT_TIMEOUT` | `1s` | Raft heartbeat and election timeout (ADR 0012 A6) |
| `CLUSTER_JOIN` / `CLUSTER_SEEDS` | – | Join (voter) / seeds (probe) |
| `CLUSTER_JOIN_TOKEN` / `JOIN_TOKEN` / `JOIN_TOKEN_FILE` | – | One-time join token (file preferred) |
| `PROBE_BUFFER_MAX_AGE` | `24h` | Maximum buffer duration of unconfirmed probe heartbeats (ADR 0034) |
| `PROBE_BUFFER_MAX_BYTES` | `100MiB` | Maximum buffer size of `metrics.db` on a probe (ADR 0034) |
| `PROBE_ACK_RETAIN` | `10m` | Retention of confirmed probe heartbeats before deletion (ADR 0034) |
| `PROBE_SESSION_TIMEOUT` | `15s` | Absence of voter ticks until automatic failover (ADR 0034) |
| `PROBE_OFFLINE_ALERT` | `5m` | Delay until the system/tenant alert when a probe goes offline (`0` = off, ADR 0035) |
| `AUTH_MODE` | `local` | `local` \| `zitadel` |
| `AUTH_COOKIE_DOMAIN` | – | Domain of the refresh cookie (empty = this host only, ADR 0008) |
| `ZITADEL_ISSUER` / `ZITADEL_AUDIENCE` | – | OIDC |
| `STORAGE_BACKEND` | `embedded` | `embedded` \| `postgres` |
| `DATABASE_URL` | – | PostgreSQL |
| `MASTER_KEY_FILE` / `MASTER_KEY` | – | KEK for secrets (mandatory from P1; can be generated on first start) |
| `MASTER_KEY_PREVIOUS_FILE` / `MASTER_KEY_PREVIOUS` | – | KEK that is being replaced, only during a rotation (ADR 0049) |
| `RAW_COMPACTION` | `true` | Compaction |
| `RETENTION_RAW_DAYS` | `30` | Retention of heartbeats and latency minutes in days (at least 3) |
| `RETENTION_HOURLY_DAYS` | `365` | Retention of hourly rollups in days |
| `RETENTION_DAILY_DAYS` | `0` | Retention of daily rollups in days (`0` = unlimited) |
| `ALERT_MAX_ATTEMPTS` | `10` | Maximum delivery attempts per alert and channel (FA-ALR-03) |
| `SELF_CHECK_TARGETS` | empty | Reference targets of node self-health, comma-separated (`host:port` for TCP, `https://…` for HTTP HEAD); empty = signal disabled (FA-CON-04, ADR 0022) |
| `SELF_HEALTH_FAIL_RATIO` | `0.5` | Threshold of the deviation rate from which a node is considered disturbed (FA-CON-04, ADR 0022) |
| `DEGRADED_AFTER` | `15s` | Duration without a known leader after which a voter enters degraded mode and sends unconfirmed alerts; `0` disables sending in degraded mode (FA-ALR-10, ADR 0024) |
| `ICMP_MODE` | `auto` | `auto` \| `privileged` \| `unprivileged` \| `off` |
| `SSRF_PROTECTION` | `auto` | `off` \| `on` \| `auto` (on in Zitadel mode) |
| `DNS_PUBLIC_RESOLVER` | `https://cloudflare-dns.com/dns-query,https://dns.google/dns-query,1.1.1.1,8.8.8.8` | Comma-separated public resolvers (IP, `udp://`, `tcp://`, `tls://`, `https://`) for DNS checks other than A/AAAA with active SSRF protection, or `off` to disable (ADR 0049) |
| `CORS_ORIGINS` | – | Additional allowed frontend origins; the `public_url` of all voters are automatically allowed (ADR 0036) |
| `FRONTEND_NODES` | – | Only `pulsequorum frontend` and `pulsequorum-web`: comma-separated voter origins for `config.json` and CSP (mandatory, ADR 0036) |
| `FRONTEND_LISTEN` | `:8080` | Only `pulsequorum frontend`: listen address |
| `FRONTEND_TLS_CERT` / `FRONTEND_TLS_KEY` | – | Only `pulsequorum frontend`: TLS files (both or neither) |
| `FRONTEND_HSTS` | `auto` | `auto` (on with TLS) \| `on` \| `off` |
| `OIDC_CLIENT_ID` | – | Only external frontend: client ID of the SPA at the IdP (voter: first entry of `OIDC_CLIENT_IDS`) |
| `LOG_LEVEL` / `LOG_FORMAT` | `info` / `json` | Logging |
| `METRICS_ADDR` | empty | Separate listener for `/metrics` (Prometheus), `host:port`; empty = off (FA-OBS-02, ADR 0025) |
| `METRICS_TOKEN` / `METRICS_TOKEN_FILE` | – | Bearer token for `/metrics`; do not set together (FA-OBS-02, ADR 0025) |
| `REPLICATION_LAG_ALERT` | `5m` | Replication backlog from which a system alert is triggered (FA-REP-05, ADR 0025) |
| `CLOCK_SKEW_ALERT` | `2s` | Clock deviation between voters from which a system alert is triggered (FA-OBS-01, ADR 0025) |
| `DISK_FREE_ALERT` | `0.15` | Share of free storage in the data directory below which a system alert is triggered (FA-OBS-01, ADR 0025) |
| `WAL_SIZE_ALERT` | `512MiB` | WAL size of a database from which a system alert is triggered; units `B`, `KiB`, `MiB`, `GiB` (FA-OBS-01, ADR 0025) |

---

## 10. User Interface

- **Navigation:** Dashboard · Monitors · Incidents · Maintenance · Notification channels · Settings; `/admin` only for `platform-admin`.
- **Dashboard:** list/tiles with consensus status, uptime 24 h, response time, status per node as compact dots; filter by tags/status; search.
- **Monitor detail:** status history (bars), latency chart per node (ECharts), uptime figures, incidents, last errors with error class.
- **Monitor editor:** generated from the JSON schema, with a preview "test now" (one-time check on the selected node).
- **Status display:** UP, DOWN, DEGRADED, PARTIAL, PENDING, MAINTENANCE, PAUSED, UNKNOWN – each with color **and** symbol/text.
- **Cluster view (admin):** nodes with role, leader, quorum, version, backlog, clock deviation, capabilities; create join token; remove node with quorum warning.

---

## 11. Constraints

### 11.1 License and Law

| ID | Requirement | P | Ph |
|----|-------------|---|----|
| RB-LIC-01 | License AGPLv3 + commercial license (E18). SPDX header in every source file (variant `AGPL-3.0-only` or `-or-later` according to the ADR). | M | P0 |
| RB-LIC-02 | External contributions only with a **CLA** (not DCO – DCO does not allow relicensing); CLA Assistant or similar in GitHub; have the text reviewed by a lawyer. | M | before the first external contribution |
| RB-LIC-03 | License check of all Go and npm dependencies in CI against an allow list (MIT, BSD-2/3, Apache-2.0, ISC, MPL-2.0); other licenses only according to an ADR. | M | P0 |
| RB-LIC-04 | AGPL §13: the UI contains a link to the source code of the running version. | M | P1 |
| RB-LIC-05 | `THIRD_PARTY_NOTICES` is generated during the build and delivered. | M | P1 |

### 11.2 Data Protection (GDPR)

- Personal data: email/name of users, IP addresses in logs/audit. Minimization, documented retention, deletion when a tenant is deleted.
- Monitored targets and responses can contain personal data → response bodies are not stored, only the result and a shortened error message (≤ 1 KB).
- For commercial operation: data processing agreement (DPA) template and TOMs (outside the software scope).

### 11.3 Technical Specifications

Go (current stable version, currently 1.27), Angular 22 (current major version), hashicorp/raft, SQLite (pure Go), gRPC, Shoutrrr, Zitadel; details and alternatives in ADRs.

---

## 12. Risks and Pitfalls

Result of the research (Oct. 2026). Each row names the problem, its significance for Pulsequorum, and the requirement derived from it. Sources in chap. 16.

### 12.1 Cluster and Raft

| ID | Pitfall | Impact | Measure |
|----|---------|--------|---------|
| PF-01 | `BootstrapCluster` may only be called "at the beginning of time"; re-bootstrapping after a restore/restart leads to errors or split clusters. | Two clusters with the same name, data loss. | FA-CLU-02 |
| PF-02 | Membership changes: known safety flaw with parallel single-server changes across term boundaries; `AddVoter` only on the leader. | Non-overlapping quorums → split brain. | FA-CLU-03, FA-CLU-04 (serialized, non-voter first, then promotion) |
| PF-03 | Raft stores addresses; changing container IPs lead to orphaned peers and loss of quorum (known Consul problems). | Cluster falls apart after restarts. | FA-NODE-03, FA-CLU-10 (stable IDs, DNS addresses) |
| PF-04 | `Apply` timeout only limits the waiting time; with `ErrLeadershipLost` the result is unclear. | Duplicate objects on client retry. | FA-CLU-06 (request ID + dedup in FSM) |
| PF-05 | FSM must be deterministic. | Diverging databases per voter. | FA-CLU-07 + determinism test |
| PF-06 | Automatic removal of "dead" voters shifts quorums; recovery after quorum loss requires a manual peers override and can lose data. | Data loss, split brain. | FA-CLU-08, FA-OBS-04 (runbook + CLI) |
| PF-07 | Node ID derived from IP/hostname. | Identity conflicts after a move. | FA-NODE-03 |
| PF-08 | Restoring large snapshots takes time; if the leader overtakes the follower within the `TrailingLogs` window, the follower gets into a snapshot loop. A snapshot made by file copy of a running SQLite DB is inconsistent. | Follower never catches up. | FA-CLU-09 (only class A in the snapshot, backup API, `TrailingLogs` sized) |
| PF-09 | Mixed versions during rolling updates (new Raft commands that old nodes do not know). | FSM errors on old nodes. | FA-CLU-12 (feature gates), NFA-MNT-04 |
| PF-10 | Join without CA pinning = trust on first use; intercepted tokens. | Foreign node in the cluster. | FA-PKI-02 (CA fingerprint in token, single use, TTL, hashed) |
| PF-11 | Certificate rotation only takes effect on new handshakes; clock skew makes valid certificates "not yet valid." | Connection aborts, outage after expiry. | FA-PKI-03 (callbacks, max connection age, backdating), FA-NODE-06 |
| PF-30 | NAT gateways and firewalls silently drop long-lived gRPC streams without TCP RST/FIN after inactivity. | Silently hanging probe streams without configuration updates or measurement upload. | FA-PRB-04 (gRPC keepalive 30 s, 5-s application tick, `PROBE_SESSION_TIMEOUT` 15 s, automatic voter failover) |

### 12.2 Replication and Time

| ID | Pitfall | Impact | Measure |
|----|---------|--------|---------|
| PF-12 | Sequence numbers start again at 1 after data loss/restore; peers discard new data as duplicates. | Silent data loss. | FA-REP-01 (incarnation in the key), FA-REP-06 |
| PF-21 | Wall clocks of different nodes deviate and jump with NTP corrections. | Wrong uptime, wrong order. | FA-UPT-02 (order per node via seq; UTC ms), FA-OBS-01 (skew alert) |

### 12.3 Checks

| ID | Pitfall | Impact | Measure |
|----|---------|--------|---------|
| PF-13 | Keep-alive/connection reuse hides outages (existing connection responds, new ones fail); HTTP/2 keeps dead connections alive; `HTTP_PROXY` silently redirects checks. | False-positive UP reports. | FA-CHK-11, FA-CHK-13 |
| PF-14 | A global `Client.Timeout` does not distinguish phases; without an error class it is unclear whether the target or the checker is disturbed (frequent Uptime Kuma complaint "timeout exceeded" with a reachable page). | Undiagnosable false alarms. | FA-CHK-03, FA-CHK-12 |
| PF-15 | Thundering herd: all monitors start at the same time; timeout ≥ interval creates overlapping checks. | Load peaks, self-DoS, false alarms. | FA-SCH-03, FA-SCH-04, FA-MON-03 |
| PF-16 | Goroutine leaks in checks without context cancellation. | Memory growth over days. | FA-CHK-02 |
| PF-17 | ICMP in containers: the unprivileged mode needs `net.ipv4.ping_group_range`, the privileged mode raw sockets/`NET_RAW`; `nonroot` + `NET_RAW` is not sufficient without an effective capability; Gatus had exactly this error. | ICMP monitors always DOWN. | FA-CHK-31, FA-CHK-32, FA-NODE-06 |
| PF-18 | DNS: truncated UDP responses (TC bit), TCP/53 blocked, order of multiple responses varies. | False DNS errors. | FA-CHK-41 |
| PF-19 | A node's own network outage looks like the outage of all targets. | Mass false alarm (Uptime Kuma issue "false DOWN on local connection loss"). | FA-CON-04 |
| PF-20 | Without confirmation logic, single packet losses generate alarms. | Alarm fatigue. | FA-CON-03, majority rule |

### 12.4 Storage (SQLite)

| ID | Pitfall | Impact | Measure |
|----|---------|--------|---------|
| PF-22 | `SQLITE_BUSY` with several writing connections from the `database/sql` pool; pragmas in the DSN are silently ignored on typos (then no WAL, `busy_timeout=0`). | Sporadic write errors under load (Uptime Kuma 2.x also affected). | Storage ADR: **one** write connection (`_txlock=immediate`) + separate read pool; batch inserts; FA-NODE-06 (verify pragmas at startup) |
| PF-23 | Deleted data does not shrink the file (`auto_vacuum=NONE`); `auto_vacuum` can only be set before the tables are created. Uptime Kuma: databases of many GB, slow dashboards from ~500 monitors due to full scans. | Full disks, slow UI. | First migration sets `auto_vacuum=INCREMENTAL`; FA-UPT-06; rollups instead of raw data scans (NFA-PERF-03) |
| PF-24 | WAL grows without limit (checkpoint starvation) with long-open read transactions; large `DELETE`s keep the writer busy for a long time. | Disk and latency problems. | Short read transactions (no open cursors across streams), read pool of `metrics.db` limited to 4 connections, `journal_size_limit`, `wal_checkpoint(TRUNCATE)` every 60 s, WAL size as a metric with system alert from 512 MB; FA-UPT-06. Confirmed in the spike: under continuous load the WAL grew to 1.3–4.1 GB (ADR 0013 C4) |
| PF-35 | `sqlc` generates separate packages and types per engine; queries must be maintained twice for SQLite and PostgreSQL. | Double effort, semantic deviations. | Storage ADR: portable SQL (integer timestamps, 0/1 booleans), repository interface, **shared integration test suite** for both backends (NFA-PORT-03); PostgreSQL only in P5 |
| PF-36 | `synchronous=NORMAL` in WAL mode can lose the last transactions in a power failure. | Loss of the most recent heartbeats. | Acceptable for class B (replicas on other voters); the Raft log itself fsyncs. |

### 12.5 Notifications

| ID | Pitfall | Impact | Measure |
|----|---------|--------|---------|
| PF-25 | Alert per failed check → alert flood. | Channels unusable. | FA-ALR-02, FA-ALR-06 |
| PF-26 | Rate limits (Telegram ~1 message/s per chat, 20/min in groups; Discord: 10,000 invalid requests in 10 min → Cloudflare block of the IP). | A blocked platform IP affects all tenants. | FA-ALR-04, FA-ALR-05 |
| PF-27 | `text/template` escapes nothing; `html/template` does not escape for JSON. | Broken or manipulated webhook JSON. | FA-ALR-07 |
| PF-28 | "Lowest ID alerts" applies per minority partition → duplicates across several partitions; the minority often has the network problem itself. | Duplicate/misleading alerts. | FA-ALR-10, FA-ALR-11 |
| PF-29 | Notification URLs are user-defined → SSRF via webhooks. | Access to internal services. | FA-ALR-12, FA-SEC-SSRF |
| PF-37 | Shoutrrr fork `nicholas-fedor/shoutrrr` (MIT) is maintained, but is a one-person project. | Maintenance outage. | Pin version, encapsulate the dependency behind its own interface, webhook as fallback. |

### 12.6 Security, Auth, Frontend

| ID | Pitfall | Impact | Measure |
|----|---------|--------|---------|
| PF-29a | SSRF check only when parsing (TOCTOU/DNS rebinding), IPv4-in-IPv6 embeddings and non-canonical IP notations bypass filters (several CVEs in 2025/26 in known projects). | Access to metadata endpoints/internal networks. | FA-SEC-SSRF (dial-time check, complete range list, fuzz tests) |
| PF-31 | Zitadel issues **opaque** access tokens by default; only JWTs can be validated locally. Clients can request arbitrary audience scopes → audience alone is not authorization. | Login does not work or privilege escalation. | FA-AUTH-05, FA-AUTH-06, documentation on the Zitadel setup |
| PF-32 | Browsers cannot set an `Authorization` header for WebSockets; tokens in the URL end up in proxy logs. | Token leak. | FA-AUTH-11 |
| PF-33 | Login throttling per IP only can be bypassed with distributed attacks. | Credential stuffing. | FA-AUTH-04 |
| PF-34 | Cookies are bound to one host → sessions do not survive client failover between voters; `localStorage` tokens are susceptible to XSS. | Failover forces a new login or insecure storage. | NFA-SEC-04 (bearer in memory), ADR Auth (refresh strategy), FA-API-05 |
| PF-38 | `go:embed` fails if the directory is empty or contains only dot files; build order frontend → backend. | Broken CI builds. | Placeholder `index.html` in the repo, `make build` enforces the order. |
| PF-39 | Wrong cache headers: a cached `index.html` loads outdated bundles after an update. | UI errors after updates. | `index.html` `no-cache`, hashed assets `immutable`; SPA fallback not for `/api/*`. |
| PF-40 | Zoneless Angular: callbacks outside Angular (WebSocket) update the view only via signals. | "Hanging" live view. | Live data exclusively via signals. |

### 12.7 License and Project

| ID | Pitfall | Impact | Measure |
|----|---------|--------|---------|
| PF-41 | DCO is not sufficient for dual licensing; without a CLA, third-party contributions cannot be relicensed. | Commercial license legally vulnerable. | RB-LIC-02 |
| PF-42 | Incompatible licenses of transitive dependencies. | Legal risk for both licenses. | RB-LIC-03 |
| PF-43 | Uptime Kuma lacks multi-location checks, HA, API, role model, PostgreSQL – the most requested features. | Opportunity for differentiation, but also expectations. | Already covered by Z-M-02/03/06/09, FA-API, Z-S-01. |

### 12.8 Project Risks

| ID | Risk | Probability | Impact | Measure |
|----|------|-------------|--------|---------|
| R-01 | Complexity of the cluster layer exceeds the effort estimate | high | high | Raft spike in P0, single node first (P1), chaos tests early |
| R-02 | Getting up to speed in Go | medium | medium | Entry via HTTP checker (concept 18.3), reviews |
| R-03 | Duplicate storage backends tie up capacity | medium | medium | PostgreSQL only in P5, shared test suite |
| R-04 | Zitadel changes (claims, token type) | low | medium | Encapsulation in `auth`, integration test against a Zitadel container |
| R-05 | Project name/brand collides | medium | medium | Name check before the first public release |

---

## 13. Quality Assurance and Acceptance

### 13.1 Test Strategy

| Level | Content | Tool |
|-------|---------|------|
| Unit | Checkers, consensus rules, uptime calculation, scheduler jitter, templates, SSRF filter (incl. fuzzing) | `go test`, `testing/fuzz`, Vitest |
| Integration | Repository against SQLite (and PostgreSQL from P5) with a shared suite; tenant isolation; API contract against OpenAPI | `go test`, Testcontainers |
| Determinism | Raft log replay on two FSMs → identical dump; rollups on two voters identical | `go test` |
| Cluster/Chaos | 3/5 voters + probes in containers: node kill, partition (2\|1), latency, delete data directory, rolling update, recovery runbook; clock skew as an integration test with a clock offset per node, because containers share the host's wall clock (ADR 0020) | `test/chaos` (Podman/Docker, sidecar with iptables/netem), `go test` |
| E2E | Core flows in the SPA, client failover | Playwright |
| Load | 1,000 monitors, 20 s intervals, retention run | own load generator + target mock |
| Security | `govulncheck`, `npm audit`, license check, permission matrix test | CI |

### 13.2 Acceptance Scenarios (Excerpt)

| ID | Scenario | Expectation |
|----|----------|-------------|
| AS-01 | Start a single node via Compose, set up admin, create HTTP monitor, switch off target | DOWN alert via ntfy within `(retries+1) × interval + 30 s`, incident created, uptime < 100 % |
| AS-02 | Let two further voters join | Cluster with 3 voters, no interruption, all voters show identical data |
| AS-03 | Kill the leader hard | New leader < 10 s, no duplicate or lost alert |
| AS-04 | Partition 2\|1, target fails | Majority alerts confirmed, minority "unconfirmed"; after healing, correction/confirmation and identical data |
| AS-05 | Node with blocked egress | no DOWN alarm for targets, system alert "Node unhealthy" |
| AS-06 | Two tenants via Zitadel, tenant A tries to read/change a monitor of B (ID manipulation) | 404, no data leak in API and WebSocket |
| AS-07 | Tenant creates HTTP monitor on `http://169.254.169.254/` or, via DNS rebinding, on 127.0.0.1 | rejected or DOWN with error class `ssrf_blocked` |
| AS-08 | Probe behind NAT for 24 h, 1 h connection loss | all heartbeats delivered afterwards, no duplicates |
| AS-09 | Rolling update of all voters to a new minor version | no interruption of checks and alerts |
| AS-10 | 30 days of data with 1,000 monitors, retention run | storage ≤ 4 GB per voter (compaction on), API p95 < 200 ms |

### 13.3 Definition of Done (per Work Package)

- Requirements of the package met, acceptance criteria present as automated tests (where possible).
- Lint and tests green, coverage targets not undershot.
- OpenAPI/Proto updated, documentation (README/operations) updated.
- Roadmap status updated, commit(s) according to CLAUDE.md.
- For major changes: ADR in status Accepted.

---

## 14. Open Points

The following points are decided via ADRs (see [docs/adr/](adr/)):

| # | Question | Target ADR |
|---|----------|------------|
| O-01 | Raft log store: `raft-boltdb` (mature) vs. `raft-wal` (experimental) | ADR Consensus |
| O-02 | Raft transport: own TCP transport with mTLS vs. Raft over a gRPC stream (one port) | ADR Inter-node |
| O-03 | Code generation for the API: `oapi-codegen` (chi, strict server) vs. `ogen`; Angular client generator | ADR API contract |
| O-04 | Refresh strategy for local tokens during client failover (cookie per node vs. refresh token in memory + new login on reload vs. shared parent domain) | ADR Auth local |
| O-05 | Distribution of the master key (KEK) to all voters | ADR Secrets (P1) |
| O-06 | SPDX variant `AGPL-3.0-only` vs. `-or-later` | ADR License |
| O-07 | SQLite driver: `modernc.org/sqlite` vs. `ncruces/go-sqlite3` (both CGO-free); own benchmark | ADR Storage |
| O-08 | Final project name | decided 2026-11-20: Pulsequorum (ADR 0041) |

---

## 15. Glossary

For the terms node, voter, probe, leader, tenant, monitor, heartbeat, consensus status: see concept chap. 2. Additionally:

| Term | Meaning |
|------|---------|
| **Incarnation** | Random ID of a node's life cycle; changes when the data directory is newly created. |
| **High-water mark** | Highest gap-free received `seq` per (node, incarnation). |
| **Anti-entropy** | Periodic reconciliation to close replication gaps. |
| **Quorum** | Majority of the configured voters (⌊n/2⌋ + 1). |
| **Degraded mode** | Operation without quorum: measuring, reading, sending unconfirmed alerts. |
| **Capability** | Ability of a node (e.g. `icmp`, `ipv6`), basis of the assignment. |
| **Outbox** | Persistent queue of pending notifications. |
| **KEK / DEK** | Key-encryption key (master key) / data-encryption key. |
| **SSRF** | Server-side request forgery: misuse of the server for requests to internal targets. |

---

## 16. Sources

Research October 2026 (selection; details in the respective ADRs).

**Raft / Cluster**
- hashicorp/raft (MPL-2.0, v1.8.0): https://github.com/hashicorp/raft, https://pkg.go.dev/github.com/hashicorp/raft
- raft-wal (experimental): https://github.com/hashicorp/raft-wal
- Membership-change bug (raft-dev, 2015): https://groups.google.com/g/raft-dev/c/t4xj6dJTP6E
- Nomad/Vault outage recovery: https://developer.hashicorp.com/nomad/tutorials/archive/outage-recovery, https://developer.hashicorp.com/vault/tutorials/raft/raft-lost-quorum
- Consul IP changes: https://discuss.hashicorp.com/t/understanding-node-ip-changes-for-a-raft-cluster/56854
- rqlite 8.0 / 9.2 (snapshots, restarts): https://philipotoole.com/rqlite-8-0-large-dataset-support-and-core-feature-upgrades/, https://rqlite.io/docs/guides/backup/
- gRPC keepalive: https://grpc.io/docs/guides/keepalive/
- K3s join token with CA hash: https://docs.k3s.io/cli/token
- Go monotonic time: https://go.googlesource.com/proposal/+/refs/heads/master/design/12914-monotonic.md

**Storage**
- modernc.org/sqlite: https://pkg.go.dev/modernc.org/sqlite
- go-sqlite-bench: https://github.com/cvilsmeier/go-sqlite-bench
- SQLite WAL / pragmas: https://sqlite.org/wal.html, https://sqlite.org/pragma.html
- Uptime Kuma performance (#4747): https://github.com/louislam/uptime-kuma/issues/4747
- sqlc configuration (multiple engines): https://docs.sqlc.dev/en/latest/reference/config.html
- goose: https://github.com/pressly/goose

**Checks / Alerting / SSRF**
- Go net/http timeouts: https://blog.cloudflare.com/the-complete-guide-to-golang-net-http-timeouts
- golang/go#39752, #36026 (connection reuse): https://golang.org/issue/39752, https://github.com/golang/go/issues/36026
- pro-bing: https://github.com/prometheus-community/pro-bing; Gatus ICMP issue: https://github.com/TwiN/gatus/issues/697
- Go DNS TC/TCP: https://golang.org/issue/64896
- SSRF / safeurl: https://blog.doyensec.com/2022/12/13/safeurl.html
- Telegram bot limits: https://core.telegram.org/bots/faq; Discord rate limits: https://docs.discord.com/developers/topics/rate-limits
- nicholas-fedor/shoutrrr: https://github.com/nicholas-fedor/shoutrrr

**Frontend / Auth / License**
- Angular releases: https://angular.dev/reference/releases
- Go embed: https://pkg.go.dev/embed
- OWASP Password Storage / Authentication / Session Management Cheat Sheets: https://cheatsheetseries.owasp.org/
- Zitadel scopes / token type: https://zitadel.com/docs/apis/openidoauth/scopes, https://zitadel.com/docs/guides/manage/console/applications
- angular-auth-oidc-client: https://github.com/damienbod/angular-auth-oidc-client
- oapi-codegen: https://github.com/oapi-codegen/oapi-codegen; ogen: https://github.com/ogen-go/ogen
- CLA Assistant: https://github.com/cla-assistant/cla-assistant
