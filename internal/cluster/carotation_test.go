// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package cluster

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"strings"
	"testing"
	"time"

	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/pki"
	"github.com/joinsider/pulsequorum/internal/store"
)

// caTestCluster is the cluster the rotation tests run in.
const caTestCluster = "cluster-1"

// caHour is one hour in milliseconds.
const caHour = int64(time.Hour / time.Millisecond)

// recordAt is the command time of the certificate records.
const recordAt = int64(10_000)

// rotationFixture holds the CAs of a test: ca1 is the initial active CA, ca2
// and ca3 are candidates for the rotations. They are read-only after creation.
type rotationFixture struct {
	ca1, ca2, ca3    *pki.CA
	key1, key2, key3 string
}

func newRotationFixture(t *testing.T) rotationFixture {
	t.Helper()
	var f rotationFixture
	f.ca1, f.key1 = testCA(t, caTestCluster)
	f.ca2, f.key2 = testCA(t, caTestCluster)
	f.ca3, f.key3 = testCA(t, caTestCluster)
	return f
}

// caFingerprint returns the fingerprint the rotation commands use for ca.
func caFingerprint(ca *pki.CA) string { return pki.Fingerprint(ca.Cert) }

// newCAReplica returns a replica at command level level whose only CA is ca.
func newCAReplica(t *testing.T, level uint32, ca *pki.CA, keyEnc string) *replica {
	t.Helper()
	r := newReplica(t)
	expectErr(t, r.apply(NewSetFeatureLevel(fmt.Sprintf("level-%d", level), level), 900), nil)
	expectErr(t, r.apply(must(NewPutClusterCA("ca-initial", caFingerprint(ca), caDoc(ca, keyEnc))), 1000), nil)
	return r
}

