# ADR 0018: Rolling Updates – Command Versions, Feature Gate and Expand/Contract

|                 |                                                                                  |
|-----------------|----------------------------------------------------------------------------------|
| **Status**      | Accepted                                                                         |
| **Date**        | 2026-10-23                                                                       |
| **Decider**     | Project owner                                                                         |
| **References**  | FA-CLU-07/12, NFA-PORT-04, NFA-MNT-04, PF-09, ADR 0004, ADR 0005 No. 8, ADR 0017 |

## Context

FA-CLU-12 requires that voters of different minor versions run together. New Raft commands may only be used once all voters
know them. NFA-PORT-04 requires that every minor version can be reached from the previous one via a rolling update. ADR 0005
(No. 8) defines only the principle: every node reports its command version, and new versions are used only once all voters
support them. How exactly this works is still open.

Status after AP-2.5:

- `CommandVersion = 2` is the highest version the binary can apply. The FSM stops in a controlled manner when an entry
  carries a higher `version`.
- **Almost all commands carry `version = CommandVersion`**, not the version they actually need (`commands.go`,
  `sessions.go`, `pki.go`, `Node.ApplyLocal` as default). If a release raises `CommandVersion`, every older binary already
  stops at the first arbitrary command, not only at the new one. A rolling update is thus impossible.
- Every voter reports `max_command_version` in the node registry (ADR 0017). So far, nobody reads this value.
- A protobuf payload that an old binary does not know ends there as an `unsupported` rejection; the new binary, on the other
  hand, applies it. An old binary silently ignores a new field in a known payload. In both cases the states diverge without
  anyone noticing. Only the version check prevents this.
- `state.db` is migrated by goose when opened, also after a snapshot restore. A snapshot from a newer node may contain
  migrations that an older node does not know.
- There is no release with mixed versions before 1.0 (ADR 0017). Therefore there is no existing data that would have to be
  migrated without a gate.

## Options (where the enabled version comes from)

### Option A: Stored cluster command version that only rises

- The Raft state contains an **active command version** (`command_level`). The leader raises it as soon as all voters, per
  the registry, support a higher version. It never decreases.
- Pros:
    - One number that all nodes see identically. Proposing thus becomes a simple check
      `version ≤ command_level`.
    - Downgrades can be detected: a binary whose `CommandVersion` is below the stored level does not start.
    - Joins can be checked.
    - The change is in the log and visible in the admin UI.
- Cons:
    - One additional command and a background loop on the leader.
    - Once the level has been raised, no rollback to the old version is possible anymore (only restore from backup).

### Option B: Compute from the registry at every proposal

- Minimum of `max_command_version` across all voters of the current Raft configuration.
- Pros: No new command. A downgrade back is possible at any time, as long as no new command has been written.
- Cons:
    - A node that goes back to an old binary after the raise stops at the next new entry. The registry then still shows the
      old, high number.
    - Followers see a different Raft configuration than the leader as long as they lag behind.
    - No clear boundary for expand/contract.

### Option C: As A, but an admin confirms the raise manually

- Pros: The operator can still go back before the “point of no return”.
- Cons:
    - An additional operating step with every update.
    - If one forgets it, new functions stay silently disabled.
    - Unnecessary for self-hosters with small clusters.

## Decision

**Option A**, with the following decisions. A manual confirmation (Option C) can be added later as a switch without changing
the model.

**1. Command version per payload**

- Each payload has a fixed **minimum version**: the version from which a binary applies it exactly this way. A table in the
  package `cluster` assigns this version to every `oneof` case. All current payloads have version 1, except
  `RegisterNode` and `SetNodeHealth` (2).
- The constructor or `Node.Apply` sets `Command.version` from this table, not from `CommandVersion`. A test ensures that every
  `oneof` case has an entry.
- **Rule for changes:**
    - If what `Apply` does with a payload changes (new field with effect, different validation, different result), it gets a
      new minimum version. `CommandVersion` rises with it.
    - If the new field is only used optionally, the constructor sets the higher version only when it is set.
    - Proto field numbers are never reused.
- `Apply` keeps code for all versions from `MinCommandLevel` (see 4). Older entries may be in the log or snapshot.

**2. Active command version in the Raft state**

- `fsm_meta` gets the key `command_level`. It is included in the FSM fingerprint.
- If the key is missing, **2** applies: this is the base, the first release with a gate. All commands with version 1 or 2 are
  therefore always allowed.
- New command `SetCommandLevel{level}` (minimum version 2). `Apply` takes over the value only if it is greater. Otherwise
  it is a success without write access.
- **Commands that the gate itself needs** (`RegisterNode`, `SetCommandLevel`) remain permanently at the base version.
  Otherwise a new node could not register, and the level could never rise.

**3. Raising by the leader**

- A loop on the leader runs on registry changes, configuration changes and after an election, additionally every 30 s.
- It computes `target = min(max_command_version)` across all voters **of the current Raft configuration**. A voter without a
  registry entry counts with the base version.
