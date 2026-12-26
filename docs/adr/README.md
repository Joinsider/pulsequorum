# Architecture Decision Records

Ablauf und Regeln: siehe [CLAUDE.md – Regel 2](../../CLAUDE.md#regel-2-adr-vor-jeder-großen-änderung). Vorlage: [0000-template.md](0000-template.md).

Nur der Projektinhaber setzt einen ADR auf **Accepted**.

| Nr. | Titel | Status | Datum |
|-----|-------|--------|-------|
| [0001](0001-repository-structure-and-build.md) | Repository-Struktur, Build und Einbettung der SPA | Accepted | 2026-10-19 |
| [0002](0002-go-http-stack.md) | Go-HTTP-Stack, Konfiguration und Logging | Accepted | 2026-10-19 |
| [0003](0003-api-contract-and-code-generation.md) | API-Vertrag (OpenAPI) und Codegenerierung | Accepted | 2026-10-19 |
| [0004](0004-persistence.md) | Persistenzschicht (SQLite, Schema, Migrationen, Repository) | Accepted | 2026-10-19 |
| [0005](0005-consensus-raft.md) | Konsens mit hashicorp/raft und FSM-Design | Accepted | 2026-10-19 |
| [0006](0006-inter-node-communication.md) | Inter-Node-Kommunikation, mTLS und Heartbeat-Replikation | Accepted | 2026-10-19 |
| [0007](0007-frontend-stack.md) | Frontend-Stack | Accepted | 2026-10-19 |
| [0008](0008-local-authentication.md) | Lokale Authentifizierung und Token-Handling in der SPA | Accepted | 2026-10-19 |
| [0009](0009-ci-cd-and-release.md) | CI/CD, Qualitäts-Gates und Release | Accepted | 2026-10-19 |
| [0010](0010-licensing.md) | Lizenzierung, CLA und Abhängigkeitslizenzen | Accepted | 2026-10-19 |
| [0011](0011-secret-management.md) | Verschlüsselung von Geheimnissen (Envelope Encryption) | Accepted | 2026-10-19 |
| [0012](0012-clarifications-from-spikes.md) | Präzisierungen aus den Spikes (Raft, SQLite) | Accepted | 2026-10-19 |
| [0013](0013-persistence-sqlite-spike-results.md) | Persistenz: Ergebnisse des SQLite-Spikes | Accepted | 2026-10-19 |
| [0014](0014-notifications.md) | Benachrichtigungen: Kanäle, Outbox und Versand (Shoutrrr) | Accepted | 2026-10-19 |
| [0015](0015-secrets-in-monitor-configurations.md) | Geheimnisse in Monitor-Konfigurationen | Accepted | 2026-10-22 |
| [0016](0016-compact-metrics-schema.md) | Kompaktes Schema für Latenz-Minuten und Rollups | Accepted | 2026-10-22 |
| [0017](0017-monitor-assignment.md) | Zuweisung von Monitoren an Nodes, Node-Register und Node-Gesundheit | Accepted | 2026-10-23 |
| [0018](0018-rolling-updates-and-feature-gates.md) | Rolling Updates: Befehlsversionen, Feature-Gate und Expand/Contract | Accepted | 2026-10-23 |
| [0019](0019-recovery-cli.md) | Recovery-CLI: Quorumverlust und Admin-Passwort | Accepted | 2026-10-25 |
| [0020](0020-measuring-and-testing-clock-skew.md) | Uhrversatz zwischen Nodes messen und testen | Accepted | 2026-11-15 |
| [0021](0021-consensus-evaluation-on-the-leader.md) | Konsens-Bewertung auf dem Leader in Bewertungsrunden | Accepted | 2026-11-16 |
| [0022](0022-node-self-health.md) | Node-Selbstgesundheit (Konnektivität) und Ausschluss aus der Bewertung | Accepted | 2026-11-16 |
| [0023](0023-alert-throttling-bundling-flapping.md) | Alert-Drosselung, Bündelung, dauerhafte Fehler und Flapping | Accepted | 2026-11-16 |
| [0024](0024-degraded-mode-and-correction.md) | Degraded-Modus, Absender-Sicht und Korrektur nach Quorum-Rückkehr | Accepted | 2026-11-16 |
| [0025](0025-self-monitoring-and-system-alerts.md) | Selbstüberwachung, Systemalerts und Prometheus-Metriken | Accepted | 2026-11-17 |
| [0026](0026-do-not-bundle-down-alerts.md) | DOWN-Alerts werden durch die Bündelung nicht zurückgehalten | Accepted | 2026-11-17 |
| [0027](0027-oidc-integration.md) | OIDC-Anbindung mit Profilen (generisch und Zitadel) | Accepted | 2026-11-17 |
| [0028](0028-roles-from-userinfo-and-client-id.md) | Rollen aus `/userinfo` und `client_id` als Ersatz für `azp` | Accepted | 2026-11-17 |
| [0029](0029-tenant-management-plans-limits.md) | Mandantenverwaltung, Pläne, Limits und Auto-Provisionierung | Accepted | 2026-11-17 |
| [0030](0030-ssrf-enforcement.md) | SSRF-Durchsetzung: Bereichslisten, Prüfung beim Speichern, DNS-Antworten | Accepted | 2026-11-18 |
| [0031](0031-api-tokens-audit-bulk-actions.md) | API-Tokens, Audit-Log und Massenaktionen | Accepted | 2026-11-18 |
| [0032](0032-migration-local-to-oidc.md) | Migration von `local` nach `oidc` | Accepted | 2026-11-18 |
| [0033](0033-gap-between-gapjob-and-live-aggregator.md) | Lückenlose Übergabe vom GapJob an den Live-Aggregator | Accepted | 2026-11-18 |
| [0034](0034-probe-protocol-and-buffer.md) | Probe-Protokoll, Keepalive, Failover und lokaler Puffer | Accepted | 2026-11-20 |
| [0035](0035-private-probes-and-tenant-binding.md) | Private Probes, Mandantenbindung und Probe-Alerts | Accepted | 2026-11-20 |
| [0036](0036-external-frontend-and-client-failover.md) | Externes Frontend und Client-Failover | Accepted | 2026-11-20 |
| [0037](0037-postgresql-backend-and-lease-leader.md) | PostgreSQL-Backend und Lease-basierte Leaderwahl | Accepted | 2026-11-20 |
| [0038](0038-backup-export-and-restore.md) | Backup, Export und Restore | Accepted | 2026-11-20 |
| [0039](0039-ca-rotation.md) | CA-Rotation mit überlappendem Trust-Bundle | Accepted | 2026-11-20 |
| [0040](0040-ci-cd-hardening-and-manual-releases.md) | CI/CD-Härtung und manuell ausgelöste, signierte Releases | Accepted | 2026-11-20 |
| [0041](0041-project-name-and-publication.md) | Projektname Pulsequorum und Veröffentlichung als öffentliches Repository | Accepted | 2026-11-20 |
| [0042](0042-client-certificates-for-http-monitors.md) | Client-Zertifikate (mTLS) für HTTP-Monitore | Accepted | 2026-11-21 |
| [0043](0043-separate-probe-image.md) | Eigenes schlankes Probe-Binary und -Image (`pulsequorum-probe`) | Accepted | 2026-11-22 |
| [0044](0044-hardening-private-probes.md) | Härtung privater Probes im Kundennetz (lokale Zielrichtlinie und Betriebsvorgaben) | Accepted | 2026-11-22 |
| [0045](0045-push-monitors.md) | Push-Monitore (Heartbeat-Monitore) | Accepted | 2026-12-26 |
| [0046](0046-public-status-pages.md) | Öffentliche Statusseiten pro Mandant | Accepted | 2026-12-26 |
| [0047](0047-additional-monitor-types.md) | Weitere Monitortypen in Stufen | Accepted | 2026-12-26 |
| [0048](0048-post-quantum-cryptography-in-the-cluster.md) | Post-Quanten-Kryptografie für die Inter-Node-Verbindungen | Accepted | 2026-12-26 |