// rotationCAs returns the stored CAs, active first.
func rotationCAs(t *testing.T, r *replica) []store.ClusterCA {
	t.Helper()
	cas, err := r.st.ListClusterCAs(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return cas
}

// findCA returns the stored CA with the fingerprint, or fails the test.
func findCA(t *testing.T, r *replica, fp string) store.ClusterCA {
	t.Helper()
	for _, ca := range rotationCAs(t, r) {
		if ca.Fingerprint == fp {
			return ca
		}
	}
	t.Fatalf("CA %s is not stored", fp)
	return store.ClusterCA{}
}

// hasCA reports whether a CA with the fingerprint is stored.
func hasCA(t *testing.T, r *replica, fp string) bool {
	t.Helper()
	for _, ca := range rotationCAs(t, r) {
		if ca.Fingerprint == fp {
			return true
		}
	}
	return false
}

// auditCount returns the number of audit entries.
func auditCount(t *testing.T, r *replica) int {
	t.Helper()
	page, err := r.st.ListAudit(t.Context(), store.AuditQuery{Limit: 200})
	if err != nil {
		t.Fatal(err)
	}
	return len(page.Entries)
}

// auditAt returns the audit entries written by the command at raft index.
func auditAt(t *testing.T, r *replica, index uint64) []store.AuditEntry {
	t.Helper()
	page, err := r.st.ListAudit(t.Context(), store.AuditQuery{Limit: 200})
	if err != nil {
		t.Fatal(err)
	}
	var out []store.AuditEntry
	for _, e := range page.Entries {
		if e.Index == index {
			out = append(out, e)
		}
	}
	return out
}

// Command builders. The rotation commands are sent by the local CLI or the
// leader; the record uses the system actor "pki" that NewRecordIssuedCertificate sets.

func addCmd(req string, ca *pki.CA, keyEnc string) *pb.Command {
	return NewAddClusterCA(req, cliActor, AddClusterCADocument{
		Fingerprint: caFingerprint(ca), CertDER: ca.Cert.Raw, KeyEnc: keyEnc,
	})
}

func emergencyAddCmd(req string, ca *pki.CA, keyEnc string) *pb.Command {
	return NewAddClusterCA(req, cliActor, AddClusterCADocument{
		Fingerprint: caFingerprint(ca), CertDER: ca.Cert.Raw, KeyEnc: keyEnc, Emergency: true, Manual: true,
	})
}

func activateCmd(req, fp string) *pb.Command { return NewActivateClusterCA(req, cliActor, fp) }

func removeCmd(req, fp string) *pb.Command { return NewRemoveClusterCA(req, cliActor, fp) }

// makeCert creates a certificate for pub, issued by parent (nil: self-signed)
// and signed with signer.
func makeCert(t *testing.T, tmpl *x509.Certificate, pub any, parent *x509.Certificate, signer any) *x509.Certificate {
	t.Helper()
	if parent == nil {
		parent = tmpl
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, pub, signer)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return cert
}

// caTemplate returns a template for a CA certificate of caTestCluster, or for
// a certificate that is not a CA when isCA is false.
func caTemplate(isCA, maxPathLenZero bool) *x509.Certificate {
	now := time.Now()
	return &x509.Certificate{
		SerialNumber:          big.NewInt(5),
		Subject:               pkix.Name{CommonName: "Test CA"},
		NotBefore:             now.Add(-time.Minute),
		NotAfter:              now.Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  isCA,
		MaxPathLenZero:        maxPathLenZero,
		URIs:                  []*url.URL{{Scheme: "uc", Host: caTestCluster, Path: "/ca"}},
	}
}

// runSteps applies the steps at 2000, 2100, ... and checks that each succeeds.
func runSteps(t *testing.T, r *replica, steps []*pb.Command) {
	t.Helper()
	for i, s := range steps {
		expectErr(t, r.apply(s, 2000+int64(i)*100), nil)
	}
}

// TestCARotationLevelGate covers the level: below 13 every rotation command
// and the record of an issued certificate is rejected with no effect and no
// audit entry; at 13 the same command is accepted.
func TestCARotationLevelGate(t *testing.T) {
	t.Parallel()
	f := newRotationFixture(t)
	fp1, fp2 := caFingerprint(f.ca1), caFingerprint(f.ca2)
	tests := []struct {
		name  string
		steps []*pb.Command
		cmd   *pb.Command
	}{
		{"add", nil, addCmd("gate-add", f.ca2, f.key2)},
		{"activate", []*pb.Command{addCmd("gate-step-add", f.ca2, f.key2)}, activateCmd("gate-activate", fp2)},
		{"remove", []*pb.Command{addCmd("gate-step-add", f.ca2, f.key2)}, removeCmd("gate-remove", fp2)},
		{"record", nil, NewRecordIssuedCertificate("gate-record", "1a2b", "node-1", fp1, 100*caHour)},
	}
	for _, tt := range tests {
		t.Run(tt.name+" below level 13", func(t *testing.T) {
			t.Parallel()
			r := newCAReplica(t, CARotationCommandLevel-1, f.ca1, f.key1)
			before := auditCount(t, r)
			checkCode(t, r.apply(tt.cmd, 5000).Err, CodeUnsupported)
			if n := auditCount(t, r); n != before {
				t.Errorf("audit entries = %d, want %d: a rejected command must not write", n, before)
			}
			if n := len(rotationCAs(t, r)); n != 1 {
				t.Errorf("stored CAs = %d, want 1", n)
			}
		})
		t.Run(tt.name+" at level 13", func(t *testing.T) {
			t.Parallel()
			r := newCAReplica(t, CARotationCommandLevel, f.ca1, f.key1)
			runSteps(t, r, tt.steps)
			expectErr(t, r.apply(tt.cmd, 5000), nil)
		})
	}
}

// TestCARotationActors covers FA-PKI-05: only the system or the local CLI
// with an ID may propose rotation commands. Users, API tokens and an empty
// actor are rejected, and nothing is written.
func TestCARotationActors(t *testing.T) {
	t.Parallel()
	f := newRotationFixture(t)
	fp1, fp2 := caFingerprint(f.ca1), caFingerprint(f.ca2)
	withActor := func(c *pb.Command, actor *pb.Actor) *pb.Command {
		c.Actor = actor
		return c
	}
	builders := []struct {
		name  string
		build func(actor *pb.Actor) *pb.Command
	}{
		{"add", func(a *pb.Actor) *pb.Command { return withActor(addCmd("actor-add", f.ca2, f.key2), a) }},
		{"activate", func(a *pb.Actor) *pb.Command { return withActor(activateCmd("actor-activate", fp2), a) }},
		{"remove", func(a *pb.Actor) *pb.Command { return withActor(removeCmd("actor-remove", fp2), a) }},
		{"record", func(a *pb.Actor) *pb.Command {
			return withActor(NewRecordIssuedCertificate("actor-record", "1a2b", "node-1", fp1, 100*caHour), a)
		}},
	}
	actors := []struct {
		name  string
		actor *pb.Actor
	}{
		{"no actor", nil},
		{"unspecified actor", &pb.Actor{Kind: pb.Actor_KIND_UNSPECIFIED}},
		{"user", &pb.Actor{Kind: pb.Actor_KIND_USER, Id: "u-admin", Name: "Ada"}},
		{"API token", &pb.Actor{Kind: pb.Actor_KIND_API_TOKEN, Id: "tok_abcdefghijklmnop"}},
		{"system without ID", &pb.Actor{Kind: pb.Actor_KIND_SYSTEM}},
	}
	for _, b := range builders {
		for _, a := range actors {
			t.Run(b.name+" by "+a.name, func(t *testing.T) {
				t.Parallel()
				r := newCAReplica(t, CARotationCommandLevel, f.ca1, f.key1)
				before := auditCount(t, r)
				checkCode(t, r.apply(b.build(a.actor), 5000).Err, CodeInvalid)
				if n := auditCount(t, r); n != before {
					t.Errorf("audit entries = %d, want %d", n, before)
				}
				if n := len(rotationCAs(t, r)); n != 1 {
					t.Errorf("stored CAs = %d, want 1", n)
				}
			})
		}
	}
}

// TestCARotationTenantRejected covers the rule that CA commands have no tenant.
func TestCARotationTenantRejected(t *testing.T) {
	t.Parallel()
	f := newRotationFixture(t)
	fp1, fp2 := caFingerprint(f.ca1), caFingerprint(f.ca2)
	cmds := map[string]*pb.Command{
		"add":      addCmd("tenant-add", f.ca2, f.key2),
		"activate": activateCmd("tenant-activate", fp2),
		"remove":   removeCmd("tenant-remove", fp1),
		"record":   NewRecordIssuedCertificate("tenant-record", "1a2b", "node-1", fp1, 100*caHour),
	}
	for name, cmd := range cmds {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newCAReplica(t, CARotationCommandLevel, f.ca1, f.key1)
			cmd.TenantId = DefaultTenantID
			checkCode(t, r.apply(cmd, 5000).Err, CodeInvalid)
		})
	}
}

