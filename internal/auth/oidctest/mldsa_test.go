// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package oidctest

import (
	"crypto/mldsa"
	"encoding/json"
	"testing"
	"time"
)

// akpKey holds the members of an AKP JWK (RFC 9964) that the tests check.
type akpKey struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	Use string `json:"use"`
	Alg string `json:"alg"`
	Pub string `json:"pub"`
}

// mustAKPJWK returns the published AKP JWK for kid or fails the test.
func mustAKPJWK(t *testing.T, s *Server, kid string) akpKey {
	t.Helper()
	var doc struct {
		Keys []akpKey `json:"keys"`
	}
	if err := json.Unmarshal(mustFetch(t, s, jwksPath).body, &doc); err != nil {
		t.Fatalf("decode JWKS: %v", err)
	}
	for _, j := range doc.Keys {
		if j.Kid == kid {
			return j
		}
	}
	t.Fatalf("kid %q not published in JWKS", kid)
	return akpKey{}
}

// TestMLDSATokens checks that an ML-DSA key signs tokens whose header names
// the parameter set, publishes an AKP JWK with the FIPS 204 public key size,
// and verifies with the stdlib over the JWS signing input (RFC 9964).
func TestMLDSATokens(t *testing.T) {
	tests := []struct {
		alg     string
		pubSize int
	}{
		{"ML-DSA-44", 1312},
		{"ML-DSA-65", 1952},
		{"ML-DSA-87", 2592},
	}
	for _, tt := range tests {
		t.Run(tt.alg, func(t *testing.T) {
			s := New(t)
			kid := s.AddKey(tt.alg)
			tok := parseToken(t, s.Sign(s.Claims("user-1", time.Minute, time.Now())))

			if tok.header["alg"] != tt.alg || tok.header["kid"] != kid || tok.header["typ"] != "JWT" {
				t.Fatalf("header = %v, want alg %q, kid %q, typ JWT", tok.header, tt.alg, kid)
			}
			j := mustAKPJWK(t, s, kid)
			if j.Kty != "AKP" || j.Alg != tt.alg || j.Use != "sig" {
				t.Fatalf("JWK = kty %q, alg %q, use %q; want AKP, %q, sig", j.Kty, j.Alg, j.Use, tt.alg)
			}
			pub := decodeB64(t, j.Pub)
			if len(pub) != tt.pubSize {
				t.Fatalf("public key is %d bytes, want %d", len(pub), tt.pubSize)
			}
			pk, err := mldsa.NewPublicKey(mldsaParams(tt.alg), pub)
			if err != nil {
				t.Fatalf("published key does not parse: %v", err)
			}
			if err := mldsa.Verify(pk, tok.input, tok.sig, nil); err != nil {
				t.Fatalf("signature does not verify with the published JWK: %v", err)
			}
			tampered := append(append([]byte{}, tok.input...), 'x')
			if mldsa.Verify(pk, tampered, tok.sig, nil) == nil {
				t.Error("signature verifies over modified input")
			}
		})
	}
}

// TestMLDSAJWKAlgWithoutPublishAlg checks that an AKP JWK keeps its alg member
// even when SetPublishAlg turns the member off for other key types, because
// RFC 9964 makes it REQUIRED for AKP keys.
func TestMLDSAJWKAlgWithoutPublishAlg(t *testing.T) {
	s := New(t)
	s.SetPublishAlg(false)
	kid := s.AddKey("ML-DSA-65")
	if j := mustAKPJWK(t, s, kid); j.Alg != "ML-DSA-65" {
		t.Errorf("AKP JWK alg = %q, want ML-DSA-65", j.Alg)
	}
}

// TestMLDSAKeyIsActive checks that a newly added ML-DSA key becomes the
// signing key and that SignWith still selects an older key by kid.
func TestMLDSAKeyIsActive(t *testing.T) {
	s := New(t)
	rsaKID := signedKid(t, s)
	mldsaKID := s.AddKey("ML-DSA-87")
	if got := signedKid(t, s); got != mldsaKID {
		t.Fatalf("active kid = %q, want %q", got, mldsaKID)
	}
	tok := parseToken(t, s.SignWith(rsaKID, nil, s.Claims("user-1", time.Minute, time.Now())))
	if tok.header["alg"] != "RS256" || tok.header["kid"] != rsaKID {
		t.Errorf("SignWith(RS256 kid) header = %v", tok.header)
	}
}
