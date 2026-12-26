# Acceptance P3 – HA logic (AP-3.7)

**As of:** 2026-11-17. First measurement on `385dba8`, re-measurement after ADR 0026 on `7e2ba9e` with the verifier from `066dc84`; scenarios in `9437e30`.

**Measurement environment:**
- Apple M4 Pro (laptop), Podman 5.8 rootless in a VM with 4 CPUs and 7.5 GB.
- Harness `test/chaos`, see [p2-cluster.md](p2-cluster.md): 3 voters as containers, network faults via a sidecar with iptables in the network namespace of each voter, fake target and fake ntfy on the host.
- Monitors: HTTP against the fake target, interval 20 s, retries 1, assignment `all`. The limit from NFA-REL-03 is therefore (1 + 1) × 20 s + 30 s = **70 s**.

**Invocation:**

```bash
go run ./test/chaos/cmd/chaos -scenarios as04,as04nb,as05
```

`as04nb` is AS-04 with `ALERT_BUNDLE_WINDOW=0s`.

## Result

| ID | Criterion | Measured | Result |
|----|-----------|----------|--------|
| AS-04 | Partition 2\|1, target fails: majority alerts confirmed, minority "unconfirmed"; after healing, correction or confirmation and identical data | Minority degraded after 17 s (the partition = itself), majority keeps its leader. Per monitor exactly one confirmed DOWN from the majority and one DOWN from the minority with "⚠ unconfirmed – cluster degraded (1/3 nodes)" and its view row; no confirmed DOWN from the minority. After healing: leader on all voters after 2.2 s, minority no longer degraded after 3 s, both unconfirmed alerts assessed after 19 s, no "False alarm", no additional confirmation (the channel already had the confirmed alert), no repeated DOWN, snapshots identical; after restoration of the target, exactly one UP per monitor | met |
| NFA-REL-03 | DOWN alert at the latest (retries + 1) × interval + 30 s after the failure | Before ADR 0026 with bundling: second monitor 75–86 s (above the limit in 3 of 3 runs). After ADR 0026 with bundling (default 30 s), 4 valid runs: every confirmed DOWN after 41–61 s, exactly one per monitor. Without bundling (2 runs): 51–61 s | met (finding 1 fixed) |
| NFA-REL-06 | Loss of quorum: keep measuring, reading, alerting unconfirmed; automatic convergence | see AS-04; convergence came without intervention | met |
| AS-05 | Node with blocked egress: no DOWN alert for targets, system alert "Node unhealthy" | Block only to the target and reference target; cluster traffic free. Node `impaired` after 46 s (reason `reference`), system alert `node_impaired` after 63 s on the system channel; Raft health unchanged, no other node excluded, no leader change; 0 DOWN for the `majority` monitors. After the block was lifted, `ok` again after 2 min 16 s, all-clear after 2 min 32 s; snapshots identical | met (limitation 1) |

## Findings and corrections

1. **Bundling delays the second DOWN beyond the NFA-REL-03 limit.**
   - **Sequence:** the dispatcher sends the first due alert of a channel immediately. It holds back all further alerts that become due within `ALERT_BUNDLE_WINDOW` until the end of the window (ADR 0023). A "bundle" consisting of a single alert is sent as a normal message.
   - **Consequence:** if a second monitor fails a few seconds after the first, its alert arrives up to 30 s later.
   - **Measurement:**
     - Without window, about 41 s lie between the status change (backdated to the start of the first failed round) and delivery: one more round (20 s), then check timeout and reporting deadline of 5 s. This is within the limit.
     - With window, it is 62 s.
   - **Decision:** the project owner decided that DOWN alerts are never held back (ADR 0026). A due DOWN immediately sends everything due for the channel; the window remains, and other events continue to be bundled.
   - **Fixed** in `7e2ba9e`, including for the local dispatcher of degraded mode.
   - **Re-measurement:** every confirmed DOWN arrived within the limit. If two monitors fail in the same cycle, their DOWNs go out as one bundle "2 status changes". This delays nothing.
2. **System channel right after bootstrap:** `POST /api/v1/admin/system-channels` answered with 404 until the leader had created the tenant `_system`. It now returns 503 with `Retry-After` (`385dba8`).
3. **Limit in the scenario too strict:** the first version of AS-05 expected the system alert within 60 s. Per ADR 0022 and 0025, about 30 s of hysteresis plus one assessment round are to be expected. The limit is now 2 min; measured were 63 s and 83 s.
4. **Verifier did not recognize bundles:** after ADR 0026, two runs failed because the verifier recognized alerts only by the title of a single message. It did not count two simultaneous DOWN or UP in one bundle message. In one of these runs, the leader's logs show that all alerts were delivered. The verifier now also reads the lines of bundles (`066dc84`). In the first of these runs, both UPs were missing; the logs had already been deleted there. The cause is presumably the same, but this is not verified.
5. **Found and fixed during P3:**
   - The aggregator of the degraded sender received no monitors (`9e8e996`).
   - A new leader did not wait for reachable peers before the re-assessment (`ae0c905`).
   - A voter that became leader under a new address did not report its address (`7ee828f`).
   - The default webhook did not contain the `system` object (`1fce59f`).

## Limitations

1. **`any` monitor in AS-05:** with the consensus rule `any`, a false DOWN can arise until the node is excluded; accepted per ADR 0022. In an early run it occurred (DOWN after 57 s, exclusion after 68 s, UP 1 s later); in the accepted run it did not. Monitors with `majority` had no DOWN in any run.
2. **Verdict not observed directly:** the verdicts on unconfirmed alerts are checked only indirectly: no "False alarm" in ntfy, and the number of verdicts in the leader log. The harness's API snapshots do not contain `unconfirmed_alerts`. That the table is identical on all voters is checked by the integration test `TestDegradedModeAlertsAndCorrects` via the FSM fingerprints.
3. **Only 2\|1 tested:** a complete loss of quorum (1\|1\|1) with re-assessment of the gap is covered only by the integration test, not by the chaos harness.
4. **Single measurements:** each time comes from a single run. AS-04 ran three times with bundling and twice without bundling before ADR 0026, and seven times afterward (of which four were evaluable with the corrected verifier or with individual messages; all met). AS-05 ran twice.
6. **AS-05 counts system alerts only by title:** a system alert in a bundle message would not be recognized there. In the runs, each system alert arrived individually.
5. **Only Podman checked:** Docker is wired into the harness but not tested.
