// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package oidc

import (
	"context"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"

	"github.com/joinsider/pulsequorum/internal/auth/oidctest"
)

// ADR 0050, OIDC mode: ML-DSA-65 and ML-DSA-87 are accepted through
// OIDC_ALGORITHMS, ML-DSA-44 is never offered.

// TestMLDSATokensThroughFakeIdP runs tokens signed by the fake IdP through the
// whole authenticator: discovery, AKP JWKS, signature and claims checks.
func TestMLDSATokensThroughFakeIdP(t *testing.T) {
	tests := []struct {
		name    string
		alg     string
		allowed []string
		wantOK  bool
	}{
		{name: "ML-DSA-65 allowed", alg: AlgMLDSA65, allowed: []string{AlgMLDSA65}, wantOK: true},
		{name: "ML-DSA-87 allowed", alg: AlgMLDSA87, allowed: []string{AlgMLDSA87}, wantOK: true},
		{name: "ML-DSA-65 next to ES256", alg: AlgMLDSA65, allowed: []string{AlgES256, AlgMLDSA65}, wantOK: true},
		{name: "ML-DSA-65 not in OIDC_ALGORITHMS", alg: AlgMLDSA65, allowed: []string{AlgRS256}, wantOK: false},
		{name: "ML-DSA-87 not in OIDC_ALGORITHMS", alg: AlgMLDSA87, allowed: []string{AlgRS256, AlgMLDSA65}, wantOK: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarnessWith(t, func(s *oidctest.Server) { s.AddKey(tc.alg) },
				func(o *Options, _ *KeySetOptions) { o.Algorithms = tc.allowed })
			_, err := h.authenticate(h.idp.Sign(h.claims()))
			if tc.wantOK && err != nil {
				t.Fatalf("authenticate: %v", err)
			}
			if !tc.wantOK && err == nil {
				t.Fatal("authenticate accepted a token whose algorithm is not allowed")
			}
		})
	}
}

// TestMLDSAParameterSetBindsAlgorithm checks that the parameter set of the key
// decides: a token claiming the other ML-DSA algorithm is rejected.
func TestMLDSAParameterSetBindsAlgorithm(t *testing.T) {
	tests := []struct {
		name      string
		keyAlg    string
		headerAlg string
		wantOK    bool
	}{
		{name: "65 key with 65 header", keyAlg: AlgMLDSA65, headerAlg: AlgMLDSA65, wantOK: true},
		{name: "87 key with 87 header", keyAlg: AlgMLDSA87, headerAlg: AlgMLDSA87, wantOK: true},
		{name: "65 key claims 87", keyAlg: AlgMLDSA65, headerAlg: AlgMLDSA87, wantOK: false},
		{name: "87 key claims 65", keyAlg: AlgMLDSA87, headerAlg: AlgMLDSA65, wantOK: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var kid string
			h := newHarnessWith(t, func(s *oidctest.Server) { kid = s.AddKey(tc.keyAlg) },
				func(o *Options, _ *KeySetOptions) { o.Algorithms = []string{AlgMLDSA65, AlgMLDSA87} })
			token := h.idp.SignWith(kid, map[string]any{"alg": tc.headerAlg}, h.claims())
			_, err := h.authenticate(token)
			if tc.wantOK && err != nil {
				t.Fatalf("authenticate: %v", err)
			}
			if !tc.wantOK && err == nil {
				t.Fatal("authenticate accepted a key used under the other parameter set")
			}
		})
	}
}

