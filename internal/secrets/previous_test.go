// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package secrets

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/joinsider/pulsequorum/internal/store"
)

func b64Key(b byte) string {
	return base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{b}, KeySize))
}

func mustKEKs(t *testing.T, dir string, keys MasterKeys) *KEK {
	t.Helper()
	k, err := LoadKEKs(dir, keys)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func storedKey(t *testing.T, kek *KEK, id string) store.SecretKey {
	t.Helper()
	dek, err := NewDEK()
	if err != nil {
		t.Fatal(err)
	}
	w, err := kek.Wrap(id, dek)
	if err != nil {
		t.Fatal(err)
	}
	return store.SecretKey{KeyID: id, WrappedDEK: w, KEKFingerprint: kek.Fingerprint, CreatedMs: 1}
}

// TestKeyringWithPreviousMasterKey: a node with both keys reads data keys under
// either one; without the previous key it reports the mismatch.
func TestKeyringWithPreviousMasterKey(t *testing.T) {
	old := mustKEKs(t, "", MasterKeys{Key: b64Key(1)})
	both := mustKEKs(t, "", MasterKeys{Key: b64Key(2), Previous: b64Key(1)})
	fresh := mustKEKs(t, "", MasterKeys{Key: b64Key(2)})
	if got := both.Fingerprints(); len(got) != 2 || got[0] != fresh.Fingerprint || got[1] != old.Fingerprint {
		t.Fatalf("fingerprints = %v", got)
	}
	keys := []store.SecretKey{storedKey(t, old, "k1")}
	load := func(context.Context) ([]store.SecretKey, error) { return keys, nil }

	if err := NewKeyring(both, load).Reload(t.Context()); err != nil {
		t.Errorf("both keys: %v", err)
	}
	if err := NewKeyring(fresh, load).Reload(t.Context()); !errors.Is(err, ErrKEKMismatch) {
		t.Errorf("new key only: %v, want ErrKEKMismatch", err)
	}
	if used, err := both.InUse(keys); err != nil || used.Fingerprint != old.Fingerprint {
		t.Errorf("before the rewrap new data keys must use the old key: %v %v", used, err)
	}
	if _, err := fresh.InUse(keys); !errors.Is(err, ErrKEKMismatch) {
		t.Errorf("InUse without the key: %v", err)
	}
	if used, err := both.InUse(nil); err != nil || used != both {
		t.Errorf("InUse without data keys = %v %v", used, err)
	}
}

func TestLoadKEKsPrevious(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "old.key")
	if err := os.WriteFile(file, []byte(b64Key(1)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if k := mustKEKs(t, dir, MasterKeys{Key: b64Key(2), PreviousFile: file}); len(k.Fingerprints()) != 2 {
		t.Error("previous key file not loaded")
	}
	if k := mustKEKs(t, dir, MasterKeys{Key: b64Key(1), PreviousFile: file}); len(k.Fingerprints()) != 1 {
		t.Error("the same key counts twice")
	}
	for name, keys := range map[string]MasterKeys{
		"both set":     {Key: b64Key(2), Previous: b64Key(1), PreviousFile: file},
		"not base64":   {Key: b64Key(2), Previous: "???"},
		"missing file": {Key: b64Key(2), PreviousFile: filepath.Join(dir, "none")},
		// Generating a key here would give every voter a different one.
		"no new key": {PreviousFile: file},
	} {
		if _, err := LoadKEKs(dir, keys); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, GeneratedKEKFile)); err == nil {
		t.Error("a master key was generated during a rotation")
	}
}

func TestRenew(t *testing.T) {
	kek := mustKEKs(t, "", MasterKeys{Key: b64Key(1)})
	keys := []store.SecretKey{storedKey(t, kek, "k1")}
	kr := NewKeyring(kek, func(context.Context) ([]store.SecretKey, error) { return keys, nil })
	if err := kr.Reload(t.Context()); err != nil {
		t.Fatal(err)
	}
	enc, err := kr.Encrypt([]byte("v"), "a")
	if err != nil {
		t.Fatal(err)
	}
	if _, changed, err := kr.Renew(t.Context(), enc, "a"); changed || err != nil {
		t.Errorf("value under the active key: %v %v", changed, err)
	}
	keys = append(keys, storedKey(t, kek, "k2"))
	if err := kr.Reload(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := kr.Renew(t.Context(), enc, "other"); !errors.Is(err, ErrDecrypt) {
		t.Errorf("wrong AAD: %v", err)
	}
	n, changed, err := kr.Renew(t.Context(), enc, "a")
	if err != nil || !changed {
		t.Fatalf("Renew = %v %v", changed, err)
	}
	if id, _ := KeyID(n); id != "k2" {
		t.Errorf("key = %q, want k2", id)
	}
	if plain, err := kr.Decrypt(t.Context(), n, "a"); err != nil || string(plain) != "v" {
		t.Errorf("plaintext = %q %v", plain, err)
	}
}
