# ADR 0047: Additional Monitor Types in Stages

|                 |                                                             |
|-----------------|-------------------------------------------------------------|
| **Status**      | Accepted                                                    |
| **Date**        | 2026-12-26                                                  |
| **Decider**     | Project owner                                               |
| **References**  | Z-K-02, FA-CHK-01/03/04/14, AP-6.3, ADR 0017, ADR 0030, ADR 0042, ADR 0044 |

## Context

AP-6.3 names certificate and domain expiry, gRPC health, SMTP/IMAP, databases, and MQTT. The types differ
strongly in benefit, effort, and risk. A single work package would be too large to review sensibly.

Available today: HTTP warns about expiring certificates (DEGRADED). TCP with TLS shows the expiry date but does not warn.
Every connection runs through the central dialer with SSRF protection (FA-CHK-04).

Research results of 2026-12-26:

- **RDAP** is the machine-readable successor of WHOIS. The IANA directory lacks `.de`, `.eu`, `.at`, `.ch`, and
  `.io`. For these TLDs, WHOIS remains with free text per registry.
- `google.golang.org/grpc` is directly included and contains the health protocol.
- Libraries: `pgx` (MIT), `go-sql-driver/mysql` (MPL-2.0), `go-redis` (BSD-2-Clause), `go-imap` (MIT).
  For `paho.golang` (MQTT, currently included indirectly), GitHub detects no unambiguous license.

## Options

### Question 1: Scope

**1A All types in one work package**

- Pros: One approval.
- Cons: Many new dependencies at once; the simple part waits for the difficult one.

**1B Stages by benefit and risk**

- Pros: Stage 1 needs no new dependency.
- Cons: AP-6.3 remains open longer.

### Question 2: Certificate expiry

**2A Extend the TCP type with an expiry warning**

- Pros: No new type; same rule as for HTTP.
- Cons: Services with STARTTLS (SMTP, IMAP) are not reachable.

**2B Dedicated type `certificate`**

- Pros: Easy to find.
- Cons: Does almost the same as TCP with TLS.

### Question 3: Mail server

**3A Only greeting and STARTTLS, without login**

- Pros: No credentials, feasible with the standard library.
- Cons: A broken login goes unnoticed.

**3B With login**

- Pros: Checks more.
- Cons: Real mailbox credentials on every checking node; lockouts caused by frequent logins.

### Question 4: Domain expiry

**4A RDAP only**

- Pros: Clear format.
- Cons: Does not cover `.de` and other European TLDs.

**4B RDAP and WHOIS**

- Pros: More TLDs.
- Cons: One parser per registry that can break at any time. Not every registry publishes an expiry date.

**4C Defer**

- Pros: No half-usable type.
- Cons: The wish from Z-K-02 remains open.

## Decision

Proposed: **1B, 2A, 3A, 4C**.

| Stage | Content | New dependency |
|-------|--------|-------------------|
| 1 | TCP: `tlsExpiryWarningDays`; new type `grpc`; new type `mail` | none |
| 2 | Databases: PostgreSQL, MySQL/MariaDB, Redis; MQTT | per type, with addendum in this ADR |
| open | Domain expiry | – |

1. **TCP.** `tlsExpiryWarningDays` as with HTTP. Without a value there is no warning, so that existing monitors do not switch to DEGRADED through the update. For new monitors, the editor suggests 14 days.
2. **`grpc`.** Calls `grpc.health.v1.Health/Check`, optionally with a service name. `SERVING` is UP; any other state
   is DOWN with class `assertion`. TLS is the default. Each check creates a fresh connection via the central
   dialer. Proxy variables and service config via DNS are disabled.
3. **`mail`.** Protocol `smtp` or `imap`, encryption `none`, `starttls`, or `tls`. Checked are the greeting,
   STARTTLS, and certificate including expiry warning. Neither logs in nor sends a message.
4. **Read data is limited** (response line, line count, message size). Response texts from the target are shortened and freed from control characters before being included in the message.
5. **Mixed versions.** New types and the new TCP field are each bound to a node capability, as in ADR 0042.
   Older voters and probes do not receive such monitors.
6. **Stage 2** checks only connection, login, and a ping. Custom SQL queries are excluded, because they could change or read out data. Credentials are `writeOnly` and therefore encrypted and masked.

### Open Questions for the Project Owner

- **F1:** Is the order right, or are databases more important than gRPC and mail?
- **F2:** Defer domain expiry (proposal), or offer it only with RDAP, i.e., without `.de`?
- **F3:** Is the mail check without login sufficient (proposal)?

## Consequences

- Positive: Stage 1 covers certificates on arbitrary ports, gRPC, and mail servers without a new dependency. Schema,
  commands, and backup format remain unchanged, because the configuration is stored as JSON.
- Negative / risks: Three places for TLS checks (HTTP, TCP, mail). The certificate check is therefore first moved into a
  shared helper function. Mail servers with greylisting or connection limits may reject frequent checks.
- Follow-up work: Main agent: shared TLS check, dialer binding for gRPC, protection against bypassing the SSRF protection.
  Haiku agents: checkers, tests, translations, docs.

## Approval

| Date       | Status   | By     | Note |
|------------|----------|--------|-----------|
| 2026-12-26 | Proposed | Claude |           |
| 2026-12-26 | Accepted | Project owner | in chat; open questions as proposed |
