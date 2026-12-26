# ADR 0044: Hardening Private Probes in the Customer Network (Local Target Policy and Operating Requirements)

|                 |                                                             |
|-----------------|-------------------------------------------------------------|
| **Status**      | Accepted                                                    |
| **Date**        | 2026-11-22                                                  |
| **Decider**     | Project owner                                               |
| **References**  | FA-PRB-01..07, FA-SEC-SSRF, FA-CHK-04, FA-CHK-13, PF-29a, ADR 0030, ADR 0034, ADR 0035, ADR 0040, ADR 0042, ADR 0043 |

## Context

A private probe (ADR 0035) runs in the customer's network and executes check jobs that it receives from the cluster. ADR 0035
treats the probe, from the cluster's point of view, as an untrusted client. The reverse direction has not been regulated so far: **from the customer's point of view, the cluster is not trustworthy.** Anyone who controls a voter (platform operator, attacker after compromise) or may create monitors in the tenant (even with a stolen
API token) controls what the probe does in the customer network.

Current state:

- The local SSRF block is off by default for private probes (`SSRF_PROTECTION=auto` → off, ADR 0035 section 4).
  On save, internal targets are allowed if a monitor is assigned only to the tenant's own private probes.
- The probe thus addresses **every** reachable target via HTTP(S), TCP, DNS, and ICMP. HTTP monitors set method,
  headers, and body freely (`httpcheck.Config`), including `POST`, `PUT`, and `DELETE`. This is request forgery into the intranet.
- Results flow back: `message` (up to 1 KB) and `details_json`. A JSON path check reports the value read
  (up to 100 characters, `httpcheck.go`), a keyword check yields a yes/no oracle, DNS checks return the
  answers, TLS checks return certificate data. This makes it possible to read out contents of internal services.
- `deploy/probe/compose.yaml` sets neither a read-only file system nor `cap_drop` or
  `no-new-privileges`.

What already holds and is reused:

- `checker.Dialer` checks every connection in `net.Dialer.Control` on the actually connected IP and port, after
  DNS resolution and for every redirect hop. DNS rebinding does not get around this (FA-CHK-04, PF-29a).
- ICMP and DNS responses pass through `Dialer.Allow(ip)`. DNS responses in blocked ranges are already discarded
  today and not displayed (`dnscheck.blockedAnswer`).
- HTTP ignores proxy variables (FA-CHK-13).
- `probe.Policy` is already its own `AddressPolicy` for probes.

Private probes (AP-5.2) are not yet included in any release (last `v0.0.4`). Stricter default values therefore do not break any existing installation.

**Goal:** The customer sets **locally on the probe** what it may do in their network. The cluster can neither loosen nor bypass this boundary. Enforcement lies entirely in the probe.

## Options

### Question 1: Local Target Policy

**1A No target policy, only `SSRF_PROTECTION`**

- Pros: No effort.
- Cons: The customer has only "everything internal" or "nothing internal". The actual use case (a few internal services) forces "everything internal".

**1B Target policy `PROBE_ALLOW_TARGETS`, without specification everything is allowed (with a warning)**

- Pros: Convenient, no required field.
- Cons: Insecure default. Experience shows the warning goes unnoticed.

**1C Target policy `PROBE_ALLOW_TARGETS`, mandatory for private probes; deliberate disabling only with `any`**

- Pros: The customer must decide consciously once. `any` is visible and documented. No breakage, since not yet published.
- Cons: One additional step during setup.

### Question 2: Local Restriction of Check Types

**2A None**

- Cons: Write-capable HTTP methods with freely selectable body remain possible against internal services.

**2B `PROBE_ALLOW_HTTP_METHODS` (default for private probes `GET,HEAD`) and `PROBE_ALLOW_MONITOR_TYPES`
(default all)**

- Pros: The probe is read-only by default. Whoever needs `POST` health endpoints extends the list deliberately.
- Cons: Slightly more configuration. Monitors with other methods report a policy error on this probe.

### Question 3: Return Flow of Content

**3A Unchanged**

- Cons: Within the permitted targets, reading out via JSON path, keywords, DNS answers, and certificate data remains possible.

**3B Local switch `PROBE_RESULT_DETAIL=full|minimal`, default `full`**