// TestCAAddHappyPath covers the stored next CA: its state, its creation time
// and the emergency and manual flags. The active CA stays first.
func TestCAAddHappyPath(t *testing.T) {
	t.Parallel()
	f := newRotationFixture(t)
	r := newCAReplica(t, CARotationCommandLevel, f.ca1, f.key1)
	expectErr(t, r.apply(NewAddClusterCA("add-2", cliActor, AddClusterCADocument{
		Fingerprint: caFingerprint(f.ca2), CertDER: f.ca2.Cert.Raw, KeyEnc: f.key2, Emergency: true, Manual: true,
	}), 5000), nil)

	cas := rotationCAs(t, r)
	if len(cas) != 2 || cas[0].Fingerprint != caFingerprint(f.ca1) || cas[0].State != store.CAStateActive {
		t.Fatalf("CAs = %+v, want the active CA first", cas)
	}
	next := findCA(t, r, caFingerprint(f.ca2))
	switch {
	case next.State != store.CAStateNext:
		t.Errorf("state = %q, want %q", next.State, store.CAStateNext)
	case next.ClusterID != caTestCluster:
		t.Errorf("cluster ID = %q, want %q", next.ClusterID, caTestCluster)
	case string(next.CertDER) != string(f.ca2.Cert.Raw) || next.KeyEnc != f.key2:
		t.Error("certificate or key differ from the command")
	case next.CreatedMs != 5000:
		t.Errorf("created = %d, want the command time 5000", next.CreatedMs)
	case next.ActivatedMs != 0:
		t.Errorf("activated = %d, want 0 before activation", next.ActivatedMs)
	case !next.Emergency || !next.Manual:
		t.Errorf("emergency = %v, manual = %v, want both true", next.Emergency, next.Manual)
	}
}

