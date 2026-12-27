# ADR 0043: Dedicated Lean Probe Binary and Image (`pulsequorum-probe`)

|                 |                                                             |
|-----------------|-------------------------------------------------------------|
| **Status**      | Accepted                                                    |
| **Date**        | 2026-11-22                                                  |
| **Decider**     | Project owner                                               |
| **References**  | Z-M-04, FA-NODE-01, FA-PRB-01..07, FA-SEC-SSRF, NFA-PERF-02, NFA-PERF-07, NFA-PORT-01, ADR 0001, ADR 0009, ADR 0030, ADR 0034, ADR 0035, ADR 0036, ADR 0040 |

## Context

According to Z-M-04 ("One image/binary for all roles") and FA-NODE-01, there is exactly one Go binary (`cmd/pulsequorum`) and one
container image (`ghcr.io/joinsider/pulsequorum` on `gcr.io/distroless/static-debian12:nonroot`). The role is selected by
`NODE_ROLE=voter|probe`.

Since AP-5.2 (ADR 0035), tenants operate **private probes** in their own networks. There, the image size and above all
the findings of container scanners weigh more heavily during the customer's security approval: the probe image today
also contains the SPA, the REST/OpenAPI layer, OIDC, and Shoutrrr along with their dependencies, even though the probe role never runs them.

### Current State of the Dependencies (measured on 2026-11-22)

The probe role is **not** connected to the voter code only via `cmd/pulsequorum`. The probe packages themselves pull in cluster code:

| Probe package          | imports                                                                    | Reason                                                   |
|------------------------|----------------------------------------------------------------------------|----------------------------------------------------------|
| `internal/probe`       | `internal/cluster`, `membership`, `clusterpki`, `clusternet`, `store`      | Join, certificate renewal, dial, `cluster.ErrorClassToProto` |
| `internal/membership`  | `internal/cluster`, `clusterpki`, `clusternet`, `selfcheck`, `store`       | Join client (`Join`, `RenewViaLeader`) lives in the same package as the voter-side manager |
| `internal/clusterpki`  | `internal/cluster`, `store`                                                | `NodeCert` lives in the same package as the CA (`Authority`) |
| `internal/clusternet`  | `github.com/hashicorp/raft`                                                | `Mux.RaftLayer()` lives in the same package as `DialProbe`/`Security` |

As a result, `hashicorp/raft`, `raft-boltdb`, `go.etcd.io/bbolt`, `internal/cluster`, and `statedb` also end up in a
pure probe binary. A trial build (probe startup logic alone, `CGO_ENABLED=0 -trimpath -ldflags='-s -w'`, via
`go build -overlay`, without repository changes) yielded:

| Binary                              | Size      | Go modules |
|-------------------------------------|-----------|-----------|
| `cmd/pulsequorum` (without SPA)     | 31.6 MB   | 59        |
| probe startup logic only            | 21.6 MB   | 40        |

The SPA (`web/dist`, approx. 2.4 MB) is added to the main image. In the probe binary, Raft, bbolt, gRPC, and
SQLite remain. What drops out is mainly `internal/webui`, `internal/api`, `internal/auth`, `internal/alert`, Shoutrrr,
`go-oidc`, and `kin-openapi`.

### Security Assessment

Private probes sit in the customer's network and should there have a smaller attack surface than the cluster. This includes a sober
delineation of what a leaner image achieves and what it does not:

- **Inbound attack surface:** The probe opens no cluster port. Only `/healthz` and `/readyz`
  (`HTTP_ADDR`, default `:8080`) and optionally `/metrics` (`METRICS_ADDR`, default off) are reachable. A dedicated image changes nothing here.
- **Linked-in code that never runs:** In Go, code that the probe role does not call is not reachable over the network. It mainly increases the number of scanner hits and the update pressure (every CVE in Shoutrrr, OIDC, or
  OpenAPI forces a new probe image), not the actual exploitability.
- **Actual risk in the customer network:** A private probe executes check jobs that the cluster sends to it. According to
  ADR 0035, the local SSRF block for private probes is off by default, and the check on save permits internal targets if a monitor is
  assigned only to the tenant's own private probes. Anyone in the tenant who may create monitors or controls a voter can thereby have the probe
  address arbitrary internal targets via HTTP (with freely chosen headers and body), TCP, DNS, and ICMP, and receive results and error messages back. The probe is thus a possible entry point into the customer network. **This ADR does not address this risk.** It requires a
  target policy set locally by the customer on the probe and hardened operating guidelines (see follow-up work).

Option A deviates from **Z-M-04**. This is a deviation from the requirements specification and part of this decision, not merely
a documentation follow-up (see Decision).

## Options

### Option A: Additional probe binary and image, separation only at the `cmd` level (proposed)

