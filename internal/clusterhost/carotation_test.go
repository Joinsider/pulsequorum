// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package clusterhost

import (
	"context"
	"crypto/x509"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/joinsider/pulsequorum/internal/cluster"
	"github.com/joinsider/pulsequorum/internal/clusternet"
	"github.com/joinsider/pulsequorum/internal/clusterpki"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/pki"
	"github.com/joinsider/pulsequorum/internal/store"
)

const caPhaseTimeout = 40 * time.Second

// rotationCluster starts three voters at the command level of the CA rotation
// whose certificates are all recorded.
func rotationCluster(ctx context.Context, t *testing.T) []*testNode {
	t.Helper()
	voters := startThreeVotersForProbes(ctx, t, 0)
	eventually(t, "command level of the CA rotation", 30*time.Second, func() bool {
		for _, v := range voters {
			level, err := v.host.Node.CommandLevel(ctx)
			if err != nil || level < cluster.MLDSACommandLevel {
				return false
			}
		}
		return true
	})
	eventually(t, "recorded certificates of all voters", caPhaseTimeout, func() bool {
		for _, v := range voters {
			if _, err := voters[0].state.GetIssuedCert(ctx, pki.SerialString(v.host.Cert.Leaf())); err != nil {
				return false
			}
		}
		return true
	})
	return voters
}

// rotateCA runs an action over the cluster port of via, as the CLI does.
func rotateCA(ctx context.Context, via *testNode, req *pb.RotateCARequest) (*pb.RotateCAResponse, error) {
	client, done, err := via.host.dial(via.addr)
	if err != nil {
		return nil, err
	}
	defer done()
	return client.RotateCA(ctx, req)
}

func mustRotateCA(ctx context.Context, t *testing.T, via *testNode, req *pb.RotateCARequest) *pb.RotateCAResponse {
	t.Helper()
	st, err := rotateCA(ctx, via, req)
	if err != nil {
		t.Fatalf("%s: %v", req.GetAction(), err)
	}
	return st
}

func clusterCAs(ctx context.Context, t *testing.T, n *testNode) []store.ClusterCA {
	t.Helper()
	cas, err := n.state.ListClusterCAs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return cas
}

// waitOnlyCA waits until fingerprint is the only CA on every node and signed
// the certificate of every node.
func waitOnlyCA(ctx context.Context, t *testing.T, nodes []*testNode, fingerprint string) {
	t.Helper()
	eventually(t, "end of the CA rotation", caPhaseTimeout, func() bool {
		for _, n := range nodes {
			cas := clusterCAs(ctx, t, n)
			if len(cas) != 1 || cas[0].Fingerprint != fingerprint || n.host.Cert.IssuerFingerprint() != fingerprint {
				return false
			}
		}
		return true
	})
}

func waitVoterIssuer(t *testing.T, nodes []*testNode, fingerprint string) {
	t.Helper()
	eventually(t, "voter certificates of the active CA", caPhaseTimeout, func() bool {
		for _, n := range nodes {
			if n.host.Cert.IssuerFingerprint() != fingerprint {
				return false
			}
		}
		return true
	})
}

// dialWithLeaf asks n for its status with an arbitrary node certificate.
func dialWithLeaf(ctx context.Context, n *testNode, holder *pki.Holder) error {
	conn, err := clusternet.DialVoter(n.addr, clusternet.Security{Holder: holder, Verifier: n.host.sec.Verifier})
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	callCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	_, err = pb.NewClusterServiceClient(conn).GetStatus(callCtx, &pb.GetStatusRequest{})
	return err
}

func heldBy(n *testNode) *pki.Holder {
	h := &pki.Holder{}
	h.Set(n.host.Cert.Holder.Get())
	return h
}

