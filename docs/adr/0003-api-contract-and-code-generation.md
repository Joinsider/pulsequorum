# ADR 0003: API contract (OpenAPI) and code generation

|                 |                                                   |
|-----------------|---------------------------------------------------|
| **Status**      | Accepted                                          |
| **Date**        | 2026-10-19                                        |
| **Decider**     | Project owner                                          |
| **References**  | FA-API-01..06, NFA-MNT-03, O-03, Concept 14, 18.1 |

## Context

According to the concept, `api/openapi.yaml` is the contract between backend and frontend and the basis for automation
by customers. Hand-written types on both sides drift apart. The generator must fit the HTTP stack (ADR 0002:
`net/http.ServeMux`).

As of Oct. 2026: `oapi-codegen` v2.8.0 (Apache-2.0) only partially supports OpenAPI 3.1 (multiple types become
`any`); it has a `std-http-server` generator and `strict-server`. `ogen` (Apache-2.0) brings its own router.
Frontend generators: `orval` 8.x (MIT, Angular `HttpClient`/`httpResource`), `ng-openapi-gen` 1.x (MIT, Angular ≥ 16),
`@hey-api/openapi-ts` (MIT, Angular plugin unclear).

## Options

### Server

- **S1: `oapi-codegen` (`std-http-server` + `strict-server`)** – fits `net/http`, typed
  request/response objects, large user base.
- **S2: `ogen`** – very fast generated code including validation, but its own router and its own conventions.
- **S3: Hand-written + manually maintained specification** – risk of drift.

### Client

- **C1: `orval`** – actively developed, supports `httpResource` (signals), mock generation (MSW) for tests.
- **C2: `ng-openapi-gen`** – lean, closer to Angular, fewer features.
- **C3: Hand-written services** – risk of drift.

## Decision

- **Specification:** OpenAPI **3.0.3** (instead of 3.1), to avoid the known 3.1 gaps of the generators.
  Spec-first: changes start in `api/openapi.yaml`.
- **Server: S1** `oapi-codegen` v2 (version pinned in the `tools` dependency) with `std-http-server` and `strict-server`;
  generated code under `internal/api/gen`, checked in.
- **Client: C1** `orval` with `HttpClient` services; generated code under `web/src/app/api/gen`, checked in. The base URL
  comes from the `ConfigService` (runtime `config.json`), not from the specification.
- **JSON schemas of the monitor types** (checker plugins) are **not** part of the OpenAPI specification; they are
  delivered at runtime via `GET /api/v1/monitor-types` (`config` is a free-form object in the contract).
- **CI:** `make generate` followed by `git diff --exit-code` ensures that generated code is up to date;
  the specification is checked with a linter (e.g. Redocly CLI or Spectral).
- **Errors:** RFC 9457 Problem Details as a shared schema.

## Consequences

- Positive: One contract, type-safe server and client sides, customers receive reliable API documentation.
- Negative: Two code generators in the toolchain; 3.0.3 instead of 3.1 (no `type: [x, "null"]`, use `nullable` instead).
- Follow-up work: OpenAPI draft for all P1 endpoints (AP-0.12); contract tests.

## Approval

| Date       | Status   | By       | Note                                      |
|------------|----------|----------|-------------------------------------------|
| 2026-10-19 | Proposed | Claude   |                                           |
| 2026-10-19 | Accepted | Project owner | confirmed in chat for all ADRs 0001–0011 |
