# CLAUDE.md – Pulsequorum

Highly available, multi-tenant, self-hostable uptime monitor (Go backend, Angular SPA, Raft cluster).
One binary/image for all roles (`NODE_ROLE=voter|probe`).

## Authoritative documents

| Document | Purpose |
|----------|---------|
| [pulsequorum-concept.md](pulsequorum-concept.md) | Original concept (v0.3) incl. decision log E1–E21 |
| [docs/requirements.md](docs/requirements.md) | Binding requirements (FA-/NFA- IDs). In case of conflict with the concept, the requirements specification applies. |
| [docs/roadmap.md](docs/roadmap.md) | Phases, work packages, status. **Read before every piece of work, update after every piece of work.** |
| [docs/adr/](docs/adr/) | Architecture Decision Records. Accepted ADRs are binding. |

## Rule 1: Delegation to Haiku agents

**All development work** is delegated to subagents with **Haiku 5.5** (`claude-haiku-5-5`, in the Agent tool `model: "haiku"`) – **with the exception of security-relevant code**. The main agent plans, writes the specifications, checks the results and bears the responsibility.

**Delegate to Haiku:**
- Implementation of all packages: handlers, store, schema and migrations, FSM commands, jobs, scheduler, checkers, Angular components, configuration, wiring in `main`
- Tests of all kinds (unit, integration, table tests), troubleshooting, lint and formatting fixes, renamings
- Research: web research, docs/changelogs/versions, GitHub issues, licenses; codebase search and summaries
- Documentation upkeep as specified (README sections, comments, changelog)

**Do not delegate to Haiku (stays with the main agent):**
- Security-relevant code: authentication/authorization, mTLS/PKI, tenant separation (enforcement of the tenant boundary), SSRF protection, encryption and handling of plaintext secrets, masking/redaction of secrets
- Planning and design: architecture decisions, ADRs, requirements specification, roadmap, breakdown into tasks
- Review: read the diffs of the Haiku agents, run the tests, commit

**Procedure:**
- Prompts for Haiku agents are self-explanatory: context, affected files, expected result, acceptance criterion (e.g. "`go test ./internal/checker/...` green").
- Start independent tasks in parallel (several agent calls in one message).
- Results from Haiku agents are reviewed by the main agent before the commit (read the diff, run the tests).
- If a task touches security code, the main agent writes that part first (e.g. as a helper function); the Haiku agent only uses it.
- Parallel agents work on separate files and packages; if packages depend on each other, the tasks run one after the other.

## Rule 2: ADR before every major change

Before every **major change**, an ADR is created. Implementation begins only once the status is **Accepted**. **Only the project owner sets an ADR to `Accepted`** – Claude never sets Accepted itself.

**A major change** includes in particular:
- a new or replaced dependency with architectural impact (framework, DB, Raft library, auth library, codegen tool)
- changes to the data model/schema, Raft FSM commands, Protobuf or OpenAPI contracts (not backward compatible)
- a new component/package with its own responsibility, a new monitor type category, a new storage backend
- security or tenant model, license, deployment/release model
- deviation from the requirements specification or from an accepted ADR

No ADR needed: bug fixes, refactorings without behavior change, tests, documentation, implementation within an accepted ADR.

**Procedure:**
1. Create an ADR from [docs/adr/0000-template.md](docs/adr/0000-template.md) as `docs/adr/NNNN-short-title.md` (sequential number), status `Proposed`, and add it to [docs/adr/README.md](docs/adr/README.md).
2. Commit (`docs(adr): propose NNNN …`) and ask the user for a review.
3. Wait. Work packages that depend on the ADR remain in the roadmap as `blocked (ADR NNNN)`. Independent work may continue.
4. After approval by the user: status `Accepted` with a date (set by the user, or by Claude on their explicit instruction in the chat), then implement.
5. Rejected → `Rejected` with a justification. Replaced → old ADR `Superseded by NNNN`; new ADR refers back to it.

**Status:** `Proposed` → `Accepted` | `Rejected`; later `Deprecated` or `Superseded by NNNN`.

Throwaway prototypes (spikes) live under `spikes/`, may be created without approval, and are never adopted directly into product code.

## Rule 3: Git

- Commit after every completed, logically coherent change – not only at the end. One commit = one traceable step (e.g. "Backend skeleton", "Frontend skeleton", "ADR 0003 proposed"). No bundled commits across unrelated topics.
- [Conventional Commits](https://www.conventionalcommits.org/) in English: `feat(checker): add TCP checker`, `docs(adr): propose 0004 storage layer`, `chore(build): …`. The body explains the *why*.
- Before the commit: build and tests of the affected parts are green.
- No push, no force push, no rewriting of published history without explicit instruction.
- Main branch: `main` (currently `master` locally).

## Language

Everything in the repository is written in **English**, so that contributors who do not speak German can work with it:

- Documentation (requirements specification, roadmap, ADRs, operations docs, README).
- Code, identifiers, code comments, commit messages, pull requests, API fields, log messages.
- Exception: translations of the user interface and the status page (`de.json`, `internal/statuspage/texts.go`).

## Project structure

```
cmd/pulsequorum/   main – starts a voter or a probe
internal/            Go packages (api, auth, checker, scheduler, aggregator, alert, cluster, store, tenant, config, …)
proto/               Protobuf definitions (inter-node, probe service)
api/openapi.yaml     REST contract between backend and frontend
web/                 Angular SPA (build is embedded via go:embed)
deploy/              Compose examples
docs/                Requirements specification, roadmap, ADRs
spikes/              Throwaway prototypes
```

## Commands

```bash
make help            # overview
make build           # build frontend + Go binary with embedded SPA
make test            # Go and frontend tests
make lint            # go vet, gofmt, golangci-lint, Prettier, OpenAPI and Proto lint
make generate        # regenerate code from api/openapi.yaml and proto/ (never edit by hand)
make generate-check  # fails if generated code is outdated
make licenses        # license check Go + npm against the allow list (ADR 0010)
make run             # start a single voter locally (port 8080)
make web-dev         # Angular dev server with proxy to :8080
```

Generated code: `internal/api/gen`, `internal/api/unimplemented.go`, `internal/pb`, `web/src/app/api/gen`. New REST operations first in `api/openapi.yaml`, then `make generate`; the operation responds with 501 until `api.Handlers` implements the method. Generator tools are located in `tools/go.mod` (`go tool -modfile=tools/go.mod …`).

## Conventions

**Go**
- Standard library first; new dependencies only with a justification (ADR if necessary) and a compatible license (MIT, BSD, Apache-2.0, MPL-2.0, ISC).
- Explicit dependencies via constructors; no global state except the checker registry.
- `context.Context` as the first parameter for I/O; wrap errors with `fmt.Errorf("…: %w", err)`.
- Logging only via `log/slog`, structured.
- Every tenant-related repository method receives the tenant ID explicitly; tests verify the separation.
- Raft FSM `Apply` is deterministic: no clock, no randomness, no I/O except the local store.
- Tests next to the code (`_test.go`), table tests preferred.

**Angular**
- Standalone components, signals, new control-flow syntax, lazy loading per feature.
- API access only via services; the backend base URL comes from the runtime `config.json`, never hard-coded.

## Working method

- Before starting a task: read [docs/roadmap.md](docs/roadmap.md) and the relevant ADRs.
- After completing a work package: update the status in the roadmap and include it in the same commit.
- Reference requirement IDs from the requirements specification (e.g. `FA-CHK-03`) in commit bodies and tests where sensible.
