# ADR 0006: Inter-node communication, mTLS and heartbeat replication

|                 |                                                                                    |
|-----------------|------------------------------------------------------------------------------------|
| **Status**      | Accepted                                                                           |
| **Date**        | 2026-10-19                                                                         |
| **Decider**     | Project owner                                                                           |
| **References**  | FA-PKI-01..06, FA-REP-01..06, FA-CLU-05, FA-PRB-01..04, PF-10..12, PF-30, O-02, E9 |

## Context

Raft, write forwarding, heartbeat replication and the probe gateway run over the cluster port, all with mTLS via a
cluster-internal CA. Probes sit behind NAT and hold long-lived streams. Heartbeat keys must survive data loss or
reinstallation of a node.

## Options (transport)

### Option A: One port (9443), TLS listener with ALPN multiplexing

- ALPN `uc-raft/1` → hashicorp/raft `NetworkTransport` via its own `StreamLayer`; ALPN `h2` → gRPC (replication,
  forwarding, join, probes).
- Pros: One port in firewall/Compose, shared TLS configuration, Raft uses its proven transport.
- Cons: Some code for the listener mux.

### Option B: Two ports (Raft TCP + gRPC)

- Pros: Simplest.
- Cons: More ports to open, duplicate TLS configuration; the concept names only one cluster port.

### Option C: Raft over gRPC (`Jille/raft-grpc-transport` or similar)

- Pros: One protocol.
- Cons: Third-party project with a small user base on the most critical path.

## Decision

**Option A.**

**PKI and join**

- The CA (ECDSA P-256) is created at bootstrap; the CA key is stored encrypted (ADR 0011) in the Raft state so that every
  leader can issue certificates.
- Join token format: `uc1.<token-id>.<secret>.<sha256(CA-SPKI)>`; on the server only `hash(secret)` is stored,
  single use, TTL (default 1 h), role and optionally tenant. The joining node checks the CA fingerprint before sending
  its CSR.
- Leaf certificates: 90 days, `NotBefore` −5 min, renewal at 2/3 of the lifetime, issued via `GetCertificate`/
  `GetClientCertificate`; connections have `MaxConnectionAge` 1 h.
- Revocation list (serials of removed nodes) in the Raft state, checked in `VerifyPeerCertificate`.

**Replication**

- Heartbeat key `(node_id, incarnation, seq)`. Incarnation = random ID, new when the data directory is empty.
- `ReplicationService.StreamHeartbeats`: push stream per peer with a bounded buffer; if the buffer is full, the stream
  is closed and the peer catches up via anti-entropy (no blocking of the checks).
- Anti-entropy every 30 s and after reconnect: `GetWatermarks` → `FetchRange(node, incarnation, after_seq, limit=5000)`.
- Inserts are idempotent (`ON CONFLICT DO NOTHING`), in batches.
- The connected voter accepts probe heartbeats, stores them and forwards them like its own.

**gRPC parameters**

- Client keepalive 30 s (probes) or 15 s (voters), server `MinTime` 10 s, `PermitWithoutStream=true`.
- Reconnect with exponential backoff (base 1 s, max. 30 s) and jitter.

**Write forwarding**

- Followers forward write commands to the leader via gRPC `ClusterService.Apply`; the client's request ID is
  retained (ADR 0005).

## Consequences

- Positive: One port, mTLS throughout, robust replication without conflicts, probes NAT-capable.
- Negative: Own code for the ALPN mux, PKI workflow and anti-entropy – mitigated by the Raft spike (AP-0.14) and chaos
  tests.
- Follow-up work: Protobuf definitions (AP-0.13), CA rotation runbook (P5).

## Approval

| Date       | Status   | By       | Note                                      |
|------------|----------|----------|-------------------------------------------|
| 2026-10-19 | Proposed | Claude   |                                           |
| 2026-10-19 | Accepted | Project owner | confirmed in chat for all ADRs 0001–0011 |
