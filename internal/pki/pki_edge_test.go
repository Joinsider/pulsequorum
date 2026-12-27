// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package pki

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"math/big"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// selfSignedEd25519 returns a CA-flagged certificate with an unsupported key type.
func selfSignedEd25519(t *testing.T) (certDER, keyDER []byte) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: "ed"},
		NotBefore: now, NotAfter: now.Add(time.Hour), IsCA: true, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, priv)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err = x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return der, keyDER
}

func TestNewCARejectsInvalidInput(t *testing.T) {
	if _, err := NewCA("bad/id", DefaultAlgorithm, now); err == nil || !strings.Contains(err.Error(), "invalid cluster ID") {
		t.Errorf("invalid cluster ID: err = %v", err)
	}
	if _, err := NewCA("c1", Algorithm("rsa-2048"), now); err == nil {
		t.Error("unknown algorithm accepted")
	}
}

func TestNewCAWithClassicalAlgorithm(t *testing.T) {
	ca, err := NewCA("c1", ECDSAP256, now)
	if err != nil {
		t.Fatal(err)
	}
	alg, err := AlgorithmOf(ca.Cert.PublicKey)
	if err != nil || alg != ECDSAP256 {
		t.Fatalf("CA algorithm = %v, %v", alg, err)
	}
	key, err := NewKey(ECDSAP256)
	if err != nil {
		t.Fatal(err)
	}
	csr, err := NewCSR(key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := ca.Issue(csr, voter("c1", "n1"), now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := IdentityOf(cert); err != nil {
		t.Fatal(err)
	}
}

func TestParseCARejectsBrokenMaterial(t *testing.T) {
	ca := newCA(t, "c1")
	keyDER, err := ca.MarshalKey()
	if err != nil {
		t.Fatal(err)
	}
	edCert, edKey := selfSignedEd25519(t)
	leafKey, _ := NewKey(DefaultAlgorithm)
	leafDER, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: big.NewInt(9), Subject: pkix.Name{CommonName: "leaf"}, NotBefore: now, NotAfter: now.Add(time.Hour),
	}, ca.Cert, leafKey.Public(), ca.Key)
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		cert    []byte
		key     []byte
		wantSub string
	}{
		{"garbage certificate", []byte("nope"), keyDER, "parse CA certificate"},
		{"garbage key", ca.Cert.Raw, []byte("nope"), "parse CA key"},
		{"certificate is not a CA", leafDER, keyDER, "does not match"},
		{"unsupported key type", edCert, edKey, "parse CA key"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ca, err := ParseCA(tc.cert, tc.key)
			if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("err = %v, want %q", err, tc.wantSub)
			}
			if ca != nil {
				t.Fatal("partial CA returned")
			}
		})
	}
}

