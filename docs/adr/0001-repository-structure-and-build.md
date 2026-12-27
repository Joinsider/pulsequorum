# ADR 0001: Repository structure, build and embedding of the SPA

|                 |                                                             |
|-----------------|-------------------------------------------------------------|
| **Status**      | Accepted                                                    |
| **Date**        | 2026-10-19                                                  |
| **Decider**     | Project owner                                                    |
| **References**  | FA-UI-01, FA-UI-02, NFA-PERF-07, PF-38, PF-39, Concept 18.2 |

## Context

The backend (Go) and frontend (Angular) are versioned together and shipped as one binary. The SPA is embedded via
`go:embed` and should additionally be hostable externally. Known pitfalls: `go:embed` fails on an empty directory, the
build order frontend → backend must be enforced, and incorrect cache headers lead to outdated bundles after updates.
In addition, `go build ./...` must not stumble over `web/node_modules` (npm packages can contain `.go` files).

## Options

### Option A: Monorepo, one Go module in the root, Angular workspace under `web/`, embedding from `internal/webui/dist`

- Pros: One commit changes contract, backend and frontend together; simple CI; concept structure is preserved.
- Cons: The build artifact must be copied from the Angular output into the embed directory.

### Option B: Separate repositories for backend and frontend

- Pros: Independent release cycles.
- Cons: Contract changes across two repos, more complex embedding, more overhead for a one-person project.

### Option C: Build Angular directly into a Go package (`outputPath` points into `internal/…`)

- Pros: No copy step.
- Cons: Angular deletes the output directory including placeholders; generated files mix with Go code.

## Decision

**Option A.**

- Structure according to Concept 18.2 (`cmd/`, `internal/`, `proto/`, `api/`, `web/`, `deploy/`, `docs/`, additionally `spikes/`).
- Go module path provisionally `github.com/joinsider/pulsequorum` (change with the final name, O-08).
- `internal/webui` embeds `all:dist`. `dist/.gitkeep` is checked in so that the Go build works without a frontend build;
  if `index.html` is missing, the server delivers a notice page "UI not built".
- `make build` first builds the SPA (`web/dist/…/browser`), syncs it to `internal/webui/dist`, and then builds the
  binary. CI uses the same make targets.
- Delivery: files that exist are delivered; all other paths except `/api/*`, `/healthz`, `/readyz`, `/metrics` fall back
  to `index.html` (SPA routing). Under `/api/*` there are real 404s.
- Cache headers: hashed assets `public, max-age=31536000, immutable`; `index.html` and `config.json` `no-cache`.
- `config.json` is generated dynamically by the server from the node configuration (FA-UI-02); for the dev server and
  external hosting there is a static variant in `web/public/`.
- Go commands in the Makefile use `./cmd/... ./internal/...` instead of `./...`.

## Consequences

- Positive: One artifact, one version, reproducible build; Go development possible without a Node toolchain.
- Negative: Copy step in the build; developers must use `make build` instead of `go build` to see the UI.
- Follow-up work: Pre-compression (gzip/brotli) of the assets during the build (P1, optional).

## Approval

| Date       | Status   | By       | Note                                      |
|------------|----------|----------|-------------------------------------------|
| 2026-10-19 | Proposed | Claude   |                                           |
| 2026-10-19 | Accepted | Project owner | confirmed in chat for all ADRs 0001–0011 |
