# ADR 0030: SSRF enforcement: range lists, check on save, DNS answers

|                 |                                                                                                                |
|-----------------|----------------------------------------------------------------------------------------------------------------|
| **Status**      | Accepted                                                                                                       |
| **Date**        | 2026-11-18                                                                                                     |
| **Decider**     | Project owner                                                                                                  |
| **References**  | FA-SEC-SSRF, FA-ALR-12, FA-CHK-04, PF-29, PF-29a, AS-07; ADR 0014 (notifications), ADR 0022 (self-check)       |

## Context

Since P1, all outgoing connections of the checkers, the notifications and the self-check run through `checker.Dialer` (FA-CHK-04). The policy `BlockPrivate` checks, in `net.Dialer.Control`, the IP to which the socket actually connects. This covers DNS rebinding and redirects (PF-29a). `SSRF_PROTECTION=auto|on|off` switches it; `auto` is on in the Zitadel profile. ICMP checks the resolved address before sending, DNS checks send a resolver set by the tenant through the policy, webhooks and Shoutrrr services with `HTTPClientSetter` or `DialContextSetter` use the dialer, and other services are rejected while protection is active (ADR 0014).

During the review for AP-4.3, these gaps against FA-SEC-SSRF came to light:

1. **Zoned IPv6 addresses** (`[::1%lo0]`, `[fe80::1%eth0]`) bypassed every range, because `netip.Prefix.Contains` never matches them. Fixed as a bugfix without an ADR (`fix(checker): block zoned IPv6 addresses…`), together with the range `::ffff:0:0:0/96` (IPv4-translated).
2. **Ranges are fixed.** Operators can neither block additional targets (e.g. the public addresses of their own nodes) nor release individual internal targets without switching the protection off entirely. The requirements specification calls the ranges "configurable"; it is open whether that means lists or only switching on and off.
3. **Non-canonical IP notations** (`0x7f.1`, `2130706433`, `0177.0.0.1`, `127.1`) are not rejected on save. The Go resolver treats them as names, the cgo resolver (`getaddrinfo`, `inet_aton`) as IPs. The dial-time check catches both, but FA-SEC-SSRF requires rejection, and the tenant sees the error only at the DOWN check.
4. **IP literals in blocked ranges** (`http://169.254.169.254/`) are stored and only become DOWN at the check. AS-07 allows "rejected or DOWN"; a rejection on save is clearer.
5. **DNS checks as a leak.** A DNS check via the system resolver can resolve internal names (Docker services, split horizon, `metadata.google.internal`) and shows the answers in message and details. A tenant can thus map the operator's internal network without ever establishing a connection.
6. **Shoutrrr:** ADR 0014 requires a test per service that it really uses the dialer. There is only the check of the interfaces, and no test that attempts a real connection to a blocked address.
7. **Private probes** are exempt according to FA-SEC-SSRF, but they exist only with AP-5.2.

The direction questions were decided in the chat on 2026-11-18: 1A, 2B, 3B (see options).

## Options

### Question 1: Configurable ranges

**1A Fixed list.** Only the list from FA-SEC-SSRF. ← chosen

- Pros: Nothing to misconfigure.
- Cons: Own public node addresses remain reachable; internal targets on a public node only work with `SSRF_PROTECTION=off` for all tenants.

**1B Only additional blocks (`SSRF_DENY_CIDRS`).**

- Pros: Can only tighten the protection.
- Cons: As 1A for internal targets.

**1C Blocks and exemptions (`SSRF_DENY_CIDRS`, `SSRF_ALLOW_CIDRS`).**

- Pros: Operators block their own addresses and release individual internal networks in a targeted way instead of switching the protection off.
- Cons: An exemption applies to all tenants of the node. A misconfiguration opens internal networks; therefore hard limits (see decision).

### Question 2: Check on save

**2A Only at dial.** Unchanged; everything is only flagged `ssrf_blocked` at the check.

