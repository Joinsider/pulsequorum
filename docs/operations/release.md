# Release: process, checks, and failure cases

This runbook describes how a Pulsequorum release is created (ADR 0040, changes of 2026-11-20 and 2026-12-27). It is aimed at the project owner, who triggers and publishes releases.

## Overview

1. The project owner runs `make release` on a clean, current `master`.
2. The tool checks the state, calculates the version, and shows the changelog. The changelog opens in the editor and can be revised.
3. The tool creates an **annotated, signed tag**, verifies the signature locally, and pushes the tag after a confirmation prompt.
4. The tag starts the workflow `Release` (`.github/workflows/release.yml`). It re-checks the tag and CI, runs the security checks, and builds a **draft release** with archives, checksums, SBOMs, and images on GHCR.
5. The project owner checks the draft and **publishes it manually**.

The tag message is the changelog. It is signed along with the tag and becomes the text of the release.

**Why no key in CI?** The signing key is only on the project owner's machine. There is no bot account, no deploy key, and no signing secrets. An attacker who compromises CI therefore cannot create a valid tag. The workflow trusts only the keys in `.github/allowed_signers` (SSH) and `.github/release_signers.asc` (OpenPGP) on `master`. The manual publish click is the second human gate.

## Prerequisites

Check these before the first release:

- **Local signing is configured in git**, with SSH or with GPG. Both are equally valid:
  ```bash
  git config --get gpg.format        # "openpgp" (or empty) for GPG, "ssh" for SSH
  git config --get user.signingkey   # GPG key ID, or path to the SSH public key
  ```
  A GPG key on a security key asks for the PIN and a touch when the tag is created.
- **`gh` is logged in** and may read the repository (check runs are queried):
  ```bash
  gh auth status
  ```
- **The key is a trust anchor on `master`:** an SSH key in `.github/allowed_signers`, a GPG key in `.github/release_signers.asc`.
- **`master` is clean and current.** The working tree has no changes, and `master` matches `origin/master`:
  ```bash
  git switch master
  git status
  git fetch origin master
  ```

## Creating a release

### Preview: `make release-dry-run`

```bash
make release-dry-run                  # next patch version
make release-dry-run BUMP=minor       # next minor version
make release-dry-run RELEASE_VERSION=0.3.0-rc.1
```

The command shows the next version, the number of commits since the last release, and the changelog. It creates nothing, pushes nothing, and does not check CI. It does check the branch, the working tree, and the comparison with `origin/master`.

### Create a release: `make release`

```bash
make release BUMP=patch               # default: patch
make release BUMP=minor
make release BUMP=major               # not allowed in 0.x, see version rules
make release RELEASE_VERSION=0.3.0-rc.1       # explicit version, takes precedence over BUMP
```

The tool checks the following, in this order:

1. The current branch is `master`.
2. The working tree is clean.
3. After `git fetch`, the local `master` is identical to `origin/master`.
4. The version is valid. An explicit version must be greater than the last one.
5. All required checks on the commit are green: `go`, `golangci`, `web`, `licenses`, `generate`, `workflow-lint`, `secrets`, `build`. The tool queries them via `gh api`.

Then the editor opens with the changelog. An existing tag leads to an abort, because git rejects it.

**Editing the changelog.** The editor shows a header with notes. When saving, the following applies:

- Lines that begin with `# ` (and lines that consist only of `#`) are removed. The tool's header lines thus disappear automatically.
- Headings such as `### Features` are kept.
- An empty text aborts the process.
- The first line is the subject of the tag. It is not used as release text. The title of the release is always `Pulsequorum vX.Y.Z`.

The editor is selected via `GIT_EDITOR`, `VISUAL`, or `EDITOR`; otherwise `vi`.

**Tag and push.** After saving, the tool creates the tag (`git tag --sign --cleanup=verbatim`) and verifies it with `.github/scripts/verify-release-tag.sh`, the same script that the workflow uses. Only keys from the two trust anchors count; the local GPG keyring is ignored. If the check fails, the tool deletes the local tag and aborts.

**Before the push, the tool asks:** "Push signed tag … This starts the release workflow." Only `y` pushes. Any other answer leaves the tag local. Later, `git push origin refs/tags/vX.Y.Z` is sufficient.

## Version rules

- SemVer in the `0.x` range. As long as the major version is 0, anything may break.
- Breaking changes increase the **minor** number in `0.x`. All other changes increase the patch number.
- `BUMP=major` is rejected in `0.x`. `1.0.0` arises only with the explicit `RELEASE_VERSION=1.0.0`.
- The first version is `v0.0.1`. It serves the technical run-through of the pipeline.
- Pre-release versions carry a suffix: `-rc.N`, `-alpha.N`, or `-beta.N`. They are marked as pre-release on GitHub.
- Image tags: `X.Y.Z` always. `X.Y` only without suffix. `latest` only from `1.0.0` on, and only without suffix. A `latest` on a `0.x` version would silently move users onto breaking changes.

