# ADR 0046: Public Status Pages per Tenant

|                 |                                                             |
|-----------------|-------------------------------------------------------------|
| **Status**      | Accepted                                                    |
| **Date**        | 2026-12-26                                                  |
| **Decider**     | Project owner                                               |
| **References**  | FA-STP-01, FA-TEN-04, Z-K-01, E14, AP-6.1, ADR 0012, ADR 0018, ADR 0029, ADR 0036, ADR 0038 |

## Context

A tenant should be able to show its customers the status of selected services, without sign-in. FA-STP-01 names
monitors, groups, incidents, and a custom domain. The limit "status pages" is already part of the plans (FA-TEN-04).

Status pages are the first way in which a tenant's data leaves **without sign-in**. Today only the
state of the node and the node list are public. Monitor configurations contain targets, internal host names, and error messages
that do not belong outside. In addition, the load rises exactly when something has failed.

## Options

### Question 1: What is published?

**1A Monitor data with hidden fields**

- Pros: Little new code.
- Cons: Every new field is initially public. A forgotten field is a data leak.

**1B Dedicated public types, only explicitly listed information**

- Pros: Nothing becomes public by accident. The tenant assigns a public name for each entry.
- Cons: Own contract and own mapping.

### Question 2: Delivery

**2A Route in the existing SPA (`/status/<slug>`)**

- Pros: One build, existing translations and components.
- Cons: Loads the shell of the admin interface; without JavaScript the page stays empty.

**2B Backend-rendered HTML without JavaScript (`html/template`)**

- Pros: Small, fast, easy to cache, strict CSP (`script-src 'none'`), readable for search engines and
  screen readers.
- Cons: Second rendering technology alongside Angular; translations in the Go code.

### Question 3: Custom domain

**3A Not in the first stage**

- Pros: No certificate or ownership check needed.
- Cons: The page lies under the platform's domain.

**3B Assignment via the `Host` header, TLS at the operator's reverse proxy**

- Pros: Custom domain without ACME in the product.
- Cons: Without proof of ownership, a tenant can register another tenant's domain.

**3C As 3B, with proof via a DNS TXT record**

- Pros: Prevents foreign domains.
- Cons: Additional process and recurring checks.

## Decision

Proposed: **1B, 2B, 3A**, then 3C as a second stage.

**What does 2B bring?** The most important advantage shows during an outage: many visitors load the page at the same time,
often on mobile and with poor connections. 2B then delivers a single finished, briefly cacheable response. 2A
delivers first the application shell, then scripts, then the data. If one of these steps fails, the page remains
empty. In addition comes security: the only page without sign-in executes no scripts and shares no code with the
admin interface. The price is a second, small template with its own translations.

**How do others do it?** Checked on 2026-12-26 against the delivered HTML of one public page each, without
executing JavaScript:

| Product | State already in the HTML? |
|---------|------------------------|
| Atlassian Statuspage (githubstatus.com) | yes |
| Better Stack | yes |
| Instatus | yes |
| cState | yes |
| Uptime Kuma | no, empty page; the data is delivered as a script and rendered in the browser |
| Gatus | no, "Enable JavaScript to view this page" |

All six additionally load scripts for interactive elements. The services specialized in status pages thus deliver the content
pre-rendered, while the self-hosted monitors with a built-in status page rely on their browser application. 2B follows
the first group. Being entirely without scripts is stricter than all pages checked. If that later proves insufficient, a small
script can be added without overturning the decision.

1. **Model.** A status page belongs to a tenant and has a slug, title, description, language (`de`, `en`),
   time zone (IANA name, e.g., `Europe/Berlin`), published yes/no, and ordered groups. Each group contains
   entries with monitor ID and public name. At most 20 groups and 100 entries per page.
2. **Slug** is unique cluster-wide, 3 to 63 characters from `a-z`, `0-9`, and `-`, without `-` at the start or
   end. An unpublished, unknown, or
   belonging-to-a-locked-tenant page returns the same 404 response.
