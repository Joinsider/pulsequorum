# ADR 0007: Frontend stack

|                 |                                                              |
|-----------------|--------------------------------------------------------------|
| **Status**      | Accepted                                                     |
| **Date**        | 2026-10-19                                                   |
| **Decider**     | Project owner                                                      |
| **References**  | FA-UI-01..09, NFA-USE-02, PF-34, PF-40, E15, E21, Concept 13 |

## Context

The concept fixes Angular and ECharts. The current major version is Angular 22 (Active until 2027-06, LTS until 2028-06).
Since Angular 21, zoneless change detection and Vitest are the default for new projects; Karma is deprecated. The SPA
is embedded and hosted externally; live data arrives via WebSocket. To be decided are UI components, charts,
tests, OIDC library and i18n.

## Options (UI components)

- **U1: Angular Material + CDK 22** (MIT) – official, versioned in sync with Angular, good accessibility,
  Material 3 theming.
- **U2: PrimeNG** – very many components (including tables), but its own release cycle and changing license models for
  themes.
- **U3: Tailwind + own components** – maximum design freedom, considerably more own effort and A11y
  responsibility.

## Decision

- **Angular 22**, standalone components, **zoneless**, signals for state, new control-flow syntax, functional
  guards, lazy loading per feature (`/admin` separately).
- **Build:** `@angular/build:application` (esbuild), output to `web/dist`, embedding according to ADR 0001.
- **UI: U1** Angular Material + CDK.
- **Charts:** ECharts 6 (Apache-2.0) via `ngx-echarts` 22 (MIT), with tree shaking (import only the chart types needed).
- **Tests:** Vitest (unit/components, the CLI's default), Playwright (E2E, P1).
- **Lint/format:** `angular-eslint`, Prettier (set up by the CLI).
- **Live data:** WebSocket messages are written exclusively into signals (zoneless, PF-40); reconnect with
  backoff + jitter.
- **Runtime configuration:** `config.json` is loaded before bootstrap via `provideAppInitializer`; no build-time
  environment files for URLs.
- **Auth:** own `AuthService` (ADR 0008) with an exchangeable strategy; for Zitadel (P4) `angular-auth-oidc-client`
  (MIT, OpenID-certified, Angular ≥ 20).
- **i18n:** runtime translation, so that a single build artifact contains all languages (Angular's built-in i18n
  produces one build per language). Library: `@jsverse/transloco` (MIT); German and English.
- **API client:** generated (ADR 0003).

## Consequences

- Positive: Future-proof standard stack, few well-maintained dependencies, one artifact.
- Negative: Material look must be adapted for a standalone presence (theming).
- Follow-up work: Design basics (colors/status symbols, dark mode) at the start of AP-1.14.

## Approval

| Date       | Status   | By       | Note                                      |
|------------|----------|----------|-------------------------------------------|
| 2026-10-19 | Proposed | Claude   |                                           |
| 2026-10-19 | Accepted | Project owner | confirmed in chat for all ADRs 0001–0011 |