// FA-PKI-05, PF-11: a complete rotation under write load, started through a
// follower. No write fails, the leader stays, and nothing of the old CA works
// afterwards. A connected probe follows.
func TestCARotation(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	voters := rotationCluster(ctx, t)
	leader := findLeader(voters)
	probe := startTestProbe(ctx, t, leader, testProbeOptions{name: "p", sessionTimeout: 30 * time.Second})
	eventually(t, "probe session", 20*time.Second, func() bool {
		_, ok := leader.host.ProbeSessions()[probe.id]
		return ok
	})

	var follower *testNode
	for _, v := range voters {
		if v != leader {
			follower = v
		}
	}
	oldCA := clusterCAs(ctx, t, leader)[0].Fingerprint
	oldLeaf := heldBy(follower)
	oldToken, _, err := leader.host.Authority.CreateJoinToken(ctx, pki.RoleVoter, "", 0)
	if err != nil {
		t.Fatal(err)
	}

	stopWrites, writes := make(chan struct{}), make(chan error, 1)
	count := 0
	go func() {
		for {
			select {
			case <-stopWrites:
				writes <- nil
				return
			default:
			}
			id := uuid.NewString()
			cmd, err := cluster.NewPutTenant(uuid.NewString(), id, cluster.TenantDocument{Name: id, Plan: "default"})
			if err == nil {
				_, err = follower.host.Node.Apply(ctx, cmd)
				// The test shortens the wait in which gRPC replaces old
				// connections in an orderly way, so removing the CA can cut off
				// a running call. Its outcome is then unknown and the caller
				// repeats the same command, which the cluster deduplicates.
				if errors.Is(err, cluster.ErrUnknownOutcome) {
					_, err = follower.host.Node.Apply(ctx, cmd)
				}
			}
			if err != nil {
				writes <- err
				return
			}
			count++
			time.Sleep(20 * time.Millisecond)
		}
	}()

	mustRotateCA(ctx, t, follower, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_ROTATE})
	var newCA string
	eventually(t, "activation", caPhaseTimeout, func() bool {
		newCA = clusterCAs(ctx, t, leader)[0].Fingerprint
		return newCA != oldCA
	})
	waitOnlyCA(ctx, t, voters, newCA)
	close(stopWrites)
	if err := <-writes; err != nil {
		t.Errorf("a write failed during the rotation: %v", err)
	}
	if count == 0 {
		t.Error("no writes during the rotation")
	}
	if !leader.host.Node.IsLeader() {
		t.Error("the leader changed during the rotation")
	}
	if got := probe.cert.IssuerFingerprint(); got != newCA {
		t.Errorf("probe certificate of CA %s, want %s", got, newCA)
	}
	if err := dialWithLeaf(ctx, leader, oldLeaf); err == nil {
		t.Error("a certificate of the removed CA still connects")
	}
	// The joining node pins the removed CA and retries until its context ends.
	joinCtx, cancelJoin := context.WithTimeout(ctx, 3*time.Second)
	defer cancelJoin()
	if _, err := startNode(joinCtx, t, []string{leader.addr}, oldToken); err == nil {
		t.Error("a join token of the removed CA still works")
	}
	newToken, _, err := leader.host.Authority.CreateJoinToken(ctx, pki.RoleVoter, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	joined, err := startNode(ctx, t, []string{leader.addr}, newToken)
	if err != nil {
		t.Fatalf("join after the rotation: %v", err)
	}
	eventually(t, "new voter", 30*time.Second, func() bool { return isVoter(leader, joined.id) })
}

