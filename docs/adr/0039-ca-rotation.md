# ADR 0039: CA Rotation with Overlapping Trust Bundle

|                 |                                                                                                                                                  |
|-----------------|--------------------------------------------------------------------------------------------------------------------------------------------------|
| **Status** | Accepted |
| **Date**       | 2026-11-19                                                                                                                                       |
| **Decider** | Project owner                                                                                                                                                                 |
| **References**       | FA-PKI-01..06, FA-OBS-01/03/04, PF-10, PF-11, NFA-SEC-01, E9, ADR 0006, ADR 0011, ADR 0012, ADR 0018, ADR 0019, ADR 0025, AP-2.1, AP-5.1, AP-5.5 |

## Context

FA-PKI-05 requires a CA rotation with an overlapping trust bundle. The procedure must be documented, and the
runbook must be tested (priority S, P5). Rotation is necessary for two reasons:

- **Regular:** The cluster CA runs for 10 years (`pki.CAValidity`). A key should not live indefinitely. Before
  expiry a new CA must be ready, otherwise every mTLS connection fails.
- **Compromise:** The CA key has leaked, e.g. from a backup or export together with the KEK. Then the old
  CA must lose trust as quickly as possible.

**Current state in the code (AP-2.1/2.2):**

- `internal/pki`:
    - ECDSA P-256 CA with `MaxPathLenZero`. It signs leaf certificates directly, without an intermediate CA.
    - Leaves run for 90 days, `NotBefore` −5 min, renewal at 2/3 of the lifetime. `NotAfter` is capped at the `NotAfter`
      of the CA.
    - The identity is stored as a URI SAN in the leaf: `uc://<cluster>/<role>/<node>[?tenant=]`.
- **Fingerprint:** `pki.Fingerprint` is the SHA-256 over the SPKI. It survives re-signing with the same
  key.
- **`pki.Verifier`:**
    - Reads `Roots()` anew on every handshake and builds a pool from it. Intermediate certificates do not exist.
    - Checks chain, usage, revocation list (serials and nodes), cluster ID and role in `VerifyConnection`.
    - TLS 1.3, session tickets off.
    - `ServerConfig`/`ClientConfig` deliver the own certificate via `GetCertificate`/`GetClientCertificate` from an
      `atomic.Pointer` (`pki.Holder`).
    - **Hot reload for leaf and trust bundle is therefore already present.** It takes effect on new handshakes. Existing connections
      live until `MaxConnectionAge` (1 h: Raft via `agedConn`, gRPC via `keepalive.ServerParameters` with 30 s grace).
- **Raft state:**
    - `cluster_ca(fingerprint, cluster_id, cert_der, key_enc, created_ms)`. The key is encrypted per ADR 0011,
      AAD `cluster_ca/<fp>/key`.
    - `applyPutClusterCA` rejects a second CA with `conflict` ("Replacing the CA is rotation, which comes with P5").
- **`clusterpki.Authority`:**
    - `current()`, and therefore the signer, is the **oldest** row (`ORDER BY created_ms`).
    - `Bundle()` returns all rows. The cluster ID comes from the first one.
    - `CreateJoinToken` and `membership.Service.Join` take the fingerprint of `bundle[0]`.
    - `Redeem` accepts every fingerprint from the bundle.
- **Join:**
    - `pki.JoinClientConfig` requires that the addressed voter sends, alongside its leaf, the CA with the fingerprint of the
      token.
    - The leaf must be signed **directly by this CA**.
- **`NodeCert`:**
    - Stores `leaf + issuing CA` in `DATA_DIR/tls/node-cert.pem`. It does **not** store the returned `BundleDER`.
    - A voter takes the bundle from the Raft state. Before the first state it only takes its own issuing CA.
    - Today a probe would have only its issuing CA as trust anchor.
- **Renewal:**
    - Check hourly (`renewalCheck`), triggered only by the lifetime.
    - Followers renew via `RenewCertificate` at the leader. The leader takes the identity from the current leaf verified via mTLS.
- **Expiry warning:** `sysalert.caVerdict` evaluates only `cas[0]` with 30/7/1 days (FA-PKI-06).
- **Serial numbers:** Issued serials are recorded nowhere. The roadmap lists this as open under AP-2.1.

