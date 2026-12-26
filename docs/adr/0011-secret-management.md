# ADR 0011: Encryption of secrets (envelope encryption)

|                 |                                                                |
|-----------------|----------------------------------------------------------------|
| **Status**      | Accepted                                                       |
| **Date**        | 2026-10-19                                                     |
| **Decider**     | Project owner                                                       |
| **References**  | FA-SEC-SEC, FA-ALR-09, FA-AUTH-02, FA-PKI-01, O-05, Concept 15 |

## Context

Channel URLs, webhook headers, JWT signing keys and the CA key reside in the Raft state and thus in every
SQLite file, every snapshot and every export. They shall be encrypted; the key must be available on all voters and must
be rotatable. AES-GCM with random nonces is safe for up to ~2³² encryptions per key – not critical for our volume, but
it must be limited per key.

## Options (origin of the master key / KEK)

### Option A: Provided externally (`MASTER_KEY_FILE`/`MASTER_KEY`/later KMS), identical on all voters

- Pros: Theft of the database (volume, backup) alone discloses no secrets.
- Cons: The operator must distribute the key securely to all voters; loss = secrets lost.

### Option B: Generated at bootstrap, transferred to new voters over mTLS at join, stored as a file (0600) in the data directory

- Pros: Zero effort for the operator.
- Cons: Only protects exports/snapshots outside the data directory, not a stolen volume.

## Decision

**Both, with option B as the default and option A as the recommended hardening:**

- If `MASTER_KEY_FILE` or `MASTER_KEY` is set, this KEK is used (option A). For commercial operation this is
  mandatory (startup warning in Zitadel mode if not set).
- Otherwise the first voter creates a KEK in `DATA_DIR/master.key` (0600) and transfers it encrypted at join
  over mTLS (option B).
- The KEK fingerprint is stored in the Raft state; a voter with a deviating KEK refuses to start, with a clear message.

Procedure:

- **DEK:** 256-bit data key per epoch, wrapped with the KEK via AES-256-GCM and stored in the Raft state
  (`secret_keys(key_id, wrapped_dek, created_ms, retired_ms)`).
- **Ciphertext:** `v1 | key_id | nonce(12) | ciphertext+tag`; additional data = `<table>/<object-id>/<field>` (prevents
  copying between records).
- **Rotation:** new DEK via Raft command (automatically yearly or manually); a background job re-encrypts stored data;
  the old DEK is retired after full re-encryption. KEK rotation: re-wrap all DEKs (admin CLI).
- **Standard library only** (`crypto/aes`, `crypto/cipher`, `crypto/rand`).
- Decrypted values never in logs (`slog.LogValuer` masking) and never in API responses (only masked, e.g.
  `telegram://***@telegram?chats=…`).

## Consequences

- Positive: Secrets are protected in exports and snapshots; with an external KEK also in case of volume theft.
- Negative: Without an external KEK only limited protection (documented); loss of the KEK under option A cannot be remedied.
- Follow-up work: Admin CLI for KEK rotation (P2), KMS connection (later).

## Approval

| Date       | Status   | By       | Note                                      |
|------------|----------|----------|-------------------------------------------|
| 2026-10-19 | Proposed | Claude   |                                           |
| 2026-10-19 | Accepted | Project owner | confirmed in chat for all ADRs 0001–0011 |
