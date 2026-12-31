// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package clusterpki

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/joinsider/pulsequorum/internal/cluster"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/pki"
)

var testActor = &pb.Actor{Kind: pb.Actor_KIND_SYSTEM, Id: "cli:test"}

func (e *env) apply(t *testing.T, cmd *pb.Command) {
	t.Helper()
	res, err := e.node.Apply(e.ctx, cmd)
	if err == nil {
		err = res.Err
	}
	if err != nil {
		t.Fatal(err)
	}
}

func (e *env) raiseLevel(t *testing.T) {
	t.Helper()
	e.apply(t, cluster.NewSetFeatureLevel(uuid.NewString(), cluster.CommandVersion))
}

// currentCA returns the signing CA with its key, as an attacker who stole it has it.
func (e *env) currentCA(t *testing.T) *pki.CA {
	t.Helper()
	ca, err := e.auth.signer(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	return ca
}

func (e *env) addCA(t *testing.T, emergency bool) *pki.CA {
	t.Helper()
	ca, err := pki.NewCA(e.currentCA(t).ClusterID(), pki.DefaultAlgorithm, e.clock)
	if err != nil {
		t.Fatal(err)
	}
	der, err := ca.MarshalKey()
	if err != nil {
		t.Fatal(err)
	}
	fp := pki.Fingerprint(ca.Cert)
	enc, err := e.auth.Keyring.Encrypt(der, caKeyAAD(fp))
	if err != nil {
		t.Fatal(err)
	}
	e.apply(t, cluster.NewAddClusterCA(uuid.NewString(), testActor, cluster.AddClusterCADocument{
		Fingerprint: fp, CertDER: ca.Cert.Raw, KeyEnc: enc, Emergency: emergency}))
	return ca
}

func (e *env) verify(t *testing.T, leaf *x509.Certificate) error {
	t.Helper()
	v := e.verifier(t, nil)
	v.Now = e.auth.Now
	v.Accept = func(l *x509.Certificate) error { return e.auth.AcceptLeaf(e.ctx, l) }
	_, err := v.Verify([]*x509.Certificate{leaf}, x509.ExtKeyUsageClientAuth)
	return err
}

// Certificates are recorded from the command level on, not before.
func TestIssuedCertificatesAreRecorded(t *testing.T) {
	e := newEnv(t)
	node := uuid.NewString()
	if _, err := e.auth.IssueSelf(e.ctx, node, csr(t)); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.state.ListIssuedCerts(e.ctx); len(got) != 0 {
		t.Fatalf("recorded below the level: %+v", got)
	}
	e.raiseLevel(t)
	issued, err := e.auth.IssueSelf(e.ctx, node, csr(t))
	if err != nil {
		t.Fatal(err)
	}
	rec, err := e.state.GetIssuedCert(e.ctx, pki.SerialString(issued.Leaf))
	if err != nil || rec.NodeID != node || rec.CAFingerprint != pki.Fingerprint(e.currentCA(t).Cert) || rec.CertFingerprint != pki.LeafFingerprint(issued.Leaf) {
		t.Fatalf("record = %+v, %v", rec, err)
	}
}

// failingApplier fails the commands that match, before they reach the cluster.
type failingApplier struct {
	Applier
	fail func(cmd *pb.Command) error
}

func (f failingApplier) Apply(ctx context.Context, cmd *pb.Command) (cluster.ApplyResult, error) {
	if err := f.fail(cmd); err != nil {
		return cluster.ApplyResult{}, err
	}
	return f.Applier.Apply(ctx, cmd)
}

// A leader change during a join must not cost the node its single-use token
// (FA-PKI-02), and no certificate leaves without a redeemed token.
func TestRedeemKeepsTheTokenOnPassingErrors(t *testing.T) {
	isRecord := func(cmd *pb.Command) bool { return cmd.GetRecordIssuedCertificate() != nil }
	isRedeem := func(cmd *pb.Command) bool { return cmd.GetRedeemJoinToken() != nil }
	for _, tt := range []struct {
		name  string
		match func(*pb.Command) bool
		err   error
		kept  bool
	}{
		{"record not applied", isRecord, cluster.ErrNotApplied, true},
		{"record outcome unknown", isRecord, cluster.ErrUnknownOutcome, true},
		{"redeem not applied", isRedeem, cluster.ErrNotApplied, true},
		{"redeem outcome unknown", isRedeem, cluster.ErrUnknownOutcome, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			e.raiseLevel(t)
			token, _, err := e.auth.CreateJoinToken(e.ctx, pki.RoleVoter, "", 0)
			if err != nil {
				t.Fatal(err)
			}
			node := uuid.NewString()
			e.auth.Cluster = failingApplier{e.node, func(cmd *pb.Command) error {
				if tt.match(cmd) {
					return tt.err
				}
				return nil
			}}
			issued, err := e.auth.Redeem(e.ctx, token, node, csr(t))
			if err == nil || issued.Leaf != nil {
				t.Fatalf("redeem = %+v, %v, want an error and no certificate", issued, err)
			}
			if got := errors.Is(err, ErrTokenNotSpent); got != tt.kept {
				t.Fatalf("err = %v, token kept = %v, want %v", err, got, tt.kept)
			}
			if !tt.kept {
				return
			}
			e.auth.Cluster = e.node
			if _, err := e.auth.Redeem(e.ctx, token, node, csr(t)); err != nil {
				t.Fatalf("retry with the same token: %v", err)
			}
		})
	}
}

