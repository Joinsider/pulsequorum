// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package secrets

import (
	"bytes"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstallGeneratedRefusesBadInput(t *testing.T) {
	key := fixedKey(3)
	tests := []struct {
		name string
		key  []byte
		fp   string
	}{
		{"short key", key[:KeySize-1], KeyFingerprint(key[:KeySize-1])},
		{"fingerprint of another key", key, KeyFingerprint(fixedKey(4))},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			err := InstallGenerated(dir, tc.key, tc.fp)
			if err == nil || !strings.Contains(err.Error(), "does not match its fingerprint") {
				t.Fatalf("err = %v", err)
			}
			if _, statErr := os.Stat(filepath.Join(dir, GeneratedKEKFile)); statErr == nil {
				t.Fatal("key file written despite refusal")
			}
		})
	}
}

func TestInstallGeneratedExistingFile(t *testing.T) {
	key := fixedKey(5)
	fp := KeyFingerprint(key)

	t.Run("corrupt existing file is reported, not overwritten", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, GeneratedKEKFile)
		if err := os.WriteFile(path, []byte("not a key"), 0o600); err != nil {
			t.Fatal(err)
		}
		err := InstallGenerated(dir, key, fp)
		if err == nil || !strings.Contains(err.Error(), path) {
			t.Fatalf("err = %v, want error naming %s", err, path)
		}
		if raw, _ := os.ReadFile(path); string(raw) != "not a key" { //nolint:gosec // G304: test directory
			t.Fatalf("existing file was overwritten: %q", raw)
		}
	})

	t.Run("other cluster's key is refused without leaking it", func(t *testing.T) {
		dir := t.TempDir()
		other := fixedKey(6)
		path := filepath.Join(dir, GeneratedKEKFile)
		encoded := base64.StdEncoding.EncodeToString(other)
		if err := os.WriteFile(path, []byte(encoded+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		err := InstallGenerated(dir, key, fp)
		if err == nil || !strings.Contains(err.Error(), "another cluster") {
			t.Fatalf("err = %v", err)
		}
		if strings.Contains(err.Error(), encoded) {
			t.Fatal("error leaks the master key")
		}
		if raw, _ := os.ReadFile(path); string(raw) != encoded+"\n" { //nolint:gosec // G304: test directory
			t.Fatal("foreign key file was replaced")
		}
	})

	t.Run("missing data directory", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "missing")
		if err := InstallGenerated(dir, key, fp); err == nil || !strings.Contains(err.Error(), "create") {
			t.Fatalf("err = %v, want create error", err)
		}
	})
}

func TestLoadKEKFromBrokenSources(t *testing.T) {
	dir := t.TempDir()

	t.Run("key file that is a directory", func(t *testing.T) {
		_, err := LoadKEK(dir, "", dir)
		if err == nil || !strings.Contains(err.Error(), "MASTER_KEY_FILE") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("key file with an invalid key", func(t *testing.T) {
		file := filepath.Join(dir, "bad-key")
		if err := os.WriteFile(file, []byte("%%%"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := LoadKEK(dir, "", file)
		if err == nil || !strings.Contains(err.Error(), "MASTER_KEY_FILE") || strings.Contains(err.Error(), "%%%") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("env key with a wrong length does not leak the key", func(t *testing.T) {
		bad := base64.StdEncoding.EncodeToString([]byte("too-short"))
		_, err := LoadKEK(dir, bad, "")
		if err == nil || !strings.Contains(err.Error(), "MASTER_KEY") || strings.Contains(err.Error(), bad) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("generated key file is corrupt", func(t *testing.T) {
		d := t.TempDir()
		path := filepath.Join(d, GeneratedKEKFile)
		if err := os.WriteFile(path, []byte("garbage"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := LoadKEK(d, "", "")
		if err == nil || !strings.Contains(err.Error(), path) {
			t.Fatalf("err = %v, want error naming %s", err, path)
		}
		if raw, _ := os.ReadFile(path); string(raw) != "garbage" { //nolint:gosec // G304: test directory
			t.Fatal("corrupt key file was replaced")
		}
	})

	t.Run("generated key path is a directory", func(t *testing.T) {
		d := t.TempDir()
		if err := os.Mkdir(filepath.Join(d, GeneratedKEKFile), 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadKEK(d, "", ""); err == nil || !strings.Contains(err.Error(), "read ") {
			t.Fatalf("err = %v, want read error", err)
		}
	})

	t.Run("data directory missing", func(t *testing.T) {
		d := filepath.Join(t.TempDir(), "missing")
		if _, err := LoadKEK(d, "", ""); err == nil || !strings.Contains(err.Error(), "create") {
			t.Fatalf("err = %v, want create error", err)
		}
	})
}

func TestUnwrapRejectsShortAndForeignInput(t *testing.T) {
	kek, err := LoadKEK("", testKey(1), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kek.Unwrap("k1", []byte{1, 2, 3}); err == nil || !strings.Contains(err.Error(), "too short") {
		t.Fatalf("short input: err = %v", err)
	}
	dek := fixedKey(8)
	wrapped, err := kek.Wrap("k1", dek)
	if err != nil {
		t.Fatal(err)
	}
	tampered := append([]byte(nil), wrapped...)
	tampered[len(tampered)-1] ^= 0x01
	got, err := kek.Unwrap("k1", tampered)
	if err == nil || got != nil || !strings.Contains(err.Error(), "unwrap data key k1") {
		t.Fatalf("tampered input: got %v, err = %v", got, err)
	}
	if bytes.Contains(wrapped, dek) {
		t.Fatal("wrapped key contains the plaintext DEK")
	}
}

func TestTransferableOnlyForGeneratedKeys(t *testing.T) {
	env, err := LoadKEK("", testKey(2), "")
	if err != nil {
		t.Fatal(err)
	}
	if k, ok := env.Transferable(); ok || k != nil {
		t.Fatal("environment key is handed over")
	}
	generated := &KEK{Source: SourceGenerated, aead: env.aead, generated: []byte("short")}
	if k, ok := generated.Transferable(); ok || k != nil {
		t.Fatal("generated key with wrong length is handed over")
	}
}
