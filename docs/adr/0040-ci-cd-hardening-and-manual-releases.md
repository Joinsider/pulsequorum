# ADR 0040: CI/CD Hardening and Manually Triggered, Signed Releases

|                 |                                                                                                                                                                                                             |
|-----------------|-------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| **Status** | Accepted |
| **Date**       | 2026-11-19                                                                                                                                                                                                  |
| **Decider**    | Project owner                                                                                                                                                                                                    |
| **References** | NFA-SEC-06, NFA-PORT-01, NFA-MNT-02/03, RB-LIC-03/05, AP-0.9, AP-0.10, AP-5.6; partly supplements and replaces ADR 0009 (trigger, release triggering, image tags, signature); ADR 0010 (licenses of the tools) |

## Context

ADR 0009 defines GitHub Actions, GoReleaser, GHCR, and multi-arch images. The pipeline lives in the repository, but a release
has never run and there is no tag. The repository `Joinsider/pulsequorum` is **private** and belongs to a
**personal account**, not an organization. The default branch is named `master`.

The project owner wants:

1. a complete CI/CD pipeline with GitHub Actions that follows current security best practices,
2. the image on GHCR for now,
3. `v0.0.1` as the first version and SemVer `0.x` until release maturity,
4. releases that are triggered manually via `workflow_dispatch` (explicit version or bump `patch`/`minor`/`major`).
   The workflow creates a **signed tag** and a **signed release**; the changelog covers everything since the
   last release,
5. a changelog that can be overwritten afterward.

### Current State (Findings of 2026-11-19)

| #   | Finding                                                                                                                                                                                                                 | Effect                                                                                                                 |
|-----|------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|-------------------------------------------------------------------------------------------------------------------------|
| B1  | `ci.yml` triggers on `push: branches: [main]`, but the branch is named `master`.                                                                                                                                        | CI runs only for pull requests, never after a merge to `master`. A release commit would have no green run of its own. |
| B2  | `govulncheck` runs with `@latest`.                                                                                                                                                                                     | Not reproducible; unpinned execution of third-party code in CI.                                                        |
| B3  | `release.yml` grants `contents: write` and `packages: write` at workflow level.                                                                                                                                      | Every future job inherits write permissions (violates least privilege).                                                       |
| B4  | `.goreleaser.yaml` has `release.github: joinsider/pulsequorum`, and the label `org.opencontainers.image.source` points to `https://github.com/Joinsider/pulsequorum`. The repository is named `Joinsider/pulsequorum`. | The release upload would fail with 404. The GHCR package would not be linked to the repository.                    |
| B5  | `actions/checkout` without `persist-credentials: false`.                                                                                                                                                                  | The token remains in `.git/config` and is readable by every later step.                                            |
| B6  | Repository setting `sha_pinning_required: false`, `allowed_actions: all`.                                                                                                                                                | Unpinned or arbitrary actions would be allowed. Today the pins exist only by convention.                          |
| B7  | Ruleset "Protect main" (target `~DEFAULT_BRANCH`) has the bypass actors `DeployKey: always` and `RepositoryRole 5 (Admin): always`.                                                                                     | A future deploy key with write access could push directly to `master` and bypass the PR, the checks, and the signature requirement. |
| B8  | No tag ruleset, no environments, no secrets, immutable releases disabled (`GET /immutable-releases` → `enabled: false`), code scanning and secret scanning disabled.                                     | –                                                                                                                       |
| B9  | Base images (`node:24-alpine`, `golang:1.27-alpine`, `distroless/static-debian12:nonroot`) are not pinned by digest. Dependabot does not maintain a `docker` ecosystem and has no cooldown.                          | Unnoticed changes to the base images. Brand-new (possibly compromised) versions are proposed immediately.      |
| B10 | The Go module path `github.com/joinsider/pulsequorum` does not match the repository name.                                                                                                                                | `go install …@vX` does not work. Irrelevant for images and binaries; see open questions.                                |

### Restrictions Due to a Private Repository on a Personal Account (State at End of 2026)

