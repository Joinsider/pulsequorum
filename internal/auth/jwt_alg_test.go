// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package auth

import (
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

// Test signers for hand-built tokens. They bypass SignAccessToken, so the
// tokens can carry any header a stored key would never produce.

func hmacSigner(secret []byte) func([]byte) []byte {
	return func(input []byte) []byte {
		m := hmac.New(sha256.New, secret)
		m.Write(input)
		return m.Sum(nil)
	}
}

func ed25519Signer(priv ed25519.PrivateKey) func([]byte) []byte {
	return func(input []byte) []byte { return ed25519.Sign(priv, input) }
}

// noSignature is the signer for alg "none": an empty signature segment.
func noSignature([]byte) []byte { return nil }

// buildToken assembles header.payload.signature, signing the input with sign.
func buildToken(t *testing.T, hdr, pay map[string]any, sign func([]byte) []byte) string {
	t.Helper()
	h, err := json.Marshal(hdr)
	if err != nil {
		t.Fatal(err)
	}
	p, err := json.Marshal(pay)
	if err != nil {
		t.Fatal(err)
	}
	in := enc(h) + "." + enc(p)
	return in + "." + enc(sign([]byte(in)))
}

func tokenHeader(alg, kid string) map[string]any {
	return map[string]any{"alg": alg, "typ": "JWT", "kid": kid}
}

func mustTokenKey(t *testing.T, alg string) TokenKey {
	t.Helper()
	k, err := newTokenKey(alg)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// singleKeyLookup knows one key under kid "k1".
func singleKeyLookup(key TokenKey) KeyLookup {
	return func(kid string) (TokenKey, bool) {
		if kid != "k1" {
			return TokenKey{}, false
		}
		return key, true
	}
}

func TestHS256RoundTrip(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_800_000_000, 0)
	key := mustTokenKey(t, algHS256)
	c := validClaims(now)

	tok, err := SignAccessToken("k1", key, c)
	if err != nil {
		t.Fatalf("SignAccessToken: %v", err)
	}
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		t.Fatalf("token has %d segments, want 3", len(parts))
	}
	header, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil || !strings.Contains(string(header), `"alg":"HS256"`) {
		t.Fatalf("header = %s, %v; want alg HS256", header, err)
	}
	if sig, err := base64.RawURLEncoding.DecodeString(parts[2]); err != nil || len(sig) != sha256.Size {
		t.Fatalf("signature length = %d, %v; want %d", len(sig), err, sha256.Size)
	}

	got, err := VerifyAccessToken(tok, singleKeyLookup(key), now)
	if err != nil {
		t.Fatalf("VerifyAccessToken: %v", err)
	}
	if got.Subject != c.Subject || got.ID != c.ID || got.ExpiresAt != c.ExpiresAt {
		t.Errorf("claims = %+v, want %+v", got, c)
	}
}

func TestHS256SigningKeyRejectsOtherSecret(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_800_000_000, 0)
	key := mustTokenKey(t, algHS256)
	other := mustTokenKey(t, algHS256)
	tok, err := SignAccessToken("k1", key, validClaims(now))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyAccessToken(tok, singleKeyLookup(other), now); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("token verified with another secret: err = %v", err)
	}
}

func TestSignAccessTokenRejectsBadHMACKey(t *testing.T) {
	t.Parallel()
	now := time.Now()
	tests := []struct {
		name string
		key  TokenKey
	}{
		{"HS256 secret too short", TokenKey{Alg: algHS256, Secret: make([]byte, sha256.Size-1)}},
		{"HS256 secret too long", TokenKey{Alg: algHS256, Secret: make([]byte, sha256.Size+1)}},
		{"HS256 without secret", TokenKey{Alg: algHS256}},
		{"unknown algorithm", TokenKey{Alg: "none", Secret: make([]byte, sha256.Size)}},
		{"empty algorithm", TokenKey{Secret: make([]byte, sha256.Size)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := SignAccessToken("k1", tt.key, validClaims(now)); err == nil {
				t.Error("signed with an unusable key")
			}
		})
	}
}

// TestAlgorithmIsBoundToStoredKey: the stored key names the algorithm; a
// token whose header names another algorithm, or whose signature is made with
// the wrong key material, is rejected.
func TestAlgorithmIsBoundToStoredKey(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_800_000_000, 0)
	hs := mustTokenKey(t, algHS256)
	hsOther := mustTokenKey(t, algHS256)
	ed := newTestKey(t, "k1")
	edKey := ed.tokenKey()
	// What an attacker holding only the public key would use as HMAC secret.
	pubAsSecret := []byte(ed.pub)

	tests := []struct {
		name   string
		stored TokenKey
		alg    string
		sign   func([]byte) []byte
		wantOK bool
	}{
		{"HS256 signed with the stored secret", hs, "HS256", hmacSigner(hs.Secret), true},
		{"HS256 signed with another secret", hs, "HS256", hmacSigner(hsOther.Secret), false},
		{"EdDSA header with stored HS256 key, Ed25519 signature", hs, "EdDSA", ed25519Signer(ed.priv), false},
		{"EdDSA header with stored HS256 key, HMAC with the secret", hs, "EdDSA", hmacSigner(hs.Secret), false},
		{"HS256 header with stored EdDSA key, Ed25519 signature", edKey, "HS256", ed25519Signer(ed.priv), false},
		{"algorithm confusion: HS256 keyed with the Ed25519 public key", edKey, "HS256", hmacSigner(pubAsSecret), false},
		{"EdDSA header with stored EdDSA key, HMAC keyed with the public key", edKey, "EdDSA", hmacSigner(pubAsSecret), false},
		{"alg none with stored HS256 key", hs, "none", noSignature, false},
		{"alg none with stored EdDSA key", edKey, "none", noSignature, false},
		{"HS384 header with stored HS256 key", hs, "HS384", hmacSigner(hs.Secret), false},
		{"lower-case hs256 header with stored HS256 key", hs, "hs256", hmacSigner(hs.Secret), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tok := buildToken(t, tokenHeader(tt.alg, "k1"), basePayload(now), tt.sign)
			_, err := VerifyAccessToken(tok, singleKeyLookup(tt.stored), now)
			if ok := err == nil; ok != tt.wantOK {
				t.Fatalf("VerifyAccessToken accepted = %v (err %v), want %v", ok, err, tt.wantOK)
			}
			if err != nil && !errors.Is(err, ErrInvalidToken) {
				t.Errorf("error = %v, want ErrInvalidToken", err)
			}
		})
	}
}
