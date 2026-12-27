# ADR 0038: Backup, Export and Restore

|                 |                                                                                                                                                                                                  |
|-----------------|--------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| **Status** | Accepted |
| **Date**       | 2026-11-19                                                                                                                                                                                       |
| **Decider** | Project owner                                                                                                                                                                                                                                                         |
| **References**       | FA-OBS-03, Z-S-04, FA-CLU-02, FA-CLU-09, FA-SEC-SEC, FA-TEN-01, FA-DAT-01, NFA-MNT-04, PF-01, PF-08, PF-12; ADR 0004, 0005, 0011, 0012, 0013, 0015, 0016, 0018, 0019, 0029, 0031; AP-5.4, AP-5.5 |

## Context

FA-OBS-03 requires a **consistent export** (configuration and optionally measurement data) via API and CLI, and a
**restore only into a fresh cluster**. Z-S-04 also names export and import of all data for a change of
backend (PostgreSQL, AP-5.4).

What already exists:

- **Two files per voter** (ADR 0004): `state.db` (data class A, written only by the FSM) and `metrics.db` (data class
  B, local per node, rollups computed locally, heartbeats with key `(node_id, incarnation, seq)`).
- **Raft snapshots** are `VACUUM INTO` of `state.db` (`StateStore.WriteSnapshot`); restore by swapping the file after
  `PRAGMA quick_check` (`RestoreSnapshot`). The applied index is stored in `fsm_meta` in the same file. `Fingerprint`
  hashes all replicated tables.
- **Secrets** (ADR 0011, 0015): AES-256-GCM with DEKs per epoch (`secret_keys`, wrapped with the KEK,
  `kek_fingerprint`). Format `v1|key_id|nonce|ct`, AAD contains table, object ID and field
  (`notification_channels.url_enc`, webhook headers, `monitors.secrets_json`, `signing_keys.private_key_enc`,
  `cluster_ca.key_enc`). The KEK never resides in the database: either external (`MASTER_KEY_FILE`/`MASTER_KEY`) or
  generated in `DATA_DIR/master.key`.
- **Hashes instead of secrets:** passwords (Argon2id), refresh sessions, API tokens (SHA-256), join tokens.
- **Cluster identity** in the Raft state: CA (`cluster_ca`), node register, incarnations, blocked nodes and
  certificates, join tokens.
- **Recovery CLI** (ADR 0019): `pulsequorum admin …`, online commands via the cluster port with the voter certificate,
  offline commands when the node is stopped, hand-over files in `DATA_DIR` (`recovery-revoke.json`).
- **`GetStatus`** returns `applied_index` and `commit_index` of each node.
- A read lock over `metrics.db` must not stay open for long (ADR 0013 C4, WAL growth).
- Command levels and expand/contract (ADR 0018): during a rolling update, two binary versions run side by side.

What other systems do (research):

- **Consul/Vault** (hashicorp/raft like us): `snapshot save` delivers a point-in-time snapshot of the Raft state.
  Restore runs on the leader via `raft.Restore`. According to the doc comment, `Restore` takes over the **current**
  Raft configuration instead of the one from the snapshot, so that a restore into a new cluster is possible. It leaves a
  gap in the log so that followers and new nodes receive the snapshot via InstallSnapshot. This is intended for disaster
  recovery into a fresh cluster. Vault requires `-force` if the snapshot is sealed with other keys.
- **etcd**: `etcdctl snapshot save` from a member with an integrity hash. `etcdutl snapshot restore` writes into a
  **new, empty** data directory and assigns **new member and cluster IDs**, so that old members cannot join by accident. A restore always starts a new logical cluster.
- **age** (`filippo.io/age`, BSD-3-Clause, format specification age-encryption.org/v1, current line v1.3.x):
  file encryption with X25519 recipients (also hybrid post-quantum) or passphrase (scrypt, work factor can be limited
  when decrypting). Streamed in blocks with STREAM-AEAD; truncation and manipulation are detected. The documentation advises
  against passphrases for automated workflows.

## Options

### Question 1: What is a backup?

**1A Physical Raft snapshot (Consul style).** The backup is the `VACUUM INTO` copy of `state.db` with metadata. The
restore loads it via `raft.Restore`.

- Pros: Code almost entirely exists. Exactly the replicated state; fingerprint comparable.
- Cons:
    - The copy contains the **cluster identity**: the CA key, the node register and the join tokens. A restored cluster
      would then trust the same node certificates as the old one. If both run, old nodes can talk to the new one (PF-01, PF-06).
    - The DEKs are wrapped with the old KEK. Without the old `master.key` all secrets are lost; with it, the backup and the key are often on the same volume.
    - The format is the SQLite schema of a specific migration version. It is not suitable for the change to PostgreSQL
      (Z-S-04) and not for exporting a single tenant.
    - Measurement data (`metrics.db`) is not included.