| Feature                                                                                  | Available?                                                                                                                                                                 | Source/Note                                     |
|-------------------------------------------------------------------------------------------|----------------------------------------------------------------------------------------------------------------------------------------------------------------------------|------------------------------------------------------|
| GitHub Artifact Attestations (`actions/attest-build-provenance`, `gh attestation verify`) | **No.** For private repos only with GitHub Enterprise Cloud.                                                                                                              | GitHub Docs "Artifact attestations"                  |
| Immutable releases including release attestation (`gh release verify`)                        | **Yes.** The API endpoint responds, and the setting can be toggled per repository. Whether the release attestation is created for private personal repositories is checked by the first run. | GitHub Docs "Immutable releases", GA since 2025-10-28 |
| Environments                                                                              | For private repos only with **GitHub Pro** (personal account).                                                                                                             | GitHub Docs "Managing environments"                  |
| Environment protection rules "Required reviewers" and "Wait timer"                            | **No.** With Free/Pro/Team only for public repos. Deployment branch/tag policies are available with Pro.                                                                      | ditto                                                 |
| CodeQL, Dependency Review, Secret Scanning with Push Protection                            | Only with GitHub Code Security or Secret Protection (GHAS). Not available for personal accounts.                                                                          | GitHub Docs                                          |
| OpenSSF Scorecard (action)                                                                | Without GHAS no SARIF upload, no publish. Possible locally as a CLI.                                                                                                          | scorecard-action README                              |
| StepSecurity Harden-Runner                                                                | Community tier **not** for private repos (enterprise tier is paid).                                                                                              | docs.stepsecurity.io                                 |
| Sigstore (cosign, gitsign) keyless                                                        | Works. However, signatures are written to the **public** Rekor log, and the Fulcio certificate contains the repository name, workflow path, ref, and commit SHA.                      | Sigstore docs                                        |
| Rulesets for branches and tags                                                            | Yes (also for private personal accounts).                                                                                                                                  | existing ruleset proves it                        |

Already in use and continued: SonarCloud (SAST/quality), Socket Security (supply-chain check of PR dependencies, as a required check), `golangci-lint` with `gosec`, `npm audit` with an exception list, `go-licenses`.

## Options

### Question 1: Signature of the Tag

#### Option T1: gitsign (Sigstore keyless) in the workflow

- Pros: No long-lived secret. The identity is the workflow itself (`…/release.yml@refs/heads/master`).
  Apache-2.0.
- Cons: GitHub does **not** show gitsign signatures as "Verified" (the Sigstore root is not in GitHub's trust store,
  according to the gitsign README, still the case). Verification works only with `gitsign verify-tag` and an expected
  identity. For a private repo, repository metadata permanently lands in the public Rekor log. Pushing the tag still
  requires a ruleset exception.

#### Option T2: SSH signing key of a dedicated bot account, push via deploy key

- Flow: A machine account (e.g., `pulsequorum-release`) stores an Ed25519 **signing key**. The private key is kept as an
  environment secret. The workflow runs `git tag -s` with `gpg.format=ssh`, and the tagger is the noreply address of the bot.
  Pushing happens via a dedicated **deploy key with write access**, which is the only bypass actor in the tag ruleset.
- Pros: "Verified" badge in GitHub and offline verifiable with `git verify-tag` (allowed signers). No
  public log. The bot has no repository rights, so a compromised signing key can neither push nor sign as the project owner.
  The deploy key applies only to this repository.
- Cons: Two long-lived secrets (signing and deploy key) that need rotation. An additional account (GitHub's ToS
  allows one free machine account per person). Without required reviewers, the secret is protected only by the
  deployment branch policy of the environment.

#### Option T3: SSH/GPG key on the project owner's own account as a secret

- Pros: "Verified" as `Joinsider`, no additional account.
- Cons: A leaked key can **sign commits as the project owner** and thereby satisfy the signature requirement on `master`. The blast radius is too large.

#### Option T4: Tag object via the REST/GraphQL API (GITHUB_TOKEN or GitHub App token)

- Pros: No own keys; creating the tag is trivial.
- Cons: According to research, GitHub does **not sign tag objects created via the API**. Only commits made via web/API are signed with the `web-flow` key. The API also does not accept a signature. The tag would remain "unsigned" and would not meet the requirement. A spike checks this in the first trial run (`verification.reason`).

#### Option T5: Project owner signs the tag locally, the workflow reacts to the tag

- Pros: Strongest binding to a person; hardware key possible.
- Cons: Contradicts the wish for a fully automatic process triggered by `workflow_dispatch`.

### Question 2: Signature and Provenance of the Release and Image

#### Option S1: GitHub Artifact Attestations (`actions/attest-build-provenance`, SLSA build L2/L3)

- Pros: Native verification with `gh attestation verify`. SLSA build L3 with a reusable workflow.
- Cons: For a private repo only with Enterprise Cloud, so **not available**.

