# ADR 0019: Recovery CLI – Loss of Quorum and Admin Password

|                 |                                                                                   |
|-----------------|-----------------------------------------------------------------------------------|
| **Status**      | Accepted                                                                          |
| **Date**        | 2026-10-25                                                                        |
| **Decider**     | Project owner                                                                          |
| **References**  | FA-OBS-04, FA-CLU-08, FA-PKI-04, PF-06, ADR 0005, ADR 0006, ADR 0008, ADR 0012 A5 |

## Context

FA-OBS-04 requires CLI subcommands in the binary for recovery tasks. The peers override and the reset of the admin password
are explicitly named. FA-CLU-08 and PF-06 require a documented procedure for loss of quorum that gets by without
automatically removing voters.

Starting point:

- The binary currently knows only `version` and `healthcheck`.
- **Loss of quorum:** If 2 of 3 voters in a cluster fail permanently, there is no leader anymore. Write access and membership
  changes are impossible, including the removal of the dead voters. hashicorp/raft offers `raft.RecoverCluster` for this: it
  writes a new configuration offline into the log and snapshot of a stopped node. This is inherently unsafe:
    - Entries that were committed only on the lost nodes are lost.
    - Entries that were never committed on the survivor are committed.
    - If nodes with old states continue to run afterwards, split brain threatens.
- `RecoverCluster` applies all log entries to the passed FSM during compaction. Our FSM writes directly to `state.db`. During
  recovery, `state.db` is therefore brought up to date as in a normal restart.
- **Admin password:** Local users are in the Raft state (ADR 0008). A password can only be changed via a Raft command;
  changing `state.db` directly would let the replicas diverge. The initial setup via the setup token applies only as long as
  there is no user at all.

## Options

### Loss of quorum

**Option A: Offline command `admin recover` on exactly one survivor; the others rejoin**

- The operator selects the survivor with the newest log (`admin raft-info` shows last index and term). Only there
  `RecoverCluster` runs, with this node as the only voter. All other nodes are emptied and rejoin as new nodes with new tokens.
- Pros:
    - There is exactly one valid state; no reconciliation of different logs.
    - The procedure fits the existing join; the method is also recommended by the hashicorp documentation.
    - Easy to test.
- Cons:
    - The other survivors lose their local data and fetch the state again via snapshot.
    - Their locally stored heartbeats (class B) are lost. The copies of the replicated heartbeats on the recovered node remain.

**Option B: `RecoverCluster` on all survivors with identical configuration**

- Pros: No rejoin, local data remains.
- Cons:
    - If the survivors have logs of different length, each compacts its own state into a snapshot.
    - Whether Raft then merges this cleanly depends on details. An error only shows up later as a divergent state.

**Option C: `peers.json` in the data directory, evaluated at start (Consul/Nomad style)**

- Pros: Known pattern.
- Cons:
    - A forgotten file takes effect at every start.
    - No dry run, no confirmation prompt.
    - The same ambiguity as B, as soon as several nodes receive a file.

### Admin password

**Option A: Online via the cluster port with the node certificate**

- `admin reset-password` runs alongside the running node (`docker exec`). It uses the certificate from `DATA_DIR/tls` to
  send the existing commands via `ClusterService.Apply`: new hash via `PutEntity`/User, then revoke all sessions.
- Pros:
    - No new network interface and no new FSM command.
    - Takes effect across the whole cluster.
    - Anyone who can read `DATA_DIR` already has the master key and the node key; this is no new permission.
- Cons: Requires a quorum. Without quorum, run `admin recover` first.

**Option B: One-time reset token that the user redeems in the UI**

- Pros: The user types the password into the UI themselves.
- Cons: A new API endpoint and a new token concept just for the emergency.

## Decision

For loss of quorum **Option A**, for the password **Option A**.

**1. Framework**

- New subcommands under `pulsequorum admin …`, own package `internal/admincli`. They read the same environment as the server
  (`DATA_DIR`, `ADVERTISE_ADDR`, …).
