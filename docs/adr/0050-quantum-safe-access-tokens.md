# ADR 0050: Quantum-safe access tokens (HS256 in local mode, ML-DSA with OIDC)

|                 |                                                             |
|-----------------|-------------------------------------------------------------|
| **Status**      | Proposed                                                    |
| **Date**        | 2026-12-31                                                  |
| **Decider**     | Project owner                                               |
| **References**  | FA-AUTH-02, FA-AUTH-05 to FA-AUTH-07, ADR 0008, ADR 0018, ADR 0027, ADR 0028, ADR 0048 |

## Context

ADR 0048 covered the inter-node connections and left session tokens out. Both ways of signing in still depend on
classical signatures:

- **`AUTH_MODE=local`:** access tokens are JWTs signed with Ed25519 (ADR 0008, FA-AUTH-02).
- **`AUTH_MODE=oidc`:** the identity provider signs. Pulsequorum accepts only `RS256`, `ES256` and `EdDSA`, so a
  provider that signs with ML-DSA cannot be used.

Refresh tokens and API tokens are random values stored as hashes. They are not affected.

Releases up to `v0.0.7` exist, so the change has to survive a rolling update (ADR 0018).

**Guidance.** BSI TR-02102-1 (2026-01) expects to recommend classical signatures only until the end of 2035,
recommends ML-DSA-65 and -87 in principle only in hybrid use, and requires at least 128 bits of key and tag length for
HMAC. No body we read gives a recommendation for session tokens; the choice below is our own.

**State of the ecosystem** (checked on 2026-12-31):

- RFC 9964 registers `ML-DSA-44/65/87` for JOSE, with the JWK key type `AKP`.
- `go-jose` 4.1.9, `go-oidc` 3.22.0 and Go 1.27, all already in use, implement ML-DSA.
- `angular-auth-oidc-client` cannot verify ML-DSA signatures (checked 22.0.3 in use and the latest, 22.0.4). The SPA
  verifies the ID token only.
- Pocket ID 3.6.0 offers ML-DSA-65 and -87, per client and per API. The **client** setting changes ID token and access
  token together. The **API** setting changes only the access token; the client must then request the API with the
  `resource` parameter (RFC 8707). Both facts come from its source code and have not been run.
- An ML-DSA-65 token is about 5 KB long.

## Options

### Part 1: local access tokens

#### Option 1A: HMAC-SHA-256 (`HS256`)

- Pros: Not affected by Shor's algorithm. 32-byte tag, standard library only, verification stays stateless. Only voters
  issue and verify, and each of them already holds the signing key, so a public key has no user.
- Cons: Whoever can verify can also issue. A future external verifier would need another solution.

#### Option 1B: ML-DSA-65

- Pros: Asymmetric, the same family as the cluster certificates.
- Cons: A signature of 3,309 bytes exceeds the current token limit of 4,096 characters. Pure ML-DSA is not what the BSI
  recommends, and JOSE composite signatures are still a draft.

#### Option 1C: opaque access tokens

- Pros: No signature at all, immediate revocation.
- Cons: A lookup on every request, and a follower can lag behind right after sign-in. Larger change to the API layer.

### Part 2: ML-DSA from an identity provider

The voters only need a longer allow list and support for `AKP` keys. The open point is the SPA.

#### Option 2A: ML-DSA for the access token only, ID token stays classical

New optional variable `OIDC_RESOURCE`; the SPA sends it as `resource` in the authorization request. In Pocket ID the
operator creates an API with that resource URI and ML-DSA-65.

- Pros: No check is weakened. Uses a standard (RFC 8707), affects only this application.
- Cons: More setup at the provider. The client's own algorithm setting must **not** be set to ML-DSA, or sign-in fails.
  The ID token stays classical. It is not accepted by the API and authorizes nothing there.

#### Option 2B: ML-DSA for both tokens, SPA does not validate the ID token

- Pros: One switch at the provider. OpenID Connect Core 3.1.3.7 allows TLS server validation in place of the signature
  check when the ID token comes straight from the token endpoint.
- Cons: The library can only switch off **all** ID token checks at once (`disableIdTokenValidation`), including
  `nonce`, issuer, audience and expiry. We would have to rebuild those checks ourselves.

#### Option 2C: verify ML-DSA in the browser

- Pros: One switch at the provider, nothing weakened.
- Cons: Needs our own patch of the library and an ML-DSA implementation in the browser, or waiting for upstream.

## Decision

Proposed: **Option 1A and Option 2A.**

### Local mode

1. New access token signing keys are random 256-bit HMAC keys, stored encrypted like today, with an empty public key.
2. The algorithm is taken from the stored key that `kid` names, never from the token header. The header must match it.
3. **Command level 18.** The state machine accepts `HS256` keys from this level on. Below it, voters keep issuing
   EdDSA. Once the level is active, the leader rotates to an HMAC key at once.
4. EdDSA stays verifiable only for keys that already exist, until their overlap ends. Nobody has to sign in again,
   because refresh tokens are unaffected.
5. `admin` key rotation and re-encryption handle both key types.

### OIDC mode

1. `OIDC_ALGORITHMS` additionally accepts `ML-DSA-65` and `ML-DSA-87`. The default stays `RS256`.
2. An `AKP` key is used only if its `alg` matches its parameter set and is on the allow list.
3. `OIDC_RESOURCE` (optional) is validated as an absolute URI without fragment, delivered to the SPA with the other
   sign-in settings and sent as `resource`. `OIDC_AUDIENCE` is then that URI.
4. `ML-DSA-44` is not offered: the BSI recommends only -65 and -87.

## Consequences

- Positive: No access token of the cluster depends on a signature that a quantum computer could forge, in local mode
  always and with OIDC if the provider is configured for it. Local tokens get smaller.
- Negative / risks: In local mode verification and issuance are no longer separated. With OIDC the security of the
  token still depends on the provider, and ML-DSA there is pure, not hybrid. Large tokens can hit header limits of
  reverse proxies. Option 2A has not been tried against a running Pocket ID.
- Follow-up work:
  - Main agent (security code): token signing and verification, FSM check and level 18, key set of the OIDC verifier,
    configuration validation.
  - Haiku agents: SPA `resource` parameter, tests, documentation.
  - Update FA-AUTH-02, FA-AUTH-05 and the roadmap; note in ADR 0008 that this ADR replaces its signing algorithm.
  - **Tutorial for the project owner** (`docs/operations/oidc-pocketid-mldsa.md`): enable ML-DSA in Pocket ID for this
    application only, step by step, including how to check the `alg` of the token and how to roll back. Written after
    the implementation and checked against a running Pocket ID.

### Open Questions for the Project Owner

- **F1:** `HS256` for local mode (proposal), ML-DSA-65 or opaque tokens?
- **F2:** Option 2A (proposal: nothing weakened, more setup) or 2B (one switch, we take over the ID token checks)?

## Approval

| Date       | Status   | By     | Note |
|------------|----------|--------|------|
| 2026-12-31 | Proposed | Claude |      |
