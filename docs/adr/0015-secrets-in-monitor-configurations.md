# ADR 0015: Secrets in Monitor Configurations

|                 |                                                                                      |
|-----------------|--------------------------------------------------------------------------------------|
| **Status**      | Accepted                                                                             |
| **Date**        | 2026-10-21                                                                           |
| **Decider**     | Project owner                                                                             |
| **References**  | FA-SEC-SEC, NFA-SEC-02, FA-API-06, FA-MON-*, FA-PRB-01, ADR 0004, ADR 0011, ADR 0014 |

## Context

During the implementation of the frontend (AP-1.14) it became apparent that credentials in monitor configurations are
neither encrypted nor masked.

- The HTTP checker knows `auth.password` and `auth.token` (marked as `writeOnly` in the type schema) and freely selectable
  `headers`, which typically contain `Authorization`, `X-Api-Key` or similar.
- The configuration is stored as JSON in the Raft log, in `state.db`, in every snapshot and, in the future, in every export,
  in plaintext.
- `GET /monitors`, `GET /monitors/{id}` and cloning return them unchanged – to **all** roles of the tenant, including
  `tenant-viewer`.
- FA-SEC-SEC and ADR 0011 list only channel URLs, webhook headers and signing keys; for monitors there is no rule. With the
  types from P6 (SMTP/IMAP, databases, MQTT), further passwords are added.

Boundary conditions:

- Every voter runs checks and needs the plaintext at runtime; all voters have the same KEK and the DEKs (ADR 0011).
- The FSM remains deterministic and knows no plaintext (as with channels, ADR 0014).
- The configuration is type-dependent and is described via the JSON schema of the type (FA-API-06); the UI generates its
  forms from it.
- Probes (P5) receive configurations via mTLS (ADR 0006).

## Options

### Option A: Field-wise encryption, controlled via the type schema

Every field that is marked as `writeOnly: true` in the schema of the type counts as a secret. The API extracts these values
from the configuration before the Raft proposal, encrypts them individually (ADR 0011, AAD
`monitors/<id>/config<JSON-Pointer>`) and stores them in a separate map `secrets` (JSON pointer → ciphertext). Only the
placeholder `***` remains in `config`.

- Pros: Works for all current and future types, because the schema marks fields. Non-secret fields remain readable (display
  of the target, filters, search). Same pattern as for channels (encrypted + masked + “Keep” / “Replace”).
- Cons: Some code for decomposing/reassembling via JSON pointers. Secrets in unmarked fields (e.g., a token in the URL query)
  are not covered.

### Option B: Encrypt the whole configuration

`config` becomes a single ciphertext as a whole; the API decrypts for every response and then masks again according to the
schema.

- Pros: Secrets in unmarked fields are also protected at rest.
- Cons: Every list requires decryption of all monitors. Target display, search and future SQL filters on the configuration
  are not possible without decryption. Masking in the API still needs the schema marking. Larger change to store and
  migration.

### Option C: Mask only, do not encrypt

- Pros: Small.
- Cons: Misses FA-SEC-SEC (Raft log, snapshots, exports, stolen volumes remain in plaintext). Not consistent with channels.

### Option D: Deliver the configuration only to `tenant-editor` and higher

- Cons: Solves neither protection at rest nor display for editors (who should not be able to read passwords back either).

## Decision

**Option A**, supplemented by two decisions on unmarked fields:

1. **Marking:** A field is secret if it carries `writeOnly: true` in the type schema – also within `additionalProperties`
   (map values) and `items` (array elements). The HTTP checker additionally marks **all header values** as `writeOnly`,
   because credentials usually appear there (as with webhook headers, ADR 0014). A plugin test checks that every type with
   fields named `password`, `token`, `secret`, `apiKey` marks them.
2. **URLs with credentials:** A `userinfo` part with a password (`https://user:pass@host`) is rejected during validation with
   422 and refers to the `auth` object. Tokens in query parameters cannot be reliably detected; the UI points this out in the
   URL field (documented limit).
3. **Storage:** `MonitorDocument` receives `secrets map[string]string` (JSON pointer → ciphertext `v1|key_id|…`, AAD
   `monitors/<monitor-id>/config<pointer>`). Column `monitors.secrets_json` in `state.db` (migration). In `config`, the
   placeholder `***` stands at these positions. The FSM rejects documents whose `secrets` contain values without a
   ciphertext prefix (as with channels); the extraction takes place in the API before the proposal, so the plaintext never
   reaches the Raft log.
4. **API semantics (as with channels):** Responses contain `***` at secret positions. On `PUT`, a missing field or the value
   `***` means “keep the stored secret”, provided type and path remain the same; another value replaces it; a change of type
   discards all secrets. An empty string deletes the field. When cloning, the secrets are decrypted and re-encrypted with the
   AAD of the new ID.
5. **Runtime:** The scheduler and the on-demand test receive the assembled configuration via a function in the package of the
   API/secrets layer (`ResolveConfig(monitor) (json.RawMessage, error)`), which decrypts and inserts the values at the
   pointers. The plaintext lives only in memory during the check; checker messages and logs do not output it (test). Probes
   (P5) receive the resolved configuration from the voter via mTLS and do not store it.
6. **Existing data:** A one-time leader job at startup rewrites monitors with plaintext secrets into the new format via
   normal `PutEntity` commands (idempotent). Older Raft log entries and snapshots contain the plaintext until they are
   compacted; the release notes recommend rotating the affected credentials afterwards.
7. **Rotation:** Monitor secrets are included by the re-encryption job during DEK rotation (ADR 0011).
8. **Requirements specification:** FA-SEC-SEC is supplemented with “Credentials in monitor configurations (fields with
   `writeOnly` in the type schema)”; FA-API-06 with the masking and keep semantics.

## Consequences

- Positive: Check credentials are encrypted at rest and are no longer shown to any role; one mechanism for all future types;
  behavior consistent with notification channels and therefore operated the same way in the UI.
- Negative / risks: Every check run with secrets costs one AES-GCM decryption (negligible; if needed, cache per monitor
  revision in memory). Schema maintenance becomes security-relevant: an unmarked field remains plaintext (mitigated by the
  plugin test). Secrets in URL query parameters remain unprotected. Legacy data in the Raft log remains until compaction.
- Follow-up work (after acceptance, as a separate work package in P1 before AP-1.15):
    - Backend: schema walker (pointers of the `writeOnly` fields), extraction/insertion, `secrets` in `MonitorDocument` +
      migration, FSM check, PUT/clone semantics, `ResolveConfig` in the scheduler and test endpoint, data migration,
      tests (isolation, no plaintext in responses/logs/Raft log, keep/replace/delete, type change, cloning).
      Security code → main agent.
    - HTTP checker: header values as `writeOnly`, rejection of `userinfo` with password.
    - OpenAPI: description of the masking for `MonitorInput.config`/`Monitor.config`.
    - Frontend: monitor editor treats `***` like the channel editor (“Replace” action, unchanged = omit), also for map values
      (headers).
    - Requirements specification FA-SEC-SEC, FA-API-06; note in the release notes.

## Approval

| Date       | Status   | By       | Note              |
|------------|----------|----------|-------------------|
| 2026-10-21 | Proposed | Claude   |                   |
| 2026-10-22 | Accepted | Project owner | confirmed in chat |