- Output is intended for humans. Where sensible, there is `--json`.
- Exit codes: 0 = success, 1 = error, 2 = wrong usage.
- No command outputs secrets or accepts them as an argument.

**2. `admin raft-info` (offline, read-only)**

- Outputs: node ID, last log index and term, applied index from `state.db`, last Raft configuration (ID, address, role),
  command version of the cluster (ADR 0018).
- Runs only when the node is stopped. The Raft log is then not locked; if the node is still running, the command reports
  this clearly instead of waiting.
- With this information, the operator selects the survivor: highest term, then highest index.

**3. `admin recover --yes` (offline)**

- Runs only when the node is stopped. Without `--yes`, the command only shows what it would do: old configuration, new
  configuration, affected nodes, warning about data loss.
- First a backup is made: `raft/` and `state.db` as a copy to `DATA_DIR/recovery-backup-<time>/`. If the backup fails, the
  command aborts.
- Then `raft.RecoverCluster` with the FSM on `state.db` and the configuration with **only this node as voter**. The address
  comes from the previous configuration.
- The command writes the IDs of all other previous members to `DATA_DIR/recovery-revoke.json`.
- At the next start, as soon as the node is leader and the CA is available, it proposes `RevokeNode` for each of these IDs
  (FA-PKI-04). This also deletes the registry entry (ADR 0017). Afterwards it deletes the file. A returning old node is thus
  rejected at mTLS, instead of disturbing elections with outdated state (PF-06).
- The other survivors are stopped. Their data directory is set aside, not deleted. They rejoin as **new nodes** with a new
  node ID and a new join token. Their old IDs are blocked.

**4. `admin reset-password --username <name> [--tenant <id>]` (online)**

- Reads the new password from stdin, without echo when using a terminal, with repetition. Alternatively from `--password-file`.
- Checks it with `auth.CheckPassword` and hashes it with `auth.HashPassword` (Argon2id).
- Reads user and revision from the local `state.db`, read-only; SQLite in WAL mode allows this alongside the running node.
- Sends, via the cluster port of the local node (`ADVERTISE_ADDR`, mTLS with the node certificate, role voter),
  `PutEntity`/User with the new hash and the read revision, then revokes all sessions of the user. A follower forwards to the
  leader as usual (AP-2.3).
- The actor in the command is `KIND_SYSTEM` with the ID `cli:<node-id>` (audit, FA-DAT-01).
- A locked user is reactivated only on explicit request (`--enable`).
- Without a leader or quorum, there is a clear error message with a pointer to `admin recover`.

**5. Scope**

- “Replace node” (FA-CLU-08) remains in the admin API and comes into the admin UI (AP-2.8). Without loss of quorum, no CLI is
  needed.
- Probes (P5) do not need recovery commands.

**6. Runbook and tests**

- Runbook `docs/operations/recovery.md`: loss of quorum step by step, decision aid for choosing the survivor, password reset,
  failure patterns.
- Integration test in `internal/clusterhost`:
    - 3 voters, 2 are stopped.
    - `recover` on the third.
    - Restart as single voter with all previously committed data.
    - Blocked old IDs.
    - New join of a fresh node.
    - Password reset via a follower.
- The acceptance in the chaos test follows with AP-2.9.

## Consequences

- **Positive:**
    - A clear, tested path out of the loss of quorum with exactly one valid state.
    - Old nodes can no longer disturb the cluster after recovery.
    - Password reset without new attack surface, via the existing deterministic commands.
- **Negative / risks:**
    - `recover` can lose data: entries that were committed only on the failed nodes are lost. Confirmation, dry run and backup
      mitigate this but do not prevent it.
    - The newly rejoining nodes lose their local heartbeats.
    - The reset requires access to `DATA_DIR`. Anyone who has it already controls the node.
- **Follow-up work:**
    - Chaos test of the runbook (AP-2.9).
    - Entry in the audit log (P3).

## Approval

| Date       | Status   | By       | Note              |
|------------|----------|----------|-------------------|
| 2026-10-25 | Proposed | Claude   |                   |
| 2026-10-25 | Accepted | Project owner | confirmed in chat |
