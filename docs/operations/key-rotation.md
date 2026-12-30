# Rotating the master key and the data keys

This runbook replaces the keys that encrypt stored secrets (ADR 0011, ADR 0049). Two keys are involved:

- **Master key (KEK):** `MASTER_KEY`, `MASTER_KEY_FILE`, or the generated `DATA_DIR/master.key`. It is not stored in the cluster state. It only encrypts the data keys.
- **Data keys (DEK):** They are stored in the cluster state, wrapped with the master key, and encrypt the secrets: monitor passwords and tokens, channel URLs and headers, token signing keys, and the key of the cluster CA. The leader creates a new one every 365 days on its own; older ones stay available for reading.

| Situation | What to do |
|-----------|------------|
| Regular change of the master key, or a move from `master.key` to `MASTER_KEY_FILE` | Section 1 |
| The master key leaked, but no copy of the data | Section 1, then section 2 |
| The master key **and** a copy of `state.db` or a voter leaked | Sections 1, 2 and 3 |

Both commands need a running node, a leader, and command level 17 on all voters, that is, a completed rolling update. Without `--yes` they only show what they would do.

## 1. Master key

1. Back up the old key. A backup made with `pulsequorum admin backup` does not depend on it, but copies of `DATA_DIR` do.
2. Create the new key, for example with `openssl rand -base64 32`, and distribute it to every voter.
3. Restart the voters **one after the other** with both keys:
    - With an external key: the new key as `MASTER_KEY_FILE` (or `MASTER_KEY`), the old one as `MASTER_KEY_PREVIOUS_FILE` (or `MASTER_KEY_PREVIOUS`).
    - With the generated key: rename `DATA_DIR/master.key` to `DATA_DIR/master.key.old`, write the new key to `DATA_DIR/master.key` with mode 0600 (the same key on every voter), and set `MASTER_KEY_PREVIOUS_FILE` to the path of `master.key.old`. To move to an external key instead, leave `master.key` in place, set `MASTER_KEY_PREVIOUS_FILE` to it, and set `MASTER_KEY_FILE` to the new key.
4. On one voter:

    ```bash
    pulsequorum admin rotate-kek          # preview; checks that every voter has the new key
    pulsequorum admin rotate-kek --yes
    ```

    The data keys are replaced in one step. The command is rejected if a voter is unreachable or lacks the new key, because that voter would stop with `master key does not match the cluster`.
5. Wait until all voters are up to date, then restart them one after the other without `MASTER_KEY_PREVIOUS` and `MASTER_KEY_PREVIOUS_FILE`. A voter that was offline during step 4 still has the old data keys on disk; start it with both keys until it has caught up.
6. Delete the old key.

Between steps 3 and 4 no voter can join. The join waits with `a master key rotation is in progress`.

## 2. Data key

Whoever had the master key and a copy of the data also knows the data keys. A new master key does not change that, so the data key has to be replaced as well:

```bash
pulsequorum admin rotate-dek          # preview
pulsequorum admin rotate-dek --yes
```

The command creates a new data key, waits a few seconds until all nodes use it, and encrypts the secrets of all monitors, channels, and token signing keys again. Checks and sessions continue. The revision of every changed monitor and channel increases by one, so an edit that is open in the browser at that moment has to be repeated. The audit log records each object as `secrets.reencrypt`.

- **Interrupted:** All secrets stay readable. Finish with `pulsequorum admin rotate-dek --reencrypt-only --yes`.
- **Old data keys** that nothing uses any more are marked as retired. They are not deleted.
- **The key of the cluster CA** is not encrypted again. The command names the data key that still protects it. A new CA gets the new data key; see [ca-rotation.md](ca-rotation.md).

## 3. Replace the secrets themselves

Encryption cannot take back what somebody has already read. If the master key and the data leaked together, also:

- change the passwords and tokens of the monitored services and the URLs and tokens of the notification channels, and enter the new values,
- run an emergency rotation of the cluster CA ([ca-rotation.md](ca-rotation.md#7-emergency-rotation)),
- replace the token signing keys: in local mode the cluster revokes all existing keys atomically when a voter is removed (`DELETE /api/v1/admin/nodes/{id}`). To rotate them immediately without removing a voter (for example after a leaked `DATA_DIR`), run:

  ```bash
  pulsequorum admin rotate-jwt-keys          # preview
  pulsequorum admin rotate-jwt-keys --yes
  ```
- change the OIDC client secret and other secrets from the configuration of the affected voter.
