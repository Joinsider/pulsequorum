# Backup, export and restore

This runbook describes how the state of a cluster is exported in encrypted form and restored into a fresh cluster (FA-OBS-03, ADR 0038). Export happens through the admin UI, the REST API, and the CLI `pulsequorum admin backup`; restore only runs through the CLI `pulsequorum admin restore`. The commands run in the same image as the server and read the same configuration (`DATA_DIR`, `CLUSTER_ADVERTISE`, `AUTH_MODE`, `MASTER_KEY_FILE`, …). The examples shorten this to `pulsequorum admin …`.

## 1. Overview

**What a backup contains**

- The functional state of the cluster from `state.db`: tenants, plans, deleted tenants, users (with password hashes), monitors with tags, notification channels (including system channels), monitor–channel assignments, maintenance windows, API tokens (hashes only), incidents, status history, and the audit log.
- The data keys (DEKs) of the cluster. In the export they are re-wrapped with the key of the file, not with the master key (see section 2). Secrets such as webhook URLs remain as encrypted values.
- With `--metrics`, additionally the consolidated measurement data from `metrics.db`: series, uptime rollups, and latency minutes. With `--metrics-since`, only the measurement data from a point in time onward, for example the last 720 hours.
- Header (format, version, backup ID, source node, applied index, command level, `AUTH_MODE`, scope, and cut-off date `cutoff_ms`) and trailer with the count per type and a SHA-256 over all lines.

**What a backup does not contain**

- The cluster identity: CA, node register, incarnations, revoked nodes and certificates, join tokens. The target cluster keeps its own identity. For the CA, see section 8.
- The master key (`master.key` or `MASTER_KEY_FILE`) of the source cluster.
- Refresh sessions and signing keys. All users must sign in again after a restore.
- Volatile state: request deduplication, alert outbox, unconfirmed and active system alerts, alarm states of probes (`probe_alerts`), and the monitor state (`monitor_states`). Monitors start in `pending` after the restore.
- Raw heartbeats from `metrics.db` (`heartbeats`). The tables `minutes` and `rollups` are only included with `--metrics`.

**Format:** The file (extension `.ucbak`) is `age(gzip(NDJSON))`. The age envelope authenticates every block; truncated or manipulated files are detected. An unencrypted output does not exist.

**Encryption:** There are two types of recipients.

- **age public keys.** Recommended, specifically hybrid keys with a post-quantum component (`age1pq1…`). Classic X25519 keys (`age1…`) still work. The cluster can create such backups, but cannot read them. Up to 16 recipients per backup.
- **Passphrase** (scrypt). Only in the CLI, never over HTTP. At least 16 characters. When decrypting, the scrypt work factor is limited to 20.

## 2. Preparing keys