- Pros: No new code.
- Cons: The requirements specification's demand to "reject non-canonical notations" is only indirectly met; poor feedback.

**2B Additionally on save.** ← chosen

- Pros: Clear 422 message at the field; no dependence on which resolver interprets a notation how.
- Cons: Saving and dialing must use the same policy; names remain a dial-time question (they can change at any time).

### Question 3: DNS answers when protection is active

**3A Unchanged.** Answers are displayed, never contacted.

- Pros: DNS checks on internal names keep working.
- Cons: Leak of internal names and addresses to tenants.

**3B Blocked answers make the check `ssrf_blocked`.** ← chosen

- Pros: No tenant learns internal addresses; same result as an HTTP check on the name.
- Cons: DNS checks on names that deliberately resolve to private addresses do not work while protection is active (for that there is `SSRF_PROTECTION=off` in single-operator mode, or later private probes).

## Decision

### 1. Fixed range list (1A)

- The blocked ranges are the fixed list from FA-SEC-SSRF in `checker.BlockPrivate`, supplemented by `::ffff:0:0:0/96`. There are no variables for additional blocks or exemptions.
- **Interpretation of the requirements specification:** "Blocked ranges (configurable …)" in FA-SEC-SSRF means switching the protection on and off via `SSRF_PROTECTION` (`auto|on|off`), not individual ranges. The requirements specification is clarified in this sense.
- **Rationale:** Anyone who self-hosts runs a tenant in local or generic mode. There the protection with `auto` is off, so internal targets work anyway. In multi-tenant operation, an exemption would apply to all tenants of a node and would open exactly what the protection guards against. Internal targets of a tenant belong on its private probes (AP-5.2). Without lists there is nothing to misconfigure.
- **What 1A does not cover:** Public addresses that the own infrastructure trusts by source IP (the public IPs of the own nodes, services at the host with an IP allow list) remain reachable for checks. Countermeasures lie with operations and go into the operations documentation: never secure services solely via source IP (token or mTLS, as with Raft/gRPC), bind metrics only to private interfaces or protect them with `METRICS_TOKEN`, and filter the outgoing traffic of the nodes at network level (host firewall, security groups).
- **Extensible later:** An additional block list (`SSRF_DENY_CIDRS`) can be added as an optional variable without breaking changes, if operations need it. An allow list only with a new ADR.
- `GetStatus` reports whether the protection is on at the node; if voters differ, the cluster view shows it. A separate system alert for this is not part of this ADR.
- The setting remains local per node (environment variable), not in the Raft state: it is operator configuration, and a tenant must never be able to change it.

### 2. Check on save (2B)

A function `checker.ValidateHost(host string, policy AddressPolicy) error` (main agent) checks targets on save:

- **Always** (also with `SSRF_PROTECTION=off`): A host whose last label consists only of digits or begins with `0x` must be a canonical IPv4 address per `netip.ParseAddr` (four decimal parts, no leading zeros). Otherwise 422 "non-canonical IP address notation". This follows the WHATWG rule "ends in a number" that all browsers use. IPv6 literals must parse with `netip.ParseAddr`; **zones** (`%eth0`) are always rejected.
- **With protection active:** An IP literal that the policy blocks is rejected with 422 and the reason (e.g. "link-local / cloud metadata").
- Names are **not** resolved on save: the result would already be outdated at the next check, and resolving on save would confirm even internal names (question 3). They remain for the dial-time check.
- All fields that contain a target are affected: HTTP URL, TCP and ICMP host, DNS resolver, webhook URL and the host of the Shoutrrr URL (insofar as the service contacts a host from the URL). The DNS query name is not a target and remains free.
- Existing monitors and channels are not rewritten retroactively. The check applies at the next save; until then the dial-time check catches them.
- The API uses the policy of the node that accepts the request. If protection is not set equally on all voters, a target may be accepted on one node and blocked at the check on another; the display from section 1 shows this.

