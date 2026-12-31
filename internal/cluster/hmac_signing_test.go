// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package cluster

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
)

// TestHS256SigningKeyCommandLevel: HS256 access token keys need command level
// 18 (ADR 0050). Below it the FSM rejects them; at it they are accepted only
// without a public key.
func TestHS256SigningKeyCommandLevel(t *testing.T) {
	t.Parallel()
	const issuedAt = int64(2000)
	tests := []struct {
		name    string
		level   uint32 // raised with SetFeatureLevel before the put; 0 = not raised
		public  []byte
		wantErr bool
	}{
		{"below level 18, no public key", 17, nil, true},
		{"never raised, no public key", 0, nil, true},
		{"level 18, empty public key", SymmetricTokenCommandLevel, []byte{}, false},
		{"level 18, nil public key", SymmetricTokenCommandLevel, nil, false},
		{"level 18, public key present", SymmetricTokenCommandLevel, make([]byte, 32), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := newReplica(t)
			if tt.level != 0 {
				if res := r.apply(NewSetFeatureLevel("level-"+uuid.NewString(), tt.level), issuedAt); res.Err != nil {
					t.Fatalf("raise level: %v", res.Err)
				}
			}
			doc := SigningKeyDocument{Alg: SigningAlgHS256, PublicKey: tt.public, PrivateKeyEnc: "enc:v1:AAAA"}
			res := r.apply(must(NewPutSigningKey("hs-"+uuid.NewString(), "kid-hs", doc)), issuedAt)
			switch {
			case tt.wantErr && !errors.Is(res.Err, ErrInvalidCommand):
				t.Errorf("error = %v, want ErrInvalidCommand", res.Err)
			case !tt.wantErr && res.Err != nil:
				t.Errorf("error = %v, want nil", res.Err)
			}
		})
	}
}

// TestSigningKeyCommandVersion: the command version of a signing key put
// depends on its algorithm: HS256 needs version 18, EdDSA stays at the
// version it had before ADR 0050.
func TestSigningKeyCommandVersion(t *testing.T) {
	t.Parallel()
	pub := make([]byte, 32)
	tests := []struct {
		name string
		doc  SigningKeyDocument
		want uint32
	}{
		{"HS256 key", SigningKeyDocument{Alg: SigningAlgHS256, PublicKey: []byte{}, PrivateKeyEnc: "enc:v1:AAAA"}, SymmetricTokenCommandLevel},
		{"EdDSA key", SigningKeyDocument{Alg: SigningAlgEdDSA, PublicKey: pub, PrivateKeyEnc: "enc:v1:AAAA"}, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cmd := must(NewPutSigningKey("ver-"+uuid.NewString(), "kid-v", tt.doc))
			if got := cmd.GetVersion(); got != tt.want {
				t.Errorf("stamped version = %d, want %d", got, tt.want)
			}
			if got := minVersion(&pb.Command{Payload: cmd.GetPayload()}); got != tt.want {
				t.Errorf("minVersion = %d, want %d", got, tt.want)
			}
		})
	}
}
