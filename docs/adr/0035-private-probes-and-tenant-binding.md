# ADR 0035: Private Probes, Tenant Binding and Probe Alerts

|                 |                                                                                                                                                                                                                                                                                                                                                                     |
|-----------------|---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| **Status** | Accepted |
| **Date**        | 2026-11-19                                                                                                                                                                                                                                                                                                                                                          |
| **Decider**     | Project owner                                                                                                                                                                                                                                                                                                                                                            |
| **References**  | FA-PRB-05, FA-PRB-06, FA-PKI-02/04, FA-TEN-04, FA-SEC-SSRF, FA-OBS-01, FA-UI-04/05, AS-06, PF-10; concept 7.1 (private probes), E11, E21; ADR 0006, ADR 0015, ADR 0017, ADR 0018, ADR 0023 (`channel_failed`), ADR 0025 (system alerts), ADR 0029 (limits, deletion), ADR 0030 Section 5 (requirement for private probes), ADR 0031 (audit), ADR 0034 (probe protocol) |

## Context

A tenant should be able to operate its own probes in its network to check internal services (concept 7.1). These
**private probes** (`owner_tenant_id`) may only see the monitors of their tenant and may only deliver heartbeats for them
(FA-PRB-05). They are registered by the `tenant-admin` via a join token with tenant binding. If a probe fails, the platform
reports it: as a system alert for public probes, as a tenant alert for private ones (FA-PRB-06).

Private probes shift the trust boundary. They run in networks and on hosts that the customer controls, possibly with a modified
binary. A private probe must therefore be treated as an **untrusted client** that holds a valid certificate.
It may neither receive data of other tenants nor write to foreign streams, monitors or
tenants.

**Existing**

- `pki.Identity.TenantID`: The URI SAN `uc://<cluster>/probe/<id>?tenant=<t>` allows the tenant only for the role
  `probe`.
- `clusterpki.Authority.CreateJoinToken(role, tenantID, ttl)` and `Redeem`: The identity comes from the stored
  token, not from the CSR or the request.
- FSM `PutJoinToken`: checks that the tenant exists, and allows `tenant` only for `probe`.
- API `POST /api/v1/admin/join-tokens` with optional `tenantId` (only `platform-admin`).
- Limit `maxPrivateProbes` is stored in the plan, but not enforced (ADR 0029).
- ADR 0030 Section 5 requires: A private probe belongs to exactly one tenant, checks only that tenant's monitors and uses
  its own local SSRF policy (default off). Voters and public probes never relax for tenant targets.
  Notifications always originate from voters.

**Missing**

- Registry without `owner_tenant_id` (ADR 0034 adds the column and `RegisterProbe`).
- No tenant endpoint for probes.
- No checks in the (not yet existing) probe gateway.
- No probe alerts.

## Options

### Question 1: Where is the tenant binding anchored?

**1A Only in the certificate (URI SAN)**

- Pros: Already exists. Every check has the binding without a state access. It cannot be changed afterward.
- Cons: Deleting or blocking a tenant only takes effect via the revocation list. The admin UI and assignment still need the
  binding in the registry.

**1B Only in the registry (`nodes.owner_tenant_id`)**

- Pros: Changeable, immediately visible cluster-wide.
- Cons: Every check in the gateway needs a state access. An error when registering could make a probe
  public. The certificate then says nothing about authorization.

**1C The certificate is authoritative, the registry mirrors it; the gateway requires a match**

- Pros: Double safeguard. The registry is populated only from the certificate and cannot deviate without
  the gateway rejecting the session. Deletion and blocking take effect immediately via the registry and permanently via the revocation list.
- Cons: Somewhat more check code. A binding cannot be reattached (intended: new binding = new probe).

### Question 2: Who creates probe tokens with tenant binding?

**2A Only `platform-admin` (today)**

- Cons: Misses FA-PRB-05 ("registration by `tenant-admin`").