### 3. DNS answers (3B)

If protection is on, the DNS checker checks every A and AAAA answer (including those resolved through CNAME chains) with the policy, regardless of which resolver was asked. If an answer is blocked, the result is DOWN with error class `ssrf_blocked`; message and details then contain **no** answers, only the reason without the address ("answer in a blocked range: private"). Other types (TXT, MX, NS, …) remain unchanged; MX and NS targets are names, not addresses.

### 4. Shoutrrr services

One test per Shoutrrr service that `Validate` allows while protection is active: URL to a local listener (127.0.0.1 or a name that resolves there), sending with `BlockPrivate`; expected are `ErrSSRFBlocked` and **no** accepted connection at the listener. Services with a fixed target (e.g. Telegram) are tested via a redirected resolver, or are excluded with a justification. A service that fails the test goes onto a block list in `internal/alert` and, while protection is active, is rejected like a service without setter.

### 5. Private probes

The exemption for private probes (FA-SEC-SSRF) is implemented only with AP-5.2. Requirement for the ADR there: A private probe belongs to exactly one tenant, checks only that tenant's monitors and uses its own local policy (default off). Voters and public probes never use a relaxed policy for tenant targets. Notifications always originate from voters and always are subject to their policy (FA-ALR-12).

### 6. Tests

- Table tests for the policy, lists and boundaries, `ValidateHost` with all notations from PF-29a.
- Fuzz tests: `ValidateHost` against a reference parser (every host interpretable as IPv4 is canonical or rejected); policy over random IPv4/IPv6 with zone and embedding (verdict equal to the normalized form); parser of the CIDR lists.
- End to end (AS-07): HTTP monitor on `http://169.254.169.254/` (422), on a name that resolves to 127.0.0.1 (DOWN, `ssrf_blocked`), redirect from a public test server to an internal target (DOWN), webhook on 127.0.0.1 (422) or by name (delivery fails permanently), DNS check on an internal name (DOWN without address).

## Consequences

- Positive: FA-SEC-SSRF and FA-ALR-12 fully implemented; nothing to misconfigure in the range list; no internal addresses in DNS results; errors shown at the field instead of only at the check.
- Negative / risks: The application does not block public targets that the own infrastructure trusts by source IP; operations must secure this (see section 1). In multi-tenant operation there is no way until AP-5.2 to check individual internal targets. A protection setting that differs between the voters leads to inconsistent results (the display makes it visible, but does not prevent it). The rejection of non-canonical notations also applies without protection and can reject an exotic, previously stored monitor on its next save.
- Follow-up work: Clarify FA-SEC-SSRF in the requirements specification ("configurable" = `SSRF_PROTECTION`); documentation `docs/operations/ssrf.md` (blocked ranges, error patterns, securing services with an IP allow list, egress filter); entry in `compose.md`; UI note for `ssrf_blocked`; exemption for private probes in AP-5.2; possibly a system alert for a deviating setting; possibly `SSRF_DENY_CIDRS` as an extension.

## Approval

| Date       | Status   | By             | Note                                                                                                     |
|------------|----------|----------------|----------------------------------------------------------------------------------------------------------|
| 2026-11-18 | Proposed | Claude         | direction questions decided in the chat: first 1C, 2B, 3B; question 1 changed to 1A afterwards          |
| 2026-11-18 | Accepted | Project owner  | accepted in the chat ("Accept ADR 30"), entered by Claude                                                |

> **Amendment (2026-12-29, [ADR 0049](0049-security-audit-hardening.md)):** Section 3's exception leaving non-A/AAAA DNS queries on the system resolver is superseded when `SSRF_PROTECTION=on`. Non-A/AAAA queries require either a monitor-configured public resolver or `DNS_PUBLIC_RESOLVER`, and `dnscheck` also supports `dot` and `doh` transports through the SSRF-protected dialer.