**Boundary conditions:**

- **Rolling updates (ADR 0018):** New FSM commands need a new command level. An older binary would handle a second
  CA differently, namely with `conflict`, and the state would diverge. The schema is extended following expand/contract.
- **`Apply` is deterministic:** Keys and certificates are created outside the FSM on the leader. Times
  come only from `issued_at_ms`.
- **Probes (P5, not yet built):** They have no Raft state, sit behind NAT and can be offline for long periods.
  They must receive their trust bundle via the probe contract.
- **Join tokens:** They pin the CA fingerprint (FA-PKI-02, PF-10). A token must not become a backdoor through the rotation.

**Comparison with other systems (research):**

| System               | Procedure                                                                                                                                                                                                                                                       | Remark                                                                                                                  |
|----------------------|-----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|----------------------------------------------------------------------------------------------------------------------------|
| Kubernetes (manual) | `ca.crt` as bundle old+new to all components, then reissue leaves, then remove old CA. Multiple restarts.                                                                                                                                                                                       | Classic three-phase bundle. Talos calls the phases "accepted → issuing → remove accepted", StarlingX `trust-both-cas`. |
| Linkerd              | Roll out trust anchor bundle old+new, issue issuer from new root, restart data plane, remove old root, restart again.                                                                                                                                               | Bundle, no cross-signing. Buoyant warns against removing the old root too early.                                        |
| CockroachDB          | Combined `ca.crt` (new, then old) to all nodes and clients, then rotate node and client certificates, then remove old CA.                                                                                                                                                           | Bundle. Reload via SIGHUP.                                                                                                 |
| Consul Connect       | New root is **cross-signed by the old key**. Leaves of the new root are delivered with the cross certificate so that proxies with the old bundle can still verify them. Without cross-signing only with `ForceWithoutCrossSigning` and a brief disruption. | Cross-signing pays off because proxies do not get their bundle synchronously.                                                       |
| Nomad                | All certificates must come from the same CA. TLS reload via SIGHUP; new connections take the new configuration, old ones keep the previous one.                                                                                                          | No built-in rotation procedure.                                                                                       |
| etcd                 | Trust file with old+new; reload is safe only for new connections, otherwise rolling restart per member.                                                                                                                                                                                        | Bundle, phases per member.                                                                                                  |

Common pattern: **first trust, then sign, then remove**. Each phase begins only when all participants
have adopted the previous one. Only systems whose clients do not reliably receive the bundle use cross-signing.

**Go details:**

- With `GetCertificate`, `GetClientCertificate` and `VerifyConnection` with a dynamic pool, a restart is unnecessary. A
  `GetConfigForClient` is not needed.
- `x509.Verify` enforces `MaxPathLen` also for the anchor. A new CA certificate cross-signed by the old CA certificate (`MaxPathLenZero`)
  would be invalid as an intermediate certificate (`TooManyIntermediates`). Cross-signing therefore presupposes re-signing the old CA with path length 1 and distributing this certificate everywhere first. That
  is itself a bundle distribution.

## Options

### Option A: Three-phase bundle via Raft (trust → issue → retire), without cross-signing

- A new CA is written as `next` into the Raft state. Everyone trusts it, but it does not sign yet. Afterwards
  it becomes `active` and signs, the old one becomes `previous`. All leaves are reissued. Finally
  `previous` is removed.
- Pros:
    - Corresponds to Kubernetes, Linkerd, CockroachDB and Talos.
    - Voters receive the bundle synchronously and deterministically via Raft in any case. The gap that cross-signing closes
      does not exist for voters.
    - The verifier remains without intermediate certificates. The join pinning logic remains unchanged.
    - A rollback until `previous` is removed is a simple role swap.
- Cons:
    - Probes need their own path for the bundle (probe contract).
    - Between "active" and "all renewed" there is a short window in which a voter still presents an old leaf.
      Join tokens for the new CA fail at this voter, so token issuance must wait briefly.

### Option B: Cross-signing (Consul style)