// FA-PKI-05, ADR 0039 section 7: who holds the old CA key gets neither a
// connection nor a renewal in an emergency rotation, in both phases.
func TestRotationTrustsOldCA(t *testing.T) {
	for _, tt := range []struct {
		name      string
		emergency bool
	}{{"regular", false}, {"emergency", true}} {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			e.raiseLevel(t)
			old := e.currentCA(t)
			node := uuid.NewString()
			good, err := e.auth.IssueSelf(e.ctx, node, csr(t))
			if err != nil {
				t.Fatal(err)
			}
			forged, err := old.Issue(csr(t), good.Identity, e.clock)
			if err != nil {
				t.Fatal(err)
			}
			if err := e.verify(t, forged); err != nil {
				t.Fatalf("without a rotation: %v", err)
			}
			// At Command Level 17, Renew rejects a nil current certificate even with a single CA (X-69fa1731b2).
			if _, err := e.auth.Renew(e.ctx, good.Identity, nil, csr(t)); !errors.Is(err, ErrUntrustedLeaf) {
				t.Fatalf("Renew with nil current cert on single CA at level 17 = %v, want ErrUntrustedLeaf", err)
			}

			check := func(phase string) {
				t.Helper()
				// Fresh node with no recorded certificate yet (pre-level-13 legacy).
				legacyID := pki.Identity{ClusterID: good.Identity.ClusterID, NodeID: uuid.NewString(), Role: pki.RoleVoter}
				legacyLeaf, err := old.Issue(csr(t), legacyID, e.clock)
				if err != nil {
					t.Fatal(err)
				}
				if err := e.verify(t, good.Leaf); err != nil {
					t.Errorf("%s: recorded leaf: %v", phase, err)
				}
				wantForged := error(nil)
				if tt.emergency {
					wantForged = ErrUntrustedLeaf
				}
				if err := e.verify(t, forged); !errors.Is(err, wantForged) {
					t.Errorf("%s: unrecorded leaf: err = %v, want %v", phase, err, wantForged)
				}
				// Renewing an unrecorded leaf for a node that already has a
				// recorded certificate must always fail (audit #52).
				if _, err := e.auth.Renew(e.ctx, good.Identity, forged, csr(t)); !errors.Is(err, ErrUntrustedLeaf) {
					t.Errorf("%s: renewal of unrecorded leaf for recorded node: err = %v, want ErrUntrustedLeaf", phase, err)
				}
				// A legacy node with no recorded cert can still renew in a
				// regular rotation, and is rejected in an emergency rotation.
				if _, err := e.auth.Renew(e.ctx, legacyID, legacyLeaf, csr(t)); !errors.Is(err, wantForged) {
					t.Errorf("%s: renewal of legacy unrecorded leaf: err = %v, want %v", phase, err, wantForged)
				}
				if _, err := e.auth.Renew(e.ctx, good.Identity, nil, csr(t)); !errors.Is(err, ErrUntrustedLeaf) {
					t.Errorf("%s: renewal without certificate: err = %v", phase, err)
				}
			}
			next := e.addCA(t, tt.emergency)
			check("trust")
			fp := pki.Fingerprint(next.Cert)
			e.apply(t, cluster.NewActivateClusterCA(uuid.NewString(), testActor, fp))
			check("issue")

			renewed, err := e.auth.Renew(e.ctx, good.Identity, good.Leaf, csr(t))
			if err != nil {
				t.Fatal(err)
			}
			if renewed.Leaf.CheckSignatureFrom(next.Cert) != nil {
				t.Error("the renewed leaf is not from the new CA")
			}
			// A record belongs to one node.
			other := good.Identity
			other.NodeID = uuid.NewString()
			if _, err := e.auth.Renew(e.ctx, other, good.Leaf, csr(t)); !errors.Is(err, ErrUntrustedLeaf) {
				t.Errorf("renewal for another node: err = %v", err)
			}

			e.apply(t, cluster.NewRemoveClusterCA(uuid.NewString(), testActor, pki.Fingerprint(old.Cert)))
			if err := e.verify(t, good.Leaf); err == nil {
				t.Error("old leaf accepted after the old CA was removed")
			}
			if _, err := e.auth.Renew(e.ctx, good.Identity, good.Leaf, csr(t)); !errors.Is(err, ErrUntrustedLeaf) {
				t.Errorf("renewal of an old leaf after removal: err = %v", err)
			}
			if err := e.verify(t, renewed.Leaf); err != nil {
				t.Errorf("new leaf after removal: %v", err)
			}
		})
	}
}