#### Option S2: Immutable releases + cosign keyless (checksum bundle, image signature) + BuildKit SBOM/provenance in the image index

- Pros: Only built-in means. GitHub's release attestation binds tag, commit, and all assets, and for private
  repos runs through GitHub's own Sigstore instance. Tag and assets are immutable after publication;
  release notes remain editable. cosign keyless provides a signature that is verified via the workflow identity
  (`--certificate-identity …release.yml@refs/heads/master`). GoReleaser itself uses this path. GoReleaser
  `dockers_v2` attaches SBOMs by default (`sbom: true`).
- Cons: cosign keyless writes to the public Rekor log (metadata of the private repo, see open question F1).
  This is not a formal SLSA provenance level.

#### Option S3: cosign with a key pair (secret), without transparency log

- Pros: Nothing public; independent of Sigstore infrastructure.
- Cons: Long-lived key, rotation, distribution of the public key. Without a transparency log, misuse cannot be detected.

#### Option S4: `slsa-framework/slsa-github-generator` (SLSA build L3)

- Pros: Real L3 provenance even without Enterprise.
- Cons: For private repos `private-repository: true` is explicitly required (public Rekor). Latest release
  v2.1.0 from February 2025; maintenance uncertain. Integration with GoReleaser is cumbersome.

### Question 3: Changelog Mechanism

#### Option C1: GoReleaser `changelog.use: git` with Conventional Commit groups, release as
**draft**, optional override file

- Pros: Deterministic, offline, works for the first release without a predecessor tag. The groups follow the
  Conventional Commits the project already uses (243 of 263 commits compliant). The project owner reviews and edits the draft and publishes it with one click. Notes remain editable even after publication. A file
  `.github/release-notes/vX.Y.Z.md` overrides the generated text (`--release-notes`).
- Cons: No author login in the text (irrelevant with a single author).

#### Option C2: `changelog.use: github-native` (GitHub generator, categories via `.github/release.yml` and PR labels)

- Pros: Standard look, PR links.
- Cons: GoReleaser's groups and filters are lost. Works only with clean PR labeling. The commits
  on `master` follow no label scheme.

#### Option C3: `changelog.use: github` (compare API)

- Pros: Author logins.
- Cons: According to GoReleaser docs, only works if both tags exist on GitHub. There is no predecessor for `v0.0.1`.

#### Option C4: release-please or git-cliff with `CHANGELOG.md` in the repository

- Pros: Changelog versioned in the repository.
- Cons: A bot would have to commit to `master` (signature and PR requirements). release-please replaces the manual
  triggering with release PRs. One more tool.

### Question 4: Versioning Scheme and Triggering

#### Option V1: SemVer 0.x, start `v0.0.1`, manual `workflow_dispatch` with `bump` or explicit `version`

- Pros: Matches the wish. The version is set deliberately, and the bump logic is verifiable. For `0.x` the SemVer rule "anything may break" applies, so a breaking change before 1.0 bumps `minor`.
- Cons: The bump choice is manual. The suggestion from the commits is only a display.

#### Option V2: Automatic version from commits (semantic-release, svu, release-please)

- Pros: No thought about the number.
- Cons: Contradicts manual triggering. For breaking changes in 0.x, the tool may jump to 1.0.

#### Option V3: CalVer (`2026.11.0`)

- Pros: Simple.
- Cons: Contradicts ADR 0009 (SemVer), ADR 0018 (rolling updates, version comparison), and the wish.

## Decision

**T2 + S2 + C1 + V1**, plus the workflow hardening below. In detail:

### 1. Versioning (V1) and Relation to AP-5.6

- First version **`v0.0.1`** (technical proof of the release pipeline, not production-ready). After that SemVer `0.x`.
  In `0.x`, breaking changes increase the **minor** number; everything else increases the patch number.
- `workflow_dispatch` inputs: `bump` (`patch` | `minor` | `major`, default `patch`), optional `version` (explicit,
  e.g., `0.3.0` or `0.3.0-rc.1`, takes precedence), `dry_run` (boolean, default `true`).
- `major` from `0.x` (i.e., `1.0.0`) is allowed only with an explicit `version: 1.0.0`. `bump: major` aborts in `0.x`
  with a note. This way 1.0.0 never happens by accident.
- **Conflict with AP-5.6 ("Release 1.0"), resolved:** `1.0.0` remains the release-maturity goal at the end of P5, after acceptance
  AS-08 and name check O-08. The `0.x` releases before that are pre-release versions for testing and dogfooding. AP-5.6 remains unchanged in content; the roadmap receives a note (after acceptance).