// TestCAAddRejects covers the checks of a new CA against the active one and
// against the rotation in progress.
func TestCAAddRejects(t *testing.T) {
	t.Parallel()
	f := newRotationFixture(t)
	fp1, fp2, fp3 := caFingerprint(f.ca1), caFingerprint(f.ca2), caFingerprint(f.ca3)
	other, otherKey := testCA(t, "cluster-2")
	plainKey2, err := f.ca2.MarshalKey()
	if err != nil {
		t.Fatal(err)
	}
	p256, err := pki.NewKey(pki.ECDSAP256)
	if err != nil {
		t.Fatal(err)
	}
	p384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	notCA := makeCert(t, caTemplate(false, false), p256.Public(), nil, p256)
	noPathZero := makeCert(t, caTemplate(true, false), p256.Public(), nil, p256)
	p384CA := makeCert(t, caTemplate(true, true), &p384.PublicKey, nil, p384)
	// Signed by the active CA: the certificate is not self-signed.
	foreign := makeCert(t, caTemplate(true, true), p256.Public(), f.ca1.Cert, f.ca1.Key)

	addDoc := func(fp string, certDER []byte, keyEnc string) *pb.Command {
		return NewAddClusterCA("add-bad", cliActor, AddClusterCADocument{Fingerprint: fp, CertDER: certDER, KeyEnc: keyEnc})
	}
	valid3 := addDoc(fp3, f.ca3.Cert.Raw, f.key3)
	addNext := addCmd("step-add", f.ca2, f.key2)
	activateNext := activateCmd("step-activate", fp2)

	tests := []struct {
		name  string
		steps []*pb.Command
		cmd   *pb.Command
		want  error
	}{
		{"rotation in progress (next)", []*pb.Command{addNext}, valid3, store.ErrConflict},
		{"rotation in progress (next and previous)", []*pb.Command{addNext, activateNext}, valid3, store.ErrConflict},
		{"CA of another cluster", nil, addDoc(caFingerprint(other), other.Cert.Raw, otherKey), ErrInvalidCommand},
		{"same key as the active CA", nil, addDoc(fp1, f.ca1.Cert.Raw, f.key1), ErrInvalidCommand},
		{"unencrypted key", nil, addDoc(fp2, f.ca2.Cert.Raw, base64.StdEncoding.EncodeToString(plainKey2)), ErrInvalidCommand},
		{"fingerprint of another key", nil, addDoc(fp3, f.ca2.Cert.Raw, f.key2), ErrInvalidCommand},
		{"certificate is not a CA", nil, addDoc(pki.Fingerprint(notCA), notCA.Raw, f.key2), ErrInvalidCommand},
		{"CA without MaxPathLenZero", nil, addDoc(pki.Fingerprint(noPathZero), noPathZero.Raw, f.key2), ErrInvalidCommand},
		{"key is P-384", nil, addDoc(pki.Fingerprint(p384CA), p384CA.Raw, f.key2), ErrInvalidCommand},
		{"CA not self-signed", nil, addDoc(pki.Fingerprint(foreign), foreign.Raw, f.key2), ErrInvalidCommand},
		{"garbage certificate", nil, addDoc(fp2, []byte("garbage"), f.key2), ErrInvalidCommand},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := newCAReplica(t, CARotationCommandLevel, f.ca1, f.key1)
			runSteps(t, r, tt.steps)
			before := len(rotationCAs(t, r))
			expectErr(t, r.apply(tt.cmd, 3000), tt.want)
			if n := len(rotationCAs(t, r)); n != before {
				t.Errorf("stored CAs = %d, want %d after the rejection", n, before)
			}
		})
	}
}

// TestCAActivateRejects covers the conflicts of Activate: the target must be
// the CA waiting for activation, and only during a rotation.
func TestCAActivateRejects(t *testing.T) {
	t.Parallel()
	f := newRotationFixture(t)
	fp1, fp2, fp3 := caFingerprint(f.ca1), caFingerprint(f.ca2), caFingerprint(f.ca3)
	addNext := addCmd("step-add", f.ca2, f.key2)
	activateNext := activateCmd("step-activate", fp2)
	tests := []struct {
		name  string
		steps []*pb.Command
		cmd   *pb.Command
	}{
		{"no rotation", nil, activateCmd("act", fp2)},
		{"unknown fingerprint", []*pb.Command{addNext}, activateCmd("act", fp3)},
		{"the active CA", []*pb.Command{addNext}, activateCmd("act", fp1)},
		{"already activated", []*pb.Command{addNext, activateNext}, activateCmd("act", fp2)},
		{"emergency rollback", []*pb.Command{emergencyAddCmd("step-add", f.ca2, f.key2), activateNext}, activateCmd("act", fp1)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := newCAReplica(t, CARotationCommandLevel, f.ca1, f.key1)
			runSteps(t, r, tt.steps)
			expectErr(t, r.apply(tt.cmd, 3000), store.ErrConflict)
		})
	}
}