**2B Additionally `tenant-admin` via a tenant endpoint; tenant always from the principal**

- Pros: Fulfills FA-PRB-05. The tenant cannot be manipulated, because it never comes from the body. The limit is
  enforced in the FSM.
- Cons: New endpoints and a new write path for tokens outside the admin API.

**2C The tenant's API tokens may also create probe tokens**

- Pros: Automatable (infrastructure as code).
- Cons: A token leak allows probes to be smuggled in. Token rights (ADR 0031) do not provide for this.

### Question 3: How are private probe offline alerts delivered?

**3A New command `SetProbeAlert` with tenant routing**

- State in a tenant-scoped table, outbox entries for the tenant's channels subscribed to the new event `probe_offline` (analogous to `channel_failed`, ADR 0023).
- Pros: Clean tenant boundary. The data is deleted with the tenant (ADR 0029). The `tenant-admin` gets its own view,
  without opening the `_system` area.
- Cons: New command, new table, command version.

**3B `SetSystemAlert` (kind `probe_offline`) routes to `_system` or to tenant channels depending on the owner**

- Pros: One command for both cases.
- Cons: Tenant data lives in the platform-wide table `system_alerts`. For the tenant UI and deletion, this
  table must be filtered by tenant, and the `_system` protection from ADR 0025 is weakened. A different meaning of
  the same payload per owner violates the spirit of ADR 0018.

**3C Show private probes only in the UI, without notification**

- Cons: Misses FA-PRB-06.

### Question 4: SSRF policy for private probes

**4A Local on the probe, default off (ADR 0030 Section 5), check on save relaxed when only private probes
of the tenant are assigned**

- Pros: Fulfills the actual purpose (internal targets). Voters and public probes keep their enforcement at connection setup, regardless of this.
- Cons: The check on save depends on the assignment. That is more validation logic.

**4B Local off, but no relaxation on save**

- Cons: IP literals in private ranges would be rejected while protection is active. Exactly the main case (e.g.
  `http://10.0.0.5/`) would not work.

## Decision

**1C, 2B, 3A, 4A.**

### 1. Identity and binding

- **The certificate is authoritative.** `Identity.TenantID` from the URI SAN, verified during the handshake (chain, expiry,
  revocation list, cluster ID).
- **Registry:** `RegisterProbe` (ADR 0034) sets `owner_tenant_id` exclusively from the certificate of the caller, or
  from the redeemed token when joining. The FSM checks:
    - The tenant exists and is not deleted.
    - An existing entry never changes its owner (`CodeConflict`).
    - The role is `probe`.
- **Gateway at each stream start:** It rejects (`PermissionDenied`, warning log with node ID and tenant, metric
  `pulsequorum_probe_rejected_total{reason}`) if:
    - the role is not `probe`,
    - the node ID is revoked,
    - the registry entry is missing (level ≥ 10),
    - or `register.owner_tenant_id ≠ cert.TenantID` applies.

  A probe of tenant `default` in local or generic mode is an ordinary private probe of that tenant.
- A probe is **public** if and only if its certificate carries no tenant. Only the `platform-admin` creates such tokens.

### 2. Join token with tenant binding

- **New tenant endpoints**, role `tenant-admin` (tenant always from the principal, never from path or body):
    - `POST /api/v1/probes/join-tokens` `{ttlMinutes?}` → token (shown once, `Cache-Control: no-store`, never
      logged)
    - `GET /api/v1/probes` → private probes of the tenant (ID, name, region, version, health, last contact,
      buffer state; **no** addresses of other nodes)
    - `DELETE /api/v1/probes/{id}` → `RevokeNode`, only if `owner_tenant_id` = tenant, otherwise **404** (as AS-06)
    - `GET /api/v1/nodes` → nodes selectable for assignment: voters and public probes (only ID, name, region,
      capabilities) and the tenant's own private probes
- **API tokens** (ADR 0031) may not use these endpoints (2C rejected; open question F2). The FSM allows
  `PutJoinToken` with a tenant only from `USER` actors.