**1B Physical copy of both files, restore offline (etcd style).** `VACUUM INTO` of `state.db` and `metrics.db`;
restore writes a new `DATA_DIR` and replaces the identity.

- Pros: Measurement data complete. New identity as with etcd.
- Cons: The format problems of 1A remain. `metrics.db` can be several GB and needs double the space during export.
  Rollups are local per node; a copy distributes to all voters data that was never computed there.
  An offline-written `state.db` does not fit an empty Raft log: followers that catch up from the log instead of
  via snapshot would not see the data.

**1C Logical, versioned export, restore via a built snapshot file and `raft.Restore`.** ← proposed

- Export: an NDJSON stream with one record per object, own data types in the new package `internal/backup`, independent
  of the SQLite schema. The source is a `VACUUM INTO` copy of `state.db` (consistency point, see question 3).
- Restore: The leader of the fresh cluster builds a new `state.db`. It takes its **own** identity (CA, nodes,
  KEK-wrapped DEKs, command level) and inserts the domain data from the backup. It loads the file via `raft.Restore`.
  Followers and new nodes receive it via InstallSnapshot because of the gap in the log.
- Pros: Identity and domain data are separated. One format for backup, backend change and later tenant export.
  Older format versions remain readable, independent of migrations. For PostgreSQL the same importer writes directly into
  one transaction.
- Cons: Separate export and import code per table, which must grow with every schema change. A test helps here, one that
  maps each table from `sqlite_master` to a rule: exported or deliberately excluded.

**1D Logical export, import via normal Raft commands** (`PutEntity`, `Batch`).

- Pros: No special paths in the FSM; every record passes validation.
- Cons: There are no commands for incidents, status history, audit log, password hashes or tombstones. The FSM
  resets timestamps and revisions; audit entries would become entries of the import. Tens of thousands of log entries,
  slow, and an abort leaves a half-imported cluster.

### Question 2: Scope

**2A Configuration only** (tenants, plans, users, monitors, channels, maintenance windows, API tokens).

**2B Configuration and history from class A always, measurement data optional.** ← proposed

- Always included: the entire domain state from class A, including incidents, status history and audit log.
- With `--metrics`: condensed measurement data from `metrics.db` (`uptime_rollups`, `latency_minutes`, `series`), optionally from a point in time onward.

**2C Additionally raw heartbeats.** They are only kept for 48 h, are bound to node ID and incarnation, and make up the bulk
of the data volume.

### Question 3: Consistent point in time

**3A Export only on the leader** after `raft.Barrier`.

- Cons: The API would have to forward to the leader, and large downloads would load the leader.

**3B Export on every voter with read index.** ← proposed

1. The node reads the `commit_index` of the leader: on the leader itself after `Barrier`, on a follower via
   `GetStatus` over mTLS.
2. It waits until its `applied_index` reaches this value (time limit, then 503).
3. It creates a copy of `state.db` in `DATA_DIR` via `VACUUM INTO`. It reads the export only from this copy.
4. The manifest contains the applied index **from the copy**, the command level and the fingerprint of the copy. The
   fingerprint can be checked against the cluster's checkpoints (ADR 0025).

- Measurement data is class B and never exactly consistent. The export reads it page by page (keyset, short read transactions,
  ADR 0013 C4) up to a cutoff `cutoff_ms` = `last_issued_at_ms` of the copy. Retention may remove the oldest rows
  during the export; this is documented.

**3C One long read transaction across both files.** Violates ADR 0013 C4, because it blocks checkpoints.

### Question 4: Secrets and master key

**4A Export ciphertexts and wrapped DEKs unchanged.** The operator backs up the KEK separately.

- Cons: With a generated KEK (default, ADR 0011 option B) the key lies in `DATA_DIR`. If the cluster is lost, it is usually lost too.
  The restore would additionally need a way to load a foreign KEK.

**4B Re-wrap DEKs with a passphrase-based key, own procedure** (scrypt or Argon2id from `x/crypto`
plus AES-GCM). The rest of the export remains unencrypted.

- Cons: Own cryptographic format. Password hashes, token hashes, email addresses, internal monitor targets and the
  audit log would be in cleartext in the file.

**4C Encrypt the entire export with age, DEKs inside unwrapped, ciphertexts unchanged.** ← proposed

