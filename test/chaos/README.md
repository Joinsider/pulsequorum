# Chaos test harness (AP-2.9)

The harness starts Pulsequorum voters as containers, adds voters and
removes them, injects network faults and checks the behavior against the
requirements specification. It is the basis for scenario AS-02 and the following.
The acceptance scenarios run on real containers; the unit tests
do not need a container runtime.

## Prerequisites

- **podman** (rootless, version 5.x tested) or **docker**. The driver
  chooses `podman` if it is on the `PATH`, otherwise `docker`.
- For podman on macOS: the machine must be running (`podman machine start`).
  The driver checks this with `podman version` and aborts otherwise.
- Go, as in the repository (`go.mod`).
- Free host ports: `port-base+1` to `port-base+Voter` (default
  18101 to 18103), `fake-listen-base` and `fake-listen-base+1` (default
  18950 and 18951).

### Notes on rootless podman

Tested with podman 5.8 on macOS (`podman machine`, applehv, kernel 6.18):

- The voters reach the host at `host.containers.internal`. This is the
  default for podman; docker uses `host.docker.internal` instead,
  with `--add-host host.docker.internal:host-gateway`. **Docker was not
  tested.**
- The fault sidecars run with `--network container:<voter>` and
  `--cap-add NET_ADMIN`. In rootless podman, `iptables` and
  `tc netem` work in this network namespace setup (verified).
- The data volume `/data` is set to `65532:65532` once as root in the container
  before the first start (`chown`), because new volumes belong to the user
  who creates the volume. On podman the volume was writable for user 65532 even without `chown`; the step is meant for docker, where
  new volumes belong to root.
- The join token is created as a file with mode 0644 in a 0700 directory and
  mounted read-only as a single file only. This lets user 65532 read it
  without the directory being readable.
- **netem does not affect host traffic.** A delay on `eth0` of a voter
  changes only traffic between containers (Raft, anti-entropy). The HTTP API
  via the published port (`127.0.0.1:<port>`) is not delayed in the test
  (measured: 200 ms configured, host response about 1 ms). The self-test
  therefore measures the latency between voter 1 and voter 2 and reports
  the host measurement only as information.
- The kernel module `sch_netem` is present in the Podman machine (kernel 6.18, module found in the module directory); `tc netem` worked with it.

## Invocation

From the repository root:

```bash
# all scenarios
go run ./test/chaos/cmd/chaos -report /tmp/chaos.md

# AS-02 only
go run ./test/chaos/cmd/chaos -scenarios as02

# list of scenarios
go run ./test/chaos/cmd/chaos -list
```

The driver builds the images if needed: `pulsequorum:chaos` from the
`Dockerfile` (with `--build-arg VERSION=<-version>`) and `uc-chaos-netem:latest`
from `test/chaos/netem`. The first run takes several minutes
(frontend build in the Dockerfile).

The output is a Markdown table with the columns step, expected,
measured and result. The exit status is 1 if a step fails.
Secrets (admin password, setup token, join token) are never printed.

### Flags

| Flag | Default | Meaning |
|------|---------|---------|
| `-runtime` | `podman` if available, otherwise `docker` | Container runtime (`podman` or `docker`) |
| `-prefix` | `ucchaos` | Prefix of all containers, volumes and the network |
| `-image` | `pulsequorum:chaos` | Voter image |
| `-build` | `auto` | `auto` (only if missing), `always`, `never` |
| `-version` | `chaos` | Value of `VERSION` during the image build |
| `-voters` | `3` | Voter slots per scenario (1 to 5) |
| `-port-base` | `18100` | Voter *i* publishes HTTP on `127.0.0.1:port-base+i` |
| `-fake-listen-base` | `18950` | Port of the fake ntfy; the fake target uses the next port |
| `-interval` | `20s` | Monitor interval of the scenarios (20 s to 24 h) |
| `-callback-host` | per runtime | Name under which containers reach the host |
| `-scenarios` | `all` | Comma-separated IDs or `all` |
| `-keep` | off | Keep containers, volumes, network and temp directory after the run |
| `-report` | empty | Also write the Markdown report to this file |
| `-list` | off | Show the scenarios and exit |

