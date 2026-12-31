# Expanding and shrinking a cluster

This document describes how voters are added to a running cluster, removed, and replaced (requirements specification FA-CLU-03, FA-CLU-08, FA-CLU-10, FA-PKI-02 to FA-PKI-04). The details match `internal/membership`, `internal/clusterhost`, `internal/clusterpki`, `internal/pki`, and `internal/config`. The basic configuration of a single node is described in [compose.md](compose.md).

## Overview

- Each voter opens a cluster port (`CLUSTER_ADDR`, default `:9443`). Raft and the internal gRPC service run over it, each with mutual TLS authentication (mTLS). The port is only meant for cluster communication; the UI and the API run on `HTTP_ADDR` (default `:8080`).
- The certificate authority (CA) belongs to the cluster. It is created when the first voter starts for the first time and is distributed via the replicated state. Each node receives its own certificate with role and node ID.
- Every voter accepts write API requests. A follower forwards them to the leader via the cluster port and only responds once the change has also arrived at it. A load balancer may therefore distribute requests across any voters. If a follower has not heard from the leader for longer than two heartbeat timeouts, or if forwarding does not succeed within 3 s, it responds with HTTP 503 and `Retry-After`. If the response is "Result Unknown", the change may nevertheless have been applied; a retry with the same `Idempotency-Key` does not create anything twice.
- Measurement results (heartbeats) do not go through Raft. Each voter sends its results directly to the other voters and, every 30 s, reconciles with each voter what it is missing. After a network partition, a voter therefore fetches what it has missed on its own. Hourly evaluations and the compaction of old raw data wait until all voters have reconciled, but for at most one hour. The node list of the admin API shows, for each node, the replication lag (`replicationLagMs`) and the last error (`replicationError`) from the point of view of the node answering the request.
- Which node checks a monitor is determined by its assignment: `all` (all voters), `count: k` (k voters, distributed automatically), or `nodes` (the named voters). ICMP monitors are only assigned to voters whose ICMP self-test succeeded at startup. If the leader does not reach a voter for 10 s, that voter is considered unhealthy, and its `count` monitors are taken over by other voters, usually within 15 s. If it responds again for 10 s, it gets them back. The node list of the admin API shows capabilities and health for each node. During an update, voters of different versions run together (see [Updating the cluster (rolling update)](#updating-the-cluster-rolling-update)).
- `CLUSTER_ADVERTISE` is the address under which the other nodes reach this node. It is stored as the Raft server address and must be specified as `host:port` with a **stable DNS name**. The default is `<NODE_NAME>:<port from CLUSTER_ADDR>`. Planning should not rely on IP addresses, because these can change with containers and VPSs.

## Adding a voter

1. **Create a join token.** A platform administrator creates the token: REST `POST /api/v1/admin/join-tokens` with the role `voter`.
   - The token is only shown at creation (response with `Cache-Control: no-store`). The cluster only stores a hash of the secret; it cannot be retrieved again later.
   - By default it is valid for 1 hour, at most 24 hours.
   - It is single-use: after the first successful join, it is consumed.
   - Open tokens can be listed with `GET /api/v1/admin/join-tokens` and revoked with `DELETE /api/v1/admin/join-tokens/{tokenId}`, or on a voter with `pulsequorum admin join-tokens list` and `pulsequorum admin join-tokens revoke <id>` (`--all` revokes every open token). Revoke a token that is no longer needed or was sent to the wrong place. A used token cannot be revoked; remove the node instead.
   - The token contains the fingerprint of the cluster CA. The new node checks this before it sends any data, and trusts only a CA with this fingerprint.

2. **Start the new node** with the address of an existing voter and the token:
   - `CLUSTER_JOIN=<host:port of an existing voter>` (multiple addresses separated by commas; empty entries are ignored)
   - `JOIN_TOKEN_FILE=<path>` (preferred, so the token is not in the process environment) or `JOIN_TOKEN=<token>`. Setting both is an error.
   - `CLUSTER_ADVERTISE=<stable DNS name>:<port>` and its own `DATA_DIR` without Raft state.

   A node with `CLUSTER_JOIN` and without existing Raft state joins and does not bootstrap its own cluster. A node with Raft state or a certificate does not join again; `CLUSTER_JOIN` is then ignored.

3. **Admission.** The leader first admits the node as a non-voter. As soon as the node has applied its own configuration entry and is at most 100 entries behind the leader's log, the leader automatically promotes it to voter. The log shows the messages `node added as nonvoter` and `nonvoter promoted to voter` for this.
   - If the node remains a non-voter for 10 minutes, the leader writes `node did not catch up and stays a nonvoter` to the log. Promotion is then no longer attempted until a leadership change occurs. Check the cause (network, address, resources) and restart the node or let the leader change.
   - Temporary errors (such as no leader or a network error) are retried with increasing pauses (up to 30 seconds) until the join succeeds or the process ends. Final rejections (invalid token, address in use, wrong role) abort the join immediately.

4. **Master key.** There are two cases:
   - **Without `MASTER_KEY` and `MASTER_KEY_FILE`:** The cluster generated its key in `DATA_DIR/master.key` at first start. This key is handed to the new voter during the join and stored there in `master.key` with mode 0600. The operator does not need to do anything.
   - **With `MASTER_KEY` or `MASTER_KEY_FILE`:** Every voter must be configured with the same key. The new node compares the cluster's fingerprint with its key; if they do not match, startup aborts. A node without key configuration that wants to join a cluster with an external key aborts with the hint to set `MASTER_KEY` or `MASTER_KEY_FILE`. Independently of the join, each voter checks at every start, when loading the data keys, whether its master key matches the cluster, and terminates otherwise (`master key does not match the cluster`).

5. **Number of voters.** 3 or 5 voters are recommended. With 2 or 4 voters, fault tolerance does not increase compared to 1 or 3 voters. `GET /api/v1/admin/nodes` lists the members and warns about an even number or more than 5 voters.

## Removing a node

- Removal happens **only manually** by a platform administrator: REST `DELETE /api/v1/admin/nodes/{id}`. The cluster never removes a node automatically, not even if it has failed.
- A leader cannot remove itself (error "the leader cannot remove itself"). First hand over leadership: a regular stop of the leader (SIGTERM) transfers leadership to another voter, provided the cluster has more than one server. Then remove the node.
- The last voter cannot be removed.
- The response states the remaining number of voters (`votersLeft`). If fewer than 3 voters remain, or an even number, the response also contains a warning. A cluster with 2 voters does not survive the failure of a voter; with 4 voters, it does no better than with 3.
- The certificates of the removed node are revoked. The revocation takes effect on all nodes within 10 seconds at the latest. The node can then no longer connect with its old certificate.
- Removal consists of two steps: first removal from the Raft configuration, then revocation. If revocation fails, the operation returns an error; the node is then already removed from the cluster, and revocation must be triggered again.
- The call can go to any voter. A voter that is not the leader forwards the removal to the leader. If no leader is reachable or leadership is changing, it responds with `503` and asks you to try again.
- Error responses: `409` if the leader is asked to remove itself or the last voter; `404` if the node ID is not a member.
- The data directory of the removed node is unusable afterwards, because it contains Raft state and a revoked certificate, and a re-join does not take place. Delete it before reusing the directory or the host.

## Replacing a node

A new node cannot take over the address of an existing voter. A join under an address that is already in use is rejected before the token is consumed. The error message names the node ID of the previous node (`address is already used by node <id>`).

Procedure:

1. Remove the old node (see above).
2. Create a new join token.
3. Start the new node with the freed address and the new token.

During the replacement there is no spare fault tolerance; a failure of another voter during this time can cost the quorum.

## Changing the address

The address of an existing voter can be changed without a new token and without losing its vote:

1. Set the node's `CLUSTER_ADVERTISE` to the new address. `DATA_DIR` and node ID remain unchanged. The node does not join again, because it has Raft state and a certificate.
2. Restart the node.
3. The node reports the new address to the leader automatically: it asks the other voters for the leader and calls it with its certificate. The leader replaces the address in the Raft configuration; the vote is retained. The log shows `cluster address updated`. If the report fails, the node retries it with increasing pauses (up to 30 seconds) and writes `announcing the new cluster address failed, retrying`.

Until the report succeeds, the node is not reachable under the old address for the other voters. It still counts toward the quorum, but it delivers no responses. During this time, that voter's fault tolerance is missing.

If the node is itself the leader at restart, the report has not been tested. In this case, first hand over leadership (see "Removing a node").

## Updating the cluster (rolling update)

Voters are updated one at a time; the cluster remains available during this process (FA-CLU-12, ADR 0018).

1. Update only to the **next minor version**. Anyone who skips a minor version must first update to the one in between.
2. Stop one voter, start the new image, and wait until it is healthy again in the node list and shows its new version. Then do the next voter. Updating the leader last is not required, but it is customary.
3. If the voters support different command versions during the update (`maxCommandVersion`), the node list shows `upgradePending: true`. Functions that need a newer command version respond with 503 and `Retry-After` for as long as this lasts. If only the software versions (`version`) differ while the command version is the same, `upgradePending` stays `false`: there is then nothing to unlock.
4. As soon as all voters report the new version, the leader raises the **command level of the cluster** (`commandLevel`) within a few seconds. Only then are the new functions active.

**Returning to the old version** is only possible as long as `commandLevel` has not yet been raised. After that, an older binary no longer starts (`state requires command version …`). A rollback is then only possible via a backup. If you want to keep the option of returning open, update a single voter first and check it before you update the last voter.

A node with an older binary cannot join a cluster with a higher command version (`upgrade the binary before joining`).

## Certificates

- Node certificates are valid for 90 days.
- They are renewed after two thirds of their lifetime, that is, after about 60 days. The node checks this every hour. A leader renews its certificate directly; a follower has it issued through the leader.
- The files are located in `DATA_DIR/tls`: `node-cert.pem` (certificate chain) and `node-key.pem` (private key, mode 0600). The private key never leaves the node. During a renewal, the new key briefly exists alongside as `node-key.next.pem`. After a crash at this moment, the node starts with the matching one of the two keys.
- Connections are closed and re-established after one hour at the latest. This means even ongoing connections adopt a renewed certificate within 1 hour at the latest.
- Revoked certificates are reloaded from the replicated state every 10 seconds.

## Time

NTP is mandatory on every node. The cluster needs synchronized clocks, because certificates, access tokens, heartbeat timestamps, and maintenance windows use the wall clock. Raft itself works with monotonic time and is not affected by this (ADR 0020).

The tolerances the tests found:

- **Access tokens (JWT):** A node accepts a token up to 30 s before its issue time and up to 30 s after its expiry. If the clock is off by more than that, it rejects the token (`internal/auth`).
- **Node certificates:** They are valid from 5 min before issuance (`NotBefore`). A node whose clock is more than 5 min behind that of the issuing voter rejects the certificate as `not yet valid` until its clock has caught up. A node whose clock is ahead does not have this problem.
- **Measurement in the test (three voters with +90 s, −90 s, and then +6 min):** The measured deviations were within 1 s. The cluster remained intact, write requests arrived everywhere via any node, and existing certificates continued to work. A voter with 0 s rejected a certificate issued by a voter with +6 min. Had the +6-min voter taken over as leader, the voter with 0 s would have lost the mTLS connection to the certificates issued by this leader. That is why NTP is mandatory and not merely recommended.

The voters measure each other's clock deviation every 15 s via `GetStatus` and only consider responses with a round-trip time of up to 1 s. A measurement is valid for two minutes. The deviation is shown in the cluster view of the admin UI (card of each node, row "Clock offset") and in the node list of the API (`clockOffsetMs`; a positive value means the node is ahead). From a deviation of 2 s, the UI shows a warning. A system alert for this follows with AP-3.6.

## Error messages

| Message | Meaning | Action |
|---------|---------|--------|
| `invalid join token` | The token has expired, has already been used, is wrong, or belongs to another cluster. The cluster reports all cases the same way so that an attacker cannot learn the reason. | Create a new token and restart the node with it. |
| `the join token is for another role` | The token was created for a different role. | Create a token with the role `voter`. |
| `address is already used by node <id>` | The address already belongs to a node. The token remains valid. | Remove the existing node or use a different address. |
| `this node's master key differs from the cluster's` | The configured master key does not match that of the cluster. | Set `MASTER_KEY` or `MASTER_KEY_FILE` to the key of the cluster. |
| `configure MASTER_KEY or MASTER_KEY_FILE` | The cluster uses an external key, and the node has none. | Configure the same key on the new node. |
| `master key does not match the cluster` | At startup, the master key does not match the replicated data keys. | Configure the key of the cluster; never let a new one be generated. |
| `state requires command version …, this binary supports up to …` | The binary is older than the command version of the cluster (downgrade after a completed update). | Start the current binary again. A rollback is only possible via a backup. |
| `cluster command level … is older than …` | The binary skips a minor version. | First update to the next minor version, then continue. |
| `upgrade the binary before joining` | The new node has an older binary than the cluster. | Start the node with the binary of the cluster version. |
| `command version … is not enabled yet` (503) | A rolling update is still running; not all voters know the function. | Complete the update of the remaining voters. |
| `no leader available, retry` | There is currently no leader (election in progress, quorum missing). | No action needed; the join is retried. If the error persists, check quorum and network. |

## Related documents

- [recovery.md](recovery.md): loss of quorum, recovery CLI, and resetting the admin password
- [ca-rotation.md](ca-rotation.md): CA rotation and emergency rotation
- [compose.md](compose.md): configuration of a single node and variables
- [icmp.md](icmp.md): ICMP checks in the container