- The age format is the envelope. The DEKs are **re-packaged with age** in the export instead of with the KEK. Every value remains
  the ciphertext from `state.db`, with unchanged `key_id` and AAD. No cleartext of a secret arises during export;
  only the DEKs are briefly in memory.
- Recipients:
    - **X25519 recipients** (`age1…`, recommended, also hybrid PQ). The cluster can create backups but cannot read them.
      This suits automated backups.
    - **Passphrase** (scrypt, CLI only, at least 16 characters, input as with `reset-password`). When decrypting, the
      scrypt work factor is limited.
- Restore: The DEKs are wrapped with the KEK of the **new cluster** and stored with the same `key_id`s. The old
  KEK is never needed.
- Encryption is **mandatory**; an unencrypted export is not provided.

**4D Export secrets in cleartext.** Excluded (FA-SEC-SEC, ADR 0015).

### Question 5: Restore only into a fresh cluster

**5A Document only.**

**5B Enforce on the server, new cluster identity.** ← proposed

The leader accepts a restore only if all of the following conditions hold:

- The Raft configuration has **exactly one voter**, namely itself, and the register contains no other node.
- There is **no domain data**: only the tenants `default` and `_system` created at bootstrap, only the
  default plans, no users, monitors, channels, maintenance windows, API tokens or incidents. In local mode, the
  restore must therefore run before setup.
- `fsm_meta` contains no restore marker (`restored_from`).
- The call contains the confirmation `--yes`. Without it, the CLI only shows a dry run: manifest, counts per type,
  source cluster, time.

The identity of the fresh cluster remains: CA, node ID, KEK and its own bootstrap DEK. As with etcd, nodes of the
old cluster therefore can neither join nor talk via mTLS. Not taken over: CA, node register,
incarnations, blocked nodes and certificates, join tokens, refresh sessions (everyone logs in again),
signing keys, request dedup, alert outbox, unconfirmed alerts and active system alerts. The rationale is in the
table under "Decision".

**5C Restore into running clusters too (Consul style).** This could be used to roll back an error. However, `raft.Restore`
has the leader commit before its followers. Existing sessions, outbox and node register would have to be merged.
This is tempting for rollback after an update (ADR 0018), but not required.

### Question 6: Who may export?

**6A Only `platform-admin`, always the whole cluster.** ← proposed for AP-5.5

**6B Additionally `tenant-admin` for their own tenant.** Without secrets, because the DEKs apply cluster-wide and a tenant must never receive them (tenant boundary). Secret fields would appear as `***`. Channels would then be without URL; import only
into an empty tenant. Useful for tenant migrations, but a separate import path and separate tests of the tenant boundary. →
open question, not in AP-5.5.

### Question 7: API or CLI

**7A CLI only.** **7B API only.** **7C Export via API and CLI, restore only via CLI.** ← proposed

- Restore requires access to the host. Whoever has that already controls the node (as with ADR 0019). A restore endpoint in the public
  API would be a new attack surface for a one-time action.

## Decision

**1C, 2B, 3B, 4C, 5B, 6A, 7C.** Format and encryption with age.

**1. Format `pulsequorum-backup`, version 1**

- File `*.ucbak` = age (gzip (NDJSON)). Only `compress/gzip` and `encoding/json` from the standard library, plus
  `filippo.io/age`.
- Line 1 is the **header**: `format`, `format_version` (integer), program version, `backup_id` (UUIDv7),
  `created_ms`, source node, `applied_index`, `command_level`, fingerprint, auth mode, scope (`metrics`,
  `metrics_from_ms`, `cutoff_ms`).
- Then follow the records `{"t":"<type>","v":<type version>,"d":{…}}` in a fixed order: `secret_key` (DEK raw,
  `key_id`, `created_ms`, `retired_ms`), then `plan`, `tenant`, `deleted_tenant`, `user`, `notification_channel`,
  `monitor` (with tags and `secrets` as ciphertext), `monitor_channel`, `maintenance_window`, `api_token`, `incident`,
  `status_history`, `audit`. With `--metrics`, `series`, `uptime_rollup` and `latency_minute` follow.
- The last line is the **trailer**: count per type and SHA-256 over all previous lines. If the trailer is missing or
  incorrect, the restore fails.
- The age envelope detects manipulation and truncation (authenticated blocks). The trailer detects an export aborted on the producer side. There is no signature over the origin in version 1 (open question 4).
- **Versioning:** A binary always writes its `format_version` and reads all versions from 1 up to its own.
  It rejects a newer version with the message "at least version … required". Unknown fields or types are an error,
  so that nothing is lost silently. New fields increase the type version, new types the
  `format_version`. During a rolling update every voter writes its own version. The restore therefore runs
  with a binary that is at least as new as the exporter, typically the newest.