// TestCAActivateSwapsCAs covers the swap: the next CA becomes active with the
// command time, the old one becomes previous and keeps its activation time.
func TestCAActivateSwapsCAs(t *testing.T) {
	t.Parallel()
	f := newRotationFixture(t)
	r := newCAReplica(t, CARotationCommandLevel, f.ca1, f.key1)
	runSteps(t, r, []*pb.Command{addCmd("step-add", f.ca2, f.key2)})
	expectErr(t, r.apply(activateCmd("act-2", caFingerprint(f.ca2)), 3000), nil)

	cas := rotationCAs(t, r)
	if len(cas) != 2 || cas[0].Fingerprint != caFingerprint(f.ca2) {
		t.Fatalf("CAs = %+v, want the activated CA first", cas)
	}
	if cas[0].State != store.CAStateActive || cas[0].ActivatedMs != 3000 {
		t.Errorf("active CA state = %q, activated = %d; want active at 3000", cas[0].State, cas[0].ActivatedMs)
	}
	old := findCA(t, r, caFingerprint(f.ca1))
	if old.State != store.CAStatePrevious {
		t.Errorf("old CA state = %q, want %q", old.State, store.CAStatePrevious)
	}
}

// TestCAActivateDeletesUnusedJoinTokens covers the rule that a join token of
// the old CA must not be redeemable again: unused tokens go, used ones stay.
func TestCAActivateDeletesUnusedJoinTokens(t *testing.T) {
	t.Parallel()
	f := newRotationFixture(t)
	r := newCAReplica(t, CARotationCommandLevel, f.ca1, f.key1)
	const created, expires = int64(10_000), int64(20_000)
	expectErr(t, r.apply(must(NewPutJoinToken("mk-platform", "tok-platform", JoinTokenDocument{
		SecretHash: pki.HashSecret("platform"), Role: "voter", ExpiresMs: expires,
	})), created), nil)
	// A tenant-bound probe token is created by a signed-in user (FA-PKI-02).
	tenantToken := must(NewPutJoinToken("mk-tenant", "tok-tenant", JoinTokenDocument{
		SecretHash: pki.HashSecret("tenant"), Role: "probe", TenantID: DefaultTenantID, ExpiresMs: expires,
	}))
	tenantToken.Actor = &pb.Actor{Kind: pb.Actor_KIND_USER, Id: "u-admin", Name: "Ada"}
	expectErr(t, r.apply(tenantToken, created), nil)
	expectErr(t, r.apply(must(NewPutJoinToken("mk-used", "tok-used", JoinTokenDocument{
		SecretHash: pki.HashSecret("used"), Role: "voter", ExpiresMs: expires,
	})), created), nil)
	expectErr(t, r.apply(NewRedeemJoinToken("redeem-used", "tok-used", pki.HashSecret("used"), "node-u"), 10_500), nil)

	runSteps(t, r, []*pb.Command{addCmd("step-add", f.ca2, f.key2)})
	expectErr(t, r.apply(activateCmd("act-2", caFingerprint(f.ca2)), 12_000), nil)

	for _, id := range []string{"tok-platform", "tok-tenant"} {
		if _, err := r.st.GetJoinToken(t.Context(), id); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("unused token %s: error = %v, want ErrNotFound", id, err)
		}
	}
	used, err := r.st.GetJoinToken(t.Context(), "tok-used")
	if err != nil {
		t.Fatalf("used token: %v", err)
	}
	if used.UsedMs != 10_500 || used.UsedBy != "node-u" {
		t.Errorf("used token = %+v, want used at 10500 by node-u", used)
	}
}

// TestCAActivateRollback covers the rollback: activating the previous CA makes
// the CA that was active before it next again, with its activation time kept.
func TestCAActivateRollback(t *testing.T) {
	t.Parallel()
	f := newRotationFixture(t)
	r := newCAReplica(t, CARotationCommandLevel, f.ca1, f.key1)
	runSteps(t, r, []*pb.Command{addCmd("step-add", f.ca2, f.key2)})
	expectErr(t, r.apply(activateCmd("act-2", caFingerprint(f.ca2)), 3000), nil)
	expectErr(t, r.apply(activateCmd("rollback", caFingerprint(f.ca1)), 4000), nil)

	restored := findCA(t, r, caFingerprint(f.ca1))
	if restored.State != store.CAStateActive || restored.ActivatedMs != 4000 {
		t.Errorf("restored CA state = %q, activated = %d; want active at 4000", restored.State, restored.ActivatedMs)
	}
	rolledBack := findCA(t, r, caFingerprint(f.ca2))
	if rolledBack.State != store.CAStateNext || rolledBack.ActivatedMs != 3000 {
		t.Errorf("rolled back CA state = %q, activated = %d; want next, activated 3000 kept",
			rolledBack.State, rolledBack.ActivatedMs)
	}
}