// ADR 0048, 3: a cluster starts with ML-DSA-65, changes to ECDSA P-256 and back.
// Voters and a connected probe follow, and a node that joins in between uses the
// algorithm of the active CA.
func TestCARotationChangesTheAlgorithm(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	nodes := rotationCluster(ctx, t)
	leader := findLeader(nodes)
	probe := startTestProbe(ctx, t, leader, testProbeOptions{name: "p", sessionTimeout: 30 * time.Second})
	eventually(t, "probe session", 20*time.Second, func() bool {
		_, ok := leader.host.ProbeSessions()[probe.id]
		return ok
	})
	requireAlgorithm := func(want pki.Algorithm) {
		t.Helper()
		leaves := map[string]*x509.Certificate{"probe": probe.cert.Leaf()}
		for _, n := range nodes {
			leaves[n.id] = n.host.Cert.Leaf()
		}
		for name, leaf := range leaves {
			if got, err := pki.AlgorithmOf(leaf.PublicKey); err != nil || got != want {
				t.Errorf("%s: certificate with %q (%v), want %s", name, got, err, want)
			}
		}
	}
	requireAlgorithm(pki.MLDSA65)
	for _, step := range []struct {
		request pb.CAAlgorithm
		want    pki.Algorithm
	}{
		{pb.CAAlgorithm_CA_ALGORITHM_ECDSA_P256, pki.ECDSAP256},
		{pb.CAAlgorithm_CA_ALGORITHM_UNSPECIFIED, pki.MLDSA65},
	} {
		// Through a follower, which has to forward the algorithm.
		via := nodes[0]
		if via == leader {
			via = nodes[1]
		}
		before := clusterCAs(ctx, t, leader)[0].Fingerprint
		mustRotateCA(ctx, t, via, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_ROTATE, Algorithm: step.request})
		var active string
		eventually(t, "activation", caPhaseTimeout, func() bool {
			active = clusterCAs(ctx, t, leader)[0].Fingerprint
			return active != before
		})
		waitOnlyCA(ctx, t, nodes, active)
		eventually(t, "probe certificate", caPhaseTimeout, func() bool { return probe.cert.IssuerFingerprint() == active })
		requireAlgorithm(step.want)

		if step.want == pki.ECDSAP256 {
			token, _, err := leader.host.Authority.CreateJoinToken(ctx, pki.RoleVoter, "", 0)
			if err != nil {
				t.Fatal(err)
			}
			joined, err := startNode(ctx, t, []string{leader.addr}, token)
			if err != nil {
				t.Fatalf("join a cluster with %s: %v", step.want, err)
			}
			eventually(t, "new voter", 30*time.Second, func() bool { return isVoter(leader, joined.id) })
			nodes = append(nodes, joined)
			requireAlgorithm(step.want)
		}
	}
}

// FA-PKI-05: abort before the activation removes the new CA at once; abort
// afterwards returns every node to the old CA first.
func TestCARotationAbort(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	voters := rotationCluster(ctx, t)
	leader := findLeader(voters)
	oldCA := clusterCAs(ctx, t, leader)[0].Fingerprint
	// The rollback also covers nodes that already changed the algorithm (ADR 0048).
	rotate := &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_ROTATE, Manual: true, Algorithm: pb.CAAlgorithm_CA_ALGORITHM_ECDSA_P256}

	started := time.Now()
	mustRotateCA(ctx, t, leader, rotate)
	if _, err := rotateCA(ctx, leader, rotate); err == nil {
		t.Error("a second rotation started")
	}
	// On a loaded machine the short dwell time can pass before this call; the
	// activation is then allowed. TestDwellTime covers the rule with a fake clock.
	if _, err := rotateCA(ctx, leader, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_ACTIVATE}); err == nil && time.Since(started) < testCARotationDwell {
		t.Error("activation without the minimum dwell time")
	}
	mustRotateCA(ctx, t, leader, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_ABORT})
	waitOnlyCA(ctx, t, voters, oldCA)

	mustRotateCA(ctx, t, leader, rotate)
	eventually(t, "manual activation", caPhaseTimeout, func() bool {
		_, err := rotateCA(ctx, leader, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_ACTIVATE})
		return err == nil
	})
	if _, _, err := leader.host.Authority.CreateJoinToken(ctx, pki.RoleVoter, "", 0); !errors.Is(err, clusterpki.ErrRotationInProgress) {
		t.Errorf("join token right after the activation: %v, want ErrRotationInProgress", err)
	}
	waitVoterIssuer(t, voters, clusterCAs(ctx, t, leader)[0].Fingerprint)
	eventually(t, "join tokens after all voters renewed", 10*time.Second, func() bool {
		_, _, err := leader.host.Authority.CreateJoinToken(ctx, pki.RoleVoter, "", 0)
		return err == nil
	})
	st := mustRotateCA(ctx, t, leader, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_ABORT})
	if st.GetPhase() != pb.RotateCAResponse_PHASE_ABORT {
		t.Errorf("phase after the rollback = %s", st.GetPhase())
	}
	waitOnlyCA(ctx, t, voters, oldCA)
}