## What the workflow does

The workflow `Release` starts on a tag `v*` or manually via `workflow_dispatch`. Permissions exist only per job. Runs execute one after another (`concurrency: release`, without cancellation).

| Job | Trigger | Task |
|-----|----------|---------|
| `verify-tag` | tag push | Checks that the tag is SemVer and annotated. Checks the SSH or GPG signature against `.github/allowed_signers` and `.github/release_signers.asc` from `origin/master`. Checks that the tagged commit is on `master`. Checks that all required checks are green on the commit. Outputs version, SHA, and notes. |
| `gates` | tag push | `govulncheck` (pinned via `tools/go.mod`) and `npm audit` with a checked exception list. A finding aborts the release (NFA-SEC-06). |
| `image-scan` | tag push and `workflow_dispatch` | Builds the web image locally from `Dockerfile.web` (`linux/amd64`, never pushed) and scans it with Grype. A finding of `High` or above without a valid exception in `.github/image-scan-exceptions.json` aborts the release (ADR 0036 6B). The exceptions follow the same rules as for `npm audit`: justification, expiry date; expired exceptions and exceptions that are no longer reported fail. The same scan runs in CI for every pull request. |
| `goreleaser` | tag push, after `verify-tag`, `gates`, and `image-scan` | Runs in the environment `release`. Checks out exactly the verified commit. Builds a **draft** with GoReleaser (archives, SBOMs, multi-arch images on GHCR; arm64 for the web image via QEMU, because it applies Alpine updates). Signs `checksums.txt` and the images with cosign keyless. Creates build provenance. Verifies checksums, signatures, and attestation, and writes a link to the draft into the step summary. |
| `snapshot` | only `workflow_dispatch`, after `image-scan` | Trial run: `goreleaser release --snapshot --skip=publish,sign`. Publishes nothing. The artifacts are kept for 7 days as workflow artifact `snapshot-dist`. |

The trial run is suitable for testing the build and configuration without a tag. It changes no release.

## Checking and publishing the draft

1. Open the link to the draft in the step summary of the run, or search for the draft under **Releases**.
2. Check:
   - Title `Pulsequorum vX.Y.Z` and notes. The notes come from the signed tag message.
   - Archives for Linux and macOS (amd64, arm64), `checksums.txt`, `checksums.txt.sigstore.json`, and the SBOMs.
   - The pre-release marking matches the suffix.
   - The step summary shows the digests of the three images (`pulsequorum`, `pulsequorum-probe`, `pulsequorum-web`).
3. Publish the draft with **Publish release**.

With publication, the tag and assets become **immutable** (immutable releases). GitHub creates the release attestation. After that, an error in the tag or in an asset can no longer be corrected. See "Failure cases".

### Changing the release notes afterward

The title and notes can still be changed after publication via **Edit** on the release. The tag and assets remain unchanged. The signed tag message, however, stays as it was when created. A release text that differs from the tag message is therefore permissible. The tag message is the authoritative, signed text.

## Checking the artifacts

All commands replace `X.Y.Z` with the version without `v` (for images), and `vX.Y.Z` with the tag. The repository is `Joinsider/pulsequorum`.

**1. Tag signature** (in the repository directory):

```bash
.github/scripts/verify-release-tag.sh vX.Y.Z .github
```

Use a current `master` for this, not the checkout of the tag. The script accepts SSH and GPG signatures from the trusted release keys.

**2. Checksums** (load the archives, `checksums.txt`, and `checksums.txt.sigstore.json` into an empty directory, e.g. with `gh release download vX.Y.Z --repo Joinsider/pulsequorum`):

```bash
sha256sum -c checksums.txt
```

If only individual archives are present, use `sha256sum --ignore-missing -c checksums.txt`. On macOS without GNU tools: `shasum -a 256 -c checksums.txt`.

**3. Signature of the checksums:**

```bash
cosign verify-blob --bundle checksums.txt.sigstore.json \
  --certificate-identity https://github.com/Joinsider/pulsequorum/.github/workflows/release.yml@refs/tags/vX.Y.Z \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  checksums.txt
```

**4. Signature of the images** (main image and probe image, ADR 0043):

```bash
cosign verify \
  --certificate-identity https://github.com/Joinsider/pulsequorum/.github/workflows/release.yml@refs/tags/vX.Y.Z \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  ghcr.io/joinsider/pulsequorum:X.Y.Z

cosign verify \
  --certificate-identity https://github.com/Joinsider/pulsequorum/.github/workflows/release.yml@refs/tags/vX.Y.Z \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  ghcr.io/joinsider/pulsequorum-probe:X.Y.Z
```

**5. Provenance of the images:**

