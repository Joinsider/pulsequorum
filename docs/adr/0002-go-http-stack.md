# ADR 0002: Go HTTP stack, configuration and logging

|                 |                                                                                              |
|-----------------|----------------------------------------------------------------------------------------------|
| **Status**      | Accepted                                                                                     |
| **Date**        | 2026-10-19                                                                                   |
| **Decider**     | Project owner                                                                                     |
| **References**  | FA-NODE-02, FA-NODE-05, FA-NODE-07, FA-API-01..05, Concept 18.1 (chi, coder/websocket, slog) |

## Context

The concept foresees `net/http` + `chi` as the router. Since Go 1.22, `http.ServeMux` supports methods and path
parameters (`GET /api/v1/monitors/{id}`). Every additional dependency must be maintained with regard to licensing (dual
licensing) and security. The REST layer is generated from the OpenAPI specification (ADR 0003); the generator must
support the router.

## Options

### Option A: Standard library `net/http.ServeMux` + own middleware

- Pros: No dependency; path parameters and method routing are native; supported by `oapi-codegen` as `std-http-server`.
- Cons: Middleware groups/sub-routers have to be assembled manually (a few lines).

### Option B: `go-chi/chi/v5` (as in the concept)

- Pros: Proven, convenient middleware groups, many examples.
- Cons: Additional dependency without functional benefit over Go ≥ 1.22.

### Option C: Framework (Echo, Gin, Fiber)

- Cons: Own handler signatures, poorer compatibility with the `net/http` ecosystem; Fiber is not `net/http`-compatible.

## Decision

**Option A (deviation from the concept: no chi).** A switch to chi remains possible at any time with little effort, since
both use `http.Handler`.

Further decisions:

- **Configuration:** environment variables, read into a typed `config.Config` with its own small parser function
  (standard library), validated at startup, documented defaults. No configuration library.
- **Logging:** `log/slog`, format `json` (default) or `text`, level via `LOG_LEVEL`. Secrets are masked via a
  `slog.LogValuer` type.
- **WebSocket:** `github.com/coder/websocket` (ISC), as in the concept.
- **Error format:** RFC 9457 Problem Details (`application/problem+json`).
- **Server:** separate timeouts (`ReadHeaderTimeout`, `ReadTimeout`, `WriteTimeout` – except for streams,
  `IdleTimeout`), graceful shutdown via `signal.NotifyContext` with a 10 s deadline.
- **Endpoints without auth:** `/healthz` (liveness), `/readyz` (readiness), `/api/v1/health` (public short info),
  `/config.json`.

## Consequences

- Positive: Minimal dependencies, idiomatic Go, easy to learn (Concept 18.3).
- Negative: Some custom code for middleware chains.
- Follow-up work: Middleware for request ID, recovery, logging, CORS, security headers, rate limiting (P1).

## Approval

| Date       | Status   | By       | Note                                      |
|------------|----------|----------|-------------------------------------------|
| 2026-10-19 | Proposed | Claude   |                                           |
| 2026-10-19 | Accepted | Project owner | confirmed in chat for all ADRs 0001–0011 |
