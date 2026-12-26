# Contributing to Pulsequorum

Thank you for your interest in Pulsequorum.

## Important: external contributions are not yet accepted

External pull requests are **not yet accepted**. The Contributor License
Agreement (CLA) still has to be reviewed first.
External contributions will only be accepted after that. Until then, please do not submit PRs from
outside the project team.

## Contributor License Agreement (CLA)

Every contribution requires signing a CLA before it is merged.
Signing is handled technically by [CLA Assistant](https://cla-assistant.io/)
as a GitHub App; the bot comments on the pull request and asks for consent.

- **Individual CLA** for contributions as an individual.
- **Corporate CLA** for contributions on behalf of an employer or organization.

The CLA grants the project a broad license to the contributions so that
Pulsequorum can be distributed under both the AGPL-3.0-only and the commercial
license (see [LICENSING.md](LICENSING.md)). **You keep the copyright to your contribution.**
It is not transferred.

A plain Developer Certificate of Origin (DCO) is **not** sufficient, because it does not
include a sufficient grant of rights for relicensing.

## Conventions

Please follow the project conventions from [CLAUDE.md](CLAUDE.md):

- **Commits** follow [Conventional Commits](https://www.conventionalcommits.org/) and are written in English (e.g. `feat(checker): add TCP checker`). The commit body explains the *why*.
- **Tests and build** must be green for the affected parts (`make test`, `make lint`).
- **Architecture decisions:** large changes (see CLAUDE.md, Rule 2) require an ADR in `docs/adr/` beforehand.
- **Language:** English for documentation, code, identifiers, comments, log messages and pull requests. Only the translations of the user interface are in other languages.
- **SPDX headers:** new source files receive the header `SPDX-License-Identifier: AGPL-3.0-only` with a copyright line.
- **Security vulnerabilities:** please do not report them as an issue, see [SECURITY.md](SECURITY.md).