- Image tags (changes ADR 0009): `X.Y.Z` always, `X.Y` only without a pre-release suffix, **`latest` only from `1.0.0`** and only
  without a suffix. A `latest` pointing to a `0.x` would silently move users to a version with breaking changes.
  GitHub releases with a suffix (`-rc.N`) are marked as pre-release (`prerelease: auto`).

### 2. Signed Tag (T2)

- Dedicated machine account with an Ed25519 **signing key**. Tagger: `<bot> <ID+bot@users.noreply.github.com>`.
- Pushing happens via a **deploy key with write access**, which is a bypass only in the new tag ruleset.
- **Prerequisite:** In the ruleset "Protect main", the bypass `DeployKey` is **removed** (B7) before the deploy key
  is created.
- Both private keys are stored as secrets of the environment `release`. The environment allows only the branch
  `master`. The workflow writes them to `$RUNNER_TEMP` (mode 0600), pins GitHub's SSH host keys, and deletes
  both files in an `always()` step.
- The tag is **annotated and signed** (`git tag -s`) and points to the verified commit SHA. Before pushing, it is
  checked locally with `git verify-tag` against a file `.github/allowed_signers` versioned in the repository. After
  the push, the workflow checks `verification.verified == true` via the API.
- If a tag already exists, points to the same SHA, and is validly signed, a rerun skips
  tagging. Otherwise the run aborts.

### 3. Signed Release and Image (S2)

- Enable **immutable releases** in the repository. GoReleaser creates the release as a **draft** (`release.draft: true`,
  `replace_existing_draft: true`) and uploads all assets. The project owner **publishes the draft manually**. Only then
  does the release become immutable and GitHub creates the release attestation (`gh release verify vX.Y.Z`,
  `gh release verify-asset …`). The manual publish click replaces the required reviewers missing in private repos
  as a second human gate.
- **cosign keyless** (cosign v3, bundle format): `checksums.txt` is signed with
  `cosign sign-blob --bundle checksums.txt.sigstore.json`; each image manifest is signed by digest with `cosign sign`.
  Condition: the project owner accepts the public Rekor log (open question F1). Without this consent, cosign is omitted
  until the repo is published, and the immutable release plus signed tag carry the signature alone.
- SBOMs: Syft per archive (as today) plus BuildKit SBOM in the image index (`dockers_v2.sbom: true`, default).
  BuildKit provenance with `--provenance=mode=max` is attached. It is unsigned; the cosign signature of the index
  covers it as well.
- **SLSA provenance via `actions/attest-build-provenance` follows as soon as the repository is public** (then
  free of charge). Until then, neither S1 nor S4.

### 4. Changelog (C1)

- `changelog.use: git`, `sort: asc`. Groups: breaking changes (`!:` or `BREAKING CHANGE`), features, bug fixes,
  security (`fix(security)`, `sec`), performance, refactoring, others. Excluded: `docs`, `test`, `chore`, `ci`,
  `style`, merge commits. The predecessor version is the last `v*` tag; for the first release, the entire history.
- **Overriding**, in descending priority:
    1. If `.github/release-notes/vX.Y.Z.md` exists in the tagged commit, GoReleaser uses it instead of the generated
       text (`--release-notes`).
    2. The draft is freely editable before publishing.
    3. Even after publishing, title and notes remain editable; immutable releases lock only the tag and assets.
- No `CHANGELOG.md` in the repository. This means no bot commits on `master` and no conflict with the signature and
  PR requirements.
- PRs are preferably merged by squash with a Conventional Commit title, so that every change yields a changelog entry
  (recommendation, not a requirement).

### 5. Release Workflow (`release.yml`, replaces the tag trigger from ADR 0009)

Trigger only `workflow_dispatch`, no more `push: tags`. A tag push by the deploy key would otherwise start a second
run. `permissions: {}` at workflow level, rights only per job. `concurrency: release`,
`cancel-in-progress: false`.

