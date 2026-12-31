# ADR 0049: Security Audit Hardening for Schema, Command Level 17, and Contract Changes

|                 |                                                                 |
|-----------------|-----------------------------------------------------------------|
| **Status**      | Accepted                                                        |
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
| #120 | Status page slug takeover | Record a slug tombstone in `status_page_slug_tombstones` (using `owner_tenant_id`, so tombstones survive `DeleteTenant`, with a 30-day TTL: `StatusPageSlugTombstoneTTL = 30 * 24 * time.Hour`) when a published page is deleted, renamed, or its tenant is deleted. Refuse the slug to other tenants until expiry while allowing the owning tenant to reclaim its own slug immediately. |

### B. PKI Allowlist Fingerprinting, KEK/DEK Rotation, and Probe Node Revocation

| Audit IDs | Area | Proposed Change |
|-----------|------|-----------------|
| #50, #66, #82, #144 (link 2), X-914f4017d2 | Emergency CA rotation & key rotation | Add a `cert_fingerprint` column (SHA-256 of leaf DER) to `issued_certs`, record it in `RecordIssuedCertificate` at Command Level 17, and require an exact constant-time match in `AcceptLeaf` during emergency rotation (after nodes renew once; `CARotator.checkRecorded` requires it at Level 17). Add dual-KEK support (`MASTER_KEY_PREVIOUS` / `MASTER_KEY_PREVIOUS_FILE`), atomic `RotateSecretKeys` Raft command, `pulsequorum admin rotate-kek` (re-wraps all DEKs atomically), and `pulsequorum admin rotate-dek` (rotates DEK, re-encrypts monitors, channels, and signing keys, and retires unused old DEKs), updating `docs/operations/ca-rotation.md` section 7a. |
| #59 | Probe-side voter revocation | Include revoked voter node IDs and timestamps in `probe.proto` `SubscribeResponse.revoked_voters` (excluding private probe IDs), persist and enforce them in the probe's TLS verifier and active session tracker (distinguishing `pki.ErrPeerRevoked` from client-cert rejection so probes fail over instead of stopping), and verify certificate chain signatures plus trust-chain continuity in `NodeCert.Install` on renewal. |

### C. Join Token Lifecycle Management

| Audit IDs | Area | Proposed Change |
|-----------|------|-----------------|
| #44, #45 | Open join tokens | Store `created_by_user_id` on `join_tokens`, delete open tokens created by a user when that user is deleted, disabled, or demoted in the FSM at Command Level 17, expose `GET`/`DELETE /api/v1/admin/join-tokens` (platform admins) and `GET`/`DELETE /api/v1/probes/join-tokens` (tenant admins, tenant-scoped), and add `pulsequorum admin join-tokens list|revoke` (works in OIDC mode as well). |

### D. Secret Placeholders (`${{Name}}`) and DNS Public Resolver with DoT/DoH

| Audit IDs | Area | Approved Change |
|-----------|------|-----------------|
| #42 | HTTP monitor `body` | Keep plain `body` backward-compatible and add optional `bodySecrets` (`map[string]string`, up to **20** entries, name pattern `^[A-Za-z_][A-Za-z0-9_-]{0,63}$`, max 4096 bytes/value), marked `writeOnly` per map value, encrypted via ADR 0015 AAD, masked `***` on read, origin-bound on update, replaced in a **single pass** for `${{Name}}` placeholders (never re-scanned), refusing cross-origin/downgrade redirects when `bodySecrets` are present, and gated by capability `http-body-secrets`. |
| #90 | Webhook `bodyTemplate` | Keep plain `bodyTemplate` backward-compatible and add optional `templateSecrets` (`map[string]string`, up to **20** entries, same name/size limits) stored encrypted in `notification_channels.webhook_secrets_json` (AAD bound), masked `***` on read, origin-bound on update, redacted from delivery errors, and substituted in a **single pass** alongside `{{var}}` placeholders with JSON-safe encoding. Both monitor and channel editors detect `${{Name}}` placeholders live and present secret fields. |
| #111 | DNS non-A/AAAA records & encrypted DNS (amends ADR 0030 §3) | When `SSRF_PROTECTION=on`, non-A/AAAA DNS checks never fall back to the host system resolver (`/etc/resolv.conf`): they require either a monitor-configured public resolver or `DNS_PUBLIC_RESOLVER` (UDP, TCP, DoT, or DoH; validated against `BlockPrivate` when SSRF is on). Defaults to `https://cloudflare-dns.com/dns-query,https://dns.google/dns-query,1.1.1.1,8.8.8.8` (tried in order with proportional per-resolver timeout failover); set `DNS_PUBLIC_RESOLVER=off` to disable. Extend `dnscheck` with `dot` (DNS over TLS, port 853) and `doh` (RFC 8484 DNS over HTTPS, redirects blocked, 64 KiB cap) strictly through the SSRF-protected dialer and gated by capability `dns-dot-doh`. Use `checker.SSRFActive(env.Dialer)` so private probes with `SSRF_PROTECTION=off` keep local resolver behavior. |

