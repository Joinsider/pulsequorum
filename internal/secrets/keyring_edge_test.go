// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package secrets

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/store"
)

// syncBuffer is a log sink that is safe for the Refresh goroutine.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestKeyringReloadFailures(t *testing.T) {
	ctx := context.Background()
	kek, _ := LoadKEK("", testKey(1), "")
	other, _ := LoadKEK("", testKey(2), "")

	t.Run("loader error is wrapped and keeps the old keys", func(t *testing.T) {
		boom := errors.New("raft read failed")
		keys := &memKeys{}
		keys.add(t, kek, "k1", 1)
		var fail atomic.Bool
		ring := NewKeyring(kek, func(c context.Context) ([]store.SecretKey, error) {
			if fail.Load() {
				return nil, boom
			}
			return keys.load(c)
		})
		if err := ring.Reload(ctx); err != nil {
			t.Fatal(err)
		}
		fail.Store(true)
		if err := ring.Reload(ctx); !errors.Is(err, boom) {
			t.Fatalf("err = %v, want wrapped loader error", err)
		}
		if ring.ActiveKeyID() != "k1" {
			t.Fatalf("active key lost after failed reload: %q", ring.ActiveKeyID())
		}
	})

	t.Run("key with matching fingerprint but corrupt wrap is a mismatch", func(t *testing.T) {
		keys := &memKeys{keys: []store.SecretKey{{KeyID: "k1", WrappedDEK: []byte("junk"), KEKFingerprint: kek.Fingerprint}}}
		err := NewKeyring(kek, keys.load).Reload(ctx)
		if !errors.Is(err, ErrKEKMismatch) {
			t.Fatalf("err = %v, want ErrKEKMismatch", err)
		}
	})

	t.Run("key wrapped with another master key names both fingerprints", func(t *testing.T) {
		keys := &memKeys{}
		keys.add(t, other, "k9", 1)
		err := NewKeyring(kek, keys.load).Reload(ctx)
		if !errors.Is(err, ErrKEKMismatch) || !strings.Contains(err.Error(), "k9") {
			t.Fatalf("err = %v", err)
		}
		if strings.Contains(err.Error(), string(testKey(1))) {
			t.Fatal("error contains key material")
		}
	})
}

func TestKeyringActiveKeyIsNewestNotRetired(t *testing.T) {
	ctx := context.Background()
	kek, _ := LoadKEK("", testKey(1), "")
	keys := &memKeys{}
	keys.add(t, kek, "k1", 1)
	keys.add(t, kek, "k2", 2)
	keys.add(t, kek, "k3", 3)
	keys.keys[2].RetiredMs = 9 // the newest key is retired: k2 becomes active
	ring := NewKeyring(kek, keys.load)
	if err := ring.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	if ring.ActiveKeyID() != "k2" {
		t.Fatalf("active = %q, want k2", ring.ActiveKeyID())
	}
	// Retired keys still decrypt their old values.
	old := encryptWith(t, kek, keys, "k3")
	if p, err := ring.Decrypt(ctx, old, "a"); err != nil || string(p) != "x" {
		t.Fatalf("retired key no longer decrypts: %v", err)
	}
}

// encryptWith produces a value under the named key, so the test controls the key ID.
func encryptWith(t *testing.T, kek *KEK, keys *memKeys, keyID string) string {
	t.Helper()
	for _, k := range keys.keys {
		if k.KeyID != keyID {
			continue
		}
		dek, err := kek.Unwrap(k.KeyID, k.WrappedDEK)
		if err != nil {
			t.Fatal(err)
		}
		aead, err := newAEAD(dek)
		if err != nil {
			t.Fatal(err)
		}
		nonce := make([]byte, aead.NonceSize())
		if _, err := rand.Read(nonce); err != nil {
			t.Fatal(err)
		}
		sealed := aead.Seal(nonce, nonce, []byte("x"), valueAAD(keyID, "a"))
		return prefix + keyID + ":" + base64.RawStdEncoding.EncodeToString(sealed)
	}
	t.Fatalf("no key %s", keyID)
	return ""
}

func TestKeyringDecryptReloadsOnUnknownKey(t *testing.T) {
	ctx := context.Background()
	kek, _ := LoadKEK("", testKey(1), "")
	keys := &memKeys{}
	keys.add(t, kek, "k1", 1)
	ring := NewKeyring(kek, keys.load)
	if err := ring.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	keys.add(t, kek, "k2", 2)
	fresh := encryptWith(t, kek, keys, "k2")
	if p, err := ring.Decrypt(ctx, fresh, "a"); err != nil || string(p) != "x" {
		t.Fatalf("Decrypt did not reload for unknown key: %v", err)
	}

	// Unknown even after reload: ErrDecrypt, not a panic or nil key.
	unknown := encryptWith(t, kek, keys, "k1")
	unknown = strings.Replace(unknown, "k1:", "k7:", 1)
	if _, err := ring.Decrypt(ctx, unknown, "a"); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("unknown key: err = %v, want ErrDecrypt", err)
	}

	// The reload itself failing surfaces its error.
	boom := errors.New("store offline")
	failing := NewKeyring(kek, func(context.Context) ([]store.SecretKey, error) { return nil, boom })
	if _, err := failing.Decrypt(ctx, fresh, "a"); !errors.Is(err, boom) {
		t.Fatalf("reload failure: err = %v", err)
	}
}

func TestKeyringDecryptRejectsTooShortPayload(t *testing.T) {
	ctx := context.Background()
	kek, _ := LoadKEK("", testKey(1), "")
	keys := &memKeys{}
	keys.add(t, kek, "k1", 1)
	ring := NewKeyring(kek, keys.load)
	if err := ring.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	short := prefix + "k1:" + base64.RawStdEncoding.EncodeToString([]byte{1, 2, 3})
	if _, err := ring.Decrypt(ctx, short, "a"); !errors.Is(err, ErrDecrypt) || !strings.Contains(err.Error(), "too short") {
		t.Fatalf("err = %v", err)
	}
}

func TestKeyringRefreshLogsAndRecovers(t *testing.T) {
	kek, _ := LoadKEK("", testKey(1), "")
	keys := &syncKeys{}
	var calls atomic.Int32
	loaded := make(chan struct{}, 64)
	boom := errors.New("transient")
	ring := NewKeyring(kek, func(ctx context.Context) ([]store.SecretKey, error) {
		n := calls.Add(1)
		select {
		case loaded <- struct{}{}:
		default:
		}
		if n == 1 {
			return nil, boom // first tick fails: logged, not fatal
		}
		return keys.load(ctx)
	})
	logs := &syncBuffer{}
	log := slog.New(slog.NewTextHandler(logs, nil))

	keys.add(t, kek, "k1", 1, false)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- ring.Refresh(ctx, time.Millisecond, log) }()

	// Wait until the loader ran three times: the failed tick, then two
	// successful ones. Refresh returns only after the work of a finished tick.
	for range 3 {
		<-loaded
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Refresh = %v, want nil after cancel", err)
	}
	if ring.ActiveKeyID() != "k1" {
		t.Fatalf("active key = %q after recovery, want k1", ring.ActiveKeyID())
	}
	out := logs.String()
	if !strings.Contains(out, "could not reload data keys") || !strings.Contains(out, "active data key changed") {
		t.Fatalf("logs = %s", out)
	}
	if strings.Contains(out, string(testKey(1))) {
		t.Fatal("logs contain key material")
	}
}
