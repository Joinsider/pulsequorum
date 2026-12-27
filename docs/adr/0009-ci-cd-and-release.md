# ADR 0009: CI/CD, quality gates and release

|                 |                                                                                                       |
|-----------------|-------------------------------------------------------------------------------------------------------|
| **Status**      | Accepted                                                                                              |
| **Date**        | 2026-10-19                                                                                            |
| **Decider**     | Project owner                                                                                              |
| **References**  | NFA-MNT-01/02, NFA-SEC-06, NFA-PORT-01, RB-LIC-03/05, Concept 18.1 (GitHub Actions, GHCR, distroless) |

> Partially replaced by [ADR 0040](0040-ci-cd-hardening-and-manual-releases.md) (triggers, release process, image tag `latest`, cosign).

## Context

The concept foresees GitHub Actions, multi-arch images (amd64/arm64) in GHCR and `distroless/static`. In addition come
quality gates (lint, tests, vulnerabilities, licenses) and a reproducible release process. The binary is
CGO-free and can be cross-compiled for both architectures without QEMU.

## Options (release tool)

- **R1: GoReleaser (OSS, MIT)** – builds binaries, multi-arch images, checksums, SBOM, changelog from a tag.
- **R2: Own workflows with `docker buildx`** – full control, more YAML; multi-arch build of the frontend unnecessarily
  duplicated.
- **R3: `ko`** – very lean Go images, but the frontend build and additional files are cumbersome.

## Decision

**Pipeline (GitHub Actions)**

- Triggers: push to `main`, pull requests, tags `v*`.
- Job `go`: `gofmt` check, `go vet`, `go test -race -cover`, `govulncheck`, `golangci-lint` v2 (via
  `golangci/golangci-lint-action@v9`, version pinned; golangci-lint is GPL-3.0, but only a tool, not part of the
  product).
- Job `web`: `npm ci`, lint, Vitest, production build, `npm audit --audit-level=high`.
- Job `licenses`: `github.com/google/go-licenses/v2 check` against the allow list from ADR 0010; for npm a license checker
  with the same allow list.
- Job `generate`: generated code (sqlc, oapi-codegen, orval, protobuf) is up to date (`git diff --exit-code`).
- Job `build`: `make build`; the image is built on every PR (not pushed).
- Actions are pinned by commit SHA; Dependabot for Actions, Go modules and npm.

**Release: R1 GoReleaser**

- Tag `vX.Y.Z` → frontend build, cross-compile `linux/amd64`, `linux/arm64` (additionally `darwin/arm64` as a binary),
  images `ghcr.io/<org>/pulsequorum:{X.Y.Z, X.Y, latest}` based on `gcr.io/distroless/static-debian12:nonroot`, SBOM
  (Syft), checksums, changelog from Conventional Commits.
- Image signing with cosign (keyless) – optional, P5.

**Local**

- `Makefile` is the interface (`build`, `test`, `lint`, `generate`, `run`, `docker`); CI calls the same targets.
- Versioning: SemVer; version, commit and build date via `-ldflags`.

## Consequences

- Positive: Uniform gates locally and in CI, reproducible releases, multi-arch without QEMU.
- Negative: GoReleaser configuration as an additional tool.
- Follow-up work: AP-0.9 (basic pipeline, without release) now; AP-0.10 (extended linting, licenses, release) after acceptance.

## Approval

| Date       | Status   | By       | Note                                      |
|------------|----------|----------|-------------------------------------------|
| 2026-10-19 | Proposed | Claude   |                                           |
| 2026-10-19 | Accepted | Project owner | confirmed in chat for all ADRs 0001–0011 |
