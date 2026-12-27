# Acceptance P2 – Cluster (AP-2.9)

**As of:** 2026-11-15, commits `1137552`, `3229537`, `ae926d8` (harness and scenarios), `baa3825` (signing key fix) and `b5ecb9e` (clock skew, ADR 0020).

**Measurement environment:**
- Apple M4 Pro (laptop), Podman 5.8 rootless in a VM with 4 CPUs and 7.5 GB.
- Voters as containers in the same Podman network; network faults via a sidecar in the network namespace of each voter (iptables, `tc netem`).
- Monitors: HTTP against a fake target on the host, interval 20 s, retries 1, assignment `all`; notification via a fake ntfy server.

**Tool:** `test/chaos` (README there). Clock skew does not run in the container, but as the integration test `internal/clusterhost/skew_test.go` (ADR 0020).

## Result

| ID | Criterion | Measured | Result |
|----|-----------|----------|--------|
| AS-02 | Two voters join: 3 voters, no interruption, identical data | 3 voters, one leader, no warnings; largest gap in heartbeats of voter 1 during the joins 20 s (limit 40 s); heartbeats of all 3 producers on every voter; snapshots identical; write via voter 3 visible on voters 1 and 2 | met |
| AS-03 | Hard-stop the leader: new leader < 10 s, no duplicate or lost alert | SIGKILL shortly before the due DOWN: election 1.5 s (3 voters) and 1.8 s (5 voters); exactly one DOWN and one UP per monitor; second failover 2.1 s and 1.6 s without further alerts; snapshots identical after rejoin | met |
| AS-09 | Rolling update of all voters: no interruption of checks and alerts | *n* from `HEAD`, *n+1* from the working tree, order 2, 3, 1; update 2 min 20 s; largest gap on running voters 20 s (limit 40 s); target failure during the update: exactly one DOWN and one UP per monitor; afterward all voters on *n+1*, command version 2 before and after, snapshots identical | met (limitation 1) |
| NFA-REL-01 | ⌊(n−1)/2⌋ failures without loss of checks, alerts, read or write access | One follower of 3 stopped: create, change, delete via the survivors 2–132 ms; largest heartbeat gap 20 s; alerts see AS-03 | met |
| NFA-REL-02 | New leader < 10 s at ≤ 100 ms latency | 100 ms ± 10 ms between all voters: 3.6 s and 5.2 s; partition 2\|1: 4.1 s | met |
| NFA-REL-04 | No loss of confirmed changes when a minority fails | All changes confirmed before the failure (monitor, maintenance window) present on all voters after the restart; write via the isolated minority: 503; after healing, present nowhere | met |
| NFA-REL-05 | No loss of heartbeats received by a survivor | All 12 heartbeats of the stopped node that the survivors had before the failure, afterward on all voters | met |
| FA-CLU-08 | Replace nodes; runbook in the chaos test | Join under an occupied address rejected (log: `address is already used by node <old ID>`); removal via a follower; rejoin with new node ID in 3 s; old copy of the data directory remains locked out (`bad certificate`). Quorum-loss runbook complete: `raft-info` selects the node with index 32 instead of 31, `recover`, revocation of the old members after 2 s, two rejoins, stale copy does not interfere, `reset-password` | met |
| ADR 0020 | Clock skew | Integration test with 0 s, +90 s, −90 s: cluster forms, writes via every node; measured deviation 90,000 ms and −89,999 ms respectively (required ±1 s). With +6 min, existing connections continue; a certificate is rejected as long as the verifier's clock is more than 5 min behind the issuer's; JWT tolerance ±30 s | met (limits in `docs/operations/cluster.md`, section on time) |

## Findings and corrections during acceptance

1. **Newly joined voters without signing key:**
   - **Symptom:** a voter that had not caught up at startup found no key for access tokens. Every login on it ended with 500 until the hourly maintenance. In addition, it issued a setup token. The FSM would have rejected that token, but it was misleading.
   - **Frequency:** in 3 of 4 AS-02 runs.
   - **Fixed** (`baa3825`):
     - Only the leader creates keys and the setup token.
     - A login without a key reloads.
     - Maintenance retries every 5 s as long as no key is loaded.
   - **Retest:** AS-02 without restart workaround; login on voters 2 and 3 succeeds immediately.
2. **Removal via follower** (fixed in AP-2.8): without forwarding to the leader, replacing a node via the UI would only have been possible on the leader. The replace run removes via a follower.
3. **Docs:**
   - **`upgradePending`:** the operations docs claimed `upgradePending: true` for every update. Per ADR 0018, this applies only when command versions differ. Corrected in `c3dc807`.
   - **Login without quorum:** that a login without quorum ends with 503 is now documented in the recovery runbook.

## Limitations

1. **AS-09 with the same command version:** *n* and *n+1* differ only in the software version, because there is not yet a release with a new command version. Raising the command version during an update is covered by the integration test `TestRollingUpdate` (AP-2.6). The upgrade test *n → n+1* across real releases follows with the release pipeline.
2. **Latency only between containers:** latency and partitions affect only traffic between the containers. Rootless Podman routes host access to published ports past `netem`.
3. **Minority alerts:** in the partition, the number of DOWN alerts cannot be attributed to the majority or minority. What was verified is that no DOWN is repeated after healing. Confirmed and unconfirmed alerts of the minority belong to AS-04 (P3).
4. **Heartbeat gaps at the boundary:** a missed heartbeat cycle reaches the limit of 2 × interval. In an early AS-09 run with a shorter measurement window, a gap during the leader restart was exactly 40 s.
5. **Only Podman checked:** Docker is wired into the harness but not verified.
6. **Single measurements:** each election time is one measurement per run. The highest value was 5.2 s under latency.
