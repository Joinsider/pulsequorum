# ADR 0041: Project Name Pulsequorum and Publication as a Public Repository

|                 |                                                                       |
|-----------------|-----------------------------------------------------------------------|
| **Status**      | Accepted                                                              |
| **Date**        | 2026-11-20                                                            |
| **Decider**     | Project owner                                                         |
| **References**  | O-08 (final project name), RB-LIC-01..05, ADR 0009, ADR 0010, ADR 0040 |

## Context

- The requirements specification requires the final name before the first public release (O-08). The working name
  "UptimeCluster" collides with the existing self-hosted open-source monitor "ClusterUptime" (its own
  Docker image, same category).
- The module path (`github.com/joinsider/uptimecluster`) and the repository (`Joinsider/uptime-cluster`) do not fit together;
  the first release would fail because of this (ADR 0040, F5).
- The repository is to become public (AGPL §13, free security features for public repos, ADR 0040).
- A scan of all 309 commits on all refs (gitleaks and a search for personal strings) found no real
  secrets (two false positives: an embedded OpenAPI specification, a test password). Personal data was found:
  a private email address as author in 224 commits, the project owner's first name in docs and commit texts,
  two spellings of the author name.
- GitHub keeps commits reachable permanently via `refs/pull/*` of every PR. A force push of a cleaned
  history into the existing repository therefore does not remove the old commits; only GitHub Support can do that.

## Options

### Question 1: Name

Checked via web search (without domains and trademark registers): Pulsequorum, Assentry, Wardenly, and Heartwire had no
visible collisions; Vigil, Vigilo, Tribune, Quorra, and Kvorum are taken.

- **1A Pulsequorum** – describes the core (heartbeats and quorum evaluation).
- **1B Keep UptimeCluster** – no rework, but name proximity to ClusterUptime.

### Question 2: Publication

- **2A New repository from a cleaned history** – the old repository remains private as an archive with all PRs.
  - Pros: No old commits reachable via PR refs; history is preserved.
  - Cons: PR discussions and issues remain in the archive; repository settings must be set up anew.
- **2B New repository with a single initial commit** – cleanest, but without history.
- **2C Clean up the existing repository and make it public** – old commits remain visible via PR refs.

## Decision

**1A + 2A** (name and publication path chosen by the project owner in chat on 2026-11-20).

**Name and identifiers**

| What | New |
|-----|-----|
| Display name | Pulsequorum |
| Repository | `github.com/Joinsider/pulsequorum` |
| Go module | `github.com/joinsider/pulsequorum` |
| Binary, `cmd/` | `pulsequorum`, `cmd/pulsequorum` |
| Protobuf package | `pulsequorum.v1` (`proto/pulsequorum/v1`) |
| Prometheus prefix | `pulsequorum_` |
| Images | `ghcr.io/joinsider/pulsequorum`, `ghcr.io/joinsider/pulsequorum-web` (ADR 0036, 6B) |
| Angular project, OIDC client IDs of the dev environment | `pulsequorum-web`, `pulsequorum-spa`, `pulsequorum-cli`, `pulsequorum-api` |

- The rename is deliberately **not backward-compatible** (gRPC service names, metric names, paths). There is no
  release yet and no installation outside development; local dev data directories are recreated.
- Environment variables have no project prefix and remain unchanged.
- Old commits keep the working name; only the current state is renamed.

**Cleanup and publication (one-time)**

1. Fresh clone of `master` into its own directory. Only `master` is taken over; no other branches, no
   PR refs.
2. `git filter-repo` (MIT) with
   - `.mailmap`: private email and the spelling "Joinside" → `Joinsider <…@users.noreply.github.com>`,
   - `--replace-text` and `--replace-message`: first name of the project owner → "Project owner".
3. Renewed scan of the result (gitleaks over all commits, search for the email and first name) must come back empty.
4. All commits are re-signed locally with the project owner's existing SSH signature (script with
   `git commit-tree -S` in topological order; author, committer, and timestamps are preserved). Afterward
   `git verify-commit` for every commit.
5. Create the new repository **private** first, push the cleaned `master`, set the settings per ADR 0040
   (rulesets, immutable releases, environment, Actions policy). The P5 work stack is rebased onto this `master`.
6. The project owner reviews the repository and makes it public themselves. Afterward CodeQL, secret scanning with
   push protection, dependency review, Scorecard, and build attestations are enabled (ADR 0040).
7. The old repository `Joinsider/uptime-cluster` remains private and is archived.

## Consequences

- Positive: Name without known collision; module path, repository, and image names fit together; no
  personal data in the public history.
- Negative / risks:
  - The rename touches roughly 870 files (mostly generated code and import paths); mechanical, but large.
  - Commit hashes change; local branches must be rebased onto the new `master`.
  - Domains and trademark registers (EUIPO/USPTO) have not yet been checked.
- Follow-up work:
  - AP-5.0a: Rename (own branch in the stack, delegable to Haiku, acceptance `make build test lint generate-check`).
  - AP-5.0b: Cleanup and new repository (main agent; push only after approval by the project owner).
  - Close requirements specification O-08; switch CLAUDE.md and README to the new name.

## Approval

| Date       | Status   | By     | Note |
|------------|----------|--------|-----------|
| 2026-11-20 | Proposed | Claude |           |
| 2026-11-20 | Accepted | Project owner | in chat |