// TestCARemove covers Remove: the CA that is not active can be removed, the
// active CA and unknown ones cannot, and an emergency next CA cannot be
// removed. An emergency rotation can be finished by removing the previous CA.
func TestCARemove(t *testing.T) {
	t.Parallel()
	f := newRotationFixture(t)
	fp1, fp2, fp3 := caFingerprint(f.ca1), caFingerprint(f.ca2), caFingerprint(f.ca3)
	addNext := addCmd("step-add", f.ca2, f.key2)
	activateNext := activateCmd("step-activate", fp2)
	tests := []struct {
		name  string
		steps []*pb.Command
		cmd   *pb.Command
		want  error
	}{
		{"active CA", nil, removeCmd("rm", fp1), store.ErrConflict},
		{"no rotation, unknown fingerprint", nil, removeCmd("rm", fp2), store.ErrConflict},
		{"unknown fingerprint during rotation", []*pb.Command{addNext}, removeCmd("rm", fp3), store.ErrConflict},
		{"emergency next CA", []*pb.Command{emergencyAddCmd("step-add", f.ca2, f.key2)}, removeCmd("rm", fp2), store.ErrConflict},
		{"next CA (abort)", []*pb.Command{addNext}, removeCmd("rm", fp2), nil},
		{"previous CA after a complete rotation", []*pb.Command{addNext, activateNext}, removeCmd("rm", fp1), nil},
		{"previous CA after an emergency rotation", []*pb.Command{emergencyAddCmd("step-add", f.ca2, f.key2), activateNext}, removeCmd("rm", fp1), nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := newCAReplica(t, CARotationCommandLevel, f.ca1, f.key1)
			runSteps(t, r, tt.steps)
			expectErr(t, r.apply(tt.cmd, 5000), tt.want)
		})
	}
}

// TestCARemovePreviousDeletesIssuedCerts covers the removal of the previous CA
// with the certificates it issued, while the certificates of the active CA stay.
func TestCARemovePreviousDeletesIssuedCerts(t *testing.T) {
	t.Parallel()
	f := newRotationFixture(t)
	fp1, fp2 := caFingerprint(f.ca1), caFingerprint(f.ca2)
	r := newCAReplica(t, CARotationCommandLevel, f.ca1, f.key1)
	notAfter := recordAt + 100*caHour
	expectErr(t, r.apply(NewRecordIssuedCertificate("rec-old", "1a", "node-1", fp1, notAfter), recordAt), nil)
	runSteps(t, r, []*pb.Command{addCmd("step-add", f.ca2, f.key2), activateCmd("step-activate", fp2)})
	expectErr(t, r.apply(NewRecordIssuedCertificate("rec-new", "2b", "node-2", fp2, notAfter), recordAt), nil)

	expectErr(t, r.apply(removeCmd("rm-previous", fp1), 5000), nil)
	if hasCA(t, r, fp1) {
		t.Error("previous CA is still stored")
	}
	if _, err := r.st.GetIssuedCert(t.Context(), "1a"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("certificate of the removed CA: error = %v, want ErrNotFound", err)
	}
	if _, err := r.st.GetIssuedCert(t.Context(), "2b"); err != nil {
		t.Errorf("certificate of the active CA: %v", err)
	}
}

// TestCARecordIssuedCertificate covers FA-PKI-05 for records: strict serial and
// node rules, the expiry, the active CA only, and the uniqueness of serials.
func TestCARecordIssuedCertificate(t *testing.T) {
	t.Parallel()
	f := newRotationFixture(t)
	fp1, fp2, fp3 := caFingerprint(f.ca1), caFingerprint(f.ca2), caFingerprint(f.ca3)
	future := 100 * caHour
	addNext := addCmd("step-add", f.ca2, f.key2)
	activateNext := activateCmd("step-activate", fp2)
	tests := []struct {
		name     string
		steps    []*pb.Command
		serial   string
		node     string
		caFP     string
		notAfter int64
		want     error
	}{
		{"valid", nil, "1a2b", "node-1", fp1, future, nil},
		{"serial of 40 characters", nil, strings.Repeat("a", 40), "node-1", fp1, future, nil},
		{"serial of 41 characters", nil, strings.Repeat("a", 41), "node-1", fp1, future, ErrInvalidCommand},
		{"upper-case serial", nil, "1A2B", "node-1", fp1, future, ErrInvalidCommand},
		{"empty serial", nil, "", "node-1", fp1, future, ErrInvalidCommand},
		{"non-hex serial", nil, "xyz", "node-1", fp1, future, ErrInvalidCommand},
		{"empty node ID", nil, "1a2b", "", fp1, future, ErrInvalidCommand},
		{"node ID with a space", nil, "1a2b", "node 1", fp1, future, ErrInvalidCommand},
		{"node ID of 129 characters", nil, "1a2b", strings.Repeat("n", 129), fp1, future, ErrInvalidCommand},
		{"expires at the command time", nil, "1a2b", "node-1", fp1, recordAt, ErrInvalidCommand},
		{"expired before the command time", nil, "1a2b", "node-1", fp1, recordAt - 1, ErrInvalidCommand},
		{"next CA is not active", []*pb.Command{addNext}, "1a2b", "node-1", fp2, future, store.ErrConflict},
		{"previous CA is not active", []*pb.Command{addNext, activateNext}, "1a2b", "node-1", fp1, future, store.ErrConflict},
		{"unknown CA", nil, "1a2b", "node-1", fp3, future, store.ErrConflict},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := newCAReplica(t, CARotationCommandLevel, f.ca1, f.key1)
			runSteps(t, r, tt.steps)
			cmd := NewRecordIssuedCertificate("rec", tt.serial, tt.node, tt.caFP, tt.notAfter)
			expectErr(t, r.apply(cmd, recordAt), tt.want)
		})
	}
}