- **Limit `maxPrivateProbes`** (ADR 0029, 2B: FSM binding, API in advance):
    - Counted are the registered private probes of the tenant plus the open (unused, not expired) tokens of the
      tenant.
    - `PutJoinToken` with a tenant rejects with `CodeLimit` when the limit is reached → **403** with a comprehensible message.
    - `RegisterProbe` does not check the limit again, because the token has already been counted, and an existing probe would
      otherwise be locked out on a plan change. A downgrade of the plan does not remove probes.
- **Audit** (ADR 0031): `probe.token.create`, `probe.revoke`, `probe.register`. The token itself is never logged.
- The `platform-admin` keeps `POST /api/v1/admin/join-tokens` (public and bound probes, voters).

### 3. Enforcement of the tenant boundary

Each layer checks on its own. None relies on another.

| #  | Layer                        | Rule                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                      |
|----|------------------------------|---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| D1 | `scheduler.Assigner`         | A private probe is a candidate **only** for monitors with `TenantID = owner_tenant_id`. It is not a candidate for `all`/`count` (see F1), only for `nodes: [...]`. Public probes and voters follow ADR 0034 Section 7.                                                                                                                                                                                                                                                                                                                                                                                                                                                     |
| D2 | API monitor validation       | `assignment.nodes` may contain only voters, public probes and the tenant's own private probes. A foreign private probe returns **the same message** as an unknown one ("unknown node"), so there is no oracle for foreign IDs.                                                                                                                                                                                                                                                                                                                                                                                                                                              |
| D3 | Gateway `Subscribe`          | The assignment is calculated from the local state for the certificate identity and then filtered again: for a private probe, every monitor with a foreign `TenantID` is discarded (error log, metric). Blocked or deleted tenants produce an empty assignment (existing `TenantGate`).                                                                                                                                                                                                                                                                                                                                                                                   |
| D4 | Gateway `UploadHeartbeats`   | Per heartbeat: `node_id` = certificate. `tenant_id`/`monitor_id` must designate an existing monitor of the same tenant. For a private probe, `tenant_id = cert.TenantID` applies. `ts_ms` lies at most 5 min in the future (server time) and at most `PROBE_BUFFER_MAX_AGE` + 1 h in the past. Sizes as in replication. A violation of the identity or tenant rule discards **the entire batch** and ends the stream with `PermissionDenied`. Heartbeats of deleted monitors are discarded silently but still count toward the position, so that the stream does not get stuck. `lost_below` affects only the probe's own stream (ADR 0034). |
| D5 | Gateway rate limit           | Per probe at most one `Subscribe` and one upload stream (a new session replaces the old one). Per probe a token bucket for heartbeats: allowed are 2× the expected rate from the assignment, at least 10/s, plus burst for redelivery (default 2,000/s per probe, globally 20,000/s). On excess, throttling occurs (stream flow control), not discarding.                                                                                                                                                                                                                                                                                                                                    |
| D6 | Probe (convenience, not protection) | The private probe discards received monitors of other tenants and logs this.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                   |
| D7 | Consensus                    | Counts only heartbeats of assigned nodes (ADR 0021). A heartbeat that survives D4 but is not assigned does not change any status.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                     |
| D8 | Lifecycle                    | Tenant blocked → empty assignment, connection remains. Tenant deleted → `DeleteTenant` revokes all private probes of the tenant in the same FSM step (registry entry removed, `revoked_nodes`), and open tokens are deleted (ADR 0029 already names the tokens). The gateway closes running sessions when applying this.                                                                                                                                                                                                                                                                                                                                                  |
| D9 | Visibility                   | Tenant API and WebSocket never show foreign private probes, not even as reporters of a monitor (there are none, see D1). The admin API shows all probes with their owner.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                  |

