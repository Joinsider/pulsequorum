// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package auth

import (
	"testing"
)

func TestNewTokenKeyByAlg(t *testing.T) {
	tests := []struct {
		name    string
		alg     string
		wantErr bool
	}{
		{"HS256", algHS256, false},
		{"EdDSA", algEdDSA, false},
		{"RS256 is not an access token algorithm", "RS256", true},
		{"empty", "", true},
		{"none", "none", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			k, err := newTokenKey(tt.alg)
			if (err != nil) != tt.wantErr {
				t.Fatalf("newTokenKey(%q) error = %v, want error %v", tt.alg, err, tt.wantErr)
			}
			if err == nil && !k.canSign() {
				t.Errorf("newTokenKey(%q) returned a key that cannot sign", tt.alg)
			}
		})
	}
}

// TestTokenKeyUnknownAlgNeverVerifies checks that a key only verifies with its
// own algorithm: a signature that is valid for EdDSA is rejected when the same
// material is labelled with another algorithm.
func TestTokenKeyUnknownAlgNeverVerifies(t *testing.T) {
	k, err := newTokenKey(algEdDSA)
	if err != nil {
		t.Fatal(err)
	}
	input := []byte("header.payload")
	sig := k.sign(input)
	if !k.verify(input, sig) {
		t.Fatal("control: EdDSA key does not verify its own signature")
	}
	relabelled := TokenKey{Alg: "RS256", Secret: k.Secret, Public: k.Public}
	if relabelled.verify(input, sig) {
		t.Error("key with unsupported algorithm verified a signature")
	}
	if relabelled.canSign() {
		t.Error("key with unsupported algorithm reports it can sign")
	}
}
