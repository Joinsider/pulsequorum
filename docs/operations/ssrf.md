# SSRF protection

This document describes the SSRF protection of Pulsequorum: what it blocks, when it applies, which error patterns occur, and what operations must additionally do (requirements specification FA-SEC-SSRF, FA-ALR-12, FA-CHK-04; decision in [ADR 0030](../adr/0030-ssrf-enforcement.md)). The variable `SSRF_PROTECTION` is described in [compose.md](compose.md).

## 1. Overview

Monitors and notification targets can be freely chosen by the tenant. Without protection, a tenant could use an HTTP check or a webhook to reach internal services of the operator, such as the cloud metadata service or services in the private network. The protection prevents this.

The protection checks the IP address to which an outgoing connection actually connects, at the time the connection is established. As a result, DNS rebinding and redirects to internal targets are also caught.

The setting `SSRF_PROTECTION` controls the protection:

| `AUTH_MODE`                   | `OIDC_PROFILE` | `SSRF_PROTECTION=auto` | `SSRF_PROTECTION=on` | `SSRF_PROTECTION=off` |
| ----------------------------- | -------------- | ---------------------- | -------------------- | --------------------- |
| `local`                       | –              | off                    | **on**               | off                   |
| `oidc`                        | `generic`      | off                    | **on**               | off                   |
| `oidc` or `zitadel` (alias)   | `zitadel`      | **on**                 | **on**               | off                   |

`auto` is therefore on only in the Zitadel profile. `off` disables the protection there too; this is inadvisable if tenants can create targets.

The setting applies per node (environment variable), not per cluster. If the voters differ, a target may be accepted on one node and blocked during the check on another. The cluster view shows the status per node.

## 2. Blocked ranges

The list is fixed in code (`checker.BlockPrivate`, `internal/checker/dialer.go`) and cannot be configured. Deliberately, there are no variables for additional blocks or exemptions (ADR 0030, question 1).

| CIDR              | Reason                                                 |
| ----------------- | ------------------------------------------------------ |
| `0.0.0.0/8`       | unspecified                                            |
| `10.0.0.0/8`      | private                                                |
| `100.64.0.0/10`   | carrier-grade NAT                                      |
| `127.0.0.0/8`     | loopback                                               |
| `168.63.129.16/32` | cloud platform service (Azure WireServer)             |
| `169.254.0.0/16`  | link-local, incl. cloud metadata (`169.254.169.254`)   |
| `172.16.0.0/12`   | private                                                |
| `192.0.0.0/24`    | IETF protocol assignments                              |
| `192.168.0.0/16`  | private                                                |
| `198.18.0.0/15`   | benchmarking                                           |
| `224.0.0.0/4`     | multicast                                              |
| `240.0.0.0/4`     | reserved / broadcast                                   |
| `::/96`           | IPv4-compatible / unspecified / loopback               |
| `::ffff:0:0/96`   | IPv4-mapped                                            |
| `::ffff:0:0:0/96` | IPv4-translated                                        |
| `64:ff9b::/96`    | NAT64                                                  |
| `64:ff9b:1::/48`  | local NAT64                                            |
| `100::/64`        | discard                                                |
| `2001::/32`       | Teredo                                                 |
| `2002::/16`       | 6to4                                                   |
| `fc00::/7`        | unique local (private)                                 |
| `fe80::/10`       | link-local                                             |
| `fec0::/10`       | site-local (obsolete)                                  |
| `ff00::/8`        | multicast                                              |

The API always rejects IPv6 addresses with a zone (e.g. `fe80::1%eth0`) when saving, even without protection (section 3). When establishing a connection, the protection checks the address without the zone, so `fe80::1%eth0` falls under `fe80::/10`.

## 3. Check on save and on connection

The protection works at two points.

**On save** (monitor or notification channel), the API answers with HTTP `422` before anything is stored:

- Always, even with `SSRF_PROTECTION=off`: non-canonical IP notations (`0x7f.1`, `2130706433`, `0177.0.0.1`, `127.1`, full-width digits, a trailing dot after an IP) and IPv6 addresses with a zone. The message reads, for example, `non-canonical IP address notation`.
- Only with active protection: IP literals in blocked ranges, for example `http://169.254.169.254/`. The message names the reason, for example `blocked by SSRF protection (link-local / cloud metadata)`.

Names (for example `db.intern.example`) are **not** resolved on save. They are checked only when the connection is established.

**When the connection is established** (the check runs), the protection sets the check to **DOWN** with the error class `ssrf_blocked`. This applies to names that resolve to a blocked address, to redirects to blocked targets, and to webhook deliveries, which are not delivered while protection is active.

Examples:

| Target                                                              | Protection on | Result                                                                             |
| ------------------------------------------------------------------- | ------------- | ---------------------------------------------------------------------------------- |
| `http://169.254.169.254/latest/meta-data/`                          | yes           | 422 on save                                                                        |
| `http://127.1/`                                                     | yes or no     | 422 on save (non-canonical)                                                        |
| `https://127.0.0.1.nip.io/`                                         | yes           | Save ok, check **DOWN** `ssrf_blocked` if the name resolves to `127.0.0.1`         |
| `https://intern.example/` (resolves to `10.1.2.3`)                  | yes           | Save ok, check **DOWN** `ssrf_blocked`                                             |
| `https://intern.example/`                                           | no            | Save ok, check runs normally                                                       |
| Public page that redirects to `http://192.168.1.1/`                 | yes           | Check **DOWN** `ssrf_blocked`                                                      |

Existing monitors and channels are not rewritten by a change of the protection setting. The 422 check applies only at the next save; until then, the connection establishment catches the targets.

## 4. DNS checks with active protection

A DNS check resolves the name via a resolver. With active protection:

- Every A and AAAA answer (also via CNAME chains) is checked against the blocked ranges, regardless of which resolver was queried.
- If an answer lies in a blocked range, the result is **DOWN** with the error class `ssrf_blocked`. The message and details then contain **no** addresses, only the reason (for example `answer in a blocked range: private`).
- If no resolver is specified, the system resolver is shown as `system`.
- Other record types (TXT, MX, NS, CNAME, etc.) are never looked up through the system resolver, because their answers can describe the operator's network (ADR 0049). They need a public resolver: either the field "resolver" of the monitor or `DNS_PUBLIC_RESOLVER` on the node.

`DNS_PUBLIC_RESOLVER` is a comma-separated list. By default, when unset or empty, it is:

`https://cloudflare-dns.com/dns-query,https://dns.google/dns-query,1.1.1.1,8.8.8.8`

The node tries the entries in order, sharing the monitor timeout across remaining servers so slow DoH endpoints do not starve the UDP/TCP fallbacks:

| Example | Transport |
|---|---|
| `9.9.9.9` or `udp://9.9.9.9:53` | UDP, with TCP for large answers |
| `tcp://9.9.9.9` | TCP |
| `tls://dns.quad9.net` | DNS over TLS, port 853 |
| `https://dns.quad9.net/dns-query` | DNS over HTTPS (RFC 8484) |

Private addresses are refused at startup and when connecting. Set `DNS_PUBLIC_RESOLVER=off` on voters **and** public probes if outbound queries to third-party public DNS providers are not allowed. With `off`, saving such a monitor without a resolver returns 422, and existing ones go **DOWN** with the message "SSRF protection is on: set a public resolver …".

**Before updating to the version with command level 17:** when protection is on, existing DNS monitors for other record types without a resolver automatically use the built-in Cloudflare and Google DoH endpoints (with `1.1.1.1` and `8.8.8.8` as fallbacks). Ensure voters and public probes allow outbound HTTPS (443) or DNS (53) to those resolvers, override `DNS_PUBLIC_RESOLVER` with your preferred public resolvers, or set `DNS_PUBLIC_RESOLVER=off` to forbid third-party DNS egress. Private probes with `SSRF_PROTECTION=off` keep using their local resolver.

### DNS over TLS and DNS over HTTPS

A monitor can query its resolver over `dot` (IP address or name, default port 853) or `doh` (an `https` URL). The certificate is always checked against the name or address of the resolver. Connections go through the same address check as all other targets, a DNS over HTTPS server cannot redirect the query, and answers above 64 KiB are refused. The API accepts these transports once every voter reports the capability `dns-dot-doh`; older probes report such monitors as a configuration error until they are updated.

The query itself, that is, the name the tenant asks for, is not a target and is not blocked.

Consequence: a DNS check on a name that deliberately points to a private address fails with active protection. The remedy in single-tenant operation is `SSRF_PROTECTION=off`; later, such checks can be run via private probes (AP-5.2).

## 5. Notifications

Webhooks and Shoutrrr services are subject to the same protection as checks (FA-ALR-12). Notifications always originate from the voters and follow their setting.

- **Webhook:** the URL is checked on save (section 3). Delivery to a blocked target fails permanently.
- **Shoutrrr:** services that the protection cannot redirect are **rejected when the channel is saved** while protection is active. The message reads approximately `this service cannot be used while SSRF protection is on`. Currently only `logger` is affected. All other services send via the protected dialer; a test per service proves this (`internal/alert/shoutrrr_ssrf_test.go`).
- **Host in the Shoutrrr URL:** for services that contact the host from the URL (`bark`, `generic`, `gotify`, `googlechat`/`hangouts`, `homeassistant`, `matrix`, `mattermost`, `mqtt(s)`, `ntfy`, `opsgenie`, `pagerduty`, `rocketchat`, `signal`, `smtp`, `xmpp(s)`, `zulip`, and for `telegram` the parameter `apiurl`), the same rules apply on save as for webhook URLs. Services with a fixed target on the internet (for example Discord, Slack, Pushover, Teams) use the URL host only for tokens or IDs; for them, only the check on connection establishment applies.