| Job          | Permissions                                             | Task                                                                                                                                                                                                                                                                                                                                                                                                                                 |
|--------------|---------------------------------------------------------|-----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| `prepare`    | `contents: read`, `checks: read`                        | Runs only on `refs/heads/master`. Validates the inputs via regex (through `env`, never `${{ }}` in `run`). Determines the last tag and the next version. Requires that the commit SHA matches the current `origin/master` and that all required checks (`go`, `golangci`, `web`, `licenses`, `generate`, `build`) are green on this SHA. Outputs `version`, `tag`, and `sha` and shows a changelog preview in the step summary. |
| `gates`      | `contents: read`                                        | `govulncheck` (pinned) and `npm audit` with exception list. Findings block the release (NFA-SEC-06).                                                                                                                                                                                                                                                                                                                                 |
| `tag`        | `contents: read`, environment `release`                 | Creates the signed tag per section 2 and pushes it via the deploy key. Skipped on `dry_run`.                                                                                                                                                                                                                                                                                                                              |
| `goreleaser` | `contents: write`, `packages: write`, `id-token: write` | Checkout of the tag. `goreleaser release --clean` as draft, images to GHCR, cosign signatures. On `dry_run`: `goreleaser release --snapshot --clean --skip=publish,sign` and upload of the artifacts as workflow artifacts.                                                                                                                                                                                                              |
| `verify`     | `contents: read`, `packages: read`                      | `git verify-tag`, `sha256sum -c`, `cosign verify-blob`, and `cosign verify` with the fixed identity `https://github.com/Joinsider/pulsequorum/.github/workflows/release.yml@refs/heads/master` and issuer `https://token.actions.githubusercontent.com`. Writes a link to the draft into the step summary.                                                                                                                             |

### 6. CI Hardening (`ci.yml` and new workflows)

- Trigger `push: branches: [master]` (B1), `pull_request`, `merge_group` (for a later merge queue). `concurrency`
  per ref with `cancel-in-progress` for PRs.
- `permissions: {}` at workflow level, the minimum per job (usually `contents: read`).
- Everywhere `actions/checkout` with `persist-credentials: false` (B5).
- All actions pinned by full commit SHA with a version comment. The repository setting "Require actions to be
  pinned to a full-length commit SHA" is enabled and the allowed actions are restricted to a list (B6).
- `govulncheck` via `tools/go.mod` (`go tool -modfile=tools/go.mod govulncheck`) instead of `@latest` (B2).
- New job **`workflow-lint`**: `actionlint` (MIT) and `zizmor` (MIT, offline audits plus `--persona=regular`). It
  checks, among other things, template injection, `pull_request_target`, `persist-credentials`, excessive permissions, and unpinned
  actions. It becomes a required check.
- New job **`secrets`**: `gitleaks` (MIT) over the PR diff or push, as a replacement for secret scanning, which is missing in private repos. Run as a pinned binary with checksum, not as `gitleaks-action` (which requires a license key for organizations).
- Forbidden per zizmor rule and review: `pull_request_target`, `workflow_run` with checkout of foreign refs,
  `${{ github.event.* }}` in `run:` scripts, secrets in jobs without an environment.
- Dependabot: additionally `docker` (Dockerfile, Dockerfile.release), `cooldown: default-days: 7` for all ecosystems,
  grouping for actions. Base images are pinned by digest (`image:tag@sha256:…`, B9).
- `docker/setup-qemu-action` is dropped from the release if `Dockerfile.release` still gets by without `RUN` (only `COPY`,
  cross-compiled artifact). The dry run verifies this.
- `.goreleaser.yaml`: correct `release.github` to `Joinsider/pulsequorum` and the source label to
  `https://github.com/Joinsider/pulsequorum` (B4). The image name stays
  `ghcr.io/joinsider/pulsequorum` (GHCR requires lowercase; the package name may differ from the repository name).

### 7. When the Repository Is Published (planned, not part of this ADR's scope)

Then the following are enabled: CodeQL (Go, JavaScript/TypeScript, Actions), Dependency Review as a required check, secret scanning
with push protection, OpenSSF Scorecard with `publish_results`, Harden-Runner (community tier, initially
`egress-policy: audit`, then `block`), `actions/attest-build-provenance` for archives and images, required reviewers
for the environment `release`. A separate ADR is not needed for this, as long as it stays within the scope of this ADR.

### 8. Licenses of the Tools (ADR 0010)

All tools run only in CI and are not part of the product: GoReleaser OSS (MIT), cosign/gitsign/syft
(Apache-2.0), actionlint (MIT), zizmor (MIT), gitleaks (MIT), govulncheck (BSD-3-Clause), golangci-lint (GPL-3.0, as in
ADR 0009), Harden-Runner (Apache-2.0, service proprietary), Scorecard (Apache-2.0). The CodeQL CLI and queries fall under
the GitHub CodeQL Terms and Conditions (free for public OSS repos) and are only introduced once the repo is public. None of
these licenses affects the allow list for product dependencies.