func TestIssueEdgeCases(t *testing.T) {
	ca := newCA(t, "c1")
	key, _ := NewKey(DefaultAlgorithm)
	csr, _ := NewCSR(key)

	t.Run("leaf validity is capped at the CA expiry", func(t *testing.T) {
		at := ca.Cert.NotAfter.Add(-time.Hour)
		c, err := ca.Issue(csr, voter("c1", "n1"), at)
		if err != nil {
			t.Fatal(err)
		}
		if !c.NotAfter.Equal(ca.Cert.NotAfter) {
			t.Fatalf("NotAfter = %v, want CA expiry %v", c.NotAfter, ca.Cert.NotAfter)
		}
	})

	t.Run("CSR with a different algorithm than the CA", func(t *testing.T) {
		ecKey, _ := NewKey(ECDSAP256)
		ecCSR, err := NewCSR(ecKey)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ca.Issue(ecCSR, voter("c1", "n1"), now); err == nil || !strings.Contains(err.Error(), "uses") {
			t.Fatalf("err = %v, want algorithm mismatch", err)
		}
	})

	t.Run("invalid identity is refused before the CSR is read", func(t *testing.T) {
		_, err := ca.Issue([]byte("garbage"), Identity{ClusterID: "c1", NodeID: "", Role: RoleVoter}, now)
		if err == nil || !strings.Contains(err.Error(), "invalid node ID") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestIssuerOf(t *testing.T) {
	ca := newCA(t, "c1")
	other := newCA(t, "c1")
	n := issue(t, ca, voter("c1", "n1"), now)

	if got := IssuerOf(n.cert, []*x509.Certificate{other.Cert, ca.Cert}); got != ca.Cert {
		t.Fatal("IssuerOf did not return the signing CA")
	}
	if got := IssuerOf(n.cert, []*x509.Certificate{other.Cert}); got != nil {
		t.Fatal("IssuerOf returned a CA that did not sign the leaf")
	}
	if got := IssuerOf(n.cert, nil); got != nil {
		t.Fatal("IssuerOf with no candidates returned a CA")
	}
}

func TestIdentityValidationErrors(t *testing.T) {
	long := strings.Repeat("a", 129)
	tests := []struct {
		name string
		id   Identity
		want string
	}{
		{"empty cluster", Identity{ClusterID: "", NodeID: "n", Role: RoleVoter}, "cluster ID"},
		{"overlong node", Identity{ClusterID: "c", NodeID: long, Role: RoleVoter}, "node ID"},
		{"space in tenant", Identity{ClusterID: "c", NodeID: "n", Role: RoleProbe, TenantID: "a b"}, "only allowed for probes"},
	}
	for _, tc := range tests {
		if err := tc.id.validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", tc.name, err, tc.want)
		}
	}
	if !validName("a-b_C9") || validName("") || validName("a.b") {
		t.Error("validName misclassifies")
	}
}

// certWithURIs builds a self-signed certificate carrying the given URIs,
// for IdentityOf and ClusterIDOfCA cases the CA never issues.
func certWithURIs(t *testing.T, uris ...*url.URL) *x509.Certificate {
	t.Helper()
	key, _ := NewKey(DefaultAlgorithm)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(11), Subject: pkix.Name{CommonName: "x"},
		NotBefore: now, NotAfter: now.Add(time.Hour), URIs: uris}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	c, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestIdentityOfRejectsShapes(t *testing.T) {
	tests := []struct {
		name string
		uris []*url.URL
	}{
		{"no URI", nil},
		{"two URIs", []*url.URL{{Scheme: "uc", Host: "c", Path: "/voter/a"}, {Scheme: "uc", Host: "c", Path: "/voter/b"}}},
		{"user info", []*url.URL{{Scheme: "uc", User: url.User("x"), Host: "c", Path: "/voter/a"}}},
		{"fragment", []*url.URL{{Scheme: "uc", Host: "c", Path: "/voter/a", Fragment: "f"}}},
		{"two tenant parameters", []*url.URL{{Scheme: "uc", Host: "c", Path: "/probe/a", RawQuery: "tenant=a&tenant=b"}}},
		{"other parameter", []*url.URL{{Scheme: "uc", Host: "c", Path: "/probe/a", RawQuery: "x=1"}}},
		{"broken query", []*url.URL{{Scheme: "uc", Host: "c", Path: "/probe/a", RawQuery: "%zz"}}},
		{"unknown role", []*url.URL{{Scheme: "uc", Host: "c", Path: "/admin/a"}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := IdentityOf(certWithURIs(t, tc.uris...)); err == nil {
				t.Fatal("accepted")
			}
		})
	}
	// Positive control: the same shape with one tenant parameter is valid.
	id, err := IdentityOf(certWithURIs(t, &url.URL{Scheme: "uc", Host: "c", Path: "/probe/a", RawQuery: "tenant=t1"}))
	if err != nil || id.TenantID != "t1" {
		t.Fatalf("valid probe identity: %+v, %v", id, err)
	}
	if got := ClusterIDOfCA(certWithURIs(t)); got != "" {
		t.Errorf("ClusterIDOfCA without URI = %q", got)
	}
}

func TestVerifyRejections(t *testing.T) {
	c := &cluster{ca: newCA(t, "c1"), now: now}
	good := issue(t, c.ca, voter("c1", "n1"), now)
	foreign := issue(t, newCA(t, "c1"), voter("c1", "n1"), now)
	expired := issue(t, c.ca, voter("c1", "old"), now.Add(-100*24*time.Hour))
	probe := issue(t, c.ca, Identity{ClusterID: "c1", NodeID: "p1", Role: RoleProbe}, now)
	otherCluster := issue(t, newCA(t, "c2"), voter("c2", "x"), now)

	base := func() *Verifier { return c.verifier() }
	tests := []struct {
		name    string
		v       func() *Verifier
		chain   []*x509.Certificate
		usage   x509.ExtKeyUsage
		wantErr error
		wantSub string
	}{
		{name: "no certificate", v: base, chain: nil, usage: x509.ExtKeyUsageClientAuth, wantErr: ErrNoPeerCertificate},
		{name: "foreign CA", v: base, chain: []*x509.Certificate{foreign.cert}, usage: x509.ExtKeyUsageClientAuth, wantSub: "verify peer"},
		{name: "expired", v: base, chain: []*x509.Certificate{expired.cert}, usage: x509.ExtKeyUsageClientAuth, wantSub: "verify peer"},
		{name: "wrong usage", v: base, chain: []*x509.Certificate{good.cert}, usage: x509.ExtKeyUsageCodeSigning, wantSub: "verify peer"},
		{name: "wrong cluster", v: base, chain: []*x509.Certificate{otherCluster.cert}, usage: x509.ExtKeyUsageClientAuth, wantSub: "verify peer"},
		{
			name: "revoked serial", chain: []*x509.Certificate{good.cert}, usage: x509.ExtKeyUsageClientAuth, wantErr: ErrRevoked,
			v: func() *Verifier {
				v := base()
				v.Revoked = func(s string) bool { return s == SerialString(good.cert) }
				return v
			},
		},
		{
			name: "accept hook rejects", chain: []*x509.Certificate{probe.cert}, usage: x509.ExtKeyUsageClientAuth, wantSub: "not allowed here",
			v: func() *Verifier {
				v := base()
				v.Accept = func(*x509.Certificate) error { return errors.New("probe not allowed here") }
				return v
			},
		},
		{
			name: "node revoked after issue", chain: []*x509.Certificate{good.cert}, usage: x509.ExtKeyUsageClientAuth, wantErr: ErrRevoked,
			v: func() *Verifier {
				v := base()
				v.RevokedNode = func(id string) (time.Time, bool) { return now.Add(time.Minute), id == "n1" }
				return v
			},
		},
		{
			name: "wrong cluster ID from function", chain: []*x509.Certificate{good.cert}, usage: x509.ExtKeyUsageClientAuth, wantErr: ErrWrongCluster,
			v: func() *Verifier {
				v := base()
				v.ClusterIDFunc = func() string { return "c9" }
				return v
			},
		},
		{
			name: "cluster ID not yet known", chain: []*x509.Certificate{good.cert}, usage: x509.ExtKeyUsageClientAuth, wantErr: ErrWrongCluster,
			v: func() *Verifier {
				v := base()
				v.ClusterID = ""
				return v
			},
		},
		{
			name: "self-signed certificate outside the CA", chain: []*x509.Certificate{certWithURIs(t)}, usage: x509.ExtKeyUsageClientAuth,
			v: base, wantSub: "verify peer",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			id, err := tc.v().Verify(tc.chain, tc.usage)
			if err == nil {
				t.Fatalf("accepted: %+v", id)
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if tc.wantSub != "" && !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("err = %v, want %q", err, tc.wantSub)
			}
		})
	}
}

func TestVerifyAcceptsAndRevokedNodeRejoin(t *testing.T) {
	c := &cluster{ca: newCA(t, "c1"), now: now}
	old := issue(t, c.ca, voter("c1", "n1"), now)
	// Re-joined after the revocation: a later certificate is valid again.
	rejoined := issue(t, c.ca, voter("c1", "n1"), now.Add(2*time.Minute))
	v := c.verifier()
	v.RevokedNode = func(string) (time.Time, bool) { return now.Add(time.Minute), true }

	if _, err := v.Verify([]*x509.Certificate{old.cert}, x509.ExtKeyUsageClientAuth); !errors.Is(err, ErrRevoked) {
		t.Fatalf("old certificate: err = %v, want ErrRevoked", err)
	}
	// ClusterIDFunc takes precedence and matches.
	v.ClusterIDFunc = func() string { return "c1" }
	id, err := v.Verify([]*x509.Certificate{rejoined.cert}, x509.ExtKeyUsageClientAuth)
	if err != nil || id.NodeID != "n1" {
		t.Fatalf("rejoined certificate: %+v, %v", id, err)
	}
}

func TestHolderEmpty(t *testing.T) {
	h := &Holder{}
	if h.Get() != nil {
		t.Fatal("empty holder returned a certificate")
	}
	cfg := ServerConfig(h, &Verifier{ClusterID: "c1"}, false, nil)
	if _, err := cfg.GetCertificate(&tls.ClientHelloInfo{}); err == nil || !strings.Contains(err.Error(), "not available") {
		t.Fatalf("GetCertificate on empty holder: err = %v", err)
	}
	ccfg := ClientConfig(h, &Verifier{ClusterID: "c1"}, "", nil)
	if _, err := ccfg.GetClientCertificate(&tls.CertificateRequestInfo{}); err == nil {
		t.Fatal("GetClientCertificate on empty holder succeeded")
	}
}

func TestServerConfigVerifyConnection(t *testing.T) {
	c := &cluster{ca: newCA(t, "c1"), now: now}
	srv := issue(t, c.ca, voter("c1", "srv"), now)
	cli := issue(t, c.ca, voter("c1", "cli"), now)
	probe := issue(t, c.ca, Identity{ClusterID: "c1", NodeID: "p1", Role: RoleProbe}, now)
	h := holder(srv, c.ca)
	v := c.verifier()

	t.Run("required client certificate missing", func(t *testing.T) {
		cfg := ServerConfig(h, v, true, nil)
		if err := cfg.VerifyConnection(tls.ConnectionState{}); !errors.Is(err, ErrNoPeerCertificate) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("optional client certificate missing is allowed", func(t *testing.T) {
		cfg := ServerConfig(h, v, false, nil)
		if err := cfg.VerifyConnection(tls.ConnectionState{}); err != nil {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("check rejects a probe", func(t *testing.T) {
		cfg := ServerConfig(h, v, true, OnlyVoters)
		err := cfg.VerifyConnection(tls.ConnectionState{PeerCertificates: []*x509.Certificate{probe.cert}})
		if err == nil || !strings.Contains(err.Error(), "not allowed") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("voter passes check", func(t *testing.T) {
		cfg := ServerConfig(h, v, true, OnlyVoters, "h2")
		if err := cfg.VerifyConnection(tls.ConnectionState{PeerCertificates: []*x509.Certificate{cli.cert}}); err != nil {
			t.Fatalf("err = %v", err)
		}
		if cfg.MinVersion != tls.VersionTLS13 || !cfg.SessionTicketsDisabled || len(cfg.NextProtos) != 1 {
			t.Fatalf("config = %+v", cfg)
		}
	})
	t.Run("invalid certificate is refused even when optional", func(t *testing.T) {
		cfg := ServerConfig(h, v, false, nil)
		err := cfg.VerifyConnection(tls.ConnectionState{PeerCertificates: []*x509.Certificate{certWithURIs(t)}})
		if err == nil {
			t.Fatal("accepted a certificate of an unknown CA")
		}
	})
}

func TestClientConfigVerifyConnection(t *testing.T) {
	c := &cluster{ca: newCA(t, "c1"), now: now}
	srv := issue(t, c.ca, voter("c1", "srv"), now)
	other := issue(t, c.ca, voter("c1", "other"), now)
	foreign := issue(t, newCA(t, "c1"), voter("c1", "srv"), now)
	h := holder(srv, c.ca)
	v := c.verifier()
	state := func(cert *x509.Certificate) tls.ConnectionState {
		return tls.ConnectionState{PeerCertificates: []*x509.Certificate{cert}}
	}

	cfg := ClientConfig(h, v, "srv", nil)
	if err := cfg.VerifyConnection(state(srv.cert)); err != nil {
		t.Fatalf("expected node accepted: %v", err)
	}
	if err := cfg.VerifyConnection(state(other.cert)); !errors.Is(err, ErrWrongPeer) {
		t.Fatalf("other node: err = %v, want ErrWrongPeer", err)
	}
	if err := cfg.VerifyConnection(state(foreign.cert)); err == nil {
		t.Fatal("foreign CA accepted")
	}
	checked := ClientConfig(h, v, "", func(Identity) error { return errors.New("check failed") })
	if err := checked.VerifyConnection(state(srv.cert)); err == nil || err.Error() != "check failed" {
		t.Fatalf("check error not returned: %v", err)
	}
	if err := ClientConfig(h, v, "", nil).VerifyConnection(state(other.cert)); err != nil {
		t.Fatalf("any node without expectation: %v", err)
	}
	cert, err := cfg.GetClientCertificate(&tls.CertificateRequestInfo{})
	if err != nil || cert == nil {
		t.Fatalf("GetClientCertificate = %v, %v", cert, err)
	}
}

func TestJoinClientConfigRejects(t *testing.T) {
	ca := newCA(t, "c1")
	fp := Fingerprint(ca.Cert)
	voterN := issue(t, ca, voter("c1", "srv"), now)
	probeN := issue(t, ca, Identity{ClusterID: "c1", NodeID: "p", Role: RoleProbe}, now)
	foreign := issue(t, newCA(t, "c1"), voter("c1", "srv"), now)

	tests := []struct {
		name    string
		fp      string
		chain   []*x509.Certificate
		wantSub string
	}{
		{"no CA sent", fp, []*x509.Certificate{voterN.cert}, "did not send its CA"},
		{"wrong fingerprint", "x" + fp[1:], []*x509.Certificate{voterN.cert, ca.Cert}, "does not match the fingerprint"},
		{"leaf is a probe", fp, []*x509.Certificate{probeN.cert, ca.Cert}, "not allowed"},
		{"leaf from another CA", fp, []*x509.Certificate{foreign.cert, ca.Cert}, "verify peer"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var pinned atomic.Pointer[x509.Certificate]
			cfg := JoinClientConfig(tc.fp, &pinned)
			err := cfg.VerifyConnection(tls.ConnectionState{PeerCertificates: tc.chain})
			if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("err = %v, want %q", err, tc.wantSub)
			}
			if pinned.Load() != nil {
				t.Fatal("CA pinned despite a failed handshake")
			}
		})
	}

	t.Run("success without a holder pointer", func(t *testing.T) {
		cfg := JoinClientConfig(fp, nil)
		if err := cfg.VerifyConnection(tls.ConnectionState{PeerCertificates: []*x509.Certificate{voterN.cert, ca.Cert}}); err != nil {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestTokenEdgeCases(t *testing.T) {
	fp := Fingerprint(newCA(t, "c1").Cert)
	if _, err := NewJoinToken("short"); err == nil {
		t.Error("NewJoinToken accepted a short fingerprint")
	}
	tok, err := NewJoinToken(fp)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseJoinToken("  " + tok.String() + "\n")
	if err != nil || parsed != tok {
		t.Fatalf("round trip with whitespace: %+v, %v", parsed, err)
	}

	bad := []string{
		"uc2." + tok.ID + "." + tok.Secret + "." + tok.Fingerprint,
		"uc1." + tok.ID + "." + tok.Secret,
		"uc1." + tok.ID + "." + tok.Secret + "." + tok.Fingerprint + ".extra",
		"uc1.!!." + tok.Secret + "." + tok.Fingerprint,
		"uc1." + tok.ID + ".short." + tok.Fingerprint,
		"uc1." + tok.ID + "." + tok.Secret + ".tooshort",
		"uc1." + tok.ID + "." + tok.Secret + "." + strings.Repeat("!", 43),
	}
	for _, s := range bad {
		if _, err := ParseJoinToken(s); !errors.Is(err, ErrInvalidToken) {
			t.Errorf("ParseJoinToken(%q) err = %v, want ErrInvalidToken", s, err)
		}
	}

	stored := HashSecret(tok.Secret)
	if SecretMatches("other-secret", stored) {
		t.Error("wrong secret matches")
	}
	if SecretMatches(tok.Secret, stored[:10]) {
		t.Error("truncated hash matches")
	}
	if !SecretMatches(tok.Secret, stored) {
		t.Error("correct secret does not match")
	}
}

func TestAlgorithmHelpers(t *testing.T) {
	if _, err := ParseAlgorithm("rsa"); err == nil || !strings.Contains(err.Error(), "unknown algorithm") {
		t.Errorf("ParseAlgorithm(rsa) err = %v", err)
	}
	if a, err := ParseAlgorithm(string(ECDSAP256)); err != nil || a != ECDSAP256 {
		t.Errorf("ParseAlgorithm(ecdsa) = %v, %v", a, err)
	}
	if _, err := NewKey(Algorithm("nope")); err == nil {
		t.Error("NewKey accepted an unknown algorithm")
	}
	edPub, _, _ := ed25519.GenerateKey(rand.Reader)
	if err := CheckLeafKey(&x509.Certificate{PublicKey: edPub}, edPub); err == nil {
		t.Error("CheckLeafKey accepted an unsupported CA key")
	}
	ca := newCA(t, "c1")
	if err := CheckLeafKey(ca.Cert, edPub); err == nil {
		t.Error("CheckLeafKey accepted an unsupported leaf key")
	}
	if err := OnlyVoters(Identity{Role: RoleVoter}); err != nil {
		t.Errorf("OnlyVoters(voter) = %v", err)
	}
	if l := Leaf(newCA(t, "c1").Cert, nil, ca.Cert); len(l.Certificate) != 2 {
		t.Errorf("Leaf chain length = %d", len(l.Certificate))
	}
}