The keys are created outside the cluster with the tool `age-keygen` from the [age](https://age-encryption.org) project (not part of Pulsequorum):

```bash
age-keygen -pq -o pq-backup-identity.txt   # hybrid, post-quantum; the file contains the private key
age-keygen -y pq-backup-identity.txt       # prints the public key (age1pq1…) for the identity
```

- **Why hybrid:** A backup file can be copied today and decrypted later with a quantum computer. The hybrid key remains secure as long as either of the two methods holds (ADR 0048).
- **Requirement:** age version 1.3 or later. If `age-keygen` does not know the option `-pq`, update age first. Without `-pq`, a classic X25519 key (`age1…`) is created.
- **Do not mix:** All recipients of a backup must be of the same type. Hybrid and classic keys together are rejected, because the classic one would cancel the protection. When switching, replace all recipients together. Keep the old identities for as long as there are backups that only they can open.

- The **public key** (`age1pq1…`) goes to the cluster, during export with `--recipient` or into the file for `--recipients-file` (one line per key; `#` starts a comment).
- The **identity file** (`AGE-SECRET-KEY-PQ-…`, classic `AGE-SECRET-KEY-…`) belongs offline, for example in a password manager or vault, **not** on the same host and in the same volume as `DATA_DIR`. Whoever loses it cannot open the backup anymore. This is intentional.
- Recommendation: two keys at separate locations. Each of the identities opens the file; specify both public keys as recipients.
- A passphrase is less suitable for scripts and automation; it would then sit in a file on the host. If you use a passphrase, use `--passphrase-file` with a protected file.

**The master key is not needed for the restore.** The data keys are encrypted in the backup with the file, not with the master key of the old cluster. The target cluster wraps them with its own master key.

**The master key is, however, needed for the export.** The export decrypts the DEKs of the source cluster. If `master.key` or `MASTER_KEY_FILE` is not accessible, the CLI aborts with `master key: …`. Therefore, back up the master key of the cluster separately (`MASTER_KEY_FILE`, see [compose.md](compose.md)); without it, no new backups can be created.

## 3. Export

Export is only possible for platform administrators with a session. API tokens are rejected with 403.

### 3a. Via the UI or the REST API

In the cluster view of the admin UI, the "Create backup" button opens a dialog: age public keys (one per line), optionally metrics with a time range. The download starts automatically after creation.

The same via the API: `POST /api/v1/admin/backups` with JSON:

```json
{
  "recipients": ["age1…"],
  "includeMetrics": true,
  "metricsSince": "720h"
}
```

- `metricsSince` is a Go duration (for example `720h`) and is only allowed together with `includeMetrics`. Without it, all measurement data is included.
- The response is a stream `application/octet-stream` with `Content-Disposition: attachment; filename="pulsequorum-<id>.ucbak"`, `Cache-Control: no-store`, and the header `X-Backup-Id`. Save the file unchanged.
- The export runs on the node that receives the request. It waits until this node has applied all entries that the leader had committed at the time of the request (read index). The export is therefore a consistent point in time.
- Before the first byte, the cluster writes the audit entry `backup.export` with the user as actor. If the command level of the cluster is lower than 12, the entry is only recorded in the node's log (`backup export recorded locally only`).
- Via the API, at most one export per node runs at a time.

| Status | Meaning | Remedy |
|--------|---------|--------|
| 401 | Not signed in | Sign in again. |
| 403 | API token or no platform administrator role | Export with an admin session. |
| 422 | Invalid recipients (not `age1…`, hybrid and classic mixed, more than 16), `metricsSince` without `includeMetrics`, or invalid duration | Check the field errors in the response. |
| 429 | An export is already running on this node; `Retry-After: 30` | Wait and retry. |
| 503 | Node is not yet in sync with the leader; `Retry-After: 5` | Retry. If it persists, check quorum and network ([cluster.md](cluster.md)). |

### 3b. Via the CLI

The CLI runs on the node (with Docker Compose, for example `docker compose exec`). The node must be running and the cluster must have a leader.

```bash
pulsequorum admin backup --out <file> \
  (--recipient age1… | --recipients-file <file> | --passphrase-file <file> | passphrase on stdin) \
  [--metrics [--metrics-since <duration>]]
```

Example with a recipients file (the path applies inside the container; the file must be readable there), output to stdout and storage on the host:

```bash
docker compose exec -T <service> /pulsequorum admin backup \
  --out - \
  --recipients-file /run/secrets/pq-recipients.txt \
  --metrics --metrics-since 720h \
  > /srv/backups/pq-$(date -u +%Y%m%dT%H%M%SZ).ucbak
```

- `--out` is required. `-` writes to stdout; messages then go to stderr.
- The file is created with mode 0600 as `<file>.partial` and is only renamed after it has been completely written. Existing files are never overwritten.
- Without recipients, the passphrase is read from stdin. On a terminal, entered twice without display; otherwise as one line (pipe, script). With `--passphrase-file`, from a file. Recipients and passphrase are mutually exclusive.
- `--metrics-since` requires `--metrics`; the duration is a Go value (`720h`, `24h`).
- At the end, the CLI reports the backup ID, the applied index, and the count per type. From command level 12, the export is recorded in the cluster audit log as `backup.export` with actor `cli:<node-id>`; the file has then already been written.

## 4. Retention

- **Store off-cluster.** The encrypted file does not belong on the same volume or host as `DATA_DIR`. File name with timestamp and backup ID, for example `pq-<time>-<id>.ucbak`.
- **Keep the identity separately** (see section 2). Never store the file and the key together.
- **Run restore tests regularly.** A dry run (without `--yes`) only checks the file and key; it shows scope and quantities, but does not restore a cluster. A real test is a restore into a fresh test cluster. Compare its result with the source cluster (quantities per type, cut-off date).
- **Mind the size.** The restore accepts an encrypted file up to 8 GiB (8589934592 bytes). The server rejects larger files. If the measurement data grows, use `--metrics-since` or export without `--metrics`.
- **Access protection.** The file contains password and token hashes, user data, monitor targets, and the audit log. It is not public, even if it is encrypted.
- **Format version.** A restore only succeeds with a binary that is at least as new as the one of the exporter (`at least format version … required`). Best to restore with the latest binary.

## 5. Restore

A restore imports the backup into a **fresh** cluster. It is not intended for a running cluster and cannot be repeated afterwards (the restore marker prevents it). The only way back is a new, empty cluster.

### 5.1 Prerequisites

The server checks all points (ADR 0038, 5B, `CheckRestorable`); if one is violated, the restore aborts.

- The target node is the **only** member of the Raft configuration and the **leader**. Non-voters count as well.
- The node register contains no other node.
- The tables `users`, `monitors`, `monitor_tags`, `notification_channels`, `monitor_channels`, `maintenance_windows`, `api_tokens`, `incidents`, `monitor_status_history`, and `deleted_tenants` are empty.
- Only the tenants `default` and `_system` exist; only the default plans exist.
- `fsm_meta` contains no restore marker `restored_from`.
- `CLUSTER_ADVERTISE` is set. The node is running.
- In `AUTH_MODE=local` mode, the restore must run **before** setup. The first administrator creates a user, and then the cluster is no longer fresh.

### 5.2 Procedure

**1. Bootstrap a fresh cluster.** Start a single voter with an empty `DATA_DIR`, a set `CLUSTER_ADVERTISE`, and **without** `CLUSTER_JOIN`. It forms a new cluster and becomes leader. Do not yet start further nodes.

**2. Dry run.** Without `--yes`, the CLI decrypts and checks the entire file and shows its content. The dry run does not connect to the cluster.

```bash
pulsequorum admin restore --in /srv/backups/pq-…ucbak --identity-file /run/secrets/pq-identity.txt
```

The output shows backup ID, creation time, source node, read index, command level, `AUTH_MODE`, scope, cut-off `cutoff`, and the quantities per type. It ends with `dry run only; rerun with --yes to restore into this fresh cluster`.

If `AUTH_MODE` does not match the header, the CLI warns (`the backup was made with AUTH_MODE=…`). The restore keeps the tenant bindings to organizations. The new cluster must therefore run with the same `AUTH_MODE` and issuer.

**3. Perform the restore.** With `--yes`:

```bash
pulsequorum admin restore --in /srv/backups/pq-…ucbak --identity-file /run/secrets/pq-identity.txt --yes
```

Instead of `--identity-file`, you can also use `--passphrase-file <file>` or the passphrase from stdin. The identity is streamed to the local node over the cluster port, never passed as an argument, and not logged.

The server:

1. checks the prerequisites from 5.1,
2. builds a new `state.db`: own identity and own command level, functional data from the backup, DEKs wrapped with its own master key, marker `restored_from`,
3. checks the quantities against the trailer of the file,
4. installs the file via `raft.Restore` (Raft snapshot),
5. writes the audit entry `backup.restore`,
6. imports the measurement data on the leader, if the backup contains any (section 6).

Open incidents are closed at the cut-off `cutoff_ms` of the backup and marked in the UI as "Closed on restore" (API field `restored`), because their actual end is unknown. Monitors start in `pending`. The CLI ends with `restored backup <id> from …` and the next steps.

**4. Verify.** Sign in as administrator (the passwords come from the backup), then check in the node list (`GET /api/v1/admin/nodes`) that only this node is a member. Spot checks: tenants, monitors, channels, audit log.

**5. Let further voters join.** The nodes join as **new** nodes with an empty `DATA_DIR` and a new join token, as described in [cluster.md](cluster.md#adding-a-voter). They receive the state via the Raft snapshot transfer (InstallSnapshot). After each voter has joined, run the metrics import if the backup contained measurement data.

**6. Inform users.** All users sign in again. API tokens remain valid; refresh sessions no longer exist. Restored status pages keep the `published` state from the backup; review and unpublish any page that was withdrawn or deleted after the backup was taken.

## 6. Measurement data per voter

`metrics.db` is local to each node and is not replicated. Therefore each voter imports the measurement data itself:

- **Leader:** imports directly after the restore, if the backup contains measurement data.
- **Each further voter:** run once after it has joined:

```bash
pulsequorum admin restore-metrics --in /srv/backups/pq-…ucbak --identity-file /run/secrets/pq-identity.txt
```

- The command requires no connection to the cluster and only changes the local `metrics.db`.
- It checks that the backup ID matches the marker `restored_from` of the cluster.
- **Idempotent:** A second run reports `the metrics of backup <id> are already imported on this node; nothing changed` and changes nothing. The marker is stored in `metrics.db`.
- Without the import, the node shows no history for the time before the restore.

**Detecting a pending import:** `GetStatus` returns `metrics_import_pending` (`true` as long as the import is missing). The node list of the API shows the field `metricsImportPending`, and the cluster view shows a notice.

## 7. Error messages

The CLI prefixes every message with `admin <command>: `, for example `admin restore: verify …`. File paths are shortened.

| Message | Cause | Remedy |
|---------|-------|--------|
| `this cluster is not fresh or this node is not its only member: backup: this node is not the leader` | Restore on a node that is not the leader. | Run the restore on the only voter, which is the leader. |
| `…: backup: restore needs a cluster whose only member is this node (N members, M voters)` | The cluster has further members or non-voters. | Restore only into a fresh cluster with an empty `DATA_DIR`. A cluster with data is not overwritten. |
| `…: restore needs a fresh cluster: N rows in <table>…` | The table contains data, for example users from the local setup. | Bootstrap again with an empty `DATA_DIR`, do not run setup beforehand. |
| `…: restore needs a fresh cluster: fsm_meta holds the restored_from marker …` | This cluster has already been restored. | Do not try again. See the note below. |
| `…: backup: a restore is already running on this node` | A second restore is running in parallel. | Wait for the running one, check the logs. Do not start again. |
| `…: verify <file>: backup: cannot decrypt (wrong identity or passphrase, or damaged file)` | Wrong key or passphrase, or damaged file. The message is deliberately generic. | Check the key or passphrase. Compare the file with the checksum of the original (transferred in binary mode?). |
| `…: backup: invalid identity file` | The identity file is not a valid age format. | Check the file (`AGE-SECRET-KEY-…`). |
| `…: backup: truncated, trailer missing` or `backup: checksum mismatch` | File incomplete or modified. | Get a new copy from the original. Do not try to repair it. |
| `…: line 1: backup: format version too new for this binary: at least format version N required …` | The backup comes from a newer binary. | Restore with the current binary. |
| `…: restore: rpc error: code = ResourceExhausted … backup: file exceeds 8589934592 bytes` | File larger than 8 GiB. | Use `--metrics-since` in the next export or export without `--metrics`. |
| `…: CLUSTER_ADVERTISE is not set` | The restore needs the address of the node. | Set `CLUSTER_ADVERTISE`. |
| `…: restore: rpc error: code = Internal … backup: restored, but the metrics import failed (retry with "pulsequorum admin restore-metrics")` | The restore has been applied, only the measurement data was not. | Run `restore-metrics` on the leader with the same file and identity. |
| `the metrics of backup <id> are already imported on this node; nothing changed` | The import already ran. Not a disruption, exit 0. | Do nothing. |
| `this cluster was restored from backup <id> without metrics; there is nothing to import` | Backup without `--metrics`. | Do nothing. Measurement data only exists with a backup that contains it. |
| `<file> contains no metrics` | The file passed contains no measurement data. | Specify the file of the restore (with measurement data). |
| `…: the metrics belong to backup <a>, but this cluster was restored from <b>` | Wrong file for `restore-metrics`. | Specify the file with the backup ID from the restore. |
| `this cluster was not restored from a backup; there are no restored metrics to import` | The cluster has no restore marker. | Do nothing. The command only applies to restored clusters. |
| `warning: the backup was made with AUTH_MODE=…, this node runs with AUTH_MODE=…` (warning, not an abort) | `AUTH_MODE` differs from the backup. | Adjust `AUTH_MODE` and issuer before users sign in. |
| `…: master key: …` | Export without a readable master key of the source cluster. | Provide `MASTER_KEY_FILE` or `DATA_DIR/master.key`. |
| `…: connect to <addr>: …` or `…: connect to this node at <addr>: …` | The node is not running, or neither `CLUSTER_ADDR` on this host nor `CLUSTER_ADVERTISE` leads to it. | Start the node or check the configuration ([recovery.md](recovery.md)). |
| `the cluster has no leader: …` | Export or restore needs a leader. | Restore quorum ([recovery.md](recovery.md)). |
| `passphrase must have at least 16 characters` | Passphrase too short. | Choose a longer passphrase. |
| `the passphrases do not match` | The second entry differs. | Enter again. |
| `<file> exists; choose another --out, backups are never overwritten` | Target already exists. | Choose another file name. |
| `backup file is complete but unaudited` | The file is complete, but the audit entry is missing. The CLI additionally warns. | Keep the file and check it. Look at the logs and the audit log of the cluster. |
| `backup recorded locally only` (warning in the log) | Cluster command level is below 12, so the audit entry is only local. | Bring the cluster to the current version ([cluster.md](cluster.md#updating-the-cluster-rolling-update)). |

> **Attention: restore applied, but audit failed.** The server reports `backup: restored, but the audit entry failed`. This means: the restore remains applied. The state is already installed; only the entry `backup.restore` is missing. A new restore then fails with `fsm_meta holds the restored_from marker`, because the marker is set. **Do not try again.** Instead, check the state (tenants, monitors, node list) and review the leader's logs for `backup restored` and the audit error.

## 8. Backups and CA rotation

- A backup contains neither the cluster CA nor its key nor the list of issued certificates. A restore therefore changes nothing about the trust between the nodes, even if the backup is from before a CA rotation.
- It is different with a copy of `DATA_DIR`, such as a volume snapshot: it contains the CA with its encrypted key and usually also the master key. Whoever possesses it can issue certificates. Such copies must be protected like the master key. If one has leaked, the emergency rotation in [ca-rotation.md](ca-rotation.md) helps.

## 9. Related documents

- [recovery.md](recovery.md): loss of quorum, recovery CLI, resetting the admin password
- [ca-rotation.md](ca-rotation.md): CA rotation and emergency rotation
- [cluster.md](cluster.md): adding voters, removing nodes, rolling updates
- [compose.md](compose.md): master key and configuration of a node
- ADR 0038: decision and rationale (format, scope, restore conditions)
