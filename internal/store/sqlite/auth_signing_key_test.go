// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package sqlite

import (
	"testing"

	"github.com/joinsider/pulsequorum/internal/store"
)

// TestPutSigningKeyStoresSymmetricKeyWithoutPublicKey checks ADR 0050: an HS256
// key has no public key, so one passed by the caller is dropped, while an
// asymmetric key still requires its public key.
func TestPutSigningKeyStoresSymmetricKeyWithoutPublicKey(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, err := OpenState(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	tests := []struct {
		name    string
		key     store.SigningKey
		wantErr bool
	}{
		{"HS256 drops a public key", store.SigningKey{KID: "hs", Alg: "HS256", PublicKey: []byte{1, 2, 3}, PrivateKeyEnc: "enc:hs"}, false},
		{"HS256 without public key", store.SigningKey{KID: "hs2", Alg: "HS256", PrivateKeyEnc: "enc:hs2"}, false},
		{"EdDSA without public key", store.SigningKey{KID: "ed", Alg: "EdDSA", PrivateKeyEnc: "enc:ed"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := s.Update(ctx, func(tx store.StateTx) error {
				return tx.PutSigningKey(ctx, tt.key)
			})
			if (err != nil) != tt.wantErr {
				t.Fatalf("PutSigningKey error = %v, want error %v", err, tt.wantErr)
			}
		})
	}

	keys, err := s.ListSigningKeys(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range keys {
		if k.Alg == "HS256" && len(k.PublicKey) != 0 {
			t.Errorf("stored HS256 key %s has a %d-byte public key, want none", k.KID, len(k.PublicKey))
		}
	}
	if len(keys) != 2 {
		t.Errorf("stored keys = %d, want 2", len(keys))
	}
}