// TestMLDSAKeyMatchesAlgorithm covers keyMatchesAlg for every parameter set.
func TestMLDSAKeyMatchesAlgorithm(t *testing.T) {
	var pubs = map[string]jose.JSONWebKey{}
	for _, set := range []struct {
		name   string
		params mldsa.Parameters
	}{
		{"44", mldsa.MLDSA44()}, {"65", mldsa.MLDSA65()}, {"87", mldsa.MLDSA87()},
	} {
		priv, err := mldsa.GenerateKey(set.params)
		if err != nil {
			t.Fatal(err)
		}
		pubs[set.name] = jose.JSONWebKey{Key: priv.PublicKey()}
	}
	tests := []struct {
		name string
		key  string
		alg  string
		want bool
	}{
		{"65 key with ML-DSA-65", "65", AlgMLDSA65, true},
		{"65 key with ML-DSA-87", "65", AlgMLDSA87, false},
		{"87 key with ML-DSA-87", "87", AlgMLDSA87, true},
		{"87 key with ML-DSA-65", "87", AlgMLDSA65, false},
		{"44 key with ML-DSA-65", "44", AlgMLDSA65, false},
		{"44 key with ML-DSA-87", "44", AlgMLDSA87, false},
		{"65 key with RS256", "65", AlgRS256, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := keyMatchesAlg(pubs[tc.key], tc.alg); got != tc.want {
				t.Errorf("keyMatchesAlg = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestMLDSA44KeyIsSkipped: a published ML-DSA-44 key is never loaded, even
// when the algorithm list would otherwise be satisfied by other keys.
func TestMLDSA44KeyIsSkipped(t *testing.T) {
	var kid44, kid65 string
	h := newHarnessWith(t, func(s *oidctest.Server) {
		kid44 = s.AddKey("ML-DSA-44")
		kid65 = s.AddKey(AlgMLDSA65)
	}, func(o *Options, _ *KeySetOptions) { o.Algorithms = []string{AlgMLDSA65, AlgMLDSA87} })

	if _, ok := h.keys.find(kid44, "ML-DSA-44"); ok {
		t.Error("the ML-DSA-44 key was loaded")
	}
	if _, ok := h.keys.find(kid44, AlgMLDSA65); ok {
		t.Error("the ML-DSA-44 key matches ML-DSA-65")
	}
	if _, err := h.authenticate(h.idp.SignWith(kid44, nil, h.claims())); err == nil {
		t.Error("a token signed with an ML-DSA-44 key was accepted")
	}
	if _, err := h.authenticate(h.idp.SignWith(kid65, nil, h.claims())); err != nil {
		t.Errorf("the ML-DSA-65 key next to it was not accepted: %v", err)
	}
}

// TestMLDSA44OnlyJWKSIsUnusable: a JWKS whose only key is ML-DSA-44 has no
// usable signing key, even with ML-DSA algorithms allowed.
func TestMLDSA44OnlyJWKSIsUnusable(t *testing.T) {
	priv, err := mldsa.GenerateKey(mldsa.MLDSA44())
	if err != nil {
		t.Fatal(err)
	}
	body := jwksBody(t, jose.JSONWebKey{Key: priv.PublicKey(), KeyID: "k44", Use: "sig"})
	ks, err := NewKeySet(KeySetOptions{Issuer: "https://idp.example.test", Algorithms: []string{AlgMLDSA65, AlgMLDSA87}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ks.parseJWKS(body); err == nil {
		t.Fatal("parseJWKS accepted a JWKS with only an ML-DSA-44 key")
	}
}

// TestMLDSAAndRS256Together: one JWKS with an RS256 and an ML-DSA key works for
// tokens of both algorithms.
func TestMLDSAAndRS256Together(t *testing.T) {
	var kidRS, kidDSA string
	h := newHarnessWith(t, func(s *oidctest.Server) {
		kidRS = s.AddKey(AlgRS256)
		kidDSA = s.AddKey(AlgMLDSA65)
	}, func(o *Options, _ *KeySetOptions) { o.Algorithms = []string{AlgRS256, AlgMLDSA65} })

	for _, tc := range []struct{ name, kid string }{
		{"RS256 key", kidRS},
		{"ML-DSA-65 key", kidDSA},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := h.authenticate(h.idp.SignWith(tc.kid, nil, h.claims())); err != nil {
				t.Fatalf("authenticate: %v", err)
			}
		})
	}
}

// TestMLDSAGoJoseJWKSAndTokens uses a JWKS and tokens produced by go-jose
// instead of the fake IdP, and checks the signatures through KeySet.
func TestMLDSAGoJoseJWKSAndTokens(t *testing.T) {
	const issuer = "https://idp.example.test"
	rsaPriv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	priv65, err := mldsa.GenerateKey(mldsa.MLDSA65())
	if err != nil {
		t.Fatal(err)
	}
	priv87, err := mldsa.GenerateKey(mldsa.MLDSA87())
	if err != nil {
		t.Fatal(err)
	}
	keys := []jose.JSONWebKey{
		{Key: &rsaPriv.PublicKey, KeyID: "rs", Use: "sig", Algorithm: AlgRS256},
		{Key: priv65.PublicKey(), KeyID: "dsa65", Use: "sig"},
		{Key: priv87.PublicKey(), KeyID: "dsa87", Use: "sig"},
	}
	jwks, err := json.Marshal(jose.JSONWebKeySet{Keys: keys})
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: rewriteTransport{respond: func(req *http.Request) (*http.Response, error, bool) {
		switch req.URL.Path {
		case "/.well-known/openid-configuration":
			doc, _ := json.Marshal(map[string]string{"issuer": issuer, "jwks_uri": issuer + "/keys"})
			return response(http.StatusOK, string(doc), nil), nil, true
		case "/keys":
			return response(http.StatusOK, string(jwks), nil), nil, true
		}
		return nil, nil, false
	}}}
	ks, err := NewKeySet(KeySetOptions{Issuer: issuer, Algorithms: []string{AlgRS256, AlgMLDSA65, AlgMLDSA87},
		Client: client, Now: time.Now, Log: quiet})
	if err != nil {
		t.Fatal(err)
	}
	if err := ks.Load(context.Background()); err != nil {
		t.Fatalf("load: %v", err)
	}

	sign := func(t *testing.T, signer any, alg jose.SignatureAlgorithm, kid string) string {
		t.Helper()
		s, err := jose.NewSigner(jose.SigningKey{Algorithm: alg, Key: signer},
			(&jose.SignerOptions{}).WithHeader(jose.HeaderKey("kid"), kid))
		if err != nil {
			t.Fatalf("new signer: %v", err)
		}
		obj, err := s.Sign([]byte(`{"sub":"user-1"}`))
		if err != nil {
			t.Fatalf("sign: %v", err)
		}
		raw, err := obj.CompactSerialize()
		if err != nil {
			t.Fatalf("serialize: %v", err)
		}
		return raw
	}

	tests := []struct {
		name   string
		token  string
		wantOK bool
	}{
		{"ML-DSA-65 token with its key", sign(t, priv65, AlgMLDSA65, "dsa65"), true},
		{"ML-DSA-87 token with its key", sign(t, priv87, AlgMLDSA87, "dsa87"), true},
		{"RS256 token next to ML-DSA keys", sign(t, rsaPriv, jose.RS256, "rs"), true},
		{"ML-DSA-87 signature under the 65 kid", sign(t, priv87, AlgMLDSA87, "dsa65"), false},
		{"ML-DSA-65 signature under the 87 kid", sign(t, priv65, AlgMLDSA65, "dsa87"), false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			payload, err := ks.VerifySignature(context.Background(), tc.token)
			if tc.wantOK {
				if err != nil {
					t.Fatalf("VerifySignature: %v", err)
				}
				if !strings.Contains(string(payload), "user-1") {
					t.Errorf("payload = %s", payload)
				}
				return
			}
			if err == nil {
				t.Fatal("VerifySignature accepted a token with the wrong key")
			}
		})
	}
}

// jwksBody serializes keys with go-jose, as an identity provider would.
func jwksBody(t *testing.T, keys ...jose.JSONWebKey) []byte {
	t.Helper()
	body, err := json.Marshal(jose.JSONWebKeySet{Keys: keys})
	if err != nil {
		t.Fatal(err)
	}
	return body
}
