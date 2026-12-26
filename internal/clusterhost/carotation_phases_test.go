// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package clusterhost

import (
	"context"
	"slices"
	"testing"
	"time"

	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
)

// Manual rotations hold a phase until the test continues it, so that a
// restart or a leader change happens inside the phase (ADR 0039, 4).

// phaseStart runs a manual rotation through via and returns the fingerprint of
// the new CA.
func phaseStart(ctx context.Context, t *testing.T, via *testNode) string {
	t.Helper()
	mustRotateCA(ctx, t, via, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_ROTATE, Manual: true})
	var fp string
	eventually(t, "the new CA", caPhaseTimeout, func() bool {
		cas := clusterCAs(ctx, t, via)
		if len(cas) == 2 {
			fp = cas[1].Fingerprint
		}
		return len(cas) == 2
	})
	return fp
}

// phaseStatus asks the live voters for the rotation, through any of them.
func phaseStatus(ctx context.Context, t *testing.T, live []*testNode) *pb.RotateCAResponse {
	t.Helper()
	var last error
	for _, n := range live {
		st, err := rotateCA(ctx, n, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_STATUS})
		if err == nil {
			return st
		}
		last = err
	}
	t.Fatalf("no live voter answers the status: %v", last)
	return nil
}

// idsOf returns the node IDs of nodes.
func idsOf(nodes []*testNode) []string {
	out := make([]string, 0, len(nodes))
	for _, n := range nodes {
		out = append(out, n.id)
	}
	return out
}

// waitAllTrust waits until every node in ids answers and trusts the new CA.
func waitAllTrust(ctx context.Context, t *testing.T, live []*testNode, ids []string) {
	t.Helper()
	eventually(t, "every voter trusts the new CA", caPhaseTimeout, func() bool {
		st, err := rotateCAAny(ctx, live, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_STATUS})
		if err != nil {
			return false
		}
		found := 0
		for _, n := range st.GetNodes() {
			if !slices.Contains(ids, n.GetNodeId()) {
				continue
			}
			if !n.GetReachable() || !n.GetTrustsNewCa() {
				return false
			}
			found++
		}
		return found == len(ids)
	})
}

// rotateCAAny runs req through the first live voter that answers.
func rotateCAAny(ctx context.Context, live []*testNode, req *pb.RotateCARequest) (*pb.RotateCAResponse, error) {
	var last error
	for _, n := range live {
		st, err := rotateCA(ctx, n, req)
		if err == nil {
			return st, nil
		}
		last = err
	}
	return nil, last
}

// phaseStep runs an action until a live voter accepts it: it waits for the
// preconditions that other nodes still have to meet.
func phaseStep(ctx context.Context, t *testing.T, live []*testNode, req *pb.RotateCARequest) {
	t.Helper()
	eventually(t, req.GetAction().String()+" accepted", caPhaseTimeout, func() bool {
		_, err := rotateCAAny(ctx, live, req)
		return err == nil
	})
}

// never checks that cond does not hold during d.
func never(t *testing.T, what string, d time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			t.Fatalf("%s", what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// withoutNode returns the nodes except n.
func withoutNode(nodes []*testNode, n *testNode) []*testNode {
	out := make([]*testNode, 0, len(nodes))
	for _, x := range nodes {
		if x != n {
			out = append(out, x)
		}
	}
	return out
}

// TestCARotationRestartFollowerInTrustPhase: a follower restarts while the new
// CA is only trusted. After its restart it trusts the new CA again, and the
// rotation completes.
func TestCARotationRestartFollowerInTrustPhase(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	voters := rotationCluster(ctx, t)
	leader := findLeader(voters)
	oldFP := clusterCAs(ctx, t, leader)[0].Fingerprint
	newFP := phaseStart(ctx, t, leader)
	waitAllTrust(ctx, t, voters, idsOf(voters))

	follower := followerOf(t, voters)
	moved := restart(ctx, t, follower)
	voters = replaceNode(voters, follower, moved)
	waitMemberAddress(t, leader, moved, 30*time.Second)
	waitAllTrust(ctx, t, voters, idsOf(voters))
	if moved.host.Cert.IssuerFingerprint() != oldFP {
		t.Errorf("restarted voter has certificate of %s while trust phase",
			moved.host.Cert.IssuerFingerprint())
	}

	phaseStep(ctx, t, voters, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_ACTIVATE})
	waitVoterIssuer(t, voters, newFP)
	phaseStep(ctx, t, voters, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_FINISH})
	waitOnlyCA(ctx, t, voters, newFP)
}

// TestCARotationRestartFollowerInIssuePhase: a follower restarts after the new
// CA signs. It renews its certificate once it is back, and the rotation
// completes.
func TestCARotationRestartFollowerInIssuePhase(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	voters := rotationCluster(ctx, t)
	leader := findLeader(voters)
	newFP := phaseStart(ctx, t, leader)
	waitAllTrust(ctx, t, voters, idsOf(voters))
	phaseStep(ctx, t, voters, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_ACTIVATE})

	follower := followerOf(t, voters)
	moved := restart(ctx, t, follower)
	voters = replaceNode(voters, follower, moved)
	waitMemberAddress(t, leader, moved, 30*time.Second)

	waitVoterIssuer(t, voters, newFP)
	phaseStep(ctx, t, voters, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_FINISH})
	waitOnlyCA(ctx, t, voters, newFP)
}