**2. What is taken over?** A test maps each table from `sqlite_master` of both files to exactly one row. A
new table without an entry makes the test fail.

| Table                                                                                                                                                                                                                              | Treatment                                                               |
|--------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|--------------------------------------------------------------------------|
| `tenants`, `plans`, `deleted_tenants`, `users`, `monitors`, `monitor_tags`, `notification_channels` (incl. system channels), `monitor_channels`, `maintenance_windows`, `api_tokens`, `incidents`, `monitor_status_history`, `audit_log` | exported, IDs and revisions remain (AAD of the ciphertexts stays valid) |
| `secret_keys`                                                                                                                                                                                                                        | DEKs raw in the age envelope, wrapped with the new KEK on restore       |
| `monitor_states`                                                                                                                                                                                                                     | not exported, monitors start in `pending` after the restore         |
| open incidents                                                                                                                                                                                                                     | closed at restore at `cutoff_ms`, marked `restored`       |
| `cluster_ca`, `nodes`, `node_incarnations`, `revoked_nodes`, `revoked_certs`, `join_tokens`                                                                                                                                          | never, new identity                                                      |
| `signing_keys`, `refresh_sessions`                                                                                                                                                                                                   | never, new sign-in required                                                      |
| `request_dedup`, `alert_outbox`, `unconfirmed_alerts`, `system_alerts`, `fsm_meta`                                                                                                                                                   | never, volatile or cluster-related                                        |
| `metrics.db`: `series`, `uptime_rollups`, `latency_minutes`                                                                                                                                                                          | optional (`--metrics`)                                                   |
| `metrics.db`: `heartbeats`, `minutes`, `rollups` (old), `stream_positions`, `degraded_alerts`, `purged_tenants`, `meta`                                                                                                              | never                                                                      |

**3. Export**

- **CLI:**
  `pulsequorum admin backup --out <file> (--recipient age1… | --recipients-file <f> | --passphrase-file <f> | passphrase from stdin) [--metrics [--metrics-since <duration>]]`.
  Online like `reset-password`: reads the local `DATA_DIR`, fetches the `commit_index` via the cluster port (voter mTLS)
  and writes the file with 0600. `--out -` writes to stdout.
- **API:** `POST /api/v1/admin/backups`, only `platform-admin`, not for API tokens. The body contains `recipients` (only
  X25519, no passphrase over HTTP), `includeMetrics` and `metricsSince`. The response is a streamed
  `application/octet-stream` with `Content-Disposition`. At most one export at a time per node (otherwise 429). The SPA
  gets a button in the cluster view.
- Both paths use the same function `backup.Export(ctx, src, w, opts)`. The `VACUUM INTO` copy lies as
  `.backup-*.db` in `DATA_DIR` and is deleted afterwards, including on abort.
- Every export creates an audit entry `backup.export` (actor, recipient fingerprints, scope, `backup_id`). For this there is the new command `RecordBackup` with command level **12** (ADR 0018; assignment of the P5 levels see roadmap P5).
  Before the level is raised, logging is only done via `slog`.

**4. Restore**

- **CLI:** `pulsequorum admin restore --in <file> (--identity-file <f> | --passphrase-file <f> | stdin) [--yes]`,
  online against the local node.
- Procedure:
    1. The CLI decrypts and fully checks the file: header, format version, types, trailer. Only then does it
       touch the cluster. Without `--yes` it ends here with the dry run.
    2. With `--yes` it streams the **encrypted** file and the identity or passphrase via the cluster port (new RPC `RestoreBackup`,
       voter certificate only, local node only) to the server. The identity is never passed as an argument and never logged.
    3. The server checks the conditions from 5B.
    4. It builds a new `state.db` as a temporary file (0600) in `DATA_DIR`: `VACUUM INTO` of its own `state.db`
       (identity, command level), domain data from the backup in one transaction, DEKs wrapped with its own KEK,
       marker `restored_from = <backup_id>` in `fsm_meta`. This is followed by `quick_check` and a check of the counts
       against the trailer.
    5. It loads the file via `raft.Restore`, then immediately proposes `RecordBackup{restored}` (audit, and
       the applied index moves past the snapshot) and deletes the temporary file.
    6. With `--metrics` it imports the measurement data into its own `metrics.db` (see 5).
- Afterwards, further voters join normally with a new join token and receive the state via InstallSnapshot.
- The importer works against an interface `backup.Target`, not directly against SQLite. For PostgreSQL (AP-5.4)
  the same implementation writes into one transaction.

**5. Measurement data after the restore**

