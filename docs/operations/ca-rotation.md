# CA rotation: regular and emergency

This runbook describes how the cluster CA is exchanged for a new CA without a restart (FA-PKI-05, ADR 0039). The commands run under `pulsequorum admin ca`. They require a running node that forwards the request to the leader. In Compose operation, as in [recovery.md](recovery.md): `docker compose exec <service> /pulsequorum admin ca …`. The examples below shorten this to `pulsequorum admin ca …`.

| Command | Effect |
|---------|--------|
| `admin ca status [--json]` | Phase, CAs with fingerprint and expiry, status per node, open conditions. Also available without a rotation. |
| `admin ca rotate` | Preview only. With `--yes`, the rotation starts (phase 1). |
| `admin ca rotate --manual --yes` | Starts the rotation; the steps `activate` and `finish` are performed by the operator. |
| `admin ca rotate --emergency --yes` | Emergency rotation when the CA key has leaked. |
| `admin ca rotate --algorithm ml-dsa-65\|ecdsa-p256` | Algorithm of the new CA and all node certificates, default `ml-dsa-65`. Can be combined with every type of rotation (section 1). |
| `admin ca activate [--force]` | Phase 2: the new CA signs. Not needed in the default mode. |
| `admin ca finish [--force]` | Phase 3: the old CA is removed. Not needed in the default mode. |
| `admin ca abort` | Aborts and returns to the old CA. No confirmation prompt. |

`--manual` and `--emergency` are mutually exclusive.

## 1. When to rotate

- **Regular:** The cluster CA is valid for 10 years. The system alert for the CA expiry time reports 30, 7, and 1 days before expiry. A rotation requires lead time. It should not begin only at the last warning.
- **Emergency:** The CA key has leaked, for example through a copy of `DATA_DIR` (volume snapshot) including the master key. In that case, the old CA must lose trust immediately. For this there is `--emergency` (section 7).

- **Changing the algorithm:** New clusters use ML-DSA-65, which withstands quantum computers (ADR 0048). A cluster with ECDSA P-256 switches with a normal rotation. To go back, use `--algorithm ecdsa-p256`, for example if a weakness in ML-DSA or its implementation becomes known.

**Caution:** `rotate` without `--algorithm` always creates a CA with ML-DSA-65, even if the active CA uses ECDSA. The preview, `admin ca status` and the cluster page of the UI name the algorithm. Older OpenSSL versions cannot display ML-DSA certificates; `admin ca status` shows everything that is needed.

The node certificates (90 days) renew automatically. A CA rotation is not required for this.

## 2. Procedure and duration

The rotation runs through the Raft state and is controlled by the leader. No node is restarted. The duration is about 1 to 2 hours. Most of this is waiting until no connection can still be open with the old CA (a little more than one hour, see below).

| Phase in `status` | What happens | Waiting condition |
|-------------------|--------------|-------------------|
| `1/2 trust` | The leader creates the new CA, key encrypted, and stores it as `next`. Each voter adds it to its trust bundle (`DATA_DIR/tls/ca-bundle.pem`). The old CA continues to sign. | At least 2 minutes. Afterwards, all voters and all connected probes must trust the new CA. |
| `2/2 issue` | The new CA becomes `active` and signs from now on. The old one remains trusted as `previous`. Unused join tokens are deleted. Each node renews its certificate: the leader immediately, followers within 0 to 30 seconds. | All voters and connected probes have a certificate from the active CA. Afterwards at least 1 hour 6 minutes 30 seconds, until all connections of the old CA are closed: the maximum connection age of one hour, which gRPC varies by up to 10 %, and 30 seconds for running calls. |
| (no rotation) | The old CA is removed, together with its encrypted key. Nodes close connections whose peer has a certificate of the old CA. | – |

- The leader checks the phases every 30 seconds. In an emergency, every 2 seconds.
- In the default mode, the leader advances the phases itself as soon as the conditions are met.
- Only the leader keeps track of the waiting time after `2/2 issue`. The CLI and the cluster page of every voter show its value; if the leader does not answer, the page names no time. If the leader changes, the wait starts over. This only extends the overlap.

## 3. Prerequisites

Check before every rotation:

1. **All voters on command level 13.** Otherwise the command is rejected: `the cluster is being updated: a CA rotation needs all voters on the new version`. The command level is in the cluster after the rolling update (see [cluster.md](cluster.md#updating-the-cluster-rolling-update)). `status` also works before that. A CA with ML-DSA-65 requires command level 15; until then only `--algorithm ecdsa-p256` is possible.
2. **All voters reachable and a leader present.** `status` shows `REACHABLE` for each voter.
3. **No rotation running.** `status` shows `no rotation`.
4. **Current backup** outside the cluster, see [backup.md](backup.md). The backup is mandatory before every rotation.
5. **Probes:** All probes that are supposed to take part in the rotation are online. A probe recorded as healthy without a session blocks (section 9).

## 4. Regular rotation step by step

1. Check the state:

   ```bash
   pulsequorum admin ca status
   ```

2. Show the preview. Nothing is changed without `--yes`:

   ```bash
   pulsequorum admin ca rotate
   ```

   The preview says how the rotation proceeds, which nodes are unreachable, and that open join tokens become invalid.

3. Start:

   ```bash
   pulsequorum admin ca rotate --yes
   ```

   The CLI then outputs the status.

4. Observe until `no rotation` appears. This takes about 1 to 2 hours. In between:

   ```bash
   pulsequorum admin ca status
   ```

Service and checks continue to run normally during the rotation. A leader change is allowed; the rotation then continues at the same point.

## 5. Manual rotation

With `--manual`, the leader waits in each phase for a command from the operator. The procedure:

```bash
pulsequorum admin ca rotate --manual --yes   # phase 1 starts
pulsequorum admin ca status                  # wait until trust is present everywhere
pulsequorum admin ca activate                # phase 2 starts
pulsequorum admin ca status                  # wait until all nodes have been renewed
pulsequorum admin ca finish                  # remove the old CA
```

- `activate` and `finish` check the same conditions as the default mode. If they are not met, the CLI rejects the command and names them (section 6).
- With `--manual`, the leader continues an aborted rotation anyway; see section 8.

## 6. Checking progress

```bash
pulsequorum admin ca status
pulsequorum admin ca status --json
```

The output contains:

- **phase:** the state of the rotation, with mode (`emergency`, `manual`) and start of the phase.
- **CA table:** fingerprint, state (`active`, `next`, `previous`), algorithm, and expiry date for each CA.
- **Node table:** node ID, name, role, `REACHABLE`, `TRUSTS NEW CA`, and `CERTIFICATE FROM` (the issuer of the node's certificate).
- **waiting for:** all open conditions, one line per reason.

The leader's log contains the messages `CA rotation started`, `cluster CA activated`, and `cluster CA removed, CA rotation finished`. The renewal of a node reports `node certificate renewed for the active CA`.

### What to do if the rotation does not progress

| Message in `waiting for` | Meaning | Remedy |
|--------------------------|---------|--------|
| `voter <id> is not reachable` | The voter does not respond. It blocks until it is back or removed. | Start the node, check the network. If it does not come back: remove it with `DELETE /api/v1/admin/nodes/{id}` (admin API, platform administrator). The node is then no longer a member and no longer blocks. |
| `voter <id> does not trust the new CA yet` | The voter does not yet have the new CA. | Check the node's logs. A restart is allowed; the node loads state and trust bundle from the Raft state. |
| `voter <id> has no certificate of the active CA yet` | The voter has not yet renewed its certificate. | It renews within 30 seconds. If it stays stuck, check the node's logs for `renewing the node certificate for the active CA failed`. |
| `probe <id> has no session at the moment` | A probe recorded as healthy is not connected. | Start the probe, check the network. If it stays away, see section 9. |
| `probe <id> does not trust the new CA yet` or `… has no certificate of the active CA yet` | The connected probe has not yet adopted the new state. | Wait. If the probe reconnects, it fetches the state. If it stays stuck, check the probe logs. |
| `the new CA is only trusted until <time>` | Minimum waiting time of phase 1. | Do nothing. |
| `connections of the old CA may be open until <time>` | Waiting time before the old CA is removed. | Do nothing. |

Errors when starting or advancing:

- `the CA rotation is not ready for the next phase: …` lists the blockers. The lines above apply.
- `not possible at the moment, retry: …` means: no leader, a change is in progress, or the node is unreachable. Retry after a short time.
- `not possible in this phase of the CA rotation: …` means: the command does not match the phase, for example `rotate` while a rotation is running. Check with `status`.
- `CLUSTER_ADVERTISE is not set …`, `connect to this node at …`, or `no state in …`: the node is not started or is misconfigured. See [recovery.md](recovery.md) (error messages).

### `--force`

`--force` with `activate` or `finish` overrides all open conditions, including the waiting times. The leader logs this as a warning.

**Risk:** A node that was overridden does not have the new CA or no certificate of the active CA. After `finish`, it is rejected. It must then join again (section 10). Probes with the same problem must likewise join again.

### System alert and metrics

- **System alert `ca_rotation_stalled`** (ADR 0039, section 8): The leader reports it when a rotation has been in phase 1 (`trust`), phase 2 (`issue`), or in the abort (`abort`) for longer than 24 hours. The message names the phase and the open preconditions, that is, the nodes that block; the remedy is in the table above. The alert is not a disruption in itself; the rotation takes time. It shows that the rotation is stuck. It is cleared as soon as the rotation ends, that is, when the old CA has been removed. The alerts go to the system channels.
- **Prometheus** (without tenant labels, from the local state of the node, without network calls during scraping):
    - `pulsequorum_ca_not_after_seconds{state}`: expiry time of the CA in Unix seconds, for each state `active`, `next`, or `previous`. Only what exists is exported. After the old CA is removed, its series disappears.
    - `pulsequorum_ca_rotation_phase`: 0 no rotation, 1 trust, 2 issue. Abort counts as 2, because then two CAs are still trusted and the previously active CA must still be removed.
- The warning before expiry (`cert_expiry`, levels 30/7/1 days) only evaluates the active CA. If the old or the new CA expires during the rotation, this does not trigger an alarm.

## 7. Emergency rotation

Use this if the CA key has leaked and no voter is considered compromised. If a voter is compromised, read section 7a first.

```bash
pulsequorum admin ca rotate --emergency          # preview
pulsequorum admin ca rotate --emergency --yes
```

**Preconditions** (otherwise the start is rejected):

- All voters are reachable.
- The current certificate of each voter is recorded. This has been the case since command level 13. After the rolling update, each voter renews its certificate once so that it is recorded. From command level 17 the record also contains the fingerprint of the certificate, and each voter renews its certificate once more for it. Finish a running emergency rotation before you update to this level. If a certificate is not recorded, the start is rejected with `these voters would be locked out: <id> has a certificate that was not recorded`. Then wait a few minutes and try again.

**What differs from the regular rotation:**

- No waiting time before activation, no waiting time before removal. The CLI mentions about one minute.
- Probes do not block. A probe that does not follow the new CA must join again. This includes probes whose certificate was issued before command level 17 and has not been renewed since.
- From the start, the FSM prunes `issued_certs` for the compromised CA to the serials reported by the reachable voters (at command level 17), and nodes trust the old CA only for those recorded certificates. Forwarded `RecordIssuedCertificate` commands are rejected on the leader, and anyone who has the old key cannot inject a new certificate into the allowlist.
- Removing the old CA does not wait for the old connections. The nodes close the connections themselves.
- No abort. `admin ca abort` is rejected (`an emergency rotation cannot return to the compromised CA`).
- Unused join tokens are deleted. New tokens bind the new CA.

**Voter missing:** An unreachable voter blocks the emergency rotation. The start is rejected with `… is not reachable`. It must be removed beforehand with `DELETE /api/v1/admin/nodes/{id}`.

### 7a. A voter is compromised

An attacker with access to `DATA_DIR` of a voter has its KEK (master key), its node key, and a valid, recorded certificate. **A CA rotation alone does not lock them out.** The order is therefore:

1. **Remove the node first.** The leader cannot remove itself: first hand over leadership (see [cluster.md](cluster.md#removing-a-node)). Then `DELETE /api/v1/admin/nodes/{id}`. The node's certificates are revoked and take effect within 10 seconds at the latest. Its `DATA_DIR` is considered compromised and is not reused.
2. **Emergency rotation** (section 7).
3. **Replace the master key, the data key, and all secrets**, in this order: `admin rotate-kek`, `admin rotate-dek`, then the secrets themselves (channel URLs, monitor passwords, OIDC client secret). See [key-rotation.md](key-rotation.md). The emergency rotation from step 2 created a CA key under the old data key. If the compromised voter could still read the cluster state at that time, run `admin ca rotate --emergency` again after `rotate-dek`.
4. **If it is unclear which node is affected**, the rotation is not enough. Then build a new cluster: start a fresh voter without `CLUSTER_JOIN`, and have the remaining nodes join as new nodes (section 10). Restore data from a backup only after checking it (see [backup.md](backup.md)).

## 8. Abort

```bash
pulsequorum admin ca abort
```

The command has no confirmation prompt.

- **Before `activate`** (phase `1/2 trust`): The new CA is removed immediately. There is no waiting time, because no node yet has a certificate of the new CA.
- **After `activate`** (phase `2/2 issue`): The old CA becomes active again. Nodes that already have a certificate of the new CA renew to the old CA. The new CA remains trusted until all nodes use the old CA again. Then the leader removes it automatically, without a waiting time. The nodes close the connections themselves.
- **Limits:**
    - Not possible in emergency mode.
    - After `finish`, there is no running rotation anymore, so there is nothing to abort. The old key then no longer exists.
    - An abort does not start a new rotation. To do that, run `rotate --yes` again.
    - If a voter is unreachable after `activate`, the new CA remains in place until it returns or is removed. The open conditions are shown in `status`.

## 9. Probes that were offline

- **Probe online during the rotation:** It reconnects when the state changes and receives the new trust bundle and a certificate of the active CA.
- **Probe offline, marked as unhealthy:** It does not block. If it returns during the rotation, it can adopt the new state. If it is still offline after `finish`, it must join again.
- **Probe offline and recorded as healthy:** It blocks the regular rotation until it is connected again. The status names it.
- **Probe after the rotation:** A certificate issued by the old CA is rejected. The probe joins again: empty the old `DATA_DIR`, create a new join token, start with `JOIN_TOKEN_FILE` (see [probe.md](probe.md)).
- During an emergency rotation, probes never block. Probes that do not follow the new CA — including probes that were offline across the entire trust phase — must join again.

## 10. Join tokens and rejoining

- **Unused join tokens are deleted on every activation**, that is, at `activate` and at an abort after activation. A token that was created earlier does not work afterwards, even if it has not yet expired.
- **Between activation and complete renewal**, `POST /api/v1/admin/join-tokens` is rejected with `409 Conflict`: `a CA rotation is in progress; retry when all voters have a certificate of the active CA`. Wait after this message and retry.
- **New tokens** pin the active CA. They are only issued once all voters have a certificate of the active CA (see above).

**A voter that missed the rotation** (stopped during the rotation and returned after `finish`) is rejected by the other voters. It joins as a new node:

1. Remove the old entry: `DELETE /api/v1/admin/nodes/{id}`.
2. Set its data directory aside (rename, do not delete), then use an empty `DATA_DIR`.
3. Create a new join token, set `CLUSTER_JOIN` and `JOIN_TOKEN_FILE`. As described in [cluster.md](cluster.md#adding-a-voter).

## 11. Old snapshots and backups

- **Raft:** `RemoveClusterCA` deletes the row of the old CA together with its encrypted key. Older Raft snapshots and the log up to compaction still contain the encrypted key. This is documented and uncritical during a regular rotation, because the old CA no longer has trust.
- **Backups:** `admin backup` does not export the CA (see [backup.md](backup.md), section 8). A restore therefore does not bring the old CA back.
- **Copies of `DATA_DIR`** from before the rotation contain the old CA and its encrypted key. After a compromise, do not use them anymore: a node that starts from them trusts the old CA again and is rejected by the cluster.

## 12. Related documents

- [recovery.md](recovery.md): loss of quorum, recovery CLI, admin password
- [cluster.md](cluster.md): adding and removing voters, rolling updates, certificates
- [backup.md](backup.md): backup, restore, and the cluster CA
- [probe.md](probe.md): probe operation and rejoining
- ADR 0039: decision and rationale
- ADR 0011: secret management (KEK, DEK)

## 13. Test log

> **NOT EXECUTED.** This log is a template. It contains no results. Fill it in only after an actual run against a Compose cluster, and enter the date and binary version.

- **Date:** …
- **Binary / commit:** …
- **Setup:** Compose cluster with 3 voters, `CLUSTER_ADVERTISE` with stable names, command level 13, probe online: …
- **Load profile:** Write requests during the rotation: …

| No. | Check | Expected | Result |
|-----|-------|----------|--------|
| 1 | `admin ca status` without a rotation | `phase: no rotation` | open |
| 2 | `admin ca rotate` without `--yes` | preview only, no change | open |
| 3 | `admin ca rotate --yes` | phase `1/2 trust`, two CAs | open |
| 4 | Phase 1 → 2 after at least 2 minutes | `2/2 issue`, `activate` automatic | open |
| 5 | Join token during phase 2 | `409 Conflict` | open |
| 6 | Renewal of all voters | all `CERTIFICATE FROM` = new CA, within 30 s | open |
| 7 | End after the waiting time | `no rotation`, old CA removed | open |
| 8 | Write requests during the rotation | no failed commands | open |
| 9 | Leader change in phase 2 | rotation continues | open |
| 10 | Old client certificate after `finish` | rejected | open |
| 11 | Unused token before `activate` | invalid after `activate` | open |
| 12 | `rotate --manual`, `activate`, `finish` | steps only manual | open |
| 13 | Abort in phase 1 (`abort`) | new CA removed immediately | open |
| 14 | Abort in phase 2 (`abort`) | old CA active, new CA removed after renewal | open |
| 15 | Voter stopped, `rotate` | `… is not reachable` blocks | open |
| 16 | `rotate --emergency` with stopped voter | rejected | open |
| 17 | `rotate --emergency` after removing the voter | rotation runs, without waiting time | open |
| 18 | Probe does not follow the emergency rotation | does not block, must join again | open |
| 19 | `abort` after `--emergency` | rejected | open |
| 20 | Rejoin of a missed voter | joins with new token | open |
