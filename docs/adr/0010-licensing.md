# ADR 0010: Licensing, CLA and dependency licenses

|                 |                                                         |
|-----------------|---------------------------------------------------------|
| **Status**      | Accepted                                                |
| **Date**        | 2026-10-19                                              |
| **Decider**     | Project owner                                                |
| **References**  | RB-LIC-01..05, PF-41, PF-42, O-06, E17, E18, Concept 19 |

## Context

E18 fixes AGPLv3 + commercial license. Open are the exact SPDX variant, the procedure for contributions and the
permitted licenses of dependencies. Research: a DCO is not sufficient for relicensing; a CLA with a sufficient grant of
rights is required.

## Options (SPDX variant)

### Option A: `AGPL-3.0-only`

- Pros: Full control; future FSF versions do not apply automatically. Common in dual-licensing projects.
- Cons: A later switch to a new AGPL version requires a deliberate relicensing (possible with a CLA).

### Option B: `AGPL-3.0-or-later`

- Pros: Automatic compatibility with future versions.
- Cons: License terms could change without any action on our part.

## Decision

- **SPDX:** `AGPL-3.0-only` (option A). Every source file begins with `// SPDX-License-Identifier: AGPL-3.0-only` and
  a copyright line.
- **Files:** `LICENSE` (full AGPLv3 text), `LICENSING.md` (dual licensing explained, contact for commercial licenses),
  `CONTRIBUTING.md` (CLA requirement).
- **CLA:** Individual and corporate CLA with a comprehensive grant of rights (no transfer of copyright), technically via
  CLA Assistant (GitHub App). **The text is reviewed by a lawyer before the first external contribution is accepted.** Until
  then, do not merge external PRs.
- **Permitted dependency licenses (allow list):** MIT, BSD-2-Clause, BSD-3-Clause, Apache-2.0, ISC, MPL-2.0 (only
  used unchanged), 0BSD, Unlicense. Anything else only via ADR. Checked in CI for Go and npm (ADR 0009).
- **AGPL §13:** the UI shows, under "About" and in the footer, a link to the source code of the running version
  (repository URL + commit).
- **Third-party notices:** generated during the release build and linked in the image under `/licenses` as well as in the UI.

## Consequences

- Positive: Legally sound basis for the commercial model.
- Negative: CLA somewhat reduces willingness to contribute; costs for legal review.
- Note: This is not legal advice.

## Approval

| Date       | Status   | By       | Note                                      |
|------------|----------|----------|-------------------------------------------|
| 2026-10-19 | Proposed | Claude   |                                           |
| 2026-10-19 | Accepted | Project owner | confirmed in chat for all ADRs 0001–0011 |
