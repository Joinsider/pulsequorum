# STRIDE: Backup, Export, and Restore (AP-5.5a)

| | |
|---|---|
| **References** | NFA-SEC-08, FA-OBS-03, [ADR 0038](../adr/0038-backup-export-and-restore.md), runbook [backup.md](../operations/backup.md) |
| **As of** | 2026-12-04, branch `feat/AP5.5a-backup-format` |
| **Scope** | Export via API and CLI, backup file, restore RPC, measurement data import |

## Assets and Trust Boundaries

**Assets:** Business data of all tenants, password and token hashes, encrypted secrets (webhook URLs, monitor secrets) including data encryption keys (DEKs), audit log, measurement data.

**Trust boundaries:**

1. Browser or API client → REST API (`POST /api/v1/admin/backups`).
2. Node → backup file outside the cluster (operator's storage).
3. CLI → local node via the cluster port (`RestoreBackup`, mTLS).
4. Backup file → restore (content is not trusted until verified).

## Threats and Measures

| # | STRIDE | Threat | Measure | Residual risk |
|---|--------|-----------|----------|------|
| S1 | Spoofing | A tenant admin or a stolen API token triggers an export. | Only platform admin with session; API tokens (`ViaToken`) receive 403 (`internal/api/backups.go`). | A stolen admin session can export, only to a recipient the attacker knows; the audit log shows it. |
| S2 | Spoofing | Another node or a probe calls `RestoreBackup`. | Access level `VoterOnly` and additionally: certificate node ID must be the node's own (`internal/membership/restore.go`). The CLI runs on the node itself. | Whoever has the voter certificate of the node already has the node. |
| T1 | Tampering | Backup file is modified or truncated. | age authenticates every block; completion with counts and SHA-256; without completion no import (`internal/backup/format.go`). The new state is created in a copy and installed only after `quick_check` and count verification. | None. |
| T2 | Tampering | A validly encrypted but maliciously created file (attacker knows an operator public key) injects data. | age recipient backups can be created by anyone with the public key. However, restore requires the operator's identity to decrypt **and** runs only on the node with operator access into a fresh cluster. Every record is decoded with its type; unknown types and versions abort. | The operator must restore only their own files (runbook: checksum, origin). |
| T3 | Tampering | Restore overwrites a production cluster. | `checkFresh` before and after the build: leader, sole member, no business data, no `restored_from` marker (`CheckRestorable`). | None. |
| R1 | Repudiation | Export or restore goes unnoticed. | `RecordBackup` (command level 12) with actor, recipient fingerprints, and scope; for the API export **before** the first byte. CLI export: entry after writing, otherwise warning `complete but unaudited`. | At command level 12 only a log entry; CLI export with a failed audit is possible (deliberate, file remains). Restore with a failed audit remains applied (runbook). |
| I1 | Information disclosure | Backup file reaches third parties. | Encryption is mandatory; no plaintext mode. age X25519 or hybrid; passphrase only in the CLI, at least 16 characters, scrypt. The cluster cannot read recipient backups itself. | Hashes and metadata are readable to the finder after loss of the identity. |
| I2 | Information disclosure | DEKs or secrets end up in logs or error messages. | `SecretKey` hides the DEK in `String`, `GoString`, `LogValue`; DEKs are wiped after use (`Wipe`). Errors when decrypting and parsing name neither input nor key (`ErrDecrypt`, only record number for recipients). Passphrase and identity are never passed as arguments. | Go memory may hold copies (GC); no `mlock`. |
| I3 | Information disclosure | Temporary files (VACUUM copy, spool, restore state) remain. | Mode 0600 in `DATA_DIR`; removal via `defer` and at startup (`RemoveStaleBackupCopies`, `RemoveStaleSpools`). | After a crash until the next start, in `DATA_DIR`, which contains `state.db` anyway. |
| I4 | Information disclosure | The master key of the source cluster is needed for the target cluster and is distributed in the process. | DEKs are repacked into the backup and wrapped in the target with its own KEK; the old KEK never leaves the source cluster. | None. |
| I5 | Information disclosure | The download is stored by caches or browsers. | `Cache-Control: no-store`, `Content-Disposition: attachment`. | The browser saves the file to the download folder (encrypted). |
| D1 | Denial of service | Many parallel exports strain the node and disk. | At most one API export per node (429, `Retry-After`); read-index wait time limited (30 s, otherwise 503). | The CLI has no lock (usable only with node access). |
| D2 | Denial of service | Huge or endless restore streams fill the disk. | Spool limit 8 GiB (`ResourceExhausted`), identity at most 64 KiB, only one restore at a time (`ErrRestoreBusy`). | An 8 GiB spool needs free space in `DATA_DIR`. |
| D3 | Denial of service | A passphrase file with an extreme scrypt factor blocks the node when opened. | Work factor when decrypting capped at 20. | None. |
| D4 | Denial of service | A long download holds a read lock on `metrics.db` and lets the WAL grow. | Export reads a `VACUUM INTO` copy for the state; measurement data via its own read-only connection. The extended write deadline applies only to platform admins with session. | Measurement data export holds the read lock until the end (ADR 0013 C4, to be monitored). |
| E1 | Elevation of privilege | A restore elevates privileges (foreign admins, org bindings) in the target cluster. | Restore only into a fresh cluster that the operator sets up themselves; the cluster identity (CA, nodes, join tokens) is not taken over. CLI warns on differing `AUTH_MODE`. | The users and API tokens of the backup are valid afterward (intended, ADR 0038). |
| E2 | Elevation of privilege | Through the restore path, a tenant is assigned to another one. | Records are adopted unchanged with their tenant IDs; there is no tenant import into existing tenants (ADR 0038, 6B open). | None. |

## Open Points

- Restore test with a real multi-node cluster (follower join, fingerprints, restart) is still pending (acceptance FA-OBS-03).
- CLI export without a lock per node: deliberate, documented in the runbook.
- Marking `restored` on closed incidents (ADR 0038) is not implemented; no security consequence.
