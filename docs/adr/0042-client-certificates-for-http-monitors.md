# ADR 0042: Client Certificates (mTLS) for HTTP Monitors

|                 |                                                                                              |
|-----------------|----------------------------------------------------------------------------------------------|
| **Status**      | Accepted                                                                                     |
| **Date**        | 2026-11-21                                                                                   |
| **Decider**     | Project owner                                                                                |
| **References**  | FA-CHK-10, FA-CHK-11, FA-CHK-14, FA-SEC-SEC, FA-API-06, ADR 0011, ADR 0015, ADR 0018, ADR 0034 |

## Context

Some targets require authentication via mTLS: the server requests a client certificate in the TLS handshake
(`CertificateRequest`) and aborts without a valid certificate. Without this capability, the HTTP monitor reports such
targets permanently DOWN (error class `tls`).

Tenants should be able to upload a certificate with its private key for an HTTP monitor. If the target requests a
client certificate, it is sent. If the target requests none, nothing changes.

Boundary conditions:

- The private key is a secret in the sense of FA-SEC-SEC. ADR 0015 governs secrets in monitor configurations: fields with `writeOnly: true` in the type schema are removed in the API, encrypted with the DEK
  (AAD `monitors/<id>/config<pointer>`), masked as `***`, and inserted at runtime via `ResolveConfig`. The Raft log, `state.db`, snapshots, and exports see only the ciphertext.
- The certificate itself (public key, subject, issuer, validity period) is not secret.
- The HTTP checker builds a separate transport with its own handshake for each check (`handshake` in
  `internal/checker/httpcheck`, FA-CHK-11). It verifies the server's chain itself in `VerifyConnection` (FA-CHK-14).
- Checks run on voters and in the future on probes (ADR 0034). Probes receive the resolved configuration via mTLS
  and do not store it (ADR 0015, point 5).
- The HTTP parser rejects unknown fields (`DisallowUnknownFields`). A voter with an older version cannot execute a
  monitor with the new field.

## Options

### Option A: Certificate and key directly in the monitor configuration

New optional object `clientCertificate` in the HTTP configuration:

```json
"clientCertificate": {
  "certificate": "-----BEGIN CERTIFICATE-----…",   // PEM, leaf + optional intermediate certificates, readable
  "privateKey":  "-----BEGIN PRIVATE KEY-----…"    // PEM, writeOnly → encrypted + masked (ADR 0015)
}
```

- Pros: Uses the existing mechanism from ADR 0015 fully (encryption, masking, retention on `***`,
  re-encryption when cloning and on DEK rotation, export). No new FSM command, no new entity, no
  migration. Small.
- Cons: If several monitors use the same certificate, it must be uploaded for each one and replaced individually on renewal. No central overview of expiring client certificates.

### Option B: Certificate store per tenant, monitors reference by ID

New entity `client_certificates` (tenant, name, certificate, encrypted key), its own REST resource and
UI page; the HTTP monitor receives `clientCertificateId`.

- Pros: One certificate for many monitors; renewal in one place; overview with expiry dates.
- Cons: New entity with FSM commands, store schema, migration, OpenAPI resource, permission check, deletion protection
  (certificate still in use), export/restore, tenant separation when resolving the reference. Considerably larger; the
  reference must additionally be resolved in the scheduler, test endpoint, and probe delivery.

### Option C: PKCS#12 upload only (`.p12`/`.pfx`) with password

- Pros: Format that many users receive from government or corporate PKIs.
- Cons: Requires an additional dependency for PKCS#12 (the standard library cannot do it); older files use weak
  algorithms (RC2/3DES). The password would be a further secret, even though the key is stored encrypted anyway.

## Decision

**Option A.** Option B can come later as an extension (`clientCertificateId` alongside the embedded object) without
breaking Option A. Stipulations:

1. **Schema:** `clientCertificate` is optional and has two required fields: `certificate` (PEM, `maxLength` 16384) and
   `privateKey` (PEM, `writeOnly: true`, `maxLength` 16384). The type schema gets a title and description for the
   form.
2. **Formats:** The certificate as a PEM block `CERTIFICATE`; the first block is the leaf, further blocks are
   intermediate certificates and are sent along. The key as PEM with PKCS#8, PKCS#1 (RSA), or SEC 1 (EC); supported
   are RSA ≥ 2048 bits, ECDSA P-256/P-384, and Ed25519. Encrypted PEM keys and PKCS#12 are **not** accepted at this
   stage. The error message and the UI name the `openssl` command for conversion. The UI reads the uploaded files in the
   browser as text and fills the two fields. The server never sees a file format.
   (see open question F1)
3. **Validation on save** (422 with field path): The certificate and key can be parsed; the key matches the leaf
   (`tls.X509KeyPair`); key type and length as above; the leaf allows `clientAuth` in `ExtKeyUsage`, if the extension is
   set. An already expired leaf is **accepted**, so that monitors cannot become unsaveable on renewal. The check then
   reports it (point 6). Validation runs on the assembled configuration, i.e., with the stored key if `privateKey` is
   sent as `***` or not at all.
4. **Send only on request:** The checker sets `tls.Config.GetClientCertificate` and returns the certificate only
   if the server requests one. It ignores the accepted CAs named by the server, so that a certificate from another chain
   is not silently omitted. `IgnoreTLSErrors` continues to apply only to verification of the server chain, not to the client
   certificate.