- Pros: Customers with high protection needs switch to `minimal`. The probe then reports only status, latency,
  error class, HTTP status code, DNS rcode, and certificate expiry, but no read values, DNS answers,
  certificate names, addresses, or free-form error texts.
- Cons: With `minimal`, troubleshooting in the UI is harder. A yes/no oracle via keyword checks remains, because
  the status message itself is the information.

**3C Default `minimal` for private probes**

- Cons: Makes private probes considerably less useful in the normal case. The target policy from question 1 already limits the risk to targets the customer has approved.

### Question 4: Container Hardening

**4A Documentation only**

- Cons: The example is the template that customers actually operate from.

**4B Hardened `deploy/probe/compose.yaml` as the default, supplemented by documentation on egress restriction**

- Pros: The standard path is the secure one. For unsupported settings (e.g., egress), there are concrete examples.
- Cons: Must be tested with ICMP (`ping_group_range`), SQLite buffer, and healthcheck.

### Question 5: Visibility in the Cluster

**5A None**

- Cons: Tenant admins do not see why monitors on a probe fail with a policy error, nor whether a probe runs with `any`.

**5B Probe reports only the existence of a policy as a capability**

- Pros: Via the existing `Capabilities` (`[a-z0-9_-]`, already stored in the FSM): `target-policy` if
  `PROBE_ALLOW_TARGETS` is not `any`. No proto, FSM, or OpenAPI change. The list of permitted networks does not leave
  the probe.
- Cons: The UI shows only "policy active / none", not its content.

**5C Probe reports the complete policy**

- Cons: Passes the customer's internal network structure to the cluster. This is exactly what the policy is meant to limit.

## Decision

**1C, 2B, 3B, 4B, 5B.**

### 1. Target Policy `PROBE_ALLOW_TARGETS`

- **Syntax:** Comma-separated entries `IP` or `CIDR`, each optionally with `:port` or `:from-to`. IPv6 in square
  brackets, e.g., `10.20.0.0/16:443,10.30.1.5:8000-8099,[2001:db8::/48]:443,10.0.0.53:53`. Host names are not
  permitted, because the check is performed on the connected IP. The special value `any` deliberately lifts the target restriction.
  Invalid entries abort startup with exit code ≠ 0 and a message about the entry.
- **Mandatory for private probes:** If `PROBE_ALLOW_TARGETS` is empty and the probe has a tenant certificate, it does not start
  (exit code ≠ 0, message referring to `docs/operations/probe.md`). Public probes: empty means no additional restriction (as before). The variable may be set there as an additional limit.
- **Check:** A new `AddressPolicy` checks IP **and** port in `Dialer.Control`. A connection is allowed if an entry covers it **and** the existing policy (`probe.Policy`, `SSRF_PROTECTION`) allows it. The policies are combined only in a tightening way.
- **Portless checks** (`Dialer.Allow`, i.e., ICMP and DNS responses): An entry covers the IP if it contains it regardless of port. An entry with a port thus also allows ICMP to that IP.
  DNS responses outside the policy are discarded and not reported, as today for blocked ranges.
- **Always blocked ranges:** Loopback (`127.0.0.0/8`, `::1`), link-local including cloud metadata
  (`169.254.0.0/16`, `fe80::/10`), unspecified addresses, and multicast are released only by entries that lie
  entirely within that range. `any`, `0.0.0.0/0`, or `::/0` do not cover them.
- **Normalization** as in the existing `Dialer`: IPv4-mapped IPv6 is unwrapped, IPv6 zones are removed.
- **Redirects and DNS rebinding** are covered per connection via `Control`. DNS servers of a DNS check must be captured by the policy.
- **Residual risk:** Name resolution for HTTP and TCP targets via the system resolver does not pass through the `Dialer`.
  An attacker thus learns whether an internal name is resolvable, but not the address, and without a connection to the target.
  This remains and is documented.

### 2. Check Types

- `PROBE_ALLOW_HTTP_METHODS`: comma-separated, default for private probes `GET,HEAD`, for public probes all.
  `any` allows all methods.
- `PROBE_ALLOW_MONITOR_TYPES`: comma-separated from the registered types, default all.
- The probe checks both **before** execution. On violation, no connection is established.

### 3. Result Details