// TestCARecordStoresCertificate checks the stored fields of an accepted record.
func TestCARecordStoresCertificate(t *testing.T) {
	t.Parallel()
	f := newRotationFixture(t)
	r := newCAReplica(t, CARotationCommandLevel, f.ca1, f.key1)
	notAfter := recordAt + 100*caHour
	expectErr(t, r.apply(NewRecordIssuedCertificate("rec", "1a2b", "node-1", caFingerprint(f.ca1), notAfter), recordAt), nil)
	got, err := r.st.GetIssuedCert(t.Context(), "1a2b")
	if err != nil {
		t.Fatal(err)
	}
	want := store.IssuedCert{Serial: "1a2b", NodeID: "node-1", CAFingerprint: caFingerprint(f.ca1), NotAfterMs: notAfter, IssuedMs: recordAt}
	if got != want {
		t.Errorf("stored certificate = %+v, want %+v", got, want)
	}
}

// TestCARecordDuplicateSerial covers a serial that is recorded twice under two
// request IDs: the second one is a conflict and the first one stays.
func TestCARecordDuplicateSerial(t *testing.T) {
	t.Parallel()
	f := newRotationFixture(t)
	r := newCAReplica(t, CARotationCommandLevel, f.ca1, f.key1)
	fp1 := caFingerprint(f.ca1)
	notAfter := recordAt + 100*caHour
	expectErr(t, r.apply(NewRecordIssuedCertificate("rec-1", "dd01", "node-1", fp1, notAfter), recordAt), nil)
	expectErr(t, r.apply(NewRecordIssuedCertificate("rec-2", "dd01", "node-2", fp1, notAfter), recordAt+100), store.ErrConflict)
	got, err := r.st.GetIssuedCert(t.Context(), "dd01")
	if err != nil || got.NodeID != "node-1" {
		t.Errorf("stored certificate = %+v, %v; want the first record", got, err)
	}
}

// TestCARecordPrunesExpired covers the pruning of certificates that expired
// before the command time.
func TestCARecordPrunesExpired(t *testing.T) {
	t.Parallel()
	f := newRotationFixture(t)
	r := newCAReplica(t, CARotationCommandLevel, f.ca1, f.key1)
	fp1 := caFingerprint(f.ca1)
	expectErr(t, r.apply(NewRecordIssuedCertificate("rec-a", "aa", "node-1", fp1, 20_000), 10_000), nil)
	later := int64(30_000)
	expectErr(t, r.apply(NewRecordIssuedCertificate("rec-b", "bb", "node-2", fp1, later+caHour), later), nil)

	if _, err := r.st.GetIssuedCert(t.Context(), "aa"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("expired certificate: error = %v, want ErrNotFound", err)
	}
	if _, err := r.st.GetIssuedCert(t.Context(), "bb"); err != nil {
		t.Errorf("current certificate: %v", err)
	}
}