In addition to the unchanged main image, `cmd/pulsequorum-probe` is built and published as
`ghcr.io/joinsider/pulsequorum-probe` (multi-arch). The packages `internal/probe`, `membership`,
`clusterpki`, and `clusternet` remain unchanged.

1. **Shared probe runner `internal/proberun`:** The startup logic from `cmd/pulsequorum/probe.go` and the helper functions it uses from `main.go` (`readJoinToken`, `dbFileSizes`, `checkpointInterval`), as well as the blank import `internal/checker/builtin`, move to `internal/proberun`. `cmd/pulsequorum` calls `proberun` for `NODE_ROLE=probe` (FA-NODE-01 remains fulfilled). `cmd/pulsequorum-probe` knows only `proberun` and the subcommands `healthcheck` and `version`, takes `probe` as the default role, and exits with exit code ≠ 0 and a clear message for `NODE_ROLE=voter`.
2. **Dockerfiles:**
   - `Dockerfile.probe` (local build): without the `node:24-alpine` stage; builds only `./cmd/pulsequorum-probe` with
     `CGO_ENABLED=0` on `gcr.io/distroless/static-debian12:nonroot`.
   - `Dockerfile.probe.release`: packages the `$TARGETPLATFORM/pulsequorum-probe` built by GoReleaser with
     `ENV DATA_DIR=/data`, `ENV NODE_ROLE=probe`, `EXPOSE 8080` (without `9443`), `USER nonroot:nonroot`,
     `HEALTHCHECK CMD ["/pulsequorum-probe", "healthcheck"]`, `ENTRYPOINT ["/pulsequorum-probe"]`, and, like `Dockerfile.release`, copies the license texts to `/licenses`.
3. **Release (`.goreleaser.yaml`, `release.yml`):**
   - Second build `id: pulsequorum-probe` (`main: ./cmd/pulsequorum-probe`, `linux/amd64` and `linux/arm64`).
     The global `before` hook `make web-embed` remains necessary for the main binary. The release run therefore still needs Node; only the probe binary embeds nothing.
   - Separate archive `pulsequorum-probe_<ver>_<os>_<arch>.tar.gz` (`ids: [pulsequorum-probe]`) with `LICENSE`,
     `LICENSING.md`, and `THIRD_PARTY_NOTICES.md`. The Syft SBOM is created automatically via `sboms: artifacts: archive`.
   - Second `dockers_v2` entry (`ids: [pulsequorum-probe]`, `extra_files: [LICENSE]`) with the same tag rules as
     the main image (`{{ .Version }}`, without prerelease `{{ .Major }}.{{ .Minor }}`, `latest` only from `1.0.0`).
     `docker_signs` with `artifacts: all` signs this image too.
   - `release.yml` resolves the digest for both images, creates a build provenance for each, and verifies the Cosign signature and attestation of both images before the draft release is completed.
   - `THIRD_PARTY_NOTICES.md` continues to be generated for the entire module. For the probe archive, this is a superset and sufficient under license law. Separate notices per binary are not part of this ADR.
4. **CI and Makefile:** `make go-build-probe` builds `bin/pulsequorum-probe`. `ci.yml` builds the probe binary and checks a fixed size threshold of **25 MB** for the probe binary (measured 21.6 MB). For the image, NFA-PERF-07 (< 40 MB) continues to apply. Dependabot covers the new Dockerfiles via the existing `docker` entry in `/`.
5. **Architecture test:** A Go test checks via `go list -deps ./cmd/pulsequorum-probe` that `internal/webui`,
   `internal/api`, `internal/auth`, `internal/alert`, `github.com/nicholas-fedor/shoutrrr`,
   `github.com/coreos/go-oidc/v3`, and `github.com/getkin/kin-openapi` do not end up in the dependency graph.
   `internal/cluster`, `hashicorp/raft`, and `go.etcd.io/bbolt` are deliberately **not** on the list (see Option B).
6. **Docs and UI:** `deploy/probe/compose.yaml` (image and healthcheck path `/pulsequorum-probe`),
   `docs/operations/probe.md`, and the quick start in the `probe-token-dialog` point to `ghcr.io/joinsider/pulsequorum-probe`.
   The dialog names a version tag instead of `:latest`, because `latest` according to ADR 0040 exists only from `1.0.0`.
   The existing text `pulsequorum:latest` is already wrong today.

No change to FSM commands (command level remains `10`), protobuf contracts, or OpenAPI.

- Pros:
  - Probe binary roughly a third smaller (21.6 instead of 31.6 MB; the SPA drops out as well), 19 fewer Go modules.
  - Shoutrrr, OIDC, OpenAPI, and the SPA drop out of the image and SBOM. CVEs in these parts no longer force a new probe image, and the customer's security approval has fewer findings to assess.
  - No intervention in security code (mTLS/PKI, join), no breaking change, `NODE_ROLE=probe` in the main image remains.