```bash
gh attestation verify oci://ghcr.io/joinsider/pulsequorum:X.Y.Z --repo Joinsider/pulsequorum
gh attestation verify oci://ghcr.io/joinsider/pulsequorum-probe:X.Y.Z --repo Joinsider/pulsequorum
```

**6. GitHub release attestation** (only for published releases):

```bash
gh release verify vX.Y.Z
```

If checks 3 to 5 fail, do not pass the release on. Determine the cause before any user deploys the image.

## Failure cases

**Tag is rejected (locally or on push).**
- If `verify-tag` fails locally, the tool removes the tag itself. If the tag is still present locally, delete it: `git tag -d vX.Y.Z`.
- If the server rejects the push (ruleset), the tag stays local. Determine the cause and then delete the tag: `git tag -d vX.Y.Z`. The tag was then never on the server.

**Tag is on the server, workflow fails before the publish.**
- Fix the cause, commit to `master` (via PR), and trigger again with the **next patch version**. Example: `v0.0.1` fails, then `v0.0.2`.
- Exception: if the workflow stopped **before** `goreleaser`, neither images nor a release exist. The repository administrator may then delete the tag and create it again. The ruleset blocks this for everyone else:
  ```bash
  git push origin :refs/tags/vX.Y.Z
  git tag -d vX.Y.Z
  ```

**Failure after the publish.**
- Tag and assets are permanently fixed. Only a new patch version fixes the error. The notes can still be corrected.

**Withdrawing a faulty version.**

A published release is not deleted but replaced and visibly marked. Anyone who has already pulled the version keeps it anyway, and mirrors as well as the Go module proxy keep a copy. A deleted immutable release also permanently locks the tag name.

1. **Publish a successor:** fix the error via PR on `master` and create the next patch version with `make release`.
2. **Mark the faulty version:** on the old release, use **Edit** to insert at the very top: `> ⚠️ Do not use: <short reason>. Please use vX.Y.Z+1.` The title and notes remain editable even after publication.
3. **Remove the image if necessary:** in the GHCR package `pulsequorum`, delete version `X.Y.Z` so that no one pulls it again. For severe errors, also check the tags `X.Y`, which after the successor point again to a good version. `latest` does not exist in `0.x`.
4. **Retract the Go module:** add a `retract` directive to `go.mod` of the successor; then `go get` warns about the version:

   ```
   retract v0.0.3 // short reason, see release notes
   ```

5. **Security vulnerability:** additionally create a GitHub security advisory (**Security → Advisories**) and name the affected and the fixed version.

**Draft is discarded.**
- The images are already in GHCR, but not released. They remain and must be deleted by hand: open the GHCR package `pulsequorum` and remove the version.
- The tag remains. The clean route is a new patch version. `latest` is not affected in `0.x`.

**CI checks are not green.**
- `make release` aborts and names the missing checks. Repair CI first, then start again.
- The tool's flag `-skip-ci-check` bypasses the check. It is not linked to a make target and may be used only when CI is certainly green. `verify-tag` still checks CI in the workflow. A release with red CI fails there after the push.

## Key change

A new signing key must be a trust anchor on `master` **before the next release**. Procedure:

1. Create the new key and enter it locally as `user.signingkey`.
2. Open a PR that adds the public key. The commits of the PR are signed.
   - SSH: a new line in `.github/allowed_signers`. The principal remains the noreply address.
   - GPG: append the armored key to `.github/release_signers.asc` and name the full fingerprint in the PR:
     ```bash
     gpg --armor --export-options export-minimal --export <fingerprint> >> .github/release_signers.asc
     gpg --show-keys .github/release_signers.asc
     ```
3. Merge the PR via CI. Only then does the key count, because the workflow and the tool read the files from `master`.
4. Trigger the next release with the new key.

An extended expiry date of a GPG key also needs a PR with the newly exported key. An expired or revoked key is rejected.

The old key stays in its file, as long as it is not compromised, so that older tags remain verifiable. Older verification also works via the file from the commit of the tag: `git show <commit>:.github/allowed_signers`. If compromise is suspected, remove the key immediately via PR and check the affected tags.

## False-positive secret findings

The job `secrets` (gitleaks) sometimes reports matches that are not secrets. The exceptions are in `.gitleaksignore`, one line per finding:

```text
# Justification why it is not a secret.
<commit>:<file>:<rule>:<line>
```

Procedure:

1. Check the finding. A real secret takes priority: first revoke and rotate it, then set the exception (if at all).
2. Write the justification as a comment above the line.
3. Enter the exception via PR and review the PR. An exception without justification is not permitted.

The entry binds to commit, file, rule, and line. If the line changes, the exception no longer applies.

Existing entries: the embedded OpenAPI file in `internal/api/gen/api.gen.go` and the fixed password of the acceptance test cluster AS-01 in `test/acceptance/as01/main_test.go`.
