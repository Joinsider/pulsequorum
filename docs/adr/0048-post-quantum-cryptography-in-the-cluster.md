# ADR 0048: Post-Quantum Cryptography for the Inter-Node Connections

|                 |                                                             |
|-----------------|-------------------------------------------------------------|
| **Status**      | Accepted                                                    |
| **Date**        | 2026-12-26                                                  |
| **Decider**     | Project owner                                               |
| **References**  | FA-PKI-01, FA-PKI-05, NFA-SEC-01, ADR 0006, ADR 0018, ADR 0038, ADR 0039 |

## Context

Question from the project owner about ADR 0039: Can ML-KEM and ML-DSA be used for the cluster certificates?

The two methods solve different problems:

| Method | Task | Threat | Urgency |
|-----------|---------|-----------|---------------|
| ML-KEM (FIPS 203) | Key exchange in the TLS handshake, **not** part of the certificate | Record today, decrypt later | high, takes effect retroactively |
| ML-DSA (FIPS 204) | Signature in the certificate and in the handshake | Forge a certificate and impersonate a node | not retroactive, but after the reports from December 2026 no longer far off |

**State before stage 1 (re-measured, Go 1.27.5):**

- **ML-KEM is already active.** `internal/pki` sets no `CurvePreferences`, and Go prefers the hybrid of X25519 and
  ML-KEM-768. A handshake with our `ServerConfig` and `ClientConfig` negotiates `X25519MLKEM768`. No test
  secures this, and `GODEBUG=tlsmlkem=0` would switch it off unnoticed.
- **ML-DSA would be possible.** Go 1.27 has `crypto/mldsa` and supports ML-DSA in `crypto/x509` and TLS 1.3. A chain
  of ML-DSA-65 CA and leaf works in the mutual handshake.
- Our code allows only ECDSA P-256: `pki.NewKey`, `pki.ParseCA`, `checkLeafKey`, `clusterpki.NodeCert`, and the
  FSM check in `AddClusterCA`.
- Backups can already use hybrid post-quantum recipients (`age1pq1…`, ADR 0038).

**Cost of a mutual handshake** (leaf and CA are sent, as with us):

| CA / leaf | CA certificate | Leaf | Bytes transferred |
|------------|---------------|-------|-------------------|
| ECDSA P-256 / ECDSA P-256 | 337 | 372 | 4,775 |
| ML-DSA-65 / ML-DSA-65 | 5,463 | 5,498 | 31,755 |

The computation time does not differ noticeably locally (about 2 ms each, including TCP). Over long distances, the
larger messages may cost an additional round trip. Connections live up to one hour, so this hardly matters.

**Deadlines:** According to secondary sources, NIST IR 8547 (final, October 2026) classifies ECDSA P-256 as "deprecated" after 2030 and
disallows it after 2035. The cluster CA runs for 10 years. A CA created today therefore runs until 2036.

**New situation since December 2026** (note from the project owner, checked against primary sources):

