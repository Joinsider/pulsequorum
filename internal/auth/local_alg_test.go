// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package auth

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/joinsider/pulsequorum/internal/cluster"
	"github.com/joinsider/pulsequorum/internal/store"
)

// raiseLevel applies a SetFeatureLevel command to the fixture's cluster.
func (f *localFixture) raiseLevel(level uint32) {
	f.t.Helper()
	f.apply(cluster.NewSetFeatureLevel(uuid.NewString(), level))
}

// storedKeys returns the signing keys in state, keyed by key ID.
func (f *localFixture) storedKeys() map[string]store.SigningKey {
	f.t.Helper()
	keys, err := f.state.ListSigningKeys(f.ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	out := make(map[string]store.SigningKey, len(keys))
	for _, k := range keys {
		out[k.KID] = k
	}
	return out
}

// activeStoredKey returns the single key without a retirement time.
func (f *localFixture) activeStoredKey() store.SigningKey {
	f.t.Helper()
	var active []store.SigningKey
	for _, k := range f.storedKeys() {
		if k.RetiredMs == 0 {
			active = append(active, k)
		}
	}
	if len(active) != 1 {
		f.t.Fatalf("active keys = %d, want 1", len(active))
	}
	return active[0]
}

func TestSigningAlgByLevel(t *testing.T) {
	t.Parallel()
	tests := []struct {
		level uint32
		want  string
	}{
		{0, algEdDSA},
		{2, algEdDSA},
		{17, algEdDSA},
		{cluster.SymmetricTokenCommandLevel - 1, algEdDSA},
		{cluster.SymmetricTokenCommandLevel, algHS256},
		{cluster.CommandVersion, algHS256},
	}
	for _, tt := range tests {
		if got := signingAlg(tt.level); got != tt.want {
			t.Errorf("signingAlg(%d) = %q, want %q", tt.level, got, tt.want)
		}
	}
}

func TestEnsureSigningKeyBelowLevel18CreatesEdDSA(t *testing.T) {
	f := newLocalFixture(t)
	if level, _ := f.state.CommandLevel(f.ctx); level >= cluster.SymmetricTokenCommandLevel {
		t.Fatalf("fixture level = %d, want below %d", level, cluster.SymmetricTokenCommandLevel)
	}
	if k := f.activeStoredKey(); k.Alg != algEdDSA || len(k.PublicKey) != 32 {
		t.Fatalf("active key = alg %q, public key %d bytes; want EdDSA with 32 bytes", k.Alg, len(k.PublicKey))
	}
	// Repeated calls below level 18 keep the key: no algorithm change.
	kid, _, _ := f.local.active()
	if err := f.local.EnsureSigningKey(f.ctx); err != nil {
		t.Fatal(err)
	}
	if again, _, _ := f.local.active(); again != kid {
		t.Errorf("active key changed below level 18 without rotation: %s -> %s", kid, again)
	}
	if n := len(f.storedKeys()); n != 1 {
		t.Errorf("stored keys = %d, want 1", n)
	}
}

func TestEnsureSigningKeyRotatesToHS256AtLevel18(t *testing.T) {
	f := newLocalFixture(t)
	u := f.createUser("gina", string(RoleTenantViewer), false)
	oldKID, oldKey, ok := f.local.active()
	if !ok || oldKey.alg != algEdDSA {
		t.Fatalf("initial active key = %q, %v; want EdDSA", oldKey.alg, ok)
	}
	oldTok := mint(oldKID, oldKey.tokenKey(), u.ID, f.now)

	f.raiseLevel(cluster.SymmetricTokenCommandLevel)
	// The algorithm changes at once: no 30-day wait.
	if err := f.local.EnsureSigningKey(f.ctx); err != nil {
		t.Fatal(err)
	}
	newKID, newKey, ok := f.local.active()
	if !ok || newKID == oldKID {
		t.Fatalf("active key after level 18 = %q, want a new one", newKID)
	}
	if newKey.alg != algHS256 || len(newKey.pub) != 0 || len(newKey.priv) != hmacKeySize {
		t.Fatalf("new key: alg %q, public %d bytes, secret %d bytes; want HS256 without public key and a %d-byte secret",
			newKey.alg, len(newKey.pub), len(newKey.priv), hmacKeySize)
	}
	stored := f.storedKeys()
	if stored[newKID].Alg != algHS256 || len(stored[newKID].PublicKey) != 0 {
		t.Errorf("stored new key = %+v, want HS256 with empty public key", stored[newKID])
	}
	if got := stored[oldKID].RetiredMs; got != f.now.UnixMilli() {
		t.Errorf("old EdDSA key retired at %d, want %d", got, f.now.UnixMilli())
	}

	// Calling again does not rotate a second time.
	if err := f.local.EnsureSigningKey(f.ctx); err != nil {
		t.Fatal(err)
	}
	if again, _, _ := f.local.active(); again != newKID {
		t.Errorf("second EnsureSigningKey rotated again: %s -> %s", newKID, again)
	}

	// A token issued with the old EdDSA key still verifies during the overlap.
	if _, err := f.local.Authenticate(bearer(oldTok)); err != nil {
		t.Errorf("EdDSA token during overlap: %v", err)
	}
	// And the new HS256 key signs tokens that verify.
	hank := f.createUser("hank", string(RoleTenantViewer), false)
	tokens := f.mustLogin(hank.Username)
	if _, err := f.local.Authenticate(bearer(tokens.AccessToken)); err != nil {
		t.Errorf("HS256 access token: %v", err)
	}
	if alg := tokenAlg(t, tokens.AccessToken); alg != algHS256 {
		t.Errorf("header alg = %q, want HS256", alg)
	}
}

func TestRetiredHS256KeyOverlap(t *testing.T) {
	f := newLocalFixture(t)
	u := f.createUser("ivy", string(RoleTenantViewer), false)
	f.raiseLevel(cluster.SymmetricTokenCommandLevel)
	if err := f.local.EnsureSigningKey(f.ctx); err != nil {
		t.Fatal(err)
	}
	oldKID, oldKey, ok := f.local.active()
	if !ok || oldKey.alg != algHS256 {
		t.Fatalf("active key = %q, %v; want HS256", oldKey.alg, ok)
	}
	// Rotate after 31 days: the HS256 key is retired at that time.
	f.now = f.now.Add(31 * 24 * time.Hour)
	if err := f.local.EnsureSigningKey(f.ctx); err != nil {
		t.Fatal(err)
	}
	if newKID, _, _ := f.local.active(); newKID == oldKID {
		t.Fatal("no rotation after 31 days")
	}
	stored := f.storedKeys()
	if stored[oldKID].RetiredMs != f.now.UnixMilli() {
		t.Fatalf("old HS256 key retired at %d, want %d", stored[oldKID].RetiredMs, f.now.UnixMilli())
	}
	retiredAt := f.now

	fresh := func(t *testing.T) *Local {
		t.Helper()
		l := f.localWith(nil, nil, nil)
		if err := l.ReloadKeys(f.ctx); err != nil {
			t.Fatal(err)
		}
		return l
	}

	tests := []struct {
		name   string
		after  time.Duration
		wantOK bool
	}{
		{"one hour after retirement", time.Hour, true},
		{"23 h after retirement", 23 * time.Hour, true},
		{"25 h after retirement", 25 * time.Hour, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			now := retiredAt.Add(tt.after)
			f.now = now
			tok := mint(oldKID, oldKey.tokenKey(), u.ID, now)

			_, err := f.local.Authenticate(bearer(tok))
			if (err == nil) != tt.wantOK {
				t.Errorf("same voter: Authenticate err = %v, want success %v", err, tt.wantOK)
			}
			if err != nil && !errors.Is(err, ErrUnauthenticated) {
				t.Errorf("same voter: error = %v, want ErrUnauthenticated", err)
			}

			// A fresh voter loads the retired HS256 key from state, so its
			// secret must still be decrypted during the overlap.
			_, err = fresh(t).Authenticate(bearer(tok))
			if (err == nil) != tt.wantOK {
				t.Errorf("after ReloadKeys: Authenticate err = %v, want success %v", err, tt.wantOK)
			}
		})
	}
}

// tokenAlg returns the alg of the JWT header.
func tokenAlg(t *testing.T, tok string) string {
	t.Helper()
	var h struct {
		Alg string `json:"alg"`
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.Split(tok, ".")[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &h); err != nil {
		t.Fatal(err)
	}
	return h.Alg
}