5. **Redirects:** The certificate is shown only to hosts that belong to the host of the monitor URL (same hostname, also
   with a different port or scheme `http`→`https`). If the monitor follows a redirect to another host, it sends no
   client certificate there. This matches Go's behavior for `Authorization` headers across host boundaries. If the
   foreign host requests one anyway, the handshake fails with error class `tls`, and the message names the reason.
   (see open question F2)
6. **Expiry of the client certificate:** The checker verifies the leaf on each run. If the expiry date lies within
   `tlsExpiryWarningDays`, the result is **DEGRADED** with its own message ("client certificate expires in N days").
   If it has expired or is not yet valid, the result is **DOWN** with error class `tls`, without connecting.
   The monitor detail page shows the subject, issuer, and expiry date of the client certificate. The UI reads these values
   from the readable field `certificate`. (see open question F3)
7. **Error messages:** If the server rejects the certificate (TLS alerts `bad_certificate`, `certificate_required`,
   `unknown_ca`, `certificate_revoked`, `certificate_expired`, `access_denied`), the message reads "client certificate
   rejected by server: <alert>" with error class `tls`. If the server requests a certificate without one being configured,
   the message names this ("server requested a client certificate"). This also helps monitors without mTLS
   during troubleshooting.
8. **Handling of plaintext:** The key is parsed per check from the resolved configuration and exists only in the memory of
   this check. It is not cached across checks (FA-CHK-11, no shared transports). It never appears in logs, check
   messages, error texts, audit entries, or API responses. A test verifies this for validation and handshake errors. The plugin test from ADR 0015 is extended with the field name `privateKey`.
9. **Probes:** As with all secrets, probes, including public ones, receive the resolved configuration via mTLS
   (ADR 0015, point 5) and hold it only in memory. For the probe's local buffer (ADR 0034): it buffers only
   results, never configurations. This is secured by a test in the probe code.
10. **Rolling update:** Older binaries reject the unknown field. The API therefore accepts `clientCertificate` only
    once the active command level (ADR 0018) has reached the next free level. This guarantees that all voters
    understand the field. Before that, it responds with 422 and the note "cluster upgrade in progress". There is no new
    FSM command; the level serves only as a gate. Probes of an older version report a configuration error
    (error class `internal`) for such monitors until they are updated.
11. **SSRF:** Unchanged. The target remains the host of the URL (ADR 0030); the certificate changes nothing about the connection targets.
12. **Requirements specification:** New requirement FA-CHK-16 "HTTP monitors can send a client certificate (mTLS); key encrypted and masked per FA-SEC-SEC". FA-SEC-SEC explicitly names private keys.

### Open Questions for the Project Owner

- **F1 – PKCS#12:** Is PEM in the first stage sufficient (proposal), or should `.p12`/`.pfx` be supported directly? This would require a dependency (e.g., `software.sslmate.com/src/go-pkcs12`, BSD-3-Clause) and a password field.
- **F2 – Redirects to foreign hosts:** Send no certificate (proposal), or send one there too?
- **F3 – Expiry warning:** The same threshold `tlsExpiryWarningDays` as for the server certificate (proposal), or a separate field?

### Addendum 2026-11-21: Gate via the node register instead of command level

Point 10 provided for the next free command level as the gate. Levels 10–13 are reserved for P5 and not yet
implemented. A binary with level 14 would claim it can apply their commands and would be unsafe in a mixed
cluster. By decision of the project owner in chat, the following applies instead:

- Each binary that understands `clientCertificate` reports the capability `http-client-cert` in the node registration (ADR 0017). The existing field `capabilities` suffices; there is no new FSM command and no new level.
- The API accepts an HTTP configuration with `clientCertificate` only if every registered voter reports this capability. Otherwise it responds with 422 and names the voters that still need to be updated. Without a register (a single voter before its first registration), the local binary decides.
- The mechanism is general (`checker.ClusterCapabilityRequirer`) and can be reused for future configuration fields.

## Consequences

- Positive: mTLS-protected targets can be monitored. The key is encrypted at rest and readable by no role. No new storage or command path, because ADR 0015 is reused. Better error message for `certificate_required` even without mTLS configuration.
- Negative / risks: The private key goes to all executing nodes, including public probes. This is the same trust model as for passwords today, but a key is often longer-lived. With many monitors using the same certificate, renewal is tedious (Option B as a later extension). One parse per check costs some CPU (ECDSA/Ed25519 negligible, RSA a few tens of µs). Existing data in the Raft log is not an issue, because the field is new.
- Follow-up work (after acceptance, work package AP-6.5 or brought forward on request):
    - **Main agent (security code):** Package helper function for parsing and verifying certificate and key (points 2, 3, 6), `GetClientCertificate` and redirect binding in the handshake (4, 5), mapping of TLS alerts without plaintext (7, 8), gate via the command level in the API (10), tests for non-leakage of the key.
    - **Haiku agents:** Schema extension and `Config` type, wiring of the helper functions in `validate`/`Check`, table tests with a test server that requires client certificates (`tls.RequireAndVerifyClientCert`), fixtures under `testdata`; Angular: upload fields for certificate and key in the monitor editor (read file as text, `***` as with other secrets), display of subject/issuer/expiry; OpenAPI description; requirements specification, roadmap, user documentation with the `openssl` conversion.

## Approval

| Date       | Status   | By     | Note |
|------------|----------|--------|-----------|
| 2026-11-21 | Proposed | Claude |           |
| 2026-11-21 | Accepted | Project owner | confirmed in chat; F1 PEM, F2 no certificate for foreign hosts, F3 shared threshold |
