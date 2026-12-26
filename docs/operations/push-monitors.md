# Push monitors

With a push monitor, the monitored system reports in by itself, for example a cron job after a backup. If the report ("ping") stays out, the monitor goes to DOWN (ADR 0045).

## Setup

1. Create a monitor of type "Push":
   - **Expected interval:** longest time between two pings, 30 seconds to 31 days. For a daily job, 86400.
   - **Grace period:** additional time before a missing ping counts. It should cover the job's runtime and fluctuations.
   - The **check interval** only determines how often the cluster looks.
2. On the detail page, choose "Create push URL" and copy the URL. It is shown only once.
3. Add the call to the end of the job.

Until the first ping, the monitor stays on PENDING and triggers no alert.

## Sending

```bash
backup.sh && curl -fsS --retry 3 "https://pulsequorum.example.com/api/v1/push/<token>"
```

`GET` and `POST` are equivalent. Optional parameters:

| Parameter | Meaning |
|-----------|---------|
| `status` | `up` (default) or `down`, to report a failure immediately |
| `msg` | short message, at most 250 characters |

Report success and failure:

```bash
if backup.sh; then status=up; else status=down; fi
curl -fsS --retry 3 "https://pulsequorum.example.com/api/v1/push/<token>?status=$status"
```

| Response | Meaning |
|---------|-----------|
| 204 | stored |
| 202 | accepted; it is stored as soon as the cluster has quorum again |
| 400 | `status` is neither `up` nor `down` |
| 404 | token unknown or replaced, monitor deleted, or tenant suspended |
| 429 | too many calls from this address |

## Security

- The URL is a secret. Anyone who knows it can send pings for this monitor, but cannot read anything.
- Pulsequorum stores only the hash of the token and does not write the URL to its logs. An upstream reverse proxy usually logs the path `/api/v1/push/…`; exclude that access log or shorten it there.
- If the URL has become known: "Replace push URL". The old one stops working immediately.

## Behavior during cluster disruptions

- **Leader election or brief loss of quorum:** the voter addressed remembers the ping and answers with 202. If this voter restarts before quorum returns, the ping is lost.
- **Voters without a leader** do not evaluate push monitors and therefore report no DOWN.
- **The whole cluster is unreachable:** pings during this time are missing. If the deadline expires in the meantime, the monitor goes to DOWN afterward, until the next ping arrives. `--retry` bridges short outages.
- **After a restore,** the tokens and the last ping from the backup apply.

## Probes and rolling update

Push monitors run only on voters. An assignment to probes has no effect. They can be created only after all voters run a version with command level 14.