### Parallel runs

Two runs on the same machine need their own `-prefix`, and their own
`-port-base` and `-fake-listen-base` ranges. A start cleans up all objects
with its own prefix, including from an earlier run (`Purge`). Other
prefixes remain untouched, even if they begin with the same text.

## Scenarios

| ID | Source | Content |
|----|--------|---------|
| `as02` | `cmd/chaos/as02.go` | AS-02: voter 1 with five HTTP monitors, voters 2 and 3 join. Checks: three voters, one leader, no warnings; no gap > 2 × interval in voter 1's own heartbeats during the joins; heartbeats of all three producers on every voter after about two intervals; identical data (snapshots); write access via voter 3 to voters 1 and 2 within 5 s. |
| `as03` | `cmd/chaos/as03.go` | AS-03: target fails, the leader is terminated by SIGKILL shortly before the due DOWN alert. Checks: new leader < 10 s, exactly one DOWN and one UP per monitor, rejoin of the terminated voter, identical data; second failover of the new leader. Also with `-voters 5`. |
| `minority` | `cmd/chaos/minority.go` | NFA-REL-01/04/05: confirmed writes via a follower, then a minority fails. Checks: reads and writes via all survivors, no heartbeat gap > 2 × interval, after the restart all confirmed changes and all heartbeats of the failed node that a survivor already had. |
| `partition` | `cmd/chaos/partition.go` | Partition 2\|1 with isolated leader. Checks: new leader of the majority < 10 s, writes via the majority, writes via the minority 503 and never confirmed, reads on the minority (stale), after healing identical data and no repeated DOWN alert. Confirmed/unconfirmed alerts of the minority follow with AS-04 (P3). |
| `latency` | `cmd/chaos/latency.go` | NFA-REL-02: 100 ms ± 10 ms latency between all voters, two leader failures. Checks: new leader < 10 s, writes under latency. |
| `as09` | `cmd/chaos/as09.go` | AS-09: image *n* from `-from-ref` (default `HEAD`) via `git worktree`, image *n+1* from the working tree. Rolling update, followers first, leader last, with failure of the target in between. Checks: no gap > 2 × interval on the running voters, exactly one DOWN and one UP per monitor, afterwards all voters on *n+1*, identical data. |
| `replace` | `cmd/chaos/replace.go` | FA-CLU-08 "replace node" and delete data directory: join under the same address is rejected (old node ID in the log), removal via a follower, rejoin with new node ID, a copy of the old data directory remains locked out. |
| `recovery` | `cmd/chaos/recovery.go` | Runbook `docs/operations/recovery.md`: loss of quorum (2 of 3), `admin raft-info`, `admin recover` (dry run, `--yes`), lock-out of the old members, rejoin of two fresh voters, an outdated copy does not interfere, `admin reset-password`. |
| `selftest` | `cmd/chaos/selftest.go` | Checks the fault tools: `Isolate` (voter 1 can no longer reach voter 3, replication from voter 3 breaks off), `Heal` (connection and replication return), `Latency` (requests from voter 1 to voter 2 become at least 150 ms slower), `ClearLatency`. |

New scenarios: create a file in the package `cmd/chaos` that registers
itself in `init` with `register(Scenario{ID, Label, Title, Run})`. The ID is
unique; duplicate IDs cause a panic at startup.

## Structure

```
test/chaos/
  netem/Containerfile     Sidecar with iptables and iproute2 (tc)
  harness/                Container lifecycle, faults, observation, reports
  cmd/chaos/              Driver, scenario registry, scenarios
test/internal/fake/       ntfy recorder, HTTP target with hit counters
test/internal/ucapi/      REST client of the admin API
```