// TestCARotationLeaderChangeInTrustPhase: the leader stops while the new CA is
// only trusted. The survivors elect a leader, the old leader comes back, and
// the rotation completes under the new leader.
func TestCARotationLeaderChangeInTrustPhase(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	voters := rotationCluster(ctx, t)
	oldLeader := findLeader(voters)
	newFP := phaseStart(ctx, t, oldLeader)
	waitAllTrust(ctx, t, voters, idsOf(voters))

	stop(t, oldLeader)
	survivors := withoutNode(voters, oldLeader)
	eventually(t, "new leader after the stop", 30*time.Second, func() bool { return findLeader(survivors) != nil })
	newLeader := findLeader(survivors)
	if newLeader == oldLeader {
		t.Fatal("the stopped node is still the leader")
	}

	moved := restart(ctx, t, oldLeader)
	voters = replaceNode(voters, oldLeader, moved)
	waitMemberAddress(t, newLeader, moved, 30*time.Second)
	waitAllTrust(ctx, t, voters, idsOf(voters))

	phaseStep(ctx, t, voters, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_ACTIVATE})
	waitVoterIssuer(t, voters, newFP)
	phaseStep(ctx, t, voters, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_FINISH})
	waitOnlyCA(ctx, t, voters, newFP)
}

// TestCARotationLeaderChangeInIssuePhase: the leader stops after the new CA
// has been activated. The rotation continues under the new leader.
func TestCARotationLeaderChangeInIssuePhase(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	voters := rotationCluster(ctx, t)
	oldLeader := findLeader(voters)
	newFP := phaseStart(ctx, t, oldLeader)
	waitAllTrust(ctx, t, voters, idsOf(voters))
	phaseStep(ctx, t, voters, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_ACTIVATE})

	stop(t, oldLeader)
	survivors := withoutNode(voters, oldLeader)
	eventually(t, "new leader after the stop", 30*time.Second, func() bool { return findLeader(survivors) != nil })
	newLeader := findLeader(survivors)

	moved := restart(ctx, t, oldLeader)
	voters = replaceNode(voters, oldLeader, moved)
	waitMemberAddress(t, newLeader, moved, 30*time.Second)

	waitVoterIssuer(t, voters, newFP)
	phaseStep(ctx, t, voters, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_FINISH})
	waitOnlyCA(ctx, t, voters, newFP)
}

// TestCARotationVoterDownDuringRotation: a voter is stopped before the rotation
// starts and stays down until it is finished with force. When it starts again
// its certificate of the removed CA is rejected, and it does not get back in.
func TestCARotationVoterDownDuringRotation(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	voters := rotationCluster(ctx, t)
	leader := findLeader(voters)

	victim := followerOf(t, voters)
	oldCert := heldBy(victim)
	stop(t, victim)
	survivors := withoutNode(voters, victim)

	newFP := phaseStart(ctx, t, leader)
	waitAllTrust(ctx, t, survivors, idsOf(survivors))
	mustRotateCA(ctx, t, leader, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_ACTIVATE, Force: true})
	waitVoterIssuer(t, survivors, newFP)
	mustRotateCA(ctx, t, leader, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_FINISH, Force: true})
	waitOnlyCA(ctx, t, survivors, newFP)

	if err := dialWithLeaf(ctx, leader, oldCert); err == nil {
		t.Error("the stopped voter's old certificate connects before it restarts")
	}

	moved := restart(ctx, t, victim)

	// ADR 0039, 7 (and the test plan): the voter is rejected and has to rejoin
	// through the recovery procedure. Its old certificate is refused by the
	// cluster and by the voter itself, it gets no certificate of the new CA,
	// and its new address never reaches the cluster configuration.
	if err := dialWithLeaf(ctx, leader, oldCert); err == nil {
		t.Error("the old certificate of the restarted voter still connects")
	}
	if err := dialWithLeaf(ctx, leader, heldBy(moved)); err == nil {
		t.Error("the restarted voter connects with its old certificate")
	}
	never(t, "the restarted voter gets a certificate of the new CA", 5*time.Second, func() bool {
		return moved.host.Cert.IssuerFingerprint() == newFP
	})
	never(t, "the restarted voter's new address reaches the cluster", 5*time.Second, func() bool {
		members, _, err := leader.host.Node.Members()
		if err != nil {
			return false
		}
		for _, m := range members {
			if m.ID == moved.id && m.Address == moved.addr {
				return true
			}
		}
		return false
	})
	st := phaseStatus(ctx, t, survivors)
	if st.GetPhase() != pb.RotateCAResponse_PHASE_NONE {
		t.Errorf("phase = %v after the forced finish, want none", st.GetPhase())
	}
}
