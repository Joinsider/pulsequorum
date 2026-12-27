// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package backup

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/joinsider/pulsequorum/internal/secrets"
	"github.com/joinsider/pulsequorum/internal/store"
)

// keysKEK loads a fresh generated KEK in its own temporary data directory.
func keysKEK(t *testing.T) *secrets.KEK {
	t.Helper()
	kek, err := secrets.LoadKEK(t.TempDir(), "", "")
	if err != nil {
		t.Fatalf("LoadKEK: %v", err)
	}
	return kek
}

// keysDEK returns a fresh random data key.
func keysDEK(t *testing.T) []byte {
	t.Helper()
	dek, err := secrets.NewDEK()
	if err != nil {
		t.Fatalf("NewDEK: %v", err)
	}
	return dek
}

// keysStored wraps dek with kek as the store would hold it.
func keysStored(t *testing.T, kek *secrets.KEK, keyID string, dek []byte, created, retired int64) store.SecretKey {
	t.Helper()
	wrapped, err := kek.Wrap(keyID, dek)
	if err != nil {
		t.Fatalf("Wrap: %v", err)
	}
	return store.SecretKey{
		KeyID:          keyID,
		WrappedDEK:     wrapped,
		KEKFingerprint: kek.Fingerprint,
		CreatedMs:      created,
		RetiredMs:      retired,
	}
}

// keysValid returns a valid record with the given key ID.
func keysValid(t *testing.T, keyID string) SecretKey {
	t.Helper()
	return SecretKey{KeyID: keyID, DEK: keysDEK(t), CreatedMs: 1000, RetiredMs: 0}
}

func TestKeysUnwrapWrapRoundTripWithSecondKEK(t *testing.T) {
	src := keysKEK(t)
	dst := keysKEK(t)
	if src.Fingerprint == dst.Fingerprint {
		t.Fatal("test KEKs must differ")
	}

	dek1 := keysDEK(t)
	dek2 := keysDEK(t)
	stored := []store.SecretKey{
		keysStored(t, src, "key-a", dek1, 1700000000000, 0),
		keysStored(t, src, "key-b", dek2, 1600000000000, 1650000000000),
	}

	recs, err := UnwrapKeys(src, stored)
	if err != nil {
		t.Fatalf("UnwrapKeys: %v", err)
	}
	defer Wipe(recs)
	if len(recs) != 2 {
		t.Fatalf("got %d records, want 2", len(recs))
	}
	if !bytes.Equal(recs[0].DEK, dek1) || !bytes.Equal(recs[1].DEK, dek2) {
		t.Fatal("unwrapped DEKs do not match the originals")
	}

	out, err := WrapKeys(dst, recs)
	if err != nil {
		t.Fatalf("WrapKeys: %v", err)
	}
	if len(out) != 2 {
		t.Fatalf("got %d store records, want 2", len(out))
	}
	want := []struct {
		id      string
		dek     []byte
		created int64
		retired int64
	}{
		{"key-a", dek1, 1700000000000, 0},
		{"key-b", dek2, 1600000000000, 1650000000000},
	}
	for i, w := range want {
		got := out[i]
		if got.KeyID != w.id {
			t.Errorf("record %d: key id = %q, want %q", i, got.KeyID, w.id)
		}
		if got.CreatedMs != w.created || got.RetiredMs != w.retired {
			t.Errorf("record %d: timestamps = (%d, %d), want (%d, %d)", i, got.CreatedMs, got.RetiredMs, w.created, w.retired)
		}
		if got.KEKFingerprint != dst.Fingerprint {
			t.Errorf("record %d: KEK fingerprint = %q, want %q", i, got.KEKFingerprint, dst.Fingerprint)
		}
		dek, err := dst.Unwrap(got.KeyID, got.WrappedDEK)
		if err != nil {
			t.Fatalf("record %d: unwrap with second KEK: %v", i, err)
		}
		if !bytes.Equal(dek, w.dek) {
			t.Errorf("record %d: DEK mismatch after re-wrap", i)
		}
	}
}