**Secrets:** A private probe receives the resolved configuration (plain-text secrets, ADR 0015) only for
monitors of its tenant, and only as long as they are assigned to it. These are the tenant's own secrets.
DEKs, KEK and data of other tenants never reach a probe. `JoinResponse.kek` stays empty for probes (already the case
today).

### 4. SSRF for private probes (ADR 0030 Section 5)

- **Private probe:** uses the local variable `SSRF_PROTECTION`. For `NODE_ROLE=probe` with a tenant certificate,
  `auto` = **off** applies. `ProbeMonitor.ssrf_protection` is ignored; the customer decides in its network.
- **Public probe:** Protection applies if `ProbeMonitor.ssrf_protection` **or** the local policy requires it.
  No side can relax the protection. The voter sets the field according to its policy.
- **Check on save:** IP literals in blocked ranges are allowed while protection is active, **if**
  `assignment.mode = nodes` applies and **all** named nodes are private probes of the tenant. Otherwise the
  existing rejection applies. If the assignment changes later, the check is performed again (same validation on `PUT`).
- Voters continue to check assigned monitors with their policy when connections are set up (but because of D1/D2 they are never
  assigned such monitors at all).
- Notifications continue to originate only from voters (FA-ALR-12). A private probe sends nothing.

### 5. Probe offline alerts (FA-PRB-06)

- **Basis:** the probe health in the registry (ADR 0034 Section 7). An alert arises when a probe has been unhealthy for **
  `PROBE_OFFLINE_ALERT` (default 5 min)**. This suppresses changes caused by `MaxConnectionAge`, voter updates
  and short outages. It ends after 2 evaluations without the condition, with an all-clear (as in ADR 0025).
- **Public probe → system alert:** new kind `probe_offline` (subject: node ID) in the existing `sysalert.Collector`.
  This is possible without a new command (`SetSystemAlert`). The collector has so far evaluated only voters. It now takes up public
  probes for exactly this kind. Follow-up kinds for probes (certificate expiry from `cert_not_after_ms`, incarnation change,
  clock skew from `wall_clock_unix_ms`, buffer losses from `dropped_total`) run via the fields from ADR 0034
  Section 4, likewise as system alerts. For private probes, only the `platform-admin` sees them in the admin UI, without
  notification (see F4).
- **Private probe → tenant alert (3A):**
    - New command `SetProbeAlert{probe_id, active}` with `Command.tenant_id` = owner, minimum version **10**, only from the
      leader and only on changes.
    - The FSM checks that the owner of the probe corresponds to the tenant.
    - Table `probe_alerts(tenant_id, probe_id, active, since_ms, updated_ms)`, primary key
      `(tenant_id, probe_id)`. It is part of the fingerprint and is deleted with the tenant.
    - Outbox entries for active channels of the tenant that subscribe to the new event **`probe_offline`**.
      `alert_key = probe:<probe_id>:<since>:<active|clear>`. Payload: probe name and ID, since when, sender view
      (ADR 0024). No addresses, no error texts.
    - Throttling and bundling as in ADR 0023. For new channels, `probe_offline` is included in the default events from level 10
      (as `channel_failed`).
- **Without quorum**, no new probe alerts arise (evaluation only on the leader). Probe alerts are not monitor alerts and do
  not fall under the degraded dispatch (ADR 0024).
- Removed probes (`RevokeNode`) end an open alert silently (all-clear without notification).

### 6. UI (FA-UI-04/05)

- Tenant "Private probes": list, create token (with Compose snippet), remove, health and buffer state.
- Monitor editor: selection for `nodes` from `GET /api/v1/nodes`. Hint for internal targets: "Private probes only".
- Channel editor: event `probe_offline`.
- Admin: probes in the cluster view with owner.
- System channels: kind `probe_offline`.

### 7. Tests