### Relation to ADR 0009

ADR 0009 remains valid for the choice of tool (GoReleaser), jobs, multi-arch, distroless, SBOM, and the Makefile as interface.
**Replaced** are: the trigger "push to `main`" (now `master`), the release trigger "tags `v*`" (now
`workflow_dispatch`), the image tag rule for `latest`, and the classification of the cosign signature as "Can, P5" (now
Must, subject to F1). After acceptance, ADR 0009 receives the status addition "partly replaced by 0040". The status remains
`Accepted`, because the status list does not provide for partial superseding.

## Consequences

- Positive:
    - Releases are reproducibly triggered and possible only from `master` with a green CI state. Two human steps
      (dispatch, publish) separate build and publication.
    - Tags are "Verified" and immutable; release assets are likewise immutable after publication. Signatures and
      release attestation can be verified independently of GitHub UI states.
    - The workflows are statically checked for typical Actions weaknesses (template injection, permissions, pins,
      credential persistence).
    - The changelog is generated automatically and can be overwritten in three ways, without commits on `master`.
    - The switch to a public repository is prepared (list in section 7).
- Negative / risks:
    - Two long-lived SSH keys and a bot account. Rotation annually or on suspicion. Without required reviewers,
      only the branch policy of the environment protects the secrets. Anyone with write access to `master` can
      start the release workflow; currently only the project owner.
    - cosign keyless publishes repository metadata in the public Rekor log (F1).
    - Images are already in GHCR before the draft is published. A discarded draft leaves behind signed but
      unapproved images. Cleanup by hand; `latest` is not affected in `0.x`.
    - A deleted immutable release blocks the tag name permanently. A fix after publishing can only be healed by a new
      patch version.
    - Without Harden-Runner, CodeQL, and secret scanning, coverage remains lower for a private repo (partly
      offset by SonarCloud, gosec, gitleaks, Socket).
    - Whether immutable releases and release attestation fully work for private personal repos is certain only after
      the first real release.
- Follow-up work:
    - Implementation after acceptance in this order: repository settings → CI hardening → GoReleaser corrections →
      release workflow → dry run → `v0.0.1`.
    - Roadmap: close AP-0.9/AP-0.10, new AP for this ADR, note on AP-5.6 (`0.x` before `1.0.0`). Add to ADR index.
      Annotate ADR 0009.
    - Document `docs/operations/release.md`: process, verification (`git verify-tag`, `cosign verify`, `gh release verify`),
      key rotation.
    - When the repository is published: implement section 7.

### Manual Settings in the GitHub UI (Project Owner)

1. **Ruleset "Protect main"**: remove bypass `DeployKey`. Change the admin bypass from `always` to `pull_request`
   (bypassable only via PR) or deliberately leave it. Add new required checks `workflow-lint` and `secrets`.
2. **New tag ruleset "Protect release tags"**: target `refs/tags/v*`, rules *Restrict creations*, *Restrict updates*,
   *Restrict deletions*, *Block force pushes*. Bypass only the release deploy key (`always`), optionally admin.
3. Enable **immutable releases** (Settings → General → Releases → "Enable release immutability").
4. **Actions settings**: "Require actions to be pinned to a full-length commit SHA" on. "Allow select actions" with a
   list (`actions/*`, `docker/*`, `goreleaser/*`, `sigstore/*`, `anchore/*`, `golangci/*`, `zizmorcore/*`).
   Workflow default permissions remain `read`; "Allow GitHub Actions to create and approve pull requests" remains off.
5. Create a **machine account** (e.g., `pulsequorum-release`), 2FA, verified noreply address. Store an **SSH signing
   key**. Grant no repository rights.
6. Create a **deploy key** ("release-tag-push", *Allow write access*) in the repository.
7. **Environment `release`** (requires GitHub Pro, F2): deployment branches "Selected" → `master`. Secrets
   `RELEASE_TAG_SIGNING_KEY` and `RELEASE_TAG_DEPLOY_KEY`. Variable `RELEASE_TAGGER` (name/email of the bot).
8. **Merge methods**: optionally only squash, and PR title as the commit message.
9. After the first image push: link the GHCR package `pulsequorum` with the repository (happens via the source label)
   and check the visibility (private, as long as the repo is private).

### Open Questions

- **F1:** Is it acceptable that cosign keyless (public Rekor) permanently makes the repository name, workflow path, and commit SHAs of the
  still-private repo public? If not: cosign off until publication, signature only via tag
  and immutable release.