- The new CA is additionally signed by the old key. Leaves of the new CA are delivered with this intermediate certificate
  so that participants with the old bundle can verify them.
- Pros:
    - Participants with a stale bundle, such as probes that have been offline for a long time, still verify new leaves as long as the old CA
      is valid.
    - Join tokens for the old CA remain usable during the rotation.
- Cons:
    - The old CA has `MaxPathLenZero`. It would first have to be re-signed with path length 1 and distributed, which means a bundle rotation before the rotation.
    - The verifier and `JoinClientConfig` must allow intermediate certificates. This brings more attack surface into the
      security-critical path, e.g. path building and multiple chains.
    - In a compromise scenario cross-signing is harmful: the compromised old key then vouches for the new chain.
    - After removing the old CA it no longer helps. Probes that have been offline for a long time must still rejoin.

### Option C: Renewal only (same key, new CA certificate)

- The CA certificate is re-signed with the same key and a later `NotAfter`. Fingerprint and tokens remain
  the same.
- Pros: Trivial, no phases, no reissuing needed.
- Cons:
    - The key is not changed. This does not help against compromise, and it does not fulfill FA-PKI-05.
    - The key lives indefinitely.

### Option D: Re-bootstrap (new cluster, all nodes rejoin)

- Pros: No new code, clean cut.
- Cons: Outage, loss of local data on the newly joining nodes (as with ADR 0019) and a lot of manual work. No
  "overlapping trust bundle".

### Option E: Two-level hierarchy (offline root, online intermediate CA)

- Pros: Rotating the intermediate CA changes no trust anchors. The root key is not in the Raft state.
- Cons:
    - The operator must manage an offline root, which contradicts the goal of self-hosting without PKI knowledge.
    - The model from ADR 0006 changes: path length, intermediate certificates in the verifier, pinning in the join token.
    - Root rotation remains necessary nonetheless.

## Decision

**Option A.** Option D remains the documented last resort if a voter itself is compromised (see 7).
Option B is not implemented. Option E is an open question for later.

**1. Data model (expand per ADR 0018)**

- `cluster_ca` gets the column `state TEXT NOT NULL DEFAULT 'active'` with the values `next`, `active` and `previous`.
  In addition `activated_ms INTEGER`, nullable.
    - Existing rows remain `active`.
    - At most two rows: exactly one `active` and at most one `next` or `previous`.
- **Invariants in `Apply`:**
    - All rows have the same `cluster_id`.
    - Every CA is `IsCA`, has `MaxPathLenZero`, P-256 and an encrypted key.
    - The fingerprint matches the certificate.
- **New table `issued_certs(serial, node_id, ca_fingerprint, not_after_ms, issued_ms)`.**
    - The leader thereby records every issued leaf via a Raft command before handing it out.
    - Entries are cleaned up after `not_after_ms`, like the revocation list.
    - This closes the open AP-2.1 follow-up work "record serials at issuance" and is the basis for the emergency mode (see 7).
    - The table enters the FSM fingerprint, as do the columns of `cluster_ca`.
- **Read paths:**
    - `Authority.signer`, `CreateJoinToken`, `Join` and `sysalert.caVerdict` take the row with `state='active'`,
      no longer `cas[0]`.
    - `Bundle()` returns `active` first, then the others.

**2. Raft commands** (new `oneof` payloads with command level **13**; assignment of the P5 levels see roadmap P5)

| Command                                                                   | Phase                   | Effect in `Apply`                                                                                                                                                                   | Rejection                                                                                                   |
|--------------------------------------------------------------------------|-------------------------|--------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|-------------------------------------------------------------------------------------------------------------|
| `AddClusterCA{fingerprint, doc, emergency}`                              | 1 "trust"               | Creates the CA as `next`. From the moment of application, every voter trusts it at the next handshake.                                                                                         | `next` or `previous` already exists; other cluster ID; invalid certificate; unencrypted key |
| `ActivateClusterCA{fingerprint}`                                         | 2 "issue"               | Target `next` → `active`, previously `active` → `previous`, `activated_ms = issued_at_ms`. **Deletes all unused join tokens.** Also for rollback: target `previous` swaps back. | Target is neither `next` nor `previous`                                                                       |
| `RemoveClusterCA{fingerprint}`                                           | 3 "retire" or abort | Deletes the row `next` (abort before activation) or `previous` (completion) along with the key ciphertext. Deletes the associated `issued_certs`.                                 | Target is `active`                                                                                           |
| `RecordIssuedCertificate{serial, node_id, ca_fingerprint, not_after_ms}` | every issuance        | Records the serial                                                                                                                                                                    | unknown CA                                                                                               |