- **Isolation (extension of the AS-06 driver and table tests):**
    - Tenant A lists, deletes and references private probes of B → 404 or "unknown node".
    - A probe of A never receives monitors of B in the snapshot, even after `nodes` manipulation in the Raft state (FSM fixture),
      because D3 applies independently of D1.
    - Upload with foreign `tenant_id`, foreign `node_id` or foreign `monitor_id` → `PermissionDenied`, nothing
      stored, position unchanged.
    - `lost_below` of a probe changes no foreign stream.
- **Certificate:**
    - A certificate without a tenant, or with a different tenant than in the registry, is rejected.
    - After `RevokeNode` the handshake fails, and running sessions end.
    - After `DeleteTenant`, all probes of the tenant are revoked.
- **Limit:** Token N+1 → 403. Concurrent token requests across two voters → exactly one fails (FSM).
- **SSRF:** Private probe checks `10.0.0.5` (local policy off). Public probe with `ssrf_protection=true`
  blocks despite local `off`. Saving with an IP literal: allowed only with `nodes` = exclusively the tenant's own private probes.
- **Alerts:**
    - Public offline → system channel.
    - Private offline → tenant channel with `probe_offline`, not to other tenants and not to `_system`.
    - A change caused by `MaxConnectionAge` produces no alert.
    - All-clear after return.
    - Determinism test for `SetProbeAlert`/`RegisterProbe`.

## Consequences

- **Positive:**
    - The tenant boundary is secured independently at nine points. Certificate and registry cannot drift apart unnoticed.
    - The main use case "internal targets of a customer" works despite the platform's SSRF protection.
    - Probe alerts follow the existing outbox, throttling and channel logic.
- **Negative / risks:**
    - More validation code in the gateway and in the monitor API, all security-relevant (main agent).
    - New commands (`RegisterProbe`, `SetProbeAlert`), new table and column: level 10 and feature gate.
    - A compromised private probe can deliver false results for the monitors of its tenant. That is the responsibility of the
      tenant. For other tenants, it has no effect.
    - The relaxation of the save check couples validation to the assignment. An error there could allow internal targets on
      voters. This is mitigated by the unchanged dial-time check on voters.
- **Follow-up work:**
    - OpenAPI: `/probes`, `/probes/join-tokens`, `/probes/{id}`, `/nodes`, event `probe_offline`, system alert kind
      `probe_offline`.
    - Requirements specification: FA-PRB-05 (API paths, limit counting incl. open tokens), FA-PRB-06 (threshold 5 min, event
      `probe_offline`), FA-SEC-SSRF (save check for private probes).
    - ADR 0029: counting method for `maxPrivateProbes`. ADR 0030: Section 5 implemented.
    - Operations documentation "Private probe in the customer network".

### Open questions for the project owner

- **F1 – Private probes in `all`/`count`:** Proposal: only via `nodes: [...]` (later labels). Otherwise a new
  private probe would also check all `all` monitors of the tenant and change their consensus, including public targets.
  Alternative: private probes take part in `all` and `count` of their tenant.
- **F2 – API token:** Should tenants be allowed to register private probes via API token (with new right `probes:write`)
  (automation)? Proposal: not in AP-5.2.
- **F3 – Limit counting:** Count open tokens (proposal, prevents a token stock above the limit), or only
  registered probes?
- **F4 – Platform for private probes:** Should the `platform-admin` additionally receive a system alert when a
  private probe goes offline? Proposal: no, display only. This is the customer's matter and would otherwise create alarm noise.
- **F5 – Existing channels:** Should existing tenant channels automatically subscribe to `probe_offline` (migration as
  Raft command), or only new channels? Proposal: only new ones, plus a UI hint.
- **F6 – Threshold `PROBE_OFFLINE_ALERT` = 5 min:** agreed, or configurable per tenant?

## Approval

| Date       | Status   | By     | Note                                     |
|------------|----------|--------|------------------------------------------|
| 2026-11-19 | Proposed | Claude | Preparation AP-5.2; open questions F1–F6 |
| 2026-11-20 | Accepted | Project owner | in chat; open questions as proposed |
