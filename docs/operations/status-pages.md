# Public status pages

The basis is [ADR 0046](../adr/0046-public-status-pages.md) (FA-STP-01). A status page shows, without login, how selected monitors of a tenant are doing. Status pages are only available once all voters can run command level 16 and the cluster has reached this level.

## 1. Create and publish

Under **Status pages**, you set the title, address (slug), description, language, and time zone. Then you add groups and, within each group, monitors with a **public name**. A new page is a draft and is not reachable.

| Action | Role |
|--------|-------|
| View | all roles of the tenant |
| Create, change, delete | `tenant-editor`, `tenant-admin` |
| Publish, withdraw | `tenant-admin` |

- A `tenant-editor` may also change a **page that is already published**. The change becomes public within 30 seconds.
- API tokens have no access to managing status pages.
- All changes appear in the audit log.
- The slug is unique across the whole cluster. If it is taken, including by another tenant, the server answers with 409.
- Deleting or renaming a published status page releases its slug immediately, so another tenant can register that public address right away. Slug tombstones or a cooldown window are proposed in [ADR 0049](../adr/0049-security-audit-hardening.md) (audit #120).
- Limits: 20 groups and 100 entries per page. The number of pages is limited by the tenant's plan.

## 2. What is public

Public are the title, description, groups, the public names, the state and its start, the uptime for 24 hours, 7 and 30 days, a bar per day for 90 days, and the start and end of incidents.

Never public are the internal name of the monitor, target, type, error message, node names, IDs, and the tenant.

A draft, an unknown address, and the page of a suspended tenant all return the same 404 response.

## 3. Addresses

| Address | Content |
|---------|---------|
| `/status/<slug>` | finished HTML page without JavaScript, reloads every minute |
| `/api/v1/public/status/<slug>` | the same information as JSON |

Every voter serves both addresses, even without quorum. If its state is outdated, a notice appears on the page.

## 4. Reverse proxy

- The proxy must forward `/status/` and `/api/v1/public/status/` to the voters. If it forwards everything, as in the example in [compose.md](compose.md), nothing needs to be done.
- An **external frontend host** ([frontend.md](frontend.md)) does not serve status pages. The public address always belongs to a voter.
- If the page is to survive the failure of a voter, the proxy or DNS must fail over to another voter. If the whole cluster fails, the status page is gone too.
- A separate domain per page does not exist yet (second stage in the ADR).

## 5. Load and caching

- Each voter keeps a page in memory for 30 seconds and sends `Cache-Control: public, max-age=30`. A CDN or proxy may cache it for that long.
- Withdrawing, deleting, and suspending the tenant take effect on the voter immediately. A cache in front and the browser may still show the page for up to 30 seconds.
- A deleted monitor may remain visible for up to 30 seconds.
- 100 requests per second per client IP are allowed, briefly 500. Behind a reverse proxy, the voter sees only the proxy's address. **All visitors then share this limit.** With many visitors, the proxy should cache the page for 30 seconds.