- The bootstrap CA is still created with `PutClusterCA` (version 1). This creates a row `active`.
- **Rolling updates:** The commands are only permitted once the level has been raised. During a rolling update
  `admin ca …` responds with 503 "update in progress" (ADR 0018, section 4). After the raise, no binary without these
  commands starts any more. A downgrade in the middle of the rotation is thereby ruled out.
- A rolling update to n+1 *during* a rotation is permitted. A newly started node loads its leaf from disk and the bundle from the state, and renews immediately if needed (see 3).
- **Key generation:** Only the leader creates keys and certificates (`pki.NewCA` with the same cluster ID,
  `crypto/rand`). It encrypts them with the keyring (ADR 0011, AAD `cluster_ca/<fp>/key`) and only then proposes.
  `Apply` sees only the ciphertext.

**3. Behavior outside the FSM**

- **Renewal trigger:**
    - `NodeCert.NeedsRenewal` additionally applies if the own leaf does not originate from the `active` CA (comparison
      of `AuthorityKeyId`/signature with the active CA).
    - Voters check this every 10 s together with reloading the revocation list, with jitter 0–30 s. The leader renews
      itself immediately after applying `ActivateClusterCA`.
- **Renewal across the CA boundary:**
    - `RenewCertificate` with a leaf of the `previous` CA is permitted if the serial is recorded in `issued_certs`.
    - A leaf self-issued with the old key thus receives no certificate from the new CA.
    - For leaves issued before this change (no serial recorded) a transitional rule applies: in regular mode, node ID in the Raft register and a valid chain suffice. In emergency mode it is rejected.
- **Join tokens:**
    - They always pin the `active` CA.
    - Between `ActivateClusterCA` and the point at which all voters of the Raft configuration report a leaf of the active CA, `CreateJoinToken`
      rejects with `409 rotation in progress`. Otherwise a join at a voter not yet renewed would fail at pinning.
    - `ActivateClusterCA` deletes old tokens (see 2). A token for the old CA is thus never redeemable again, not even in the compromise case in which an attacker with the old key could impersonate a voter.
- **Trust bundle on disk:** `NodeCert.Install` additionally stores `BundleDER` as `DATA_DIR/tls/ca-bundle.pem`.
  For probes this file is the source of `roots()`. For voters it is the fallback source before the first
  Raft state.
- **Existing connections:**
    - When applying `RemoveClusterCA`, every node actively closes all connections whose peer leaf originates from the removed
      CA. For this, `clusternet` maintains a connection register with the peer leaf.
    - Without this, a connection would continue with old trust for up to 1 h (`MaxConnectionAge`).
    - Raft and gRPC then reconnect and handshake with the current bundle.
- **Expiry of leaves:** The `NotAfter` of a leaf remains capped at the `NotAfter` of its issuing CA. A
  new CA is created with the full lifetime.

**4. Phase model and preconditions**

The leader controls the rotation. Between the phases it checks preconditions. The leader itself checks these, not the
FSM, because they depend on live state. The check continues after every leader change, because the phase is stored in the
Raft state (`next` present or `previous` present).

```
            AddClusterCA            ActivateClusterCA             RemoveClusterCA(previous)
 [CA1 active] ─────────▶ [CA1 active, CA2 next] ─────────▶ [CA2 active, CA1 previous] ─────────▶ [CA2 active]
                 │  ▲                               │  ▲
   RemoveClusterCA(next)                ActivateClusterCA(CA1) = Rollback
                 ▼                                  ▼
            [CA1 active]                 [CA1 active, CA2 next]
```