func TestKeysUnwrapWrongKEKErrors(t *testing.T) {
	src := keysKEK(t)
	other := keysKEK(t)
	stored := []store.SecretKey{keysStored(t, src, "key-a", keysDEK(t), 1, 0)}

	recs, err := UnwrapKeys(other, stored)
	if err == nil {
		Wipe(recs)
		t.Fatal("UnwrapKeys with wrong KEK: expected error")
	}
	if recs != nil {
		t.Fatal("UnwrapKeys error must not return records")
	}
}

func TestKeysUnwrapNilKEK(t *testing.T) {
	if _, err := UnwrapKeys(nil, nil); err == nil {
		t.Fatal("UnwrapKeys(nil KEK): expected error")
	}
	if _, err := WrapKeys(nil, nil); err == nil {
		t.Fatal("WrapKeys(nil KEK): expected error")
	}
}

func TestKeysWrapRejectsInvalidRecords(t *testing.T) {
	kek := keysKEK(t)

	dup := []SecretKey{keysValid(t, "same"), keysValid(t, "same")}
	cases := []struct {
		name string
		recs []SecretKey
	}{
		{"duplicate key_id", dup},
		{"wrong DEK length", []SecretKey{{KeyID: "k", DEK: make([]byte, secrets.KeySize-1), CreatedMs: 1}}},
		{"empty key id", []SecretKey{{KeyID: "", DEK: keysDEK(t), CreatedMs: 1}}},
		{"created zero", []SecretKey{{KeyID: "k", DEK: keysDEK(t), CreatedMs: 0}}},
		{"created negative", []SecretKey{{KeyID: "k", DEK: keysDEK(t), CreatedMs: -5}}},
		{"retired negative", []SecretKey{{KeyID: "k", DEK: keysDEK(t), CreatedMs: 1, RetiredMs: -1}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := WrapKeys(kek, tc.recs)
			if !errors.Is(err, ErrKeyRecord) {
				t.Fatalf("err = %v, want ErrKeyRecord", err)
			}
			if out != nil {
				t.Fatal("rejected input must not return records")
			}
		})
	}

	// A duplicate key ID is detected, not silently wrapped twice.
	if _, err := WrapKeys(kek, dup); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("duplicate key_id: err = %v", err)
	}
}

func TestKeysWipeZeroes(t *testing.T) {
	recs := []SecretKey{keysValid(t, "a"), keysValid(t, "b")}
	refs := [][]byte{recs[0].DEK, recs[1].DEK}
	Wipe(recs)
	for i, dek := range refs {
		if !bytes.Equal(dek, make([]byte, len(dek))) {
			t.Fatalf("DEK %d not zeroed after Wipe", i)
		}
		if recs[i].DEK == nil || len(recs[i].DEK) != secrets.KeySize {
			t.Fatalf("Wipe must zero in place, record %d lost its slice", i)
		}
	}
	Wipe(nil) // must not panic
}

func TestKeysNoLeakInFormatOrLogs(t *testing.T) {
	rec := keysValid(t, "key-leak")
	dek := rec.DEK
	needles := []string{
		hex.EncodeToString(dek),
		base64.StdEncoding.EncodeToString(dek),
		base64.RawStdEncoding.EncodeToString(dek),
		base64.URLEncoding.EncodeToString(dek),
	}

	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	logger.Info("x", "k", rec)
	logger.Info("ptr", "k", &rec)

	outputs := map[string]string{
		"Sprint":  fmt.Sprint(rec),
		"Sprintf": fmt.Sprintf("%v", rec),
		"ptr":     fmt.Sprint(&rec),
		"slog":    buf.String(),
	}
	for name, s := range outputs {
		for _, n := range needles {
			if strings.Contains(s, n) {
				t.Errorf("%s leaks DEK encoding %q", name, n)
			}
		}
	}
	if !strings.Contains(outputs["slog"], "key-leak") {
		t.Errorf("slog output should still name the key: %q", outputs["slog"])
	}
}
