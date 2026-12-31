// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package clusterpki

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/joinsider/pulsequorum/internal/cluster"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/pki"
)

func csrOf(t *testing.T, alg pki.Algorithm) []byte {
	t.Helper()
	key, err := pki.NewKey(alg)
	if err != nil {
		t.Fatal(err)
	}
	der, err := pki.NewCSR(key)
	if err != nil {
		t.Fatal(err)
	}
	return der
}

// ADR 0048: new clusters use ML-DSA-65, and a request with another algorithm is
// refused before it costs the node its single-use token.
func TestRedeemRejectsAnotherAlgorithmAndKeepsTheToken(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	if alg, err := e.auth.Algorithm(e.ctx); err != nil || alg != pki.MLDSA65 {
		t.Fatalf("algorithm of a new cluster = %q (%v)", alg, err)
	}
	token, _, err := e.auth.CreateJoinToken(e.ctx, pki.RoleVoter, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	if _, err := e.auth.Redeem(e.ctx, token, id, csrOf(t, pki.ECDSAP256)); err == nil {
		t.Fatal("an ECDSA key got a certificate of the ML-DSA CA")
	}
	if _, err := e.auth.Redeem(e.ctx, token, id, csrOf(t, pki.MLDSA65)); err != nil {
		t.Errorf("the refused request spent the token: %v", err)
	}
}

// A node changes the algorithm with the CA, in both directions, and starts with
// the stored key afterwards.
func TestNodeFollowsTheAlgorithmOfTheActiveCA(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.raiseLevel(t)
	nc := &NodeCert{DataDir: e.dir, NodeID: uuid.NewString(), Now: e.auth.Now}
	if err := nc.EnsureSelf(e.ctx, e.auth, true, e.clock); err != nil {
		t.Fatal(err)
	}
	issue := func(ctx context.Context, der []byte) (Issued, error) { return e.auth.IssueSelf(ctx, nc.NodeID, der) }
	for _, alg := range []pki.Algorithm{pki.ECDSAP256, pki.MLDSA65} {
		old := e.currentCA(t)
		fp, err := e.auth.AddNext(e.ctx, testActor, alg, false, false)
		if err != nil {
			t.Fatal(err)
		}
		// Model Phase 1 trust propagation before activation (clusterhost/cawatch.go).
		bundle, _, err := e.auth.Bundle(e.ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := nc.StoreBundle(bundle); err != nil {
			t.Fatal(err)
		}
		e.apply(t, cluster.NewActivateClusterCA(uuid.NewString(), testActor, fp))
		if err := nc.Reissue(e.ctx, e.auth.Algorithm, issue); err != nil {
			t.Fatalf("reissue with %s: %v", alg, err)
		}
		e.apply(t, cluster.NewRemoveClusterCA(uuid.NewString(), testActor, pki.Fingerprint(old.Cert)))

		again := &NodeCert{DataDir: e.dir, NodeID: nc.NodeID, Now: e.auth.Now}
		if err := again.Load(); err != nil {
			t.Fatalf("load the %s key: %v", alg, err)
		}
		if got, err := pki.AlgorithmOf(again.Leaf().PublicKey); err != nil || got != alg {
			t.Errorf("node key = %q (%v), want %s", got, err, alg)
		}
		if got, err := again.IssuerAlgorithm(e.ctx); err != nil || got != alg {
			t.Errorf("issuer = %q (%v), want %s", got, err, alg)
		}
		if err := e.verify(t, again.Leaf()); err != nil {
			t.Errorf("%s leaf: %v", alg, err)
		}
	}
}

func TestAlgorithmProtoMapping(t *testing.T) {
	for _, tc := range []struct {
		alg   pki.Algorithm
		proto pb.CAAlgorithm
	}{
		{pki.MLDSA65, pb.CAAlgorithm_CA_ALGORITHM_ML_DSA_65},
		{pki.ECDSAP256, pb.CAAlgorithm_CA_ALGORITHM_ECDSA_P256},
		{"", pb.CAAlgorithm_CA_ALGORITHM_UNSPECIFIED},
	} {
		if got := AlgorithmToProto(tc.alg); got != tc.proto {
			t.Errorf("AlgorithmToProto(%q) = %v, want %v", tc.alg, got, tc.proto)
		}
		if got, err := AlgorithmFromProto(tc.proto); err != nil || got != tc.alg {
			t.Errorf("AlgorithmFromProto(%v) = %q, %v, want %q", tc.proto, got, err, tc.alg)
		}
	}
	// A value of a newer version must not pass as "unspecified": the node
	// would then keep a key type the active CA does not certify.
	if got, err := AlgorithmFromProto(pb.CAAlgorithm(99)); err == nil {
		t.Errorf("AlgorithmFromProto(99) = %q, want an error", got)
	}
}

func TestIssuerAlgorithmWithoutCertificate(t *testing.T) {
	if alg, err := new(NodeCert).IssuerAlgorithm(t.Context()); err == nil {
		t.Errorf("IssuerAlgorithm() = %q, want an error without a certificate", alg)
	}
}