- If `target > command_level`, it proposes `SetCommandLevel(target)`. Non-voters in the catch-up phase count as soon as they
  are listed in the configuration.
- A node re-registers at every start (ADR 0017). After the update of the last voter, the level therefore rises within a few
  seconds.

**4. Checks**

- **Proposing:**
    - `Node.Apply` rejects a command with `version > command_level` (locally applied state) before it is proposed or
      forwarded.
    - The error is `*CommandError{Code: "unsupported"}` with a note about the running update. The API responds with 503 and
      a note that the function becomes available only after all voters have been updated.
    - `ApplyLocal` on the leader additionally checks `version ≤ CommandVersion` of the leader. This protects against a newer
      follower forwarding to an older leader.
- **Join:**
    - The leader rejects a join if `node.max_command_version < command_level` (`FAILED_PRECONDITION`,
      “binary too old, at least version …”).
    - A joiner without a value counts as the base version.
- **Start and downgrade:**
    - A node whose local state has `command_level > CommandVersion` does not start. The error message names the required
      version.
    - Every binary additionally has `MinCommandLevel`, the oldest version whose commands it can still apply. If the cluster
      level is below that, it also does not start (“update across more than one minor version, please first update to …”).
    - Stopping the FSM on an unknown version remains the last safeguard.

**5. Schema (expand/contract, NFA-MNT-04)**

- **Expand in release n:**
    - New tables and columns; columns only nullable or with a default. No change to the meaning of existing columns.
    - Release n−1 must run unchanged on the expanded schema.
    - New columns are written only by commands that are allowed only after the level has been raised. This way all nodes
      write the same values, and the fingerprint stays the same.
    - Backfills run as deterministic SQL in the migration (only from existing rows) or as a Raft command, never with clock time
      or randomness.
- **Contract no earlier than release n+1:**
    - Only then may anything that release n still reads be removed or renamed.
    - Because n+1 starts only on a cluster with the level of n (see 4), no binary still running needs the old form.
- **Snapshots:**
    - An older binary must be able to open a snapshot with unknown, newer migrations. goose must not fail on opening due to
      versions it does not know. A test secures this; the migration settings are adjusted as needed.
    - A newer binary applies missing migrations when opening (current behavior).
- The same expand/contract rule applies to `metrics.db` (local, not replicated), so that a node can return to the previous
  minor version as long as the level has not been raised.

**6. Other contracts**

- **gRPC between nodes:**
    - New RPCs return `Unimplemented` on older nodes. The caller treats this as “not yet available”, not as an error of the
      peer.
    - New fields are optional.
- **REST API and SPA:** New fields are optional (as before). During an update, a load balancer may distribute requests across
  different versions. The SPA must handle missing new fields.

**7. Visibility**

- The admin API shows the active command version of the cluster and, per node, `maxCommandVersion`.
- If at least one voter is below the highest reported version, it additionally shows the note “update in progress”.
- A system alert for permanently mixed versions comes with AP-3.6.

**8. Tests (PF-09)**

- A node's maximum command version can only be overridden in tests (`cluster.Config`).
- An integration test with 3 voters checks:
    - A test command with version 3 is rejected as long as one node can only do 2.
    - After the “update” of this node (restart with 3), the level rises and the command is applied.
    - A restart with 2 afterwards fails with a clear message.
    - A join with 2 is rejected.
- A real binary test n → n+1 (build the previous release tag, swap voters one by one) is added to the release pipeline as soon
  as there is a first release.

## Consequences

- **Positive:**
    - Rolling updates without stopping old nodes.
    - New functions are enabled automatically as soon as all voters are updated.
    - Downgrades and skipped minor versions are caught at startup with a clear message, instead of only in the FSM.
    - A clear boundary for when contract migrations are allowed.
- **Negative / risks:**
    - After the level has been raised, a rollback is possible only via a backup. This must be clearly stated in the
      operations documentation.
    - Discipline with every change to `Apply`: a forgotten new minimum version again leads to silent divergence.
      Countermeasures are the table test per `oneof` case, a review point in the PR template and the fingerprint comparison
      (AP-3.6).
    - During an update, new functions respond with 503.
- **Scope:** Probes do not report a command version, because they do not apply Raft commands. Their compatibility is governed
  by the probe contract (P5).
- **Follow-up work:**
    - Operations documentation “Updating a cluster” (AP-2.6).
    - PR template with a checkpoint “Apply changed → minimum version”.
    - Binary upgrade test in the release pipeline.
    - System alert for mixed versions (AP-3.6).
    - Optionally an admin switch that holds back the raise (Option C).

## Approval

| Date       | Status   | By       | Note              |
|------------|----------|----------|-------------------|
| 2026-10-23 | Proposed | Claude   |                   |
| 2026-10-23 | Accepted | Project owner | confirmed in chat |