// TestCARotationTwice covers two complete rotations in a row: each one swaps
// the CAs and removes the previous one, and one CA is left at the end.
func TestCARotationTwice(t *testing.T) {
	t.Parallel()
	f := newRotationFixture(t)
	fp1, fp2, fp3 := caFingerprint(f.ca1), caFingerprint(f.ca2), caFingerprint(f.ca3)
	r := newCAReplica(t, CARotationCommandLevel, f.ca1, f.key1)
	steps := []struct {
		cmd *pb.Command
		at  int64
	}{
		{addCmd("r1-add", f.ca2, f.key2), 2000},
		{activateCmd("r1-activate", fp2), 3000},
		{removeCmd("r1-remove", fp1), 4000},
		{addCmd("r2-add", f.ca3, f.key3), 5000},
		{activateCmd("r2-activate", fp3), 6000},
		{removeCmd("r2-remove", fp2), 7000},
	}
	for _, s := range steps {
		expectErr(t, r.apply(s.cmd, s.at), nil)
	}
	cas := rotationCAs(t, r)
	if len(cas) != 1 || cas[0].Fingerprint != fp3 || cas[0].State != store.CAStateActive || cas[0].ActivatedMs != 6000 {
		t.Errorf("CAs = %+v, want only the third CA, active since 6000", cas)
	}
}

// TestCARotationAudit covers the audit entries of the rotation: the action,
// the object and the actor of each command.
func TestCARotationAudit(t *testing.T) {
	t.Parallel()
	f := newRotationFixture(t)
	fp1, fp2 := caFingerprint(f.ca1), caFingerprint(f.ca2)
	r := newCAReplica(t, CARotationCommandLevel, f.ca1, f.key1)
	notAfter := recordAt + 100*caHour
	tests := []struct {
		cmd        *pb.Command
		action     string
		objectKind string
		objectID   string
		actorID    string
	}{
		{addCmd("audit-add", f.ca2, f.key2), "cluster_ca.add", "cluster_ca", fp2, "cli:node-1"},
		{activateCmd("audit-activate", fp2), "cluster_ca.activate", "cluster_ca", fp2, "cli:node-1"},
		{NewRecordIssuedCertificate("audit-issue", "1a2b", "node-1", fp2, notAfter), "certificate.issue", "certificate", "1a2b", "pki"},
		{removeCmd("audit-remove", fp1), "cluster_ca.remove", "cluster_ca", fp1, "cli:node-1"},
	}
	at := recordAt
	for _, tt := range tests {
		res := r.apply(tt.cmd, at)
		at += 1000
		expectErr(t, res, nil)
		entries := auditAt(t, r, res.Index)
		if len(entries) != 1 {
			t.Errorf("%s: audit entries = %d, want 1", tt.cmd.GetRequestId(), len(entries))
			continue
		}
		e := entries[0]
		if e.Action != tt.action || e.ObjectKind != tt.objectKind || e.ObjectID != tt.objectID ||
			e.ActorKind != "system" || e.ActorID != tt.actorID || e.RequestID != tt.cmd.GetRequestId() {
			t.Errorf("audit entry = %+v, want action %q on %s %q by system %q", e, tt.action, tt.objectKind, tt.objectID, tt.actorID)
		}
	}
}

// TestCARotationDeterministic applies the same command sequence to two
// independent stores. Apply reads no clock and no randomness, so both must end
// with the same results and the same state fingerprint.
func TestCARotationDeterministic(t *testing.T) {
	t.Parallel()
	f := newRotationFixture(t)
	fp1, fp2 := caFingerprint(f.ca1), caFingerprint(f.ca2)
	cmds := []*pb.Command{
		NewSetFeatureLevel("level-13", CARotationCommandLevel),
		must(NewPutClusterCA("ca-initial", fp1, caDoc(f.ca1, f.key1))),
		addCmd("det-add", f.ca2, f.key2),
		activateCmd("det-activate", fp2),
		NewRecordIssuedCertificate("det-issue", "1a2b", "node-1", fp2, 100*caHour),
	}
	type outcome struct {
		results     []string
		fingerprint string
	}
	run := func() outcome {
		r := newReplica(t)
		var out outcome
		for i, c := range cmds {
			res := r.apply(c, 1000+int64(i)*100)
			expectErr(t, res, nil)
			out.results = append(out.results, string(res.Result))
		}
		fp, err := r.st.Fingerprint(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		out.fingerprint = fp
		return out
	}
	a, b := run(), run()
	if len(a.results) != len(b.results) {
		t.Fatalf("result counts differ: %d vs %d", len(a.results), len(b.results))
	}
	for i := range a.results {
		if a.results[i] != b.results[i] {
			t.Errorf("result %d differs: %s vs %s", i, a.results[i], b.results[i])
		}
	}
	if a.fingerprint != b.fingerprint {
		t.Errorf("fingerprints differ: %s vs %s", a.fingerprint, b.fingerprint)
	}
}