- **F2:** Does the account have GitHub Pro? Without Pro there are no environments in private repos; the keys would then be
  repository secrets without branch binding (still not visible to fork PRs and Dependabot).
- **F3:** A bot account (T2) or the key on one's own account (T3, simpler, larger blast radius)?
- **F4:** Should `0.x` releases on GitHub generally be marked as pre-release (not only for `-rc`)?
- **F5:** Will the Go module path be changed to `github.com/joinsider/pulsequorum`, or the repository renamed to
  `pulsequorum` (B10)? This affects all import paths and is a separate step.
- **F6:** When should the repository become public? AGPL §13 and RB-LIC-04 require, at the latest when the
  image is distributed to third parties, reachable source code. Section 7 is related to this.

## Change of 2026-11-20: Locally Signed Tag and Public Repository

Decided in chat (project owner), following ADR 0041 (name Pulsequorum, new public repository). This change
**replaces** sections 2 and 5, makes section 7 part of the implementation, and replaces the list of manual
settings. Everything else applies unchanged.

**Signed tag: locally by the project owner (instead of T2)**

- As with Linux, Node.js, etcd, or Prometheus, a human signs the tag on their own machine; no signing key lives in GitHub. Bot account, deploy key, and the secrets `RELEASE_TAG_*` are dropped.
- `make release BUMP=patch|minor|major` (optionally `RELEASE_VERSION=0.3.0-rc.1`) starts `go run ./build/release`:
  1. checks: branch `master`, clean working tree, local `master` equals `origin/master` after `git fetch`, all required checks green on this SHA (via `gh api`), tag does not yet exist;
  2. computes the version per section 1 (V1);
  3. generates the changelog since the last `v*` tag per section 4 and opens it in `$EDITOR` for revision;
  4. creates an **annotated, signed** tag (`git tag -s`, local Git configuration), verifies it with
     `git verify-tag` against `.github/allowed_signers`, and pushes it after confirmation.
- **Overriding the changelog:** The tag message *is* the changelog. It is thus co-signed and becomes the text of the
  release. In addition, the draft remains editable before publishing, and title and notes also afterward. The
  file `.github/release-notes/vX.Y.Z.md` is dropped.
- `.github/allowed_signers` contains the public SSH signing key of the project owner with the noreply address as
  principal. Key change only via a signed PR.

**Release workflow (replaces section 5)**

Trigger: `push: tags: ['v*']` for real releases; `workflow_dispatch` only as a trial run (snapshot, nothing is published). `permissions: {}` at workflow level, `concurrency: release`, `cancel-in-progress: false`.

| Job          | Permissions                                                                    | Task |
|--------------|--------------------------------------------------------------------------------|---------|
| `verify-tag` | `contents: read`, `checks: read`                                               | Tag name is SemVer; tag is annotated and validly signed against `.github/allowed_signers` from `origin/master`; tagged commit is an ancestor of `origin/master`; all required checks green on the SHA. Outputs `version`, `sha`, and the release notes (tag message). |
| `gates`      | `contents: read`                                                               | `govulncheck` (pinned via `tools/go.mod`) and `npm audit` with exception list (NFA-SEC-06). |
| `goreleaser` | `contents: write`, `packages: write`, `id-token: write`, `attestations: write` | `goreleaser release --clean --release-notes` as **draft**, images to GHCR, cosign keyless for `checksums.txt` and images, `actions/attest-build-provenance` for archives and images. Trial run: `--snapshot --skip=publish,sign`, artifacts as workflow artifact. |
| `verify` (step in job `goreleaser`) | –                                              | `sha256sum -c`, `cosign verify-blob`, and `cosign verify` with the fixed identity `https://github.com/Joinsider/pulsequorum/.github/workflows/release.yml@refs/tags/vX.Y.Z`, `gh attestation verify`. Link to the draft in the step summary. |

- The tag ruleset allows creating `v*` tags only for the project owner (repository admin); updating and deleting are
  blocked for everyone. A foreign tag would also fail at `verify-tag`.
- The environment `release` binds the job `goreleaser` to tags `v*` (deployment rule "Selected tags"). It contains
  no secrets; it serves traceability of deployments.

**Public repository (section 7 is implemented)**

- CodeQL (Go, JavaScript/TypeScript, Actions), Dependency Review as a required check in PRs, OpenSSF Scorecard with
  `publish_results`, secret scanning with push protection, build attestations. Harden-Runner remains planned.
