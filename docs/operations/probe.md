# Probe operation

This document describes how to operate Pulsequorum nodes with the role `NODE_ROLE=probe` (requirements specification FA-PRB-01 to FA-PRB-07, ADR 0034 and ADR 0035). The details match `internal/probe`, `internal/probegw`, `internal/membership`, `internal/sysalert`, `internal/config` and `cmd/pulsequorum/probe.go`. A ready-to-use compose example is in [deploy/probe/compose.yaml](../../deploy/probe/compose.yaml).

## Probe image

Probes run in their own image `ghcr.io/joinsider/pulsequorum-probe` (ADR 0043). The binary `/pulsequorum-probe` is the entrypoint; it knows the subcommands `healthcheck` and `version` and sets `NODE_ROLE=probe` by default. With `NODE_ROLE=voter` it refuses to start.

Why a separate image:

- **Smaller:** Without the SPA, REST API, OIDC and Shoutrrr code, the image is considerably leaner.
- **Fewer findings and less frequent forced updates:** The scanner finds fewer vulnerabilities in a leaner image. As a result, probe operators need to update less often because of findings outside the probe function.
- **Honestly limited:** The code paths of Raft and bbolt are still included in the probe binary but are never executed during probe operation. This is **not a security boundary**. The effective protection is the [local policy of the probe](#local-probe-policy-adr-0044) in this document.

The main image `ghcr.io/joinsider/pulsequorum` with `NODE_ROLE=probe` still works. Existing installations do not have to be switched. The compose example [deploy/probe/compose.yaml](../../deploy/probe/compose.yaml) uses the probe image.

**Tags:** The probe image follows the tags of the main image: `X.Y.Z` (e.g. `0.0.5`) and `X.Y` (e.g. `0.0`) for versions without a suffix. The tag `latest` only exists from version `1.0.0` (ADR 0040). Until then `latest` must not be used, because it would point to breaking changes in `0.x`. For production environments a fixed `X.Y.Z` tag is recommended.

The container health check in the compose example calls `/pulsequorum-probe healthcheck`.

## Architecture & quorum neutrality

- **Pure measurement nodes:** A probe runs monitors but holds no Raft state, no `state.db`, no user or tenant data and no cluster UI (`HTTP_ADDR` serves only `/healthz` and `/readyz`).
- **Outbound mTLS:** The probe does not open a cluster port. Instead it connects outbound via gRPC/mTLS to the cluster port (`CLUSTER_ADDR`, default `:9443`) of a voter. It therefore works behind NAT and firewalls without incoming port forwarding.
- **Quorum-neutral (FA-PRB-07):** Probes appear in the admin cluster overview and in the node registry with the role `probe`, but they never count as Raft voters or non-voters. The failure of all probes affects neither the Raft leader nor the quorum; conversely, probes do not rescue a lost voter quorum.
- **Secrets only in memory:** Encrypted monitor credentials are decrypted only on the voter, during streaming, and are kept on the probe exclusively in RAM — never in `voters.json`, log output or `metrics.db`.

## First join (initial join) & persisted files

1. **Create a join token:**
   - **Public probe:** A platform administrator creates a one-time token via REST `POST /api/v1/admin/join-tokens` with `{"role": "probe"}`.
   - **Private probe (FA-PRB-05, ADR 0035):** A `tenant-admin` creates a one-time token via REST `POST /api/v1/probes/join-tokens` (or in the web UI under *Private probes*). The token is bound on the voter to the creator's own tenant (`owner_tenant_id`) (subject to the plan limit `maxPrivateProbes`).
2. **Configure the environment:**
   - `NODE_ROLE=probe`
   - `PROBE_MODE`: `private` (default) or `public` — must be set to `public` explicitly for operator-run public probes. The probe validates the certificate's tenant binding against `PROBE_MODE` before installing it on initial join and on every restart (ADR 0049).
   - `CLUSTER_SEEDS`: comma-separated addresses of one or more voters (`host:port` or `https://host:port`)
   - `PROBE_ALLOW_VOTERS` (optional): restricts learned voter failover addresses outside `CLUSTER_SEEDS` (`seeds`, comma-separated IP/CIDR entries with optional `:port`, or `any`). Enforced both before persisting `voters.json` and post-DNS at dial time (ADR 0049).
   - `JOIN_TOKEN_FILE` (preferred) or `CLUSTER_JOIN_TOKEN` / `JOIN_TOKEN` (only `JOIN_TOKEN_FILE` **or** the environment variable, never both at the same time)
   - optional `NODE_NAME`, `NODE_REGION` (max. 64 bytes), `NODE_LABELS` (`key=value,key2=value2`, max. 32 pairs)
3. **Files in `DATA_DIR` (`/data`):**
   - `node.id` – persisted UUID of the node
   - `node.key` / `node.crt` – probe certificate issued via mTLS (`Role: probe`)
   - `ca-bundle.pem` – trust anchor for the cluster CA (kept current by the voter on certificate renewal or snapshot)
   - `voters.json` – locally learned list of all known voter addresses; after the first join the probe can reach every voter, even without unchanged `CLUSTER_SEEDS`
   - `probe/revoked-voters.json` – voters that were removed from the cluster. The probe no longer connects to them, even if they still hold a valid certificate (ADR 0049)
   - `metrics.db` – local SQLite buffer with its own `incarnation` and a small cache (`ProbeMetricsCacheKiB = 2 MiB`, `ReadConns = 1`)

As soon as `node.crt` exists, a set join token is ignored at startup. Before rejoining with the same directory after a removal, `DATA_DIR` must be emptied.

## Local buffer & outage bridging

If the connection to the cluster is lost, the probe continuously buffers all check results in `metrics.db` under its own stream ID `(node_id, incarnation)` with a monotonically increasing `seq`:

| Variable | Default | Meaning |
|----------|----------|-----------|
| `PROBE_BUFFER_MAX_AGE` | `24h` | Maximum retention period of unconfirmed measurements before cleanup |
| `PROBE_BUFFER_MAX_BYTES` | `100MiB` | Maximum file size of `metrics.db` (`B`, `KiB`, `MiB`, `GiB`, `KB`, `MB`, `GB`) |
| `PROBE_ACK_RETAIN` | `10m` | Retention period of already confirmed measurements after `Ack` by the voter |

- **Discarded reporting (`lost_below`):** If unconfirmed entries must be deleted because of age or size limits, `metrics.db` logs the discarded rows (`dropped_total`) and advances `lost_below`. On reconnection the voter skips the lost gap cleanly, and the probe counts the total in the cluster overview (`probeBuffer.droppedTotal`).
- **Delivery without duplicates:** After a reconnect the upload starts at the maximum of `voterPos` (`StreamPosition`) and `minSeq - 1`, so that with normal buffering every measurement is replicated exactly once to all voters.

## Keepalive, tick monitoring & voter failover

- **gRPC keepalive:** Client ping every `30 s` (`PermitWithoutStream: true`, timeout `10 s`); the server accepts pings from `15 s` even without active RPCs. This prevents long-lived TCP connections from being silently dropped by NAT gateways.
- **Application tick & timeout:** The voter sends at least every `5 s` a `SubscribeResponse` keepalive, snapshot or delta. If no server message arrives for longer than `PROBE_SESSION_TIMEOUT` (default `15 s`), the probe aborts the session and switches to the next known voter.
- **Change of voter:** If the probe knows more than one voter, it switches to the next one about once an hour. This is how it learns that the voter it was connected to has been removed; a compromised voter would not say so itself. The switch takes less than a second, and the buffer bridges it.
- **Backoff with jitter:** After an established connection, switching to another voter starts immediately, without a pause. Only when a complete round over all voter candidates fails does an exponential full-jitter backoff (`1 s` to `30 s`) apply.

## Private probes & tenant binding (FA-PRB-05, ADR 0035)

- **Tenant binding in the PKI:** When joining with a private join token, the cluster CA writes `owner_tenant_id` binding into the client certificate and into the `nodes` registry. Private probes count toward the plan limit `maxPrivateProbes` (checked both when the token is issued and atomically during the join).
- **Strict isolation:** The voter gateway (`internal/probegw`), the scheduler (`Assigner`) and the probe runtime enforce the same tenant boundary throughout (`owner_tenant_id == monitor.tenant_id`). Private probes never receive or process monitors of other tenants; public probes do not receive foreign private monitors.
- **Monitor assignment & internal targets (SSRF):**
  - Public and own private probes can be retrieved under `GET /api/v1/monitors/assignable-nodes` and assigned to a monitor specifically with `assignment.mode = "nodes"`.
  - If an HTTP, TCP, ICMP or DNS monitor is assigned exclusively to own private probes (`assignment.mode = "nodes"`), the server relaxes the SSRF target check when saving (`POST`/`PUT`) (RFC 1918 / loopback targets allowed). On the probe itself, `SSRF_PROTECTION` (default `false` for private probes, `true` for public ones) controls the actual dialer protection.
- **Tenant administration:** `tenant-admin` users manage their private probes via `GET /api/v1/probes`, `POST /api/v1/probes/join-tokens` and `DELETE /api/v1/probes/{id}`. Open tokens of the tenant are listed with `GET /api/v1/probes/join-tokens` and revoked with `DELETE /api/v1/probes/join-tokens/{tokenId}`. The UI for this is under `/probes` (including buffer status).

## Removing a probe & revoking its certificate

- **Public probe:** A platform administrator removes it via `DELETE /api/v1/admin/nodes/{id}` or the admin cluster UI.
- **Private probe:** A `tenant-admin` removes it via `DELETE /api/v1/probes/{id}` or `/probes` (or a platform administrator via `/admin/nodes/{id}`). When a tenant is deleted (`DeleteTenant`), all of its private probes are removed automatically and their certificates are revoked.
- Probes do **not** trigger quorum warnings when they are removed.
- The cluster adds the node ID to the revocation list (`revoked_nodes`) and deletes the entry from the registry.
- The connected voter closes the active `Subscribe` stream immediately; subsequent requests are rejected with `PERMISSION_DENIED` or by the mTLS revocation.
- As soon as all known voters have confirmed the rejection, the probe process terminates with a distinct error (`ErrCertRejected` → exit code `1`), to avoid a permanent reconnect storm. To rejoin, the old `DATA_DIR` is deleted and a new join token is created.

**Removed voters and revoked serials:** A probe refuses every voter and certificate serial that the cluster has revoked (`probe/revoked-voters.json`, capped at 4,096 non-expired entries per list without evicting live revocations), and fails over to another voter. Also remove decommissioned voters from `CLUSTER_SEEDS` so a restarted probe does not dial them before learning the updated list. Voters that were removed before command level 17 are reported only to public probes, because the cluster did not record whether the removed node was a voter. Revoked certificate serials are sent without owning node IDs so private probe identities are not leaked. If a voter was compromised before that update, restart private probes with an empty `DATA_DIR` and a new join token. If all voters appear in the list by mistake, stop the probe and delete `probe/revoked-voters.json`.

A certificate renewal is accepted only if the new certificate is signed by a CA the probe already trusts and the bundle holds at most two self-signed CAs of the same cluster (following the two-phase ADR 0039 progression). A probe that was offline across the entire trust phase of a CA rotation has to join again.

## Probe offline alerts (`FA-PRB-06`)

- **Delay (`PROBE_OFFLINE_ALERT`, default `5m`):** If an already registered probe reports no heartbeat for longer than `PROBE_OFFLINE_ALERT` and has no active stream connection (`last_seen_ms` / `probe_offline`), the cluster triggers an alert (`0` disables the detection; the probe health check runs via `ProbeHealthWatcher` in the cluster).
- **Routing:**
  - **Public probes (`owner_tenant_id` empty):** The event goes as a system alert to the system channel `_system` (and to the admin system alert overview).
  - **Private probes (`owner_tenant_id` set):** The event `probe_offline` goes exclusively to the notification channels of the respective tenant (from command level `10`; enabled by default for new channels).
- When the connection is re-established or a heartbeat arrives again, the resolved recovery event (`probe_offline` with status `recovered`) is sent.

## Health, metrics & resource requirements

- **`/healthz` & `/readyz`:** Listen on `HTTP_ADDR` (default `:8080`). `/healthz` reports the process state (Docker/Compose `healthcheck` via `/pulsequorum-probe healthcheck`, which queries the same endpoint). `/readyz` returns `200 OK` only once the probe is actively connected to a voter and has received its first configuration snapshot (otherwise `503 Service Unavailable`).
- **Prometheus `/metrics`:** Optionally enabled via `METRICS_ADDR` and optionally protected with `METRICS_TOKEN` / `METRICS_TOKEN_FILE`. Voters additionally export `pulsequorum_probe_rejected_total{reason}` (among others `non_probe_role`, `revoked`, `unregistered`, `owner_mismatch`, `foreign_monitor`, `upload_identity`) for rejected probe accesses.
- **Probe policy `/metrics`:** Probes export `pulsequorum_probe_policy_blocked_total{reason}` (`target`, `method`, `type`) for checks that were blocked by the local probe policy (`PROBE_ALLOW_TARGETS`, `PROBE_ALLOW_HTTP_METHODS`, `PROBE_ALLOW_MONITOR_TYPES`).
- **Memory requirements:** Because there is no Raft, UI or state store, and the SQLite reader pool is limited (`1` reader, `2 MiB` cache), memory use in regular operation stays well below `64 MiB` RSS (NFA-PERF-02). In the compose example a tight limit (e.g. `mem_limit: 128m`) can be set.

## Local probe policy (ADR 0044)

**Why:** The probe executes what the cluster sends it. In the customer's network, however, the cluster is not trustworthy: a compromised voter or a stolen tenant token can create monitors that the probe runs inside the internal network. Therefore the customer defines **locally on the probe** which targets it may reach, which HTTP methods and check types it executes, and how many result details it reports. The cluster cannot loosen or bypass this boundary. Enforcement lies entirely in the probe. The entries never leave the probe; the cluster only sees whether a policy is active (capability `target-policy`, display "Target policy active" or "No target policy").

### Variables

| Variable | Default | Meaning |
|----------|----------|-----------|
| `PROBE_ALLOW_TARGETS` | unset; **required** for private probes | Allowed targets as comma-separated IP or CIDR entries, optionally with `:port` or `:from-to`. `any` deliberately lifts the target restriction. |
| `PROBE_ALLOW_HTTP_METHODS` | private probes: `GET,HEAD`; public probes: all | Allowed HTTP methods (`GET`, `HEAD`, `POST`, `PUT`, `PATCH`, `DELETE`, `OPTIONS`) or `any`. |
| `PROBE_ALLOW_MONITOR_TYPES` | all (`http`, `tcp`, `icmp`, `dns`) | Allowed monitor types, comma-separated. |
| `PROBE_RESULT_DETAIL` | `full` | `full` reports all result details, `minimal` reduces them (see below). |

Invalid values abort the startup with an exit code ≠ 0 and a message about the faulty entry.

### Syntax of `PROBE_ALLOW_TARGETS`

- Entries are IPv4 or IPv6 addresses or CIDR networks. Hostnames are not allowed, because the check is performed on the IP that is actually connected to.
- Optionally `:port` (a single port) or `:from-to` (a port range). IPv6 with a port is enclosed in square brackets.
- Without a port specification, an entry allows all ports. ICMP does not check a port: every entry, including one with a port, allows ICMP to the addresses of its network.
- The special value `any` is only allowed on its own. `any` lifts the target restriction, except for the always-blocked ranges listed below.

Examples:

```bash
# Internal web services in network 10.20.0.0/16 only on HTTPS, one service with a port range, IPv6 with port, DNS server
PROBE_ALLOW_TARGETS=10.20.0.0/16:443,10.30.1.5:8000-8099,[2001:db8::/48]:443,10.0.0.53:53

# All ports in network 10.0.0.0/8 (including ICMP)
PROBE_ALLOW_TARGETS=10.0.0.0/8

# Deliberately without a target restriction (only for probes that are meant to check freely)
PROBE_ALLOW_TARGETS=any

# Check health endpoints via POST and allow only HTTP and DNS monitors
PROBE_ALLOW_HTTP_METHODS=GET,HEAD,POST
PROBE_ALLOW_MONITOR_TYPES=http,dns

# Report only reduced result details
PROBE_RESULT_DETAIL=minimal
```

**DNS servers:** The DNS servers of a DNS check must be covered by `PROBE_ALLOW_TARGETS`. If a response contains addresses outside the policy, the check fails with `ssrf_blocked`, without reporting the addresses.

### Always blocked ranges

The following ranges are opened only by an entry that lies **entirely** within them (e.g. `169.254.169.254/32:80`). `any`, `0.0.0.0/0` and `::/0` do not open them:

| Range | Meaning |
|---------|-----------|
| `0.0.0.0/8`, `::/128` | unspecified addresses |
| `127.0.0.0/8`, `::1/128` | loopback |
| `169.254.0.0/16`, `fe80::/10` | link-local, including cloud metadata (`169.254.169.254`) |
| `224.0.0.0/4`, `ff00::/8` | multicast |
| `255.255.255.255/32` | broadcast |

### Behavior on violation

- The result is `DOWN` with the error class `ssrf_blocked` and the message `blocked by local probe policy: target`, `method` or `type`. On private probes, the target IP and port do not appear in the message.
- For a forbidden method or type, the check does not start at all. A forbidden target is rejected when the connection is established, before any connection is made.
- The counter `pulsequorum_probe_policy_blocked_total{reason="target|method|type"}` counts the violations.
- At startup the probe logs the effective policy locally (`probe local policy`, level `info`).
- Monitors that are no longer allowed after a policy change fail on this probe. The message then names the local policy as the cause. Adjust the policy and restart the probe.

### Start without a target policy (private probes)

If a private probe has a tenant certificate but `PROBE_ALLOW_TARGETS` is not set, it terminates after joining with an error that refers to this documentation. The certificate is kept. After setting the variable (or `any`, deliberately), a restart is sufficient; rejoining is not necessary.

### Minimal result mode (`PROBE_RESULT_DETAIL=minimal`)

The probe reports only:

- Status, latency, error class, timings
- HTTP status code or DNS rcode
- Time of the certificate expiry
- ICMP packet and RTT statistics

Not reported are read values (JSON path), DNS responses, certificate names, addresses and free-text error messages. The probe reduces the data before the buffer (`metrics.db`); what it does not store, it cannot transmit.

**Trade-off:** Troubleshooting in the UI becomes harder, because the cause of an error no longer appears in the text. A keyword check remains a yes/no oracle, because the status itself carries the information. `minimal` is intended mainly for customers with high protection requirements.

### Residual risk

- **Name resolution:** HTTP and TCP targets with hostnames are resolved via the probe's system resolver. This resolution does not go through the target policy. An attacker can therefore learn whether an internal name is resolvable, but not its address, and thus does not reach a connection to the target. Anyone who wants to exclude this must block DNS for the probe except for the internal resolver, or use IP addresses.
- **Contents of allowed targets:** Within the allowed targets, the mode `full` can expose content via JSON path checks, DNS responses and certificate data. `minimal` helps against this.
- **`any`:** With `any` the target restriction is lifted. The probe can then reach all targets outside the always-blocked ranges. This setting belongs only on probes that are deliberately meant to check freely.

### Container hardening in the compose example

[deploy/probe/compose.yaml](../../deploy/probe/compose.yaml) is hardened:

- `read_only: true`: The root filesystem is read-only. The following remain writable: `/data` (volume `probe-data`, with `node.id`, certificates, `voters.json` and `metrics.db`) and `/tmp` (`tmpfs`) for SQLite helper files.
- `cap_drop: [ALL]`: No Linux capabilities. ICMP runs via unprivileged ping sockets (`net.ipv4.ping_group_range`, see [ICMP monitors in the container](icmp.md)).
- `security_opt: [no-new-privileges:true]`: Processes cannot gain additional privileges.
- `pids_limit: 128` and `mem_limit: 128m` limit processes and memory.
- `PROBE_ALLOW_TARGETS` is set as a required field with a placeholder. `PROBE_ALLOW_HTTP_METHODS`, `PROBE_ALLOW_MONITOR_TYPES` and `PROBE_RESULT_DETAIL` are commented out with their default values.

With `read_only`, changes to the compose example must be checked: all write accesses of the probe must lie under `/data` or `/tmp`.

### Limit egress

The target policy works inside the probe. In addition, the network egress of the probe container should be limited to the targets that are actually needed. If the probe itself is compromised, its local policy no longer applies. The firewall then remains as a second layer.

#### nftables (Docker host)

The example allows outgoing traffic from the probe container only to the voter ports `9443` of the specified voters and to the allowed target networks. Everything else is dropped. Addresses and networks must be adapted.

```nft
table inet pulsequorum_probe {
  set probe_addr { type ipv4_addr; elements = { 172.20.0.10 } }
  set voters { type ipv4_addr; elements = { 203.0.113.10, 203.0.113.11 } }
  set targets { type ipv4_addr; flags interval; elements = { 10.20.0.0/16, 10.0.0.53 } }

  # Priority -10: these rules run before Docker's own forward rules.
  chain egress {
    type filter hook forward priority -10; policy accept;

    ip saddr @probe_addr ip daddr @voters tcp dport 9443 accept
    ip saddr @probe_addr ip daddr @targets accept
    ip saddr @probe_addr drop
  }
}
```

Notes:

- The network rules are coarser than `PROBE_ALLOW_TARGETS` (all ports in the target network). The probe checks ports and methods itself; the firewall is the second layer.
- Name resolution via the system resolver requires egress to the DNS server. The resolver must therefore be reachable via `targets` or via a rule of its own.
- The rule applies to the container's IP in the Docker network (`172.20.0.10` in the example). With a fixed address in your own network, the set can be kept stable.

#### Kubernetes NetworkPolicy

The policy allows egress to the voters on port `9443`, to an allowed target network on port `443`, and DNS. Ingress is not restricted, because the probe does not accept incoming connections. Namespace, labels and CIDRs must be adapted.

```yaml
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: pulsequorum-probe-egress
  namespace: pulsequorum
spec:
  podSelector:
    matchLabels:
      app: pulsequorum-probe
  policyTypes:
    - Egress
  egress:
    # Voter gateway (gRPC/mTLS)
    - to:
        - ipBlock:
            cidr: 203.0.113.10/32
        - ipBlock:
            cidr: 203.0.113.11/32
      ports:
        - protocol: TCP
          port: 9443
    # Allowed target network (example: HTTPS in network 10.20.0.0/16)
    - to:
        - ipBlock:
            cidr: 10.20.0.0/16
      ports:
        - protocol: TCP
          port: 443
    # DNS in the cluster (kube-dns / CoreDNS)
    - to:
        - namespaceSelector: {}
          podSelector:
            matchLabels:
              k8s-app: kube-dns
      ports:
        - protocol: UDP
          port: 53
        - protocol: TCP
          port: 53
```

Notes:

- NetworkPolicies distinguish only TCP, UDP and SCTP. ICMP cannot be allowed specifically with them. A `to` entry without `ports` allows all protocols, including ICMP, for the CIDR; restricting the targets is then done by the probe's target policy.
- The policy takes effect only if the CNI supports NetworkPolicies.