// TestConsecutiveEmergencyRotations verifies audit #51 and partial #50:
// in a second consecutive emergency rotation, the newly compromised CA2's
// emergency flag from the first rotation must not exempt forged CA2 leaves.
func TestConsecutiveEmergencyRotations(t *testing.T) {
	e := newEnv(t)
	e.raiseLevel(t)
	ca1 := e.currentCA(t)

	// First emergency rotation: CA1 -> CA2.
	ca2 := e.addCA(t, true)
	e.apply(t, cluster.NewActivateClusterCA(uuid.NewString(), testActor, pki.Fingerprint(ca2.Cert)))
	e.apply(t, cluster.NewRemoveClusterCA(uuid.NewString(), testActor, pki.Fingerprint(ca1.Cert)))

	node := uuid.NewString()
	goodCA2, err := e.auth.IssueSelf(e.ctx, node, csr(t))
	if err != nil {
		t.Fatal(err)
	}
	forgedCA2, err := ca2.Issue(csr(t), goodCA2.Identity, e.clock)
	if err != nil {
		t.Fatal(err)
	}

	// Second emergency rotation: CA2 -> CA3.
	ca3 := e.addCA(t, true)
	goodCA3, err := ca3.Issue(csr(t), goodCA2.Identity, e.clock)
	if err != nil {
		t.Fatal(err)
	}

	// Trust phase (CA2 active, CA3 next) and Issue phase (CA3 active, CA2 previous).
	for _, phase := range []string{"trust", "issue"} {
		if err := e.verify(t, goodCA2.Leaf); err != nil {
			t.Errorf("%s: recorded CA2 leaf rejected: %v", phase, err)
		}
		if err := e.verify(t, goodCA3); err != nil {
			t.Errorf("%s: CA3 leaf rejected: %v", phase, err)
		}
		if err := e.verify(t, forgedCA2); !errors.Is(err, ErrUntrustedLeaf) {
			t.Errorf("%s: forged CA2 leaf = %v, want ErrUntrustedLeaf", phase, err)
		}
		if _, err := e.auth.Renew(e.ctx, goodCA2.Identity, forgedCA2, csr(t)); !errors.Is(err, ErrUntrustedLeaf) {
			t.Errorf("%s: renew forged CA2 leaf = %v, want ErrUntrustedLeaf", phase, err)
		}
		if phase == "trust" {
			e.apply(t, cluster.NewActivateClusterCA(uuid.NewString(), testActor, pki.Fingerprint(ca3.Cert)))
		}
	}

	// Cross-CA serial check (partial #50): a forged CA2 leaf reusing a serial
	// recorded under CA3 must not be accepted.
	recordedCA3, err := e.auth.IssueSelf(e.ctx, node, csr(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := e.auth.AcceptLeaf(e.ctx, recordedCA3.Leaf); err != nil {
		t.Fatalf("recorded CA3 leaf rejected: %v", err)
	}
	rec, err := e.state.GetIssuedCert(e.ctx, pki.SerialString(recordedCA3.Leaf))
	if err != nil || rec.CAFingerprint != pki.Fingerprint(ca3.Cert) {
		t.Fatalf("unexpected CA3 record: %+v %v", rec, err)
	}
	// Mutating a CA2-signed cert isn't possible without matching serial, so test
	// AcceptLeaf directly by storing a fake record under CA3 with forgedCA2's serial.
	e.apply(t, cluster.NewRecordIssuedCertificate(uuid.NewString(), pki.SerialString(forgedCA2), node, pki.Fingerprint(ca3.Cert), forgedCA2.NotAfter.UnixMilli()))
	if err := e.auth.AcceptLeaf(e.ctx, forgedCA2); !errors.Is(err, ErrUntrustedLeaf) {
		t.Fatalf("cross-CA serial accepted: err = %v, want ErrUntrustedLeaf", err)
	}
}

func TestReissueReplacesACertificateThatIsNotDue(t *testing.T) {
	e := newEnv(t)
	nc := &NodeCert{DataDir: e.dir, NodeID: uuid.NewString(), Now: e.auth.Now}
	if err := nc.EnsureSelf(e.ctx, e.auth, true, e.clock); err != nil {
		t.Fatal(err)
	}
	first := pki.SerialString(nc.Leaf())
	e.raiseLevel(t)
	e.addCA(t, false)
	issue := func(ctx context.Context, der []byte) (Issued, error) { return e.auth.IssueSelf(ctx, nc.NodeID, der) }
	if err := nc.Renew(e.ctx, e.clock, e.auth.Algorithm, issue); err != nil || pki.SerialString(nc.Leaf()) != first {
		t.Fatalf("Renew replaced a certificate that is not due (err %v)", err)
	}
	if err := nc.Reissue(e.ctx, e.auth.Algorithm, issue); err != nil || pki.SerialString(nc.Leaf()) == first {
		t.Fatalf("Reissue kept the certificate (err %v)", err)
	}
	if len(nc.BundleFingerprints()) != 2 {
		t.Errorf("bundle after Reissue = %v, want both CAs", nc.BundleFingerprints())
	}
}

// forgeWithSerial signs a certificate with the stolen CA key that copies the
// serial and identity of like, which are public.
func forgeWithSerial(t *testing.T, ca *pki.CA, like *x509.Certificate) *x509.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: like.SerialNumber, Subject: like.Subject, URIs: like.URIs, DNSNames: like.DNSNames, IPAddresses: like.IPAddresses,
		NotBefore: like.NotBefore, NotAfter: like.NotAfter, KeyUsage: like.KeyUsage, ExtKeyUsage: like.ExtKeyUsage,
		BasicConstraintsValid: like.BasicConstraintsValid, ExtraExtensions: nil,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.Cert, key.Public(), ca.Key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return cert
}

// TestForgedCertificateWithRecordedSerial covers audit #50 and #144: the serial
// and node ID of a record do not help the thief of the CA key.
func TestForgedCertificateWithRecordedSerial(t *testing.T) {
	e := newEnv(t)
	e.raiseLevel(t)
	old := e.currentCA(t)
	good, err := e.auth.IssueSelf(e.ctx, uuid.NewString(), csr(t))
	if err != nil {
		t.Fatal(err)
	}
	forged := forgeWithSerial(t, old, good.Leaf)
	if id, err := pki.IdentityOf(forged); err != nil || id != good.Identity {
		t.Fatalf("identity of the forged certificate = %+v, %v; the test needs %+v", id, err, good.Identity)
	}

	// Before any rotation the forged certificate must not buy a recorded one.
	if _, err := e.auth.Renew(e.ctx, good.Identity, forged, csr(t)); !errors.Is(err, ErrUntrustedLeaf) {
		t.Errorf("renewal before the rotation: err = %v, want ErrUntrustedLeaf", err)
	}
	next := e.addCA(t, true)
	for _, phase := range []string{"trust", "issue"} {
		if err := e.verify(t, good.Leaf); err != nil {
			t.Errorf("%s: recorded leaf: %v", phase, err)
		}
		if err := e.verify(t, forged); !errors.Is(err, ErrUntrustedLeaf) {
			t.Errorf("%s: forged leaf: err = %v, want ErrUntrustedLeaf", phase, err)
		}
		if _, err := e.auth.Renew(e.ctx, good.Identity, forged, csr(t)); !errors.Is(err, ErrUntrustedLeaf) {
			t.Errorf("%s: renewal of the forged leaf: err = %v, want ErrUntrustedLeaf", phase, err)
		}
		if phase == "trust" {
			e.apply(t, cluster.NewActivateClusterCA(uuid.NewString(), testActor, pki.Fingerprint(next.Cert)))
		}
	}
}

// TestRecordWithoutFingerprint: a record from before the update still allows a
// renewal, but proves nothing in an emergency rotation at command level 17.
func TestRecordWithoutFingerprint(t *testing.T) {
	for level, want := range map[uint32]error{cluster.HardeningCommandLevel - 1: nil, cluster.HardeningCommandLevel: ErrUntrustedLeaf} {
		e := newEnv(t)
		e.apply(t, cluster.NewSetFeatureLevel(uuid.NewString(), cluster.HardeningCommandLevel-1))
		issued, err := e.auth.IssueSelf(e.ctx, uuid.NewString(), csr(t))
		if err != nil {
			t.Fatal(err)
		}
		if level == cluster.HardeningCommandLevel {
			e.raiseLevel(t)
		}
		renewed, err := e.auth.Renew(e.ctx, issued.Identity, issued.Leaf, csr(t))
		if err != nil {
			t.Fatalf("level %d: renewal: %v", level, err)
		}
		e.addCA(t, true)
		if err := e.verify(t, issued.Leaf); !errors.Is(err, want) {
			t.Errorf("level %d: old record in the emergency: err = %v, want %v", level, err, want)
		}
		if err := e.verify(t, renewed.Leaf); err != nil {
			t.Errorf("level %d: renewed certificate: %v", level, err)
		}
	}
}

// TestOldRecordRenewsOnlyOnce: the serial of a certificate from before the
// update is public. Once its node has a certificate with a fingerprint, the
// thief of the CA key cannot use the old serial to get a recorded one.
func TestOldRecordRenewsOnlyOnce(t *testing.T) {
	e := newEnv(t)
	e.apply(t, cluster.NewSetFeatureLevel(uuid.NewString(), cluster.HardeningCommandLevel-1))
	issued, err := e.auth.IssueSelf(e.ctx, uuid.NewString(), csr(t))
	if err != nil {
		t.Fatal(err)
	}
	forged := forgeWithSerial(t, e.currentCA(t), issued.Leaf)
	e.raiseLevel(t)
	if _, err := e.auth.Renew(e.ctx, issued.Identity, issued.Leaf, csr(t)); err != nil {
		t.Fatal(err)
	}
	// The answer may have been lost, so the node may ask again for a while.
	if _, err := e.auth.Renew(e.ctx, issued.Identity, issued.Leaf, csr(t)); err != nil {
		t.Errorf("retry of the renewal: %v", err)
	}
	e.clock = e.clock.Add(renewalRetryWindow + 5*time.Minute)
	if _, err := e.auth.Renew(e.ctx, issued.Identity, forged, csr(t)); !errors.Is(err, ErrUntrustedLeaf) {
		t.Errorf("renewal with the old serial after the window: err = %v, want ErrUntrustedLeaf", err)
	}
}

// TestInstallChecksTrust covers the trust checks of a renewal (audit #59,
// X-28deef2a8e): the certificate must be signed by a currently trusted CA of
// the same cluster, and the bundle holds at most two self-signed CAs of that
// cluster across the 3-phase ADR 0039 progression.
func TestInstallChecksTrust(t *testing.T) {
	now := time.Now()
	newCA := func(clusterID string) *pki.CA {
		ca, err := pki.NewCA(clusterID, pki.DefaultAlgorithm, now)
		if err != nil {
			t.Fatal(err)
		}
		return ca
	}
	oldCA, nextCA, foreign, otherCluster := newCA("c1"), newCA("c1"), newCA("c1"), newCA("c2")
	id := pki.Identity{ClusterID: "c1", NodeID: "n1", Role: pki.RoleProbe}
	install := func(nc *NodeCert, signer, ca *pki.CA, bundle []*pki.CA) error {
		key, csr, err := nc.NewCSR(pki.DefaultAlgorithm)
		if err != nil {
			return err
		}
		leaf, err := signer.Issue(csr, id, now)
		if err != nil {
			return err
		}
		issued := Issued{ChainDER: [][]byte{leaf.Raw, ca.Cert.Raw}}
		for _, c := range bundle {
			issued.BundleDER = append(issued.BundleDER, c.Cert.Raw)
		}
		return nc.Install(key, issued)
	}

	t.Run("3-phase ADR 0039 rotation succeeds", func(t *testing.T) {
		nc := &NodeCert{DataDir: t.TempDir(), NodeID: "n1"}
		if err := install(nc, oldCA, oldCA, []*pki.CA{oldCA}); err != nil {
			t.Fatalf("initial install: %v", err)
		}
		// Phase 1: oldCA adds nextCA to the bundle.
		if err := install(nc, oldCA, oldCA, []*pki.CA{oldCA, nextCA}); err != nil {
			t.Fatalf("phase 1 trust: %v", err)
		}
		// Phase 2: nextCA signs once trusted.
		if err := install(nc, nextCA, nextCA, []*pki.CA{oldCA, nextCA}); err != nil {
			t.Fatalf("phase 2 issue: %v", err)
		}
		// Phase 3: nextCA retires oldCA.
		if err := install(nc, nextCA, nextCA, []*pki.CA{nextCA}); err != nil {
			t.Fatalf("phase 3 retire: %v", err)
		}
	})

	tests := []struct {
		name   string
		signer *pki.CA
		ca     *pki.CA
		bundle []*pki.CA
	}{
		{"other signer", foreign, oldCA, []*pki.CA{oldCA}},
		{"CA not in the bundle", nextCA, nextCA, []*pki.CA{oldCA}},
		{"untrusted CA smuggled with old CA", foreign, foreign, []*pki.CA{oldCA, foreign}},
		{"all CAs replaced", foreign, foreign, []*pki.CA{foreign}},
		{"replaced without a bundle", foreign, foreign, nil},
		{"more than 2 CAs in bundle", oldCA, oldCA, []*pki.CA{oldCA, nextCA, foreign}},
		{"other cluster CA in bundle", oldCA, oldCA, []*pki.CA{oldCA, otherCluster}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			nc := &NodeCert{DataDir: t.TempDir(), NodeID: "n1"}
			if err := install(nc, oldCA, oldCA, []*pki.CA{oldCA}); err != nil {
				t.Fatal(err)
			}
			before := nc.Leaf()
			if err := install(nc, tt.signer, tt.ca, tt.bundle); err == nil {
				t.Fatal("Install succeeded, want error")
			}
			if !nc.Leaf().Equal(before) {
				t.Error("a rejected certificate replaced the current one")
			}
		})
	}
}