### E. Follow-Up Hardening of Remaining Verification Residuals (Command Level 17)

| Audit ID | Area | Implemented Change |
|----------|------|--------------------|
| X-5060c9836a | Incident retention & cap | Add `RETENTION_INCIDENTS_DAYS` (default `0`, unlimited time retention), `PruneAudit.incidents_resolved_before_ms`, and deterministic FSM trimming to `MaxResolvedIncidentsPerMonitor = 1000` resolved incidents per monitor in `applySetMonitorState` and `applyRecordMonitorHistory` at Command Level 17 (open incidents stay). |
| X-dca9be78e0 | Durable JWT key revocation & CLI | Revoke all signing keys (`retired_ms = 1`) atomically inside `applyRevokeNode` when removing a voter at Command Level 17, and add `pulsequorum admin rotate-jwt-keys [--yes]` for immediate local signing-key rotation (e.g., leaked `DATA_DIR` without voter removal). |
| X-69fa1731b2 | Emergency CA allowlist pruning | Add `AddClusterCA.keep_issued_serials` populated by `CARotator.checkRecorded` at Command Level 17 so starting an emergency rotation prunes `issued_certs` of the compromised CA to live voter serials only. Block forwarded `RecordIssuedCertificate` in `Service.Apply`, reject `current == nil` in `Authority.Renew` at Level 17, and shorten `renewalRetryWindow` to `5m`. |
| X-28deef2a8e | Probe CA trust & revocations | Tighten `NodeCert.checkTrust` to require `len(bundle) <= 2`, same cluster ID + self-signature for bundle CAs, and `ca` in currently trusted CAs (two-phase rotation progression). Raise probe/gateway caps to `4096` with expiry-based pruning (never evicting live entries) and stream `SubscribeResponse.revoked_certs` (serial + expiry, no node ID) and `RevokedVoter.not_after_ms`. |
| F-52a37f03c5 | Local probe mode binding | Add `PROBE_MODE` (default `private`; `public` must be set explicitly), validated before `Cert.Install` in `membership.Join` and against `pinProbeIdentity` on start so a cluster cannot weaken private defaults by issuing a tenantless certificate. |
| F-85949ac199 | Learned-voter dial policy | Add `PROBE_ALLOW_VOTERS` (`seeds` \| CIDR[:port] \| `any`). Default private probes with public seeds to `PublicSeedLearnedFilter` plus dial-time `checker.BlockPrivate`, and private probes with private/loopback seeds to `DenyAllLearnedFilter` / `DenyAllAddressPolicy`. Enforce `LearnedPolicy` post-DNS via `grpc.WithContextDialer` for every address outside `CLUSTER_SEEDS`, installed before `Prepare` persists `voters.json`. |

## Options

### Option A: Adopt all items in one phased Command Level 17 release

- Pros: Closes all remaining schema, FSM, PKI, and contract findings together; single rolling-update command-level bump (16 -> 17).
- Cons: Larger migration and review surface; mixes contract decisions (#42, #90, #111) with internal FSM hardening.

### Option B: Split into focused follow-up ADRs (FSM Level 17, PKI/KEK rotation, Secret contracts)

- Pros: Smaller, independent reviews; unblocks non-breaking FSM hardening (#34/#113, #46/#104, #47, #114–#119) before deciding breaking API changes (#42, #90) or ADR 0030 policy (#111).
- Cons: Requires coordinating multiple ADR reviews and potentially more than one command-level bump if shipped separately.

## Decision

**Accepted (Option A, phased on `fix/security-audit-2026-12` at Command Level 17)** with backward-compatible `${{Name}}` secret placeholders (up to 20) for HTTP `body` and webhook `bodyTemplate` (#42, #90) and mandatory public resolver for non-A/AAAA DNS checks under `SSRF_PROTECTION=on` plus DoT and DoH transport support (#111, amending ADR 0030 section 3).

## Consequences

- Positive: Full elimination of race conditions, emergency-rotation forgery paths, post-compromise KEK reuse, stale push writes, orphaned join tokens, and immediate status-page slug reuse.
- Negative / risks: Rolling upgrades must wait until all voters support Command Level 17 before new checks activate (ADR 0018); secret-handling changes in #42/#90 may break existing API readers or templates unless introduced via new fields.
- Follow-up work: Implement approved sections with expand/contract migrations, tests, and updated operations docs once the owner sets the status to `Accepted` (or splits out accepted subsets).

## Approval

| Date       | Status   | By     | Note                                      |
|------------|----------|--------|-------------------------------------------|
| 2026-12-29 | Proposed | Claude | Remaining audit items requiring owner ADR |
| 2026-12-29 | Accepted | Project owner | Approved in chat with `${{Name}}` body/template secrets (max 20) and DNS public resolver + DoT/DoH |
