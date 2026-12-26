# ADR 0020: Measuring and Testing Clock Skew Between Nodes

|                 |                                                                                                                                            |
|-----------------|--------------------------------------------------------------------------------------------------------------------------------------------|
| **Status**      | Accepted                                                                                                                                   |
| **Date**        | 2026-11-15                                                                                                                                 |
| **Decider**     | Project owner                                                                                                                                   |
| **References**  | Requirements specification 13.1 (cluster/chaos), FA-PKI-03, FA-OBS-01, FA-UPT-02, ch. 3 (NTP mandatory), ch. 9 cluster view, PF-11, ADR 0012, AP-2.9 |

## Context

The test strategy (requirements specification 13.1) requires chaos tests with 3/5 voters in Docker, including, among others,
**clock skew**. While designing the harness for AP-2.9, the following became apparent:

- **Containers share the wall clock of the host kernel.** Linux time namespaces exist only for `CLOCK_MONOTONIC` and
  `CLOCK_BOOTTIME`, not for `CLOCK_REALTIME`. A single container therefore cannot be shifted.
- **libfaketime has no effect.** The binary is built statically (`CGO_ENABLED=0`, distroless). Go reads the clock via the vDSO
  or a system call, not via libc.
- **Wall-clock dependent in the code** are, among others:
    - the validity of the node certificates (`NotBefore` backdated by 5 min, FA-PKI-03);
    - JWTs (30 s tolerance), which every node checks, even if another node issued them;
    - `IssuedAtMs` of the Raft commands (set by the leader, the FSM adopts it);
    - timestamps of the heartbeats (set by the producer, FA-UPT-02);
    - maintenance windows (leader);
    - the replication position.

  Raft itself uses monotonic time.
- **The clock offset is not measured so far.** The concept (“Nodes exchange their clock time; warning in the UI at > 2 s
  deviation”), the cluster view (requirements specification ch. 9) and the system alert in FA-OBS-01 do, however, presuppose
  it. The admin UI from AP-2.8 therefore does not yet show it.

The other chaos scenarios are not affected by this: node kill, partition, latency, deleting the data directory and rolling
update work with Compose. They are pure test code and are implemented in AP-2.9 without an ADR.

## Options

### Option A: Test clock skew in-process, measure the deviation in operation

- Components with a wall clock receive their clock as `func() time.Time` via constructors and `clusterhost.Options.Clock`.
  These are the remaining direct `time.Now()` calls outside the checker latency measurement.
- An integration test in `internal/clusterhost` starts 3 voters in the same process, each with its own shifted clock.
- In operation, `GetStatus` additionally returns the wall clock of the node queried. The leader computes the deviation of
  each node from this (midpoint of the round trip, NTP-like) and outputs it in the node list of the admin API. The admin UI
  displays it and warns from 2 s.
- Pros:
    - Runs everywhere, including in CI; deterministic and fast.
    - No test interface in the product binary: no environment variable, no build tag.
    - The measurement fulfills the open requirement from the concept and requirements specification.
- Cons:
    - No test across real network and TLS stacks with the real kernel clock.
    - Libraries such as `crypto/tls` and gRPC read the clock themselves. For this, the test sets the clock in the verifier via
      the existing callbacks (`tls.Config.Time` or `pki.Verifier`).
    - The rework touches many constructors without changing behavior.

### Option B: Environment variable for a clock offset, only in a chaos build (`-tags chaos`)

- Pros: Real test in the container together with the other chaos scenarios.
- Cons:
    - Test code in the product source and a second image.
    - Libraries that read the clock themselves still do not see the offset. The test thus pretends a coverage it does not have.
    - A global clock remains necessary, contradicting “no global state”.

### Option C: A separate VM per voter with a shifted clock (e.g., one Podman machine each, NTP off)

- Pros: Fully realistic.
- Cons:
    - Heavy, slow and platform-dependent.
    - Hardly feasible in CI.
    - Poorly reproducible.

## Decision

Option A is proposed.

**1. Clock as a dependency**

- `clusterhost.Options.Clock func() time.Time` (default `time.Now`) is passed through to all components that use the wall
  clock for decisions:
    - PKI issuance and verification;
    - JWT, tickets and rate limiting;
    - `IssuedAtMs`;
    - scheduler timestamps and heartbeat writer;
    - maintenance;
    - node health;
    - replication;
    - uptime jobs.
- Latency measurements of the checkers remain with `time.Now()`/`time.Since`. They measure durations with monotonic time.

**2. Measuring the clock offset**

- `GetStatusResponse` receives `wall_clock_unix_ms` (new field, backward compatible).
- The leader queries the status anyway for promotion and replication display. It estimates the deviation as
  `remote − (t0 + t1)/2` and discards measurements with a round-trip time over 1 s.
- The node list of the admin API receives `clockOffsetMs` (optional; the leader itself has 0).
- The admin UI shows the value and warns from 2 s (concept, FA-OBS-01).
- The corresponding system alert follows with AP-3.6.

**3. Test**

- Integration test in `internal/clusterhost` with 3 voters and the following clocks:
    - node B shifted by +90 s, node C shifted by −90 s;
    - then C shifted by +6 min.
- Expected:
    - The cluster forms or remains intact; writing via every node works.
    - An access token issued on A is accepted on B only within the documented tolerance.
    - The admin API shows the deviations with ±1 s accuracy.
    - At 6 min offset, new certificates from C are expected to fail at `NotBefore`. The test records the error message.
- The results go into the operations documentation as tolerance values: NTP is mandatory, and it is described what happens
  from which offset onward.

## Consequences

- **Positive:**
    - Clock skew is tested reproducibly, without test interfaces in the binary.
    - The required display of the clock offset is added and creates the basis for the system alert (AP-3.6).
- **Negative / risks:**
    - Deviation from requirements specification 13.1: clock skew does not run in the container chaos test, but as an
      integration test.
    - Clock errors that act only in libraries outside the injected paths remain untested.
    - Many constructors change, which can cause conflicts with parallel work.
- **Follow-up work:**
    - Refine requirements specification 13.1 (clock skew → integration test, ADR 0020).
    - System alert “clock deviation > 2 s” in AP-3.6.

## Approval

| Date       | Status   | By       | Note              |
|------------|----------|----------|-------------------|
| 2026-11-15 | Proposed | Claude   |                   |
| 2026-11-15 | Accepted | Project owner | confirmed in chat |
