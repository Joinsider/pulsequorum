// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package pki

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"testing"
	"time"
)

func mustCA(t *testing.T, alg Algorithm) *CA {
	t.Helper()
	ca, err := NewCA("c1", alg, now)
	if err != nil {
		t.Fatal(err)
	}
	return ca
}

func mustKey(t *testing.T, key crypto.Signer, err error) crypto.Signer {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// ADR 0048, 2: a CA certifies only keys of its own algorithm, so no node keeps
// a leaf that is weaker than the CA.
func TestIssueKeepsTheAlgorithmOfTheCA(t *testing.T) {
	t.Parallel()
	keys := map[string]crypto.Signer{}
	mldsa65, err := NewKey(MLDSA65)
	keys["ml-dsa-65"] = mustKey(t, mldsa65, err)
	p256, err := NewKey(ECDSAP256)
	keys["p-256"] = mustKey(t, p256, err)
	p384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	keys["p-384"] = mustKey(t, p384, err)
	mldsa44, err := mldsa.GenerateKey(mldsa.MLDSA44())
	keys["ml-dsa-44"] = mustKey(t, mldsa44, err)
	_, ed, err := ed25519.GenerateKey(rand.Reader)
	keys["ed25519"] = mustKey(t, ed, err)

	allowed := map[Algorithm]map[string]bool{
		MLDSA65:   {"ml-dsa-65": true},
		ECDSAP256: {"p-256": true},
	}
	for alg, want := range allowed {
		ca := mustCA(t, alg)
		for name, key := range keys {
			csr, err := NewCSR(key)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := ca.Issue(csr, voter("c1", "n1"), now); (err == nil) != want[name] {
				t.Errorf("%s CA, %s key: err = %v, want allowed %v", alg, name, err, want[name])
			}
		}
	}
}

func TestParseCAKeepsTheAlgorithm(t *testing.T) {
	t.Parallel()
	for _, alg := range []Algorithm{MLDSA65, ECDSAP256} {
		ca := mustCA(t, alg)
		der, err := ca.MarshalKey()
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := ParseCA(ca.Cert.Raw, der)
		if err != nil {
			t.Fatalf("%s: %v", alg, err)
		}
		if got, err := AlgorithmOf(parsed.Cert.PublicKey); err != nil || got != alg {
			t.Errorf("algorithm = %q (%v), want %s", got, err, alg)
		}
		leaf := issueWith(t, parsed, alg)
		if err := leaf.cert.CheckSignatureFrom(ca.Cert); err != nil {
			t.Errorf("%s: leaf of the parsed CA: %v", alg, err)
		}
	}
	if _, err := ParseAlgorithm("ml-dsa-87"); err == nil {
		t.Error("ParseAlgorithm accepted an unsupported algorithm")
	}
	if _, err := NewKey(""); err == nil {
		t.Error("NewKey accepted an empty algorithm")
	}
}

func issueWith(t *testing.T, ca *CA, alg Algorithm) node {
	t.Helper()
	key, err := NewKey(alg)
	if err != nil {
		t.Fatal(err)
	}
	csr, err := NewCSR(key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := ca.Issue(csr, voter("c1", "n-"+string(alg)), now)
	if err != nil {
		t.Fatal(err)
	}
	return node{key: key, cert: cert}
}

// During a rotation between algorithms both chains are in use (ADR 0048):
// every combination connects while both CAs are trusted, and only the remaining
// algorithm does afterwards.
func TestMutualTLSAcrossAlgorithms(t *testing.T) {
	t.Parallel()
	cas := map[Algorithm]*CA{MLDSA65: mustCA(t, MLDSA65), ECDSAP256: mustCA(t, ECDSAP256)}
	holders := map[Algorithm]*Holder{}
	for alg, ca := range cas {
		n := issueWith(t, ca, alg)
		h := &Holder{}
		h.Set(Leaf(n.cert, n.key, ca.Cert))
		holders[alg] = h
	}
	configs := func(srv, cli Algorithm, roots ...*x509.Certificate) (*tls.Config, *tls.Config) {
		v := verifierAt(roots...)
		return ServerConfig(holders[srv], v, true, OnlyVoters), ClientConfig(holders[cli], v, "", OnlyVoters)
	}
	for srv := range cas {
		for cli := range cas {
			s, c := configs(srv, cli, cas[MLDSA65].Cert, cas[ECDSAP256].Cert)
			if se, ce := handshake(t, s, c); se != nil || ce != nil {
				t.Errorf("server %s, client %s: %v, %v", srv, cli, se, ce)
			}
		}
	}
	s, c := configs(MLDSA65, ECDSAP256, cas[MLDSA65].Cert)
	if se, _ := handshake(t, s, c); se == nil {
		t.Error("a certificate of the removed ECDSA CA still connects")
	}
}

func verifierAt(roots ...*x509.Certificate) *Verifier {
	return &Verifier{ClusterID: "c1", Roots: func() []*x509.Certificate { return roots }, Now: func() time.Time { return now }}
}