- `PROBE_RESULT_DETAIL=full|minimal`, default `full`.
- `minimal` reduces `message` to a fixed text per error class (e.g., `assertion failed`, `HTTP 503`) and
  `details_json` to a fixed allowlist: HTTP status code, DNS rcode, days until certificate expiry. The reduction
  happens in the probe before the buffer (`metrics.db`). What the probe never stores, it cannot transmit.

### 4. Policy Violations

- Result `DOWN` with the existing error class `ssrf_blocked` and the message `blocked by local probe policy:
  <target|method|type>`. Target IP and port do not appear in the message for private probes. No new error class,
  therefore no proto change.
- Metric `pulsequorum_probe_policy_blocked_total{reason="target|method|type"}`.
- At startup, the probe logs the effective policy locally (`info`). The entries are the customer's configuration and are logged only locally, never sent to the cluster.

### 5. Visibility

- Capability `target-policy` if `PROBE_ALLOW_TARGETS` is set and not `any`. The probe view in the UI shows
  "Target policy active" or "no target policy (`any`)".
- The cluster uses the capability **for display only**. It neither loosens nor tightens anything based on it. Enforcement remains
  solely local.

### 6. Container Hardening (`deploy/probe/compose.yaml`, `docs/operations/probe.md`)

- `read_only: true`, `tmpfs: [/tmp]`, data only in the volume `/data`.
- `cap_drop: [ALL]`, `security_opt: [no-new-privileges:true]`, `pids_limit`, existing `mem_limit`.
- ICMP continues via `net.ipv4.ping_group_range` without a capability (as today).
- `PROBE_ALLOW_TARGETS` as a required field in the example with a placeholder; `PROBE_ALLOW_HTTP_METHODS` and
  `PROBE_RESULT_DETAIL` commented.
- Docs: restrict the probe's egress to the voter ports and the permitted targets (examples for `nftables` and
  Kubernetes `NetworkPolicy`), classification of `any` and `minimal`, the residual risk of name resolution.

### 7. What Does Not Change

- No change to FSM commands (command level remains `10`), protobuf contracts, or OpenAPI.
- Check on save and `SSRF_PROTECTION` remain as in ADR 0035. The new policy applies on top of them.
- Applies to the main image with `NODE_ROLE=probe` and, if ADR 0043 is accepted, equally to `pulsequorum-probe`.

## Consequences

- **Positive:** The customer limits the probe itself to approved targets and read-only access. A compromised
  cluster or a stolen tenant token can no longer deploy the probe freely in the customer network. The standard path
  in the compose example is hardened. This is a more effective security measure for private probes than a leaner
  image (ADR 0043).
- **Negative / risks:**
  - One more required field when setting up private probes.
  - Monitors may suddenly fail after a policy change on the probe. The message must therefore clearly point to the local policy.
  - Within the approved targets, with `full` reading out via check results remains possible. This is documented;
    `minimal` is the countermeasure.
  - Name resolution via the system resolver remains a small residual risk.
- **Follow-up work:**
  - After `Accepted`: implementation as **AP-5.2c**, prioritized ahead of AP-5.2b.
  - **Security code is written by the main agent** (CLAUDE.md rule 1): parser and `AddressPolicy` of the target policy,
    linking with `probe.Policy`, check of method and type before execution, reduction for `minimal`,
    startup abort.
  - For Haiku agents: table tests (parser, IPv4-mapped, zones, boundaries of port ranges, always-blocked ranges,
    redirect to a disallowed target, DNS rebinding, ICMP, DNS responses, `minimal`), metric, capability and
    UI display, hardened compose example with a start test (including ICMP and buffer under `read_only`), docs.
  - End-to-end test with Podman without internet (as `deploy/ssrf-dev/`): permitted target UP, disallowed target,
    redirect, and `POST` with policy error.
  - Requirements specification: new requirements **FA-PRB-08** (local target policy, mandatory for private probes),
    **FA-PRB-09** (local restriction of methods and types), **FA-PRB-10** (reduced result details). Roadmap.

## Approval

| Date       | Status   | By     | Note |
|------------|----------|--------|-----------|
| 2026-11-22 | Proposed | Claude | Awaiting review by project owner |
| 2026-11-22 | Accepted | Project owner | confirmed in chat |