- The workflows are already created in the private repository; CodeQL and attestations run successfully only after switching
  to public.

**Answers to the open questions**

- F1: cosign keyless with public Rekor is acceptable; the repository becomes public.
- F2: dropped (public repository: environments without Pro).
- F3: locally signed tag (see above).
- F4: `0.x` releases are **not** generally marked as pre-release; only versions with a suffix (`prerelease: auto`).
- F5: resolved by ADR 0041 (module `github.com/joinsider/pulsequorum`, repository `Joinsider/pulsequorum`).
- F6: after review of the new repository by the project owner, before `v0.0.1`.

**Manual settings in the new repository (replaces the list above)**

1. Ruleset "Protect master": PR requirement, signed commits, no force pushes and deletions, required checks `go`,
   `golangci`, `web`, `licenses`, `generate`, `build`, `workflow-lint`, `secrets`, `dependency-review`. No
   deploy key bypass.
2. Ruleset "Protect release tags" for `refs/tags/v*`: restrict creations/updates/deletions, block force pushes; bypass
   only repository admin for creating.
3. Enable immutable releases.
4. Actions: enforce SHA pinning, allowed actions as a list, default permissions `read`, actions may not
   create/approve PRs; workflows from fork PRs only after approval.
5. Environment `release` with deployment rule "Selected tags: `v*`".
6. After switching to public: enable secret scanning and push protection, private vulnerability reporting, Dependabot
   alerts and security updates; set GHCR packages `pulsequorum` to public.

## Change of 2026-12-27: Release Tags Signed with SSH or GPG

Decided in chat (project owner). This change **extends** the section "Signed tag: locally by the project owner".
Everything else applies unchanged.

**Reason**

- The project owner now signs with a GPG key on a hardware security key. `v0.0.7` was signed with it and failed in
  `verify-tag`, because only SSH keys from `.github/allowed_signers` are trusted there.
- `make release` did not notice this before the push. `git verify-tag` accepts any OpenPGP key from the local keyring, so
  the local check was weaker than the one in CI.

**Decision**

- A release tag is valid with an SSH **or** an OpenPGP signature. Both signature types are supported permanently.
- There are two trust anchors, and a key counts only if it is in one of them:
  - `.github/allowed_signers`: SSH keys (unchanged)
  - `.github/release_signers.asc`: ASCII-armored OpenPGP public keys. First entry: primary key fingerprint
    `E42247A2843876CE13D3D88C9F1E8C58602F404E`
- Verification uses a fresh, temporary `GNUPGHOME` that contains only the keys from `.github/release_signers.asc`. The
  user's keyring has no influence. An expired or revoked key fails.
- The workflow and `make release` use the same script, so that both checks cannot drift apart. The workflow takes the
  script **and** both trust anchors from `origin/master`, not from the tagged commit.
- No key is downloaded during verification, neither from a keyserver nor from the GitHub account. Otherwise a compromised
  account could add a release key without a pull request.
- A key change still happens only via a signed PR. Old keys stay in the files unless they are compromised.

**Consequences**

- The hardware key requires a physical confirmation for every release tag, and its private key cannot be copied.
- As long as the SSH key stays trusted, it remains a second, weaker way to sign a release: it is a file on the owner's
  machine. Removing it later is possible, but then the tags up to `v0.0.6` can only be verified with an older version
  of the file.
- The public key contains the owner's name and email address. Both are already public through the GitHub account and the
  tag metadata.
- A failed tag may be deleted by the repository administrator and created again only if the workflow stopped before
  `goreleaser`, so that neither images nor a release exist. In all other cases the next patch version is used.

**Implementation:** by the main agent (security-relevant), with tests for: SSH key trusted, OpenPGP key trusted, unknown SSH
key, unknown OpenPGP key that is in the user's keyring, unsigned tag. `docs/operations/release.md` is updated.

## Approval

| Date       | Status   | By     | Note |
|------------|----------|--------|-----------|
| 2026-11-19 | Proposed | Claude |           |
| 2026-11-20 | Accepted | Project owner | in chat; brought forward before AP-5.1; F1–F6 are clarified during implementation |
| 2026-11-20 | Accepted | Project owner | change in chat: locally signed tag, public repository (section "Change of 2026-11-20") |
| 2026-12-27 | Proposed | Claude | change: release tags signed with SSH or GPG (section "Change of 2026-12-27") |
| 2026-12-27 | Accepted | Project owner | change in chat: release tags signed with SSH or GPG |