| Transition    | Precondition (leader checks, `--force` overrides)                                                                                                                                                                                                                                                                                             |
|-------------|---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| Phase 1 → 2 | Every voter of the Raft configuration reports in `GetStatus` an `applied_index ≥` the index of `AddClusterCA` and the new CA in `trust_bundle_fingerprints`. Every known, connected probe reports the new CA in the bundle. Minimum dwell time 2 min.                                                                                            |
| Phase 2 → 3 | Every voter reports `cert_issuer_fingerprint = active`. Every known probe likewise, or it is marked as offline and explicitly named in the status. Afterwards at least `MaxConnectionAge + Grace` has been waited **or** the active closing of connections (3) is present. By default it waits, as a double safeguard. |

- **Why 1 → 2 waits for the applied index:** A follower that has not yet applied `AddClusterCA` would reject the
  leader's new leaf. It would then no longer receive `AppendEntries` and could never catch up.
- **Advancement:**
    - By default the leader loop (like `SetCommandLevel`, every 30 s and on changes) advances the phases
      automatically as soon as the preconditions hold.
    - With `--manual` it waits in each phase for `admin ca activate` or `admin ca finish`.
    - The mode is stored in the document of `AddClusterCA`, so that a new leader knows it.
- **Regular duration:** about 1–2 h. Most of it is waiting for `MaxConnectionAge`.

**5. Operation (extension of the admin CLI per ADR 0019)**

- **Online commands via the cluster port** with the node certificate (role voter), like `reset-password`, via a new
  RPC `ClusterService.RotateCA{action, fingerprint, force, emergency, manual}`. A follower forwards to the leader.
  Only voter certificates may call it.
    - `pulsequorum admin ca status [--json]`: phase, CAs with fingerprint, state and `NotAfter`, per node the issuer
      of the leaf and bundle, open preconditions.
    - `pulsequorum admin ca rotate [--manual] [--emergency]`: phase 1. Without `--yes` only a preview.
    - `pulsequorum admin ca activate [--force]`, `pulsequorum admin ca finish [--force]`: manual steps.
    - `pulsequorum admin ca abort`: abort before `finish`. Before activation it removes `next`. After activation it
      swaps back (`ActivateClusterCA(previous)`), then `RemoveClusterCA(next)`.
- **Admin API:** read-only, `GET /api/v1/admin/cluster/ca` for `platform-admin`, displayed in the cluster view.
  Write actions exist only via the CLI. Reason: rare, consequential, requires access to a voter.
- **Audit:** Actor `KIND_SYSTEM`, ID `cli:<node-id>`, in the audit log (ADR 0031).

**6. Probes (specification for AP-5.1)**

- The probe stores the bundle from `JoinResponse`/`RenewCertificateResponse` (`ca_bundle_der`) in `ca-bundle.pem` and
  trusts only this.
- **Comparison of the bundle:**
    - The voter sends `active_ca_fingerprint` and `trust_bundle_fingerprints` in the subscribe stream (assignments or keepalive).
    - If this deviates from the probe's, it calls `RenewCertificate`. The response contains the new bundle and, from phase 2 on,
      a leaf of the new CA.
    - The probe reports its issuer and its bundle in the hello or heartbeat. The leader uses this for the
      preconditions.
- **A probe that was offline for the whole rotation** does not trust the new voter leaf, and its old leaf
  is rejected. It must rejoin with a new token. The status names it, and the probe-offline alert (P5) reports
  it.
- **No cross-signing for probes:** Accepted deliberately. Probes are stateless, a rejoin costs only a
  token.

**7. Security: regular rotation vs. compromise**

- **Regular rotation:** Overlap as long as necessary, automatic phases, rollback until `finish`. The old key
  is deleted from the state with `RemoveClusterCA`.
    - The ciphertext remains in older Raft snapshots, in the log until compaction, and in backups. This is documented.
      With a regular rotation it is uncritical, because the old key no longer has trust.