- Cons:
  - Second multi-arch image in GoReleaser, release workflow, and docs (with AP-5.3 `pulsequorum-web`, there are three).
  - Raft, bbolt, and `internal/cluster` remain in the probe image. This is visible to scanners but not executable.
  - Deviation from Z-M-04.

### Option B: As A, plus decoupling of the probe paths from the cluster code

As Option A. In addition, the probe-side parts are separated from the cluster packages so that `internal/cluster`,
`hashicorp/raft`, `raft-boltdb`, and `go.etcd.io/bbolt` disappear from the probe binary:

- `clusternet`: `RaftLayer` into its own package; `DialProbe`/`Security` remain without the Raft import.
- `clusterpki`: separate `NodeCert` (node side) from `Authority` (CA, Raft commands).
- `membership`: separate the join client (`Join`, `RenewViaLeader`) from the voter-side `Manager`.
- Move `cluster.ErrorClassToProto` into a neutral package.
- Architecture test additionally with `internal/cluster`, `hashicorp/raft`, and `go.etcd.io/bbolt`.

- Pros:
  - Probe SBOM without Raft and bbolt. The probe demonstrably cannot contain Raft or state code.
  - Clearer package boundaries between the node side and the cluster side.
- Cons:
  - Refactoring in security-relevant code (mTLS/PKI, join, certificate renewal). Per CLAUDE.md rule 1, the main agent writes this, with its own review and full regression tests of join, renewal, revocation, and failover.
  - Small additional benefit compared with A. Raft and bbolt have little CVE history and are not reachable in the probe role. The size gain over A was not measured and is likely to be considerably smaller.

### Option C: Keep only one shared image

- Pros:
  - No additional release or maintenance effort. Z-M-04 remains literally fulfilled.
- Cons:
  - Every probe contains the SPA, API, OIDC, and Shoutrrr. More scanner hits and more frequent mandatory updates in the customer network.

### Option D: Hard separation (remove `NODE_ROLE=probe` from `cmd/pulsequorum`)

- Pros:
  - Unambiguous roles in the code.
- Cons:
  - Breaks FA-NODE-01 and existing probe setups with the main image without need. Rejected.

## Decision

**Option A** is proposed. It delivers most of the measurable gain (size, SBOM, update pressure) without
intervention in security code. **Option B** is explicitly not implemented now. It will be re-evaluated if
customers specifically object to Raft or bbolt in the probe image, or if the package boundaries are cut anyway for other reasons.

The requirements specification is adjusted with this ADR:

- **Z-M-04** new: "One binary/image (`pulsequorum`) for all roles; additionally a lean, optional probe image
  (`pulsequorum-probe`); growth from 1 to n voters without data migration."
- **FA-NODE-01** remains unchanged and applies to `pulsequorum`. Supplemented for `pulsequorum-probe`: `NODE_ROLE` empty or
  `probe` starts the probe; any other value ends with exit code ≠ 0 and an understandable message.

This ADR is **not** a security gain for the probe in the customer network in the narrower sense. The effective measures for this are
listed under follow-up work and have priority.

## Consequences

- **Positive:** Smaller probe image, significantly fewer findings in container scans in the customer network, less frequent
  mandatory updates of the probe, no `EXPOSE 9443`, architecture test against unintended voter dependencies.
- **Negative / risks:** Two (with AP-5.3, three) images must be checked together in the release for digest, Cosign signature, and
  provenance. Raft and bbolt remain in the probe SBOM. Anyone who misunderstands the image as a security measure overestimates the gain. Docs and release notes therefore describe the benefit soberly.
- **Follow-up work:**
  - After `Accepted`: implementation as **AP-5.2b** (list from Option A, requirements specification Z-M-04/FA-NODE-01, roadmap).
  - **Priority and independent of this ADR** (own ADR, because it concerns the security model): hardening of the private probe in the customer network, in particular
    - a **local target policy** on the probe (e.g., permitted CIDRs, hosts, ports), which only the customer sets via the probe configuration, which the dialer enforces, and which the cluster cannot loosen;
    - hardened guidelines in `deploy/probe/compose.yaml` and `docs/operations/probe.md`: `read_only: true` with `tmpfs`
      where needed, `cap_drop: [ALL]`, `security_opt: [no-new-privileges:true]`, egress only to the voter ports and the permitted targets.

## Approval

| Date       | Status   | By     | Note |
|------------|----------|--------|-----------|
| 2026-11-22 | Proposed | Claude | Awaiting review by project owner |
| 2026-11-22 | Proposed | Claude | Revised: dependencies measured, Option B (decoupling) added and deferred, Z-M-04 deviation, licenses, tag in UI, security assessment |
| 2026-11-22 | Accepted | Project owner | confirmed in chat |