- `metrics.db` is local per node; rollups are not replicated. Each voter therefore imports the measurement data itself:
  on the leader during the restore, on every further voter after joining, with
  `pulsequorum admin restore-metrics --in <file> …`. This is purely local, without Raft.
- The command checks that `backup_id` matches the marker `restored_from`, and is idempotent (marker in `metrics.db`).
- Series of old node IDs are retained as historical series. The uptime calculation across all reporters is not affected by this.
- A voter without import shows no history for the time before the restore. `GetStatus` reports whether the import has
  taken place, and the cluster view shows a hint.

**6. Dependency**

- `filippo.io/age` (BSD-3-Clause, on the allow list of ADR 0010). The version pinned is the current v1.3.x version at the time of implementation. The transitive dependencies (incl. `golang.org/x/crypto`, already present) are checked by `make licenses`.
- No custom cryptographic format is built.

**7. Operations**

- A runbook `docs/operations/backup.md` describes export, storage, restore step by step, measurement data per voter,
  auth mode and common errors.
- It recommends X25519 recipients whose private key is kept offline, and regular restore tests.
- Recurring backups run externally in version 1 (cron or systemd timer with `admin backup`), see open question 5.
- The restore takes over tenant bindings to organizations (ADR 0027–0029). The new cluster must therefore run with the
  same `AUTH_MODE` and issuer. The CLI warns if they differ from the header.

## Consequences

- **Positive:**
    - One format for backup, backend change and later tenant migrations. Independent of the SQLite schema and readable across
      several versions.
    - No cleartext secret arises during export. The old KEK is not needed for the restore, so the most common trap (backup without key) disappears.
    - With X25519 recipients a compromised cluster cannot read its own backups.
    - The fresh cluster keeps its own identity. Old nodes cannot interfere (as with etcd, PF-01).
    - The restore reaches all voters via the proven InstallSnapshot path, without a half-imported state.
- **Negative / risks:**
    - For every new table, export and import code is needed or a deliberate exclusion. The mapping test
      enforces the decision, not its correctness.
    - Whoever loses the passphrase or the age key loses the backup. This is intentional.
    - A backup contains password and token hashes. API tokens remain valid after a restore.
    - Measurement data must be imported per voter. A forgotten import shows only as a hint.
    - A restore with a binary older than the exporter is not possible.
    - If old and new clusters run in parallel, both check the same targets and alert twice (documented).
    - `raft.Restore` is used for the first time. The tests must cover restart, follower join and fingerprints after the
      restore.
- **Follow-up work:**
    - Package `internal/backup` (format, export, import, mapping test).
    - CLI `admin backup`, `admin restore`, `admin restore-metrics`.
    - RPC `RestoreBackup`, command `RecordBackup` with command level.
    - API `POST /admin/backups` and SPA button.
    - Runbook, restore test (acceptance FA-OBS-03), STRIDE supplement.
    - Refine requirements specification FA-OBS-03 (format, encryption requirement, measurement data per voter).
    - Not part of this ADR: CA rotation (FA-PKI-05, also AP-5.5); it gets its own ADR.

### Open questions for the project owner

1. **Tenant export (6B):** Should a `tenant-admin` be able to export their tenant and import it into an empty tenant,
   without secrets? Proposal: not in AP-5.5; later with its own ADR.
2. **Raw heartbeats (2C):** Are condensed measurement data sufficient, or should the last 48 h of raw heartbeats be included optionally?
   Proposal: not in version 1.
3. **Passphrase:** Allow only in the CLI (proposal) or also in the API in the body?
4. **Signature:** Is the integrity of the age envelope sufficient, or should a backup additionally be signed (e.g. Ed25519 with
   a key of the operator)? Proposal: not in version 1.
5. **Scheduled backups in the server** (`BACKUP_SCHEDULE`, `BACKUP_DIR`, `BACKUP_RECIPIENTS` on the leader, rotation of
   files): now, later or never? Proposal: later. Version 1 runs externally via cron.
6. **Restore into a running cluster (5C)** as rollback after a failed update: keep deliberately excluded?
7. **API tokens after the restore:** keep valid (proposal, automation continues to run) or revoke all?

## Approval

| Date      | Status   | By  | Note |
|------------|----------|--------|-----------|
| 2026-11-19 | Proposed | Claude |           |
| 2026-11-20 | Accepted | Project owner | in chat; open questions adopted as proposed |
| 2026-12-04 | Clarified | Project owner | in chat: The audit entry `backup.export`/`backup.restore` contains actor and `backup_id`; recipient fingerprints and scope are only in the Raft entry `RecordBackup`, no detail column in `audit_log` |
