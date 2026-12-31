# Architecture Decision Records

Process and rules: see [CLAUDE.md – Rule 2](../../CLAUDE.md#rule-2-adr-before-every-major-change). Template: [0000-template.md](0000-template.md).

Only the project owner sets an ADR to **Accepted**.

| No. | Title | Status | Date |
|-----|-------|--------|------|
| [0001](0001-repository-structure-and-build.md) | Repository structure, build and embedding of the SPA | Accepted | 2026-10-19 |
| [0002](0002-go-http-stack.md) | Go HTTP stack, configuration and logging | Accepted | 2026-10-19 |
| [0003](0003-api-contract-and-code-generation.md) | API contract (OpenAPI) and code generation | Accepted | 2026-10-19 |
| [0004](0004-persistence.md) | Persistence layer (SQLite, schema, migrations, repository) | Accepted | 2026-10-19 |
| [0005](0005-consensus-raft.md) | Consensus with hashicorp/raft and FSM design | Accepted | 2026-10-19 |
| [0006](0006-inter-node-communication.md) | Inter-node communication, mTLS and heartbeat replication | Accepted | 2026-10-19 |
| [0007](0007-frontend-stack.md) | Frontend stack | Accepted | 2026-10-19 |
| [0008](0008-local-authentication.md) | Local authentication and token handling in the SPA | Accepted | 2026-10-19 |
| [0009](0009-ci-cd-and-release.md) | CI/CD, quality gates and release | Accepted | 2026-10-19 |
| [0010](0010-licensing.md) | Licensing, CLA and dependency licenses | Accepted | 2026-10-19 |
| [0011](0011-secret-management.md) | Encryption of secrets (envelope encryption) | Accepted | 2026-10-19 |
| [0012](0012-clarifications-from-spikes.md) | Clarifications from the spikes (Raft, SQLite) | Accepted | 2026-10-19 |
| [0013](0013-persistence-sqlite-spike-results.md) | Persistence: results of the SQLite spike | Accepted | 2026-10-19 |
| [0014](0014-notifications.md) | Notifications: channels, outbox and delivery (Shoutrrr) | Accepted | 2026-10-19 |
| [0015](0015-secrets-in-monitor-configurations.md) | Secrets in monitor configurations | Accepted | 2026-10-22 |
| [0016](0016-compact-metrics-schema.md) | Compact schema for latency minutes and rollups | Accepted | 2026-10-22 |
| [0017](0017-monitor-assignment.md) | Assignment of monitors to nodes, node register and node health | Accepted | 2026-10-23 |
| [0018](0018-rolling-updates-and-feature-gates.md) | Rolling updates: command versions, feature gate and expand/contract | Accepted | 2026-10-23 |
| [0019](0019-recovery-cli.md) | Recovery CLI: loss of quorum and admin password | Accepted | 2026-10-25 |
| [0020](0020-measuring-and-testing-clock-skew.md) | Measuring and testing clock skew between nodes | Accepted | 2026-11-15 |
| [0021](0021-consensus-evaluation-on-the-leader.md) | Consensus evaluation on the leader in evaluation rounds | Accepted | 2026-11-16 |
| [0022](0022-node-self-health.md) | Node self-health (connectivity) and exclusion from evaluation | Accepted | 2026-11-16 |
| [0023](0023-alert-throttling-bundling-flapping.md) | Alert throttling, bundling, persistent errors and flapping | Accepted | 2026-11-16 |
| [0024](0024-degraded-mode-and-correction.md) | Degraded mode, sender view and correction after quorum is restored | Accepted | 2026-11-16 |
| [0025](0025-self-monitoring-and-system-alerts.md) | Self-monitoring, system alerts and Prometheus metrics | Accepted | 2026-11-17 |
| [0026](0026-do-not-bundle-down-alerts.md) | DOWN alerts are not held back by bundling | Accepted | 2026-11-17 |
| [0027](0027-oidc-integration.md) | OIDC integration with profiles (generic and Zitadel) | Accepted | 2026-11-17 |
| [0028](0028-roles-from-userinfo-and-client-id.md) | Roles from `/userinfo` and `client_id` as a replacement for `azp` | Accepted | 2026-11-17 |
| [0029](0029-tenant-management-plans-limits.md) | Tenant management, plans, limits and auto-provisioning | Accepted | 2026-11-17 |
| [0030](0030-ssrf-enforcement.md) | SSRF enforcement: range lists, checks on save, DNS responses | Accepted | 2026-11-18 |
| [0031](0031-api-tokens-audit-bulk-actions.md) | API tokens, audit log and bulk actions | Accepted | 2026-11-18 |
| [0032](0032-migration-local-to-oidc.md) | Migration from `local` to `oidc` | Accepted | 2026-11-18 |
| [0033](0033-gap-between-gapjob-and-live-aggregator.md) | Gapless handover from the GapJob to the live aggregator | Accepted | 2026-11-18 |
| [0034](0034-probe-protocol-and-buffer.md) | Probe protocol, keepalive, failover and local buffer | Accepted | 2026-11-20 |
| [0035](0035-private-probes-and-tenant-binding.md) | Private probes, tenant binding and probe alerts | Accepted | 2026-11-20 |
| [0036](0036-external-frontend-and-client-failover.md) | External frontend and client failover | Accepted | 2026-11-20 |
| [0037](0037-postgresql-backend-and-lease-leader.md) | PostgreSQL backend and lease-based leader election | Accepted | 2026-11-20 |
| [0038](0038-backup-export-and-restore.md) | Backup, export and restore | Accepted | 2026-11-20 |
| [0039](0039-ca-rotation.md) | CA rotation with an overlapping trust bundle | Accepted | 2026-11-20 |
| [0040](0040-ci-cd-hardening-and-manual-releases.md) | CI/CD hardening and manually triggered, signed releases | Accepted | 2026-11-20 |
| [0041](0041-project-name-and-publication.md) | Project name Pulsequorum and publication as a public repository | Accepted | 2026-11-20 |
| [0042](0042-client-certificates-for-http-monitors.md) | Client certificates (mTLS) for HTTP monitors | Accepted | 2026-11-21 |
| [0043](0043-separate-probe-image.md) | Separate lean probe binary and image (`pulsequorum-probe`) | Accepted | 2026-11-22 |
| [0044](0044-hardening-private-probes.md) | Hardening private probes in the customer network (local target policy and operating requirements) | Accepted | 2026-11-22 |
| [0045](0045-push-monitors.md) | Push monitors (heartbeat monitors) | Accepted | 2026-12-26 |
| [0046](0046-public-status-pages.md) | Public status pages per tenant | Accepted | 2026-12-26 |
| [0047](0047-additional-monitor-types.md) | Additional monitor types in stages | Accepted | 2026-12-26 |
| [0048](0048-post-quantum-cryptography-in-the-cluster.md) | Post-quantum cryptography for the inter-node connections | Accepted | 2026-12-26 |
| [0049](0049-security-audit-hardening.md) | Security audit hardening for schema, command level 17, and contract changes | Accepted | 2026-12-29 |
| [0050](0050-quantum-safe-access-tokens.md) | Quantum-safe access tokens (HS256 in local mode, ML-DSA with OIDC) | Proposed | 2026-12-31 |