- **Emergency mode (`--emergency`)** when the CA key has leaked with no indication of a compromised voter:
    - Phases 1 and 2 follow each other immediately: `ActivateClusterCA` directly after applying `AddClusterCA` on
      all voters, without waiting time for probes.
    - From `AddClusterCA{emergency}` the verifier trusts the `previous` CA **only for serials from `issued_certs`**
      (allowlist). An attacker with the old key can thereby no longer connect even during the overlap.
    - Renewal across the CA boundary is only available for recorded serials. Without a serial, nothing is renewed, not even with the transitional rule.
    - `finish` is permitted as soon as all voters are renewed, without waiting for `MaxConnectionAge`. Active closing
      of connections is mandatory for this. Probes not renewed must rejoin.
    - No rollback to the compromised CA (`abort` is blocked in emergency mode).
    - All unused join tokens are deleted. New tokens pin the new CA.
- **What CA rotation does not solve:**
    - If a voter is compromised (access to `DATA_DIR`), the attacker has the KEK, the node key and a real,
      recorded serial. The rotation then does not exclude it.
    - Runbook for this: remove and block the affected node with `RemoveNode` (FA-PKI-04), then emergency rotation,
      KEK rotation (ADR 0011), rotation of all secrets (channel URLs, OIDC client secret, JWT keys). If it is unclear
      which node is affected: re-bootstrap (option D).
    - The runbook states this explicitly, so that the rotation does not create false security.
- **Revocation list:** The revocation list (FA-PKI-04) does not help against a compromised CA key, because the attacker
  chooses serials and node IDs freely. The allowlist exists for this purpose.
- **Backups (AP-5.5):** A backup created before the rotation contains the old CA with key ciphertext.
    - A restore resets trust to the old CA. All nodes with new leaves are then foreign and must
      rejoin.
    - In a compromise case, old backups are to be treated as compromised.
    - The export (FA-OBS-03) includes the rotation state and `issued_certs`.

**8. Expiry monitoring (supplement to ADR 0025)**

- `cert_expiry` for the CA evaluates the `active` CA, not `cas[0]`. The levels 30/7/1 days remain (FA-PKI-06). The alert
  refers to the runbook.
- **New system alert `ca_rotation_stalled`:** A rotation remains in phase 1 or 2 for longer than 24 h. Details are the
  open preconditions and the nodes that block them. A long overlap extends the time window for the old
  CA.
- **Prometheus:** `pulsequorum_ca_not_after_seconds{state}` and `pulsequorum_ca_rotation_phase` (0 = none, 1 =
  trust, 2 = issue), without tenant labels.

**9. Tests and runbook (acceptance FA-PKI-05)**

- **Table tests per command in `internal/cluster`:** transitions, rejections, deletion of the tokens, fingerprint,
  determinism.
- **Integration test in `internal/clusterhost`** with 3 voters under write load:
    - Complete rotation without leader loss and without failed write commands (PF-11).
    - After `finish` a client with the old leaf is rejected. An old token is invalid, a new token
      works.
    - Rollback in phase 2, abort in phase 1.
    - Restart of a voter in every phase. Leader change in every phase.
    - A voter that was stopped during the entire rotation is rejected and rejoins using the recovery procedure.
    - Emergency mode: a voter leaf self-issued with the old key is rejected already during the overlap
      and receives no renewal.
- Runbook `docs/operations/ca-rotation.md` with a test log against a Compose cluster (like `docs/operations/recovery.md`).

## Consequences

- **Positive:**
    - FA-PKI-05 is fulfilled without outage and without restart. Hot reload uses the existing callbacks.
    - The procedure corresponds to the proven pattern of Kubernetes, Linkerd and CockroachDB. It runs deterministically via Raft and survives leader changes and rolling updates.
    - The verifier stays simple: no intermediate certificates, join pinning unchanged.
    - `issued_certs` closes the open AP-2.1 follow-up work and makes the emergency mode effective in the first place.
    - A clear distinction between regular rotation and compromise, with an honest boundary (compromised voter).
- **Negative / risks:**
    - New command level. Rotation only once all voters are updated.
    - Short window after activation without issuance of join tokens (409).
    - Probes that have been offline for a long time must rejoin after a rotation.
    - The old key ciphertext remains in old snapshots and backups.
    - Additional Raft entry per certificate issuance. Negligible with 90-day leaves.
    - Preconditions depend on the live status of the nodes. An unreachable voter blocks the rotation until `--force`
      overrides it. With `--force` the operator risks that this voter must rejoin.
    - More security-critical code: allowlist, renewal across the CA boundary, connection register. The main agent writes all of it.