With `SSRF_PROTECTION=off`, all Shoutrrr services can be created as before.

## 6. What the protection does not cover, and what operations must do

The protection knows only the blocked ranges. It does not detect whether a public address belongs to a service that trusts the node by its source IP. Operations must ensure this:

- **Public addresses with trust by source IP:** the public IPs of the own nodes and of services at the hoster that allow only certain IPs are reachable for checks. A tenant can specify them as a target. Never secure such services solely via the source IP.
- **Authentication instead of IP trust:** protect services that should be reached only by nodes with a token or mTLS. Communication between the voters (Raft, gRPC) already uses mTLS.
- **Protect metrics:** bind `/metrics` only to private interfaces (`METRICS_ADDR` set to an internal address), or protect it with `METRICS_TOKEN` or `METRICS_TOKEN_FILE`.
- **Filter egress:** restrict the outgoing traffic of the nodes at the network level, for example with a host firewall or security groups. A node needs only the target ports that the checks actually use. Internal networks and metadata addresses must be blocked there as well.
- **Error messages:** local node addresses, resolver addresses, and SSRF-blocked target addresses are stripped from tenant-visible check error messages and `ssrf_blocked` details. For sensitive networks, still avoid exposing node addresses unnecessarily and set up the egress filter (above).

## 7. Error patterns

| Symptom                                                                                               | Cause                                                                                                        | Action                                                                                                                                                                                                           |
| ----------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------ | ---------------------------------------------------------------------------------------------------------------- |
| 422 `non-canonical IP address notation`                                                               | The target uses an unusual IP notation (`0x7f.1`, `2130706433`, `127.1`, trailing dot).                     | Give the address in decimal form with four parts (`127.0.0.1`). Such an address in a target is almost always a bypass attempt or a typo.                                                                          |
| 422 `… blocked by SSRF protection (link-local / cloud metadata)` (or another reason from section 2)   | The IP literal lies in a blocked range and the protection is on.                                             | Give the target as a public name or public address. Internal targets are not intended with this protection; in single-tenant operation, set `SSRF_PROTECTION=off` if necessary.                                |
| 422 for monitors with an IPv6 zone (`%eth0`)                                                          | IPv6 zones are always blocked.                                                                               | Remove the zone and give the address without `%…`.                                                                                                                                                             |
| DOWN, error class `ssrf_blocked`, for a name                                                          | The name resolves to a blocked address when the connection is established (or a redirect leads there).      | Check where the name resolves (`dig +short <name>`). If that is intended and the target is public, the resolution probably comes from an internal resolver: check the operator's DNS. Otherwise, change the target. |
| DNS check DOWN, error class `ssrf_blocked`, message without address                                   | An A or AAAA answer lies in a blocked range.                                                                 | Intended with active protection. The name must resolve publicly. Internal names cannot be checked with this protection.                                                                                       |
| Saving a channel: `this service cannot be used while SSRF protection is on`                          | The Shoutrrr service cannot send via the protected dialer.                                                   | Choose a service with a webhook interface, or a service with a fixed public target. Alternatively `SSRF_PROTECTION=off`, single-tenant operation only.                                                           |
| Webhook not delivered, error in the delivery attempt                                                  | The target URL is a blocked target.                                                                          | Change the URL to a publicly reachable target.                                                                                                                                                                 |
| DOWN, error class `ssrf_blocked`, for a target in the operator's network                              | The protection is on and the target lies in a blocked range.                                                 | Intended in multi-tenant operation. In single-tenant operation, set `SSRF_PROTECTION=off`. Internal targets of a tenant will follow with the private probes (AP-5.2).                                          |
| A voter shows different results than the others                                                       | `SSRF_PROTECTION` is set differently on the voter.                                                           | Check the status per node in the cluster view and align the environment variable.                                                                                                                              |

## 8. Test log

**2026-11-18, AP-4.3:** End to end with the local environment [`deploy/ssrf-dev/`](../../deploy/ssrf-dev/README.md) (Podman, one voter, no internet service). With `SSRF_PROTECTION=on`, 24 of 24 checks passed: 422 for the metadata IP, private IP, and `0x7f.1`; DOWN `ssrf_blocked` for names on internal addresses and on `127.0.0.1`, for redirects to IP, names, metadata, and loopback, for TCP to an internal name, and for a DNS check on an internal name (without address, resolver `system`); DNS rebinding: 5 UP, 5 `ssrf_blocked`, no hit on the internal target; webhook to an internal IP 422, to an internal name saved, test send fails. The internal target received no hit at all. Counter-check with `SSRF_PROTECTION=off`: 22 of 22 passed, internal targets reachable, `0x7f.1` still 422.

Finding from the run, fixed: the message for the rejected webhook read `invalid web*** URL`, because the masking also hit the fixed prefix (path part `hook`).