3. **Public information per entry:** name, state and its start, uptime for 24 h, 7 and 30 days, and one bar per
   day for 90 days. A day is a calendar day in the page's time zone, formed from the hourly values.
   The state is mapped to `operational`, `degraded`, `down`, `maintenance` and `unknown`. PENDING
   appears as operational, because the outage is not yet confirmed. Never public: target, type,
   error message, error class, node names, monitor ID, and tenant.
4. **Incidents** appear with start, end, and affected entry, without cause. Free-text notes from the tenant on an
   incident are a later extension.
5. **Delivery** under `GET /status/{slug}` as HTML and `GET /api/v1/public/status/{slug}` as JSON. Both use
   the same public type. A test compares the JSON fields with a fixed list.
6. **Load.** Each voter holds the result in memory for 30 s and computes it only once per page at a time.
   `Cache-Control: public, max-age=30`, plus the rate limit of the public endpoints. The page does not need a quorum
   and shows a note when the data is stale.
7. **Permissions.** Creating and changing as for monitors; publishing only `tenant-admin`. Both are recorded in the audit log.
8. **Data.** Table `status_pages` with the document as JSON; commands `PutStatusPage` and `DeleteStatusPage` in the
   next free command level. When a monitor is deleted, its entries drop out on read. Included in the backup.

**Conditions of the project owner on 2B (2026-12-26):** The in-house build stays small, and the page does not look significantly
worse than a page with JavaScript. It follows that:

- **Effort.** Only `html/template` from the standard library, one template, one CSS file, and texts for two languages.
  No own framework, no new dependency. Model, permissions, cache, and editor incur the same costs with 2A.
- **Appearance.** Colors, spacing, and typography come from the same CSS variables as the SPA, with light and dark
  mode. Day bars, states, and collapsible groups need only HTML and CSS. Fluid live updates are missing;
  instead the page reloads every 60 s.
- **Checkpoint.** Implementation begins with a draft of the finished page, which the project owner approves. If it does not convince, 2A applies.

### Open Questions for the Project Owner

- **F1:** HTML from the backend (proposal 2B) or route in the SPA (2A)?
- **F2:** Custom domain only in the second stage (proposal)?
- **F3:** Should there be pages with a password? Proposal: no; in the first stage only public or unpublished.
- **F4:** Should incidents appear automatically (proposal), or only after approval by the tenant?

### Approved Draft (2026-12-26)

The project owner approved the draft of the page. The checkpoint is thereby met, and 2B applies.

- **Layout.** At the top is the overall state on a surface in the color of the worst state, below it the
  currently affected entries with start and duration. Then follow the groups with day bars and uptime, the legend, and
  the resolved incidents (open for 14 days, older ones collapsed). Disrupted days are taller than undisrupted ones, so that color
  is not the only indicator.
- **Time zone.** Without a script, the server does not know the visitor's time zone. Therefore each page has its own; all times
  name it.
- **Tolerated.** On reload, expanded and collapsed sections return to their initial state. The value of a single
  day appears only on hover. On narrow screens, 45 instead of 90 days are visible.
- **API tokens** may not manage status pages. What becomes public is decided by a signed-in person.
- **CSS.** It is included in the page itself and permitted in the CSP via its hash. This keeps it to one response.

## Consequences

- Positive: The customers of the tenant see the state without an account. The separation of internal and public data is
  enforced by the type system and is tested.
- Negative / risks: New attack surface without sign-in. HTML from tenant texts requires consistent escaping
  (`html/template`, CSP without scripts). If the cluster itself has failed, the status page is gone too; anyone who wants
  to avoid this operates the voters at separate sites.
- Follow-up work: Main agent: public type, publication and tenant check, CSP. Haiku agents: store,
  commands, template, editor in Angular, docs.

## Approval

| Date       | Status   | By     | Note |
|------------|----------|--------|-----------|
| 2026-12-26 | Proposed | Claude |           |
| 2026-12-26 | Accepted | Project owner | in chat; open questions as proposed, 2B with the stated conditions |
| 2026-12-26 | Accepted | Project owner | in chat; draft of the page approved, field "Time zone" added |
