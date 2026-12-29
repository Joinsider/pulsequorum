# ADR 0049: Security Audit Hardening for Schema, Command Level 17, and Contract Changes

|                 |                                                                 |
|-----------------|-----------------------------------------------------------------|
| **Status**      | Proposed                                                        |
| **Date**        | 2026-12-29                                                      |
| **Decider**     | Project owner                                                   |
| **References**  | Security audit 2026-12-29, ADR 0011, ADR 0015, ADR 0018, ADR 0029, ADR 0030, ADR 0031, ADR 0035, ADR 0039, ADR 0045, ADR 0046 |

## Context

Most findings from the 2026-12-29 security audit were fixed directly on the `fix/security-audit-2026-12` branch without breaking wire formats, database schemas, OpenAPI contracts, or accepted ADRs. The remaining items require one or more of the following, which per `CLAUDE.md` Rule 2 require owner approval before implementation:

- A new Raft command version (**Command Level 17**) and corresponding FSM validation logic (ADR 0018).
- SQLite state schema migrations or new Protobuf/OpenAPI fields.
- Changes to secret-handling contracts (`writeOnly` / masking behavior) or re-evaluation of an accepted ADR decision.

Already closed prior to this ADR (for accurate scope tracking):
- `CAFingerprint` matching, unrecorded-leaf renewal laundering (#52), and open-connection voter revocation (#48, #49, #56, and #144 link 1) are already implemented.
- API-side maintenance window caps (#34, #113) are already implemented; only the FSM-side limit remains here.
- A warning about immediate status-page slug release (#120) is documented in [docs/operations/status-pages.md](../operations/status-pages.md).

## Scope of Proposed Changes

### A. Command Level 17 FSM and Schema Hardening

| Audit IDs | Area | Proposed Change |
|-----------|------|-----------------|
| #34, #113 | Maintenance windows | Add a per-tenant maintenance window cap (plan limit or fixed constant) enforced in `applyPutMaintenanceEntity` on create at Command Level 17, complementing the existing API limit. |
| #46, #104 | Session creation race | Carry the verified user revision or password-hash digest in `CreateSession`; reject the command in `applyCreateSession` if it differs from the current user record. |
| #47 | Tenant org rebind | In `applyUpdateTenant`, delete all tenant `api_tokens` when `OrgId` changes from a non-empty value, and carry the creator's organization in `CreateAPIToken` to close concurrent create races. |
| #114 | Join token CA pinning | Add the pinned active CA fingerprint to `JoinTokenDocument` and reject `applyPutJoinToken` if that CA is no longer active when applied. |
| #115 | Revoked probe pruning | Store the latest certificate expiry on `revoked_nodes` so expired probe revocations can be pruned, and optionally limit private-probe enrollments per tenant per day. |
| #116, #117 | Private probe quota race | Redeem the join token and register the private probe in one FSM step (or count recently redeemed tokens whose node is not yet registered) so parallel enrollments cannot exceed `maxPrivateProbes`. |
| #118 | Push token replacement | Add `token_hash` to `RecordPushes.Push` behind Command Level 17 and require `AND token_hash = @token_hash` on `RecordPush` updates so stale queued pushes from a partitioned voter cannot land after rotation. |
| #119 | User delete race | Add `expected_revision` to `DeleteEntity`, pass `current.Revision` from `DeleteUser`, and reject revision mismatches in `applyDeleteUser` (preventing deletion of a concurrently promoted platform admin). |
| #120 | Status page slug takeover | Record a slug tombstone (with tenant ID and expiry/retention) when a published page is deleted, renamed, or its tenant is deleted, and refuse the slug to other tenants during the tombstone period. |

### B. PKI Allowlist Fingerprinting, KEK/DEK Rotation, and Probe Node Revocation

| Audit IDs | Area | Proposed Change |
|-----------|------|-----------------|
| #50, #66, #82, #144 (link 2), X-914f4017d2 | Emergency CA rotation & key rotation | Add a `cert_fingerprint` column (SHA-256 of leaf DER) to `issued_certs`, record it in `RecordIssuedCertificate` at Command Level 17, and require an exact match in `AcceptLeaf` during emergency rotation (after nodes renew once). Separately add an explicit KEK and DEK rotation command/runbook step that executes before generating a new CA key after suspected compromise. |
| #59 | Probe-side voter revocation | Include revoked voter node IDs (and timestamps) in `probe.proto` `SubscribeResponse`, enforce them in the probe's TLS verifier, and verify trust-chain continuity when a probe accepts renewed certificates/bundles. |

### C. Join Token Lifecycle Management

| Audit IDs | Area | Proposed Change |
|-----------|------|-----------------|
| #44, #45 | Open join tokens | Store `created_by_user_id` on `join_tokens`, delete open tokens created by a user when that user is deleted, disabled, or demoted in the FSM, and expose REST/CLI endpoints to list and revoke individual open join tokens using the existing `NewDeleteJoinToken` command (covering OIDC admins as well). |

### D. Breaking Secret-Handling Contract Changes and Accepted-ADR Review

| Audit IDs | Area | Proposed Change |
|-----------|------|-----------------|
| #42 | HTTP monitor `body` | Decide between (1) marking `body` `writeOnly: true`, encrypting it under ADR 0015, and running the secret migration (breaking read contract for viewers), or (2) introducing a separate `secretBody` write-only field and explicitly documenting `body` as non-secret. |
| #90 | Webhook `bodyTemplate` | Decide between (1) restricting `bodyTemplate` visibility to edit/admin roles and encrypting it like webhook headers, or (2) adding write-only template secret placeholders and explicitly documenting `bodyTemplate` as non-secret. |
| #111 | DNS non-A/AAAA records (ADR 0030) | Review ADR 0030 section 3 ("Other types TXT, MX, NS, ... remain unchanged"): decide whether to keep system-resolver non-A/AAAA lookups as accepted risk or require an operator-configured public resolver when `SSRF_PROTECTION=on` (covering SRV/CNAME/TXT/MX/NS/SOA). |

## Options

### Option A: Adopt all items in one phased Command Level 17 release

- Pros: Closes all remaining schema, FSM, PKI, and contract findings together; single rolling-update command-level bump (16 -> 17).
- Cons: Larger migration and review surface; mixes contract decisions (#42, #90, #111) with internal FSM hardening.

### Option B: Split into focused follow-up ADRs (FSM Level 17, PKI/KEK rotation, Secret contracts)

- Pros: Smaller, independent reviews; unblocks non-breaking FSM hardening (#34/#113, #46/#104, #47, #114–#119) before deciding breaking API changes (#42, #90) or ADR 0030 policy (#111).
- Cons: Requires coordinating multiple ADR reviews and potentially more than one command-level bump if shipped separately.

## Decision

Pending project owner review. Recommended starting point: approve **Section A** and **Section B (#50/#66/#82/#144/#59)** as Command Level 17, and separately confirm the desired contract options for **Section C** (#44/#45) and **Section D** (#42, #90, #111).

## Consequences

- Positive: Full elimination of race conditions, emergency-rotation forgery paths, post-compromise KEK reuse, stale push writes, orphaned join tokens, and immediate status-page slug reuse.
- Negative / risks: Rolling upgrades must wait until all voters support Command Level 17 before new checks activate (ADR 0018); secret-handling changes in #42/#90 may break existing API readers or templates unless introduced via new fields.
- Follow-up work: Implement approved sections with expand/contract migrations, tests, and updated operations docs once the owner sets the status to `Accepted` (or splits out accepted subsets).

## Approval

| Date       | Status   | By     | Note                                      |
|------------|----------|--------|-------------------------------------------|
| 2026-12-29 | Proposed | Claude | Remaining audit items requiring owner ADR |