- **Follow-up work:**
    - Proto: commands, RPC `RotateCA`, `GetStatus` extended with `cert_issuer_fingerprint` and `trust_bundle_fingerprints`.
    - Migration and FSM, `clusterpki`, connection register in `clusternet`.
    - Admin CLI and API status, system alert and metrics.
    - Specifications for the probe contract (AP-5.1).
    - Runbook and integration tests.
    - Note in the backup documentation (AP-5.5).

## Addendum (2026-12-25, implementation of AP-5.5b)

Clarifications from the implementation; the decision remains the same:

- **One-time reissue for question 4:** The transitional rule applies as proposed. In addition, from command level 13 onward every voter renews its certificate once if its serial is not in `issued_certs`. Otherwise an
  emergency rotation in the first weeks after the update would lock out all voters.
- **Pre-check in emergency mode:** `rotate --emergency` is rejected as long as a voter is unreachable or its
  serial is not recorded. The operator removes a failed voter beforehand with `RemoveNode`.
- **Abort after activation:** The leader loop removes the new CA as soon as all voters and connected probes
  have returned, also with `--manual`. It does not wait for `MaxConnectionAge` in the process, because every node
  closes the connections itself.
- **Waiting time before `finish`:** Since when all nodes have been renewed is not stored in the Raft state. After a leader change
  the waiting time starts again. This only extends the overlap.
- **Duration of the waiting time:** gRPC spreads `MaxConnectionAge` by up to 10 % and lets running calls expire 30 s
  afterwards. The waiting time is therefore 66 min + 30 s instead of 1 h + 30 s.
- **Backups:** Contrary to what was assumed in section 7, the backup per ADR 0038 does not export the cluster identity, so
  not the CA, rotation state or `issued_certs` either. A restore does not change trust. The warning applies to copies of
  `DATA_DIR`.
- **Probes:** A probe reports issuer and bundle when establishing the connection. After a change it therefore reconnects. A private probe of a tenant can also hold up a regular rotation until it is offline or the
  operator uses `--force`.
- **Join during a leader change:** Since the recording, a join writes twice via Raft. The certificate is therefore recorded before the join token is redeemed, and only delivered afterwards. If recording fails, the
  token remains valid and the node tries again. If someone activates the new CA in between, the token is deleted and
  the node receives no certificate from the old CA. A leftover entry only matches the discarded certificate.

## Open questions for the project owner

1. **Automatic advancement as default** (proposal) or confirm each phase manually (`--manual` as default)?
2. **Lifetime of the CA:** Leave at 10 years or reduce to e.g. 5 years? And a recommended or automatic regular
   rotation, e.g. annually, analogous to the DEK rotation from ADR 0011?
3. **Expiry warning for the CA:** Are 30/7/1 days (FA-PKI-06) sufficient, or should the CA additionally warn 180/90 days in advance?
   A rotation takes only hours, but it must be planned.
4. **Transitional rule for leaves without a recorded serial** (issued before this change): allow in regular mode,
   as proposed? Alternative: introducing `issued_certs` immediately renews all leaves once, after which the rule is no longer needed.
5. **Write actions only via the CLI** (proposal) or also via admin API and UI for `platform-admin`?
6. **Option E (offline root with intermediate CA)** to be noted as a later hardening for commercial operation, or discarded permanently?
7. **Algorithm change:** Should the rotation allow a change to Ed25519? FA-PKI-01 permits both. Proposal:
   no, keep P-256.

## Approval

| Date      | Status   | By  | Note |
|------------|----------|--------|-----------|
| 2026-11-19 | Proposed | Claude |           |
| 2026-11-20 | Accepted | Project owner | in chat; open questions adopted as proposed |
| 2026-12-26 | Clarified | Project owner | in chat: addendum confirmed; option E is noted for later as an optional enterprise feature (roadmap AP-6.7). Question on ML-KEM/ML-DSA: ADR 0048 |