// ADR 0039, 7: with a stolen CA key anyone can sign a voter certificate. During
// an emergency rotation it neither connects nor renews, although the old CA is
// still in the bundle, and connections that it opened before are closed.
func TestCARotationEmergency(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	voters := rotationCluster(ctx, t)
	leader := findLeader(voters)
	old := clusterCAs(ctx, t, leader)[0]

	// The attacker has the key of the CA.
	keyDER, err := leader.keyring.Decrypt(ctx, old.KeyEnc, "cluster_ca/"+old.Fingerprint+"/key")
	if err != nil {
		t.Fatal(err)
	}
	stolen, err := pki.ParseCA(old.CertDER, keyDER)
	if err != nil {
		t.Fatal(err)
	}
	forged, forgedLeaf := forgeVoter(t, stolen, old.ClusterID, voters[1].id)
	conn, err := clusternet.DialVoter(leader.addr, clusternet.Security{Holder: forged, Verifier: leader.host.sec.Verifier})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	attacker := pb.NewClusterServiceClient(conn)
	if _, err := attacker.GetStatus(ctx, &pb.GetStatusRequest{}); err != nil {
		t.Fatalf("the forged certificate must work before the rotation: %v", err)
	}
	// Pre-seed a poisoned issued_certs record (as a leaked CA key holder could
	// have attempted before emergency rotation). It must be pruned when the
	// emergency rotation begins (X-69fa1731b2).
	poisonedSerial := pki.SerialString(forgedLeaf)
	poisonRes, err := leader.host.Node.Apply(ctx, cluster.NewRecordIssuedCertificateWithFingerprint(
		"poison-"+poisonedSerial, poisonedSerial, voters[1].id, old.Fingerprint,
		forgedLeaf.NotAfter.UnixMilli(), pki.LeafFingerprint(forgedLeaf),
	))
	if err != nil || poisonRes.Err != nil {
		t.Fatalf("seed poisoned issued cert: err=%v cmdErr=%v", err, poisonRes.Err)
	}

	mustRotateCA(ctx, t, leader, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_ROTATE, Emergency: true})

	if _, err := leader.state.GetIssuedCert(ctx, poisonedSerial); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("poisoned issued cert %s still present after emergency rotation start: %v", poisonedSerial, err)
	}

	eventually(t, "forged connection to be cut", 10*time.Second, func() bool {
		callCtx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		_, err := attacker.GetStatus(callCtx, &pb.GetStatusRequest{})
		return err != nil
	})
	if err := dialWithLeaf(ctx, leader, forged); err == nil {
		t.Error("the forged certificate connects during the emergency rotation")
	}
	if _, err := leader.host.Authority.Renew(ctx, pki.Identity{ClusterID: old.ClusterID, NodeID: voters[1].id, Role: pki.RoleVoter},
		forgedLeaf, newCSR(t)); !errors.Is(err, clusterpki.ErrUntrustedLeaf) {
		t.Errorf("renewal of the forged certificate: %v, want ErrUntrustedLeaf", err)
	}
	if _, err := rotateCA(ctx, leader, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_ABORT}); err == nil {
		t.Error("an emergency rotation was aborted")
	}
	eventually(t, "new CA", caPhaseTimeout, func() bool {
		cas := clusterCAs(ctx, t, leader)
		return len(cas) == 1 && cas[0].Fingerprint != old.Fingerprint
	})
	waitOnlyCA(ctx, t, voters, clusterCAs(ctx, t, leader)[0].Fingerprint)
}

func newCSR(t *testing.T) []byte {
	t.Helper()
	key, err := pki.NewKey(pki.DefaultAlgorithm)
	if err != nil {
		t.Fatal(err)
	}
	csr, err := pki.NewCSR(key)
	if err != nil {
		t.Fatal(err)
	}
	return csr
}

// forgeVoter signs a voter certificate outside of the cluster.
func forgeVoter(t *testing.T, ca *pki.CA, clusterID, nodeID string) (*pki.Holder, *x509.Certificate) {
	t.Helper()
	key, err := pki.NewKey(pki.DefaultAlgorithm)
	if err != nil {
		t.Fatal(err)
	}
	csr, err := pki.NewCSR(key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := ca.Issue(csr, pki.Identity{ClusterID: clusterID, NodeID: nodeID, Role: pki.RoleVoter}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	h := &pki.Holder{}
	h.Set(pki.Leaf(leaf, key, ca.Cert))
	return h, leaf
}