- On 2 December: ONCD, NSA, and CISA state that discoveries by AI companies concern "the security of some cryptography
  currently in use", without an immediate and broad threat
  ([CISA](https://www.cisa.gov/news-events/news/joint-statement-recent-advances-cryptographic-and-cybersecurity-capabilities)).
  Amazon, Anthropic, Apple, Cloudflare, Google, Meta, Microsoft, OpenAI, and Oracle call for a switch to the NIST methods
  "as soon as possible"
  ([statement](https://www.anthropic.com/news/joint-statement-post-quantum-cryptography)).
- On 5 December: Anthropic and OpenAI confirm weaknesses in part of the cryptography in use on the internet today. The
  NIST post-quantum standards are explicitly not affected
  ([statement](https://www.anthropic.com/news/joint-statement-cryptography)).
- **Not published** is which methods are affected and whether an attack requires a quantum computer. ECDSA and
  X25519 may be among them. For planning, this means: protection by ECDSA must no longer be assumed for the lifetime of a
  new CA.

## Options

### Option A: Change nothing

- Pros: No effort. Protection against recording already exists.
- Cons: It depends on a default setting of Go. A change of signature is not possible.

### Option B: Enforce ML-KEM, make ML-DSA-65 selectable

- Pros: The existing protection is guaranteed and tested. Whoever needs ML-DSA switches through CA rotation from
  ADR 0039 without a rebuild. ECDSA remains the proven standard.
- Cons: Two algorithms must be tested. The key type must be generalized in several places.

### Option C: ML-DSA-65 immediately as the default

- New clusters create their CA and all leaves with ML-DSA-65. ECDSA P-256 remains selectable via an option.
- Pros: Before `v0.0.1` there are no existing clusters. A later switch is unnecessary for all operators. Matches the call from December 2026.
- Cons: The Go implementation has been stably released only since August 2026. Pure ML-DSA certificates have no classical fallback if the method or the implementation turns out to be flawed (way out: CA rotation back to ECDSA). Operators' tools (older OpenSSL versions) cannot display them.

### Option D: Composite signatures (ECDSA and ML-DSA)

- Pros: Secure as long as one of the methods holds.
- Cons: The Go standard library does not support them. Custom cryptography in the TLS path is out of the question.

## Decision

Proposed: **Option C**, both stages before `v0.0.1`. The first draft of the same day proposed Option B. The situation
since December and the absence of existing clusters argue for making the switch now, while it costs no one anything.

1. **Stage 1, enforce ML-KEM.** `ServerConfig`, `ClientConfig`, and `JoinClientConfig` allow only hybrid
   methods with ML-KEM. Hybrid means: the key stays secure as long as one of the two methods holds. A test
   checks the negotiated method. All nodes use Go 1.27; a classical fallback is not needed.
2. **Stage 2, ML-DSA-65 as default for new clusters.** Leaves follow the method of the active CA. A mixed setup
   (ML-DSA CA with ECDSA leaf) is not offered: it costs bandwidth, and the leaf would remain attackable.
3. **Switch in both directions** via the rotation from ADR 0039:
   `pulsequorum admin ca rotate --algorithm ml-dsa-65|ecdsa-p256`. Existing test clusters keep ECDSA until
   the operator rotates.
4. **New command level** for stage 2, because older voters reject such a CA in `AddClusterCA` and the state would otherwise diverge. The implementation assigns the number.
5. **ML-DSA-65 rather than -87:** Category 3 lies above the level of P-256 and keeps the handshakes smaller.
6. **Requirements specification:** FA-PKI-01 names Ed25519 and ECDSA P-256. ML-DSA-65 is added as the default.

Not part of this ADR are the browser connections (TLS ends at the operator's reverse proxy), the signatures of session tokens
and releases, and the X25519 recipients for backups. An inventory of these places is a follow-up task. For backups, the hybrid
recipient type already exists; the runbook should recommend it as the default, because backups too can be copied today and decrypted later.

### Open Questions for the Project Owner

- **F1:** Option C (proposal) or Option B, i.e., ML-DSA only on request?
- **F2:** Both stages before `v0.0.1` (proposal)? This postpones the first release by this work package.
- **F3:** Should the backup runbook recommend hybrid recipients as the default (proposal: yes)?

## Consequences

- Positive: Recorded cluster traffic remains protected even against quantum computers, and this is verifiable. New
  clusters no longer rely on elliptic curves for their identity.
- Negative / risks: Nodes with ML-KEM disabled cannot join. Handshakes with ML-DSA are about seven times
  larger. The mixed state during rotation (old chain ECDSA, new ML-DSA) needs its own tests.
- Follow-up work: Main agent, because it is PKI: key type in `internal/pki` and `clusterpki`, FSM check, CLI option, tests.
  Haiku agents: docs as specified.

## Approval

| Date       | Status   | By     | Note |
|------------|----------|--------|-----------|
| 2026-12-26 | Proposed | Claude |           |
| 2026-12-26 | Stage 1 instructed | Project owner | in chat: explicitly enable and test ML-KEM; implemented on branch `feat/AP5.5a-restored-incidents` |
| 2026-12-26 | Consent to F1 and F2 | Project owner | in chat: ML-DSA-65 as default for new clusters, before `v0.0.1`; F3 and the status are open |
| 2026-12-26 | Accepted | Project owner | in chat; F1 to F3 as proposed |