- **Runtime** (`harness/runtime.go`) encapsulates the CLI. Each call has
  a context and a timeout; errors contain the command and a shortened error output.
- **Cluster** (`harness/cluster.go`): per voter *i* one container
  `<prefix>-v<i>`, one volume `<prefix>-v<i>-data`, one sidecar
  `<prefix>-v<i>-netem` and one shared network `<prefix>-net`.
  - `Bootstrap`: voter 1 starts alone, the setup token is read from the log,
    the admin gets a random password (in memory only).
  - `Join(i)`: create a join token at the leader, write it to the temp file,
    start voter *i* with `CLUSTER_JOIN`, wait for health and
    membership as a voter. The token file is deleted afterwards.
  - `Start`, `Stop`, `Kill`, `Restart`, `Remove`, `WipeData`, `RemoveMember`.
    `Start` always creates the container anew from the same volume, because a
    join container still has the token mount whose file is gone. The
    sidecar is recreated on every restart of the voter.
  - `Teardown`: removes everything of the prefix and the temp directory,
    also on errors (except with `-keep`).
- **Faults** (`harness/faults.go`) run in the sidecar of the same voter:
  - `Isolate` / `IsolateOneWay` / `Heal`: `iptables -I INPUT|OUTPUT -s|-d <IP> -j DROP`
    for the IPs of the other running voters; `Heal` flushes INPUT and OUTPUT.
    The host still reaches the published port, because this traffic
    does not come from another voter.
  - `Latency` / `ClearLatency`: `tc qdisc replace dev eth0 root netem delay … loss …`.
  - `Reachable`: TCP connection from the sidecar of one voter to another
    (`nc -z`); `TimeHTTP`: measured duration of a request between containers.
- **Observation** (`harness/observe.go`, `snapshot.go`, `gaps.go`):
  - `Leader` / `LeaderOf` / `WaitLeader`: the leader counts only if all
    reachable voters agree.
  - `Snapshot`: normalized view of monitors, channels, maintenance windows,
    users and members. Volatile fields (status, timestamp of the check,
    last login, replication metrics) are omitted, so that identical data yields
    identical snapshots. `CompareSnapshots` lists the differences.
  - `HeartbeatGap` / `MaxGap`: largest gap between heartbeats of one producer
    within a window. A window without heartbeats yields
    its length.
- **Report** (`harness/report.go`): Markdown per scenario, with an overall verdict.

## Limits

- **No clock skew.** Containers share the host's clock. Clock offset
  is not tested; see ADR 0020 (measurement of the clock offset and skew tests).
- **netem applies only between containers** (see above). Latency to clients or
  to the host cannot be tested with this setup.
- **ICMP** is not available in the containers (warning in the voter's log,
  `docs/operations/icmp.md`). The scenarios use only HTTP monitors.
- **One run per prefix.** The same prefix must not run in parallel.
- **Docker** is built in, but not tested.
- **Image state.** The voter image is built from the current working directory,
  including uncommitted changes. For reproducible runs, commit the
  repository beforehand or use a finished image with `-build never`.

## Known product problems (findings from the runs)

- **Signing key missing after join.** A voter starts its HTTP server
  and the login before its Raft state is replicated. At startup
  `cmd/pulsequorum/main.go` creates the signing key once; if no data key is there yet
  (`no active data key`), it is never created again.
  Every login on this voter then answers with HTTP 500
  (`no signing key available`, `internal/auth/local.go`). In the runs
  this affected voter 2 or 3 in most, but not all, runs.
  AS-02 detects this and restarts the affected voter. The restart
  appears in the report as an INFO step. This is a workaround; the error lies
  in the product.
- **Setup token on joining nodes.** A joining voter logs a setup token,
  because before replication it does not see any user yet. This is misleading,
  because the cluster has users.
</content>
