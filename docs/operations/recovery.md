# Recovery: loss of quorum, diverging state, and admin password

This runbook describes the commands under `pulsequorum admin` (ADR 0019, FA-OBS-04, FA-CLU-08). They run in the same image as the server and read the same configuration (`DATA_DIR`, `CLUSTER_ADVERTISE`, …), for example with `docker compose run --rm <service> admin …` while the node is stopped, or `docker compose exec <service> /pulsequorum admin …` while it is running. The examples below shorten this to `pulsequorum admin …`.

Commands that need the running node connect to its listen address (`CLUSTER_ADDR`) on the same host and accept only the certificate of this node. If nothing listens there, for example in a separate container, they use `CLUSTER_ADVERTISE`. Up to `v0.0.7`, only `CLUSTER_ADVERTISE` was used, which fails with a timeout if a container cannot reach itself through the address of its host. There, add `-e CLUSTER_ADVERTISE=127.0.0.1:9443` to `docker compose exec`.

| Command | Node | Purpose |
|---------|------|---------|
| `admin raft-info [--json]` | stopped | Show the log position and last Raft configuration of this node |
| `admin recover [--yes]` | stopped | Make this node the only voter after loss of quorum |
| `admin reset-password --username <name>` | running | Set a new password for a local user |

## Loss of quorum

**How to recognize it:** no node is leader, write access ends with 503 (`no leader available`), and the logs show repeated elections. A new login also ends with 503, because it creates a session in the Raft state. Existing access tokens keep working for read access until they expire (15 min). Checks continue to run; results are stored locally (NFA-REL-06).

**First check whether the failed nodes can come back.** If the majority of voters returns, quorum restores itself without data loss. `recover` is meant only for the case where the majority is **permanently** lost.

> **Warning:** `recover` can lose data. Changes that were confirmed only on the lost nodes are gone afterward. Changes that were not yet confirmed on the selected node are considered confirmed afterward.

### 1. Stop all surviving nodes

Every surviving voter is stopped. As long as a node is running, `raft-info` and `recover` refuse to work (`the node is still running`).

### 2. Select the node with the newest state

On each survivor:

```bash
pulsequorum admin raft-info
```

The node with the **highest last term** is selected; in case of a tie, the one with the **highest last index**. It loses the least.

### 3. Run `recover` on exactly this node

First without `--yes`, to see the plan (old and new configuration, nodes that will be revoked):

```bash
pulsequorum admin recover
```

Then run:

```bash
pulsequorum admin recover --yes
```

The command:

1. backs up `raft/` and `state.db` to `DATA_DIR/recovery-backup-<time>/`,
2. writes a new Raft configuration with this node as the only voter,
3. records the other previous members in `DATA_DIR/recovery-revoke.json`.

**Never run `recover` on more than one node.** Two nodes with their own configuration would be two separate clusters.

### 4. Start the recovered node

It becomes leader immediately. As soon as the cluster CA is available, it revokes the certificates of all other previous members (`old members revoked after recovery` in the log) and deletes `recovery-revoke.json`. An old node that starts up again later is rejected at the cluster port.

Check: the node list of the admin API shows only this node, and write access works again.

### 5. Let the other nodes rejoin

The other survivors have a stale state and revoked certificates. They rejoin as **new nodes**:

1. Set the node's data directory aside (rename it, do not delete it, until the cluster runs stably again).
2. Start with an empty data directory, a new join token (admin API), and `CLUSTER_JOIN`, as described in [cluster.md](cluster.md#adding-a-voter). The node gets a new node ID.
3. One node after another, until 3 (or 5) voters are running again.

Locally stored heartbeats of these nodes are lost in the process. The copies that the recovered node had received from them remain.

### 6. Clean up

Once the cluster runs again with full failure reserve, the backup `recovery-backup-<time>/` and the set-aside data directories can be deleted.

## Diverging fingerprint

**How to recognize it:** the system alert "FSM fingerprint mismatch" (`fingerprint_mismatch`); in the leader's log, `fsm fingerprints differ`. Once per hour, all voters form a checksum over their replicated state at the same log index (ADR 0025). If the checksums differ, nodes have different data despite the same log. The cluster does not repair this on its own.

Common causes are a program error, a manual change to `state.db`, or a defective data carrier. A restart does not fix the divergence, because the node continues to work with its existing `state.db`.

### 1. Identify the deviating node

The field `groups` in the alert and in the log groups the nodes with the same checksum, largest group first. With `[["n1","n3"],["n2"]]`, `n2` deviates.

If there is **no majority** (`[["n1"],["n2"]]`), probably not every voter had reported its checkpoint yet. Wait for the next checkpoint after one hour; it triggers its own alert. If there is still no majority, **do not replace anything**. Instead, back up a copy from each voter (step 2) and report the case.

### 2. Secure evidence

Stop the deviating node and copy its `DATA_DIR` completely. The copy contains keys (`master.key`, certificates) and belongs in a protected location. While the node is down, a failure reserve is missing; with three voters, no other voter may fail.

If the deviating node is the **leader**, it hands over leadership on a regular stop. Before step 3, check that the new leader belongs to the majority group: a joining node receives its state from the leader.

### 3. Replace the node

Remove the node as described in [cluster.md, "Node ersetzen"](cluster.md#replacing-a-node), empty its data directory, and let it join with a new join token. It receives the state of the majority. Measurement data that it had not yet transferred to other voters is lost.

With an external master key, `MASTER_KEY` or `MASTER_KEY_FILE` must be set as before.

### 4. Check

After the next checkpoint, i.e. at the latest after one hour, no new alert may appear. If the divergence occurs again, the cause is not the node's data: check the host's data carrier and memory, and report the case with the copy from step 2.

## Reset admin password

Use this when no `platform-admin` can sign in any more. Prerequisites: the node runs, the cluster has a leader, and `AUTH_MODE=local`. After switching back to `local`, all local users must sign in again with their password; the procedure is described in [oidc.md](oidc.md#9-switching-from-local-to-oidc).

```bash
docker compose exec -it <service> /pulsequorum admin reset-password --username admin
```

The password is requested twice without display. For scripts: `--password-file <file>` or via stdin (`printf '%s\n' "$PW" | … reset-password --username admin`). The password never appears in the arguments or in the log.

The command sets the new password across the whole cluster and ends all sessions of the user. A locked user stays locked, unless `--enable` is used. The command records `cli:<node-id>` as the actor; the audit log (P3) shows it that way.

Anyone who can run `admin` commands has access to `DATA_DIR` and therefore to the master key and the node's key. Access to containers and volumes must be protected accordingly.

## Error messages

| Message | Meaning | Action |
|---------|-----------|----------|
| `the node is still running` | The Raft log is locked by a running process. | Stop the node, repeat the command. |
| `no Raft state in …` | The data directory never belonged to a cluster, or `DATA_DIR` points elsewhere. | Check `DATA_DIR`. |
| `this node is not a member of its last configuration` | The node was no longer a member at its last configuration. | Run `recover` on another survivor. |
| `the cluster has no leader` | `reset-password` requires quorum. | First restore quorum (see above). |
| `this node at … does not answer` | The node is not running, or neither `CLUSTER_ADDR` on this host nor `CLUSTER_ADVERTISE` leads to it. | Start the node or check the configuration. |
| `the user was changed in the meantime, or this node has not caught up …` | The user was just changed, or this node lags behind the leader. | Repeat after a few seconds. |
| `no local user …` | The user name does not exist. | Check the user name (case-insensitive). |
| `password must have 12 to … characters` | The password is too short or too long. | Choose a longer password. |

## Related documents

- [cluster.md](cluster.md): expand the cluster, remove nodes, rolling updates
- [ca-rotation.md](ca-rotation.md): CA rotation and emergency rotation
- ADR 0019: decision and rationale
