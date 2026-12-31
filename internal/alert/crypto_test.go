// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package alert

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/joinsider/pulsequorum/internal/secrets"
	"github.com/joinsider/pulsequorum/internal/store"
)

func testKeyring(t *testing.T) *secrets.Keyring {
	t.Helper()
	kek, err := secrets.LoadKEK("", base64.StdEncoding.EncodeToString([]byte(strings.Repeat("k", 32))), "")
	if err != nil {
		t.Fatal(err)
	}
	dek, err := secrets.NewDEK()
	if err != nil {
		t.Fatal(err)
	}
	wrapped, err := kek.Wrap("key-1", dek)
	if err != nil {
		t.Fatal(err)
	}
	kr := secrets.NewKeyring(kek, func(context.Context) ([]store.SecretKey, error) {
		return []store.SecretKey{{KeyID: "key-1", WrappedDEK: wrapped, KEKFingerprint: kek.Fingerprint}}, nil
	})
	if err := kr.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	return kr
}

// TestChannelSecrets covers ADR 0011/0014: secrets round-trip, are bound to
// their channel and field, and masked headers keep their stored value.
func TestChannelSecrets(t *testing.T) {
	ctx := context.Background()
	kr := testKeyring(t)
	urlEnc, err := EncryptURL(kr, "ch-1", "https://hooks.example.com/secret")
	if err != nil {
		t.Fatal(err)
	}
	headers, err := EncryptHeaders(kr, "ch-1", map[string]string{"Authorization": "Bearer abc"}, nil, Mask)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(urlEnc, "secret") || !secrets.IsEncrypted(urlEnc) || !secrets.IsEncrypted(headers["Authorization"]) {
		t.Fatalf("not encrypted: %s %v", urlEnc, headers)
	}
	ch := store.NotificationChannel{ID: "ch-1", Kind: store.ChannelWebhook, URLEnc: urlEnc, WebhookHeaders: headers, WebhookMethod: http.MethodPut}
	target, err := DecryptTarget(ctx, kr, ch)
	if err != nil || target.URL != "https://hooks.example.com/secret" || target.Headers["Authorization"] != "Bearer abc" || target.Method != http.MethodPut {
		t.Fatalf("target = %+v, %v", target, err)
	}

	// Copying the ciphertext to another channel or field must fail.
	moved := ch
	moved.ID = "ch-2"
	if _, err := DecryptTarget(ctx, kr, moved); err == nil {
		t.Error("URL of another channel decrypted")
	}
	swapped := ch
	swapped.URLEnc = headers["Authorization"]
	if _, err := DecryptTarget(ctx, kr, swapped); err == nil {
		t.Error("header ciphertext decrypted as URL")
	}

	// An update with the Mask keeps the stored header; a new value replaces it.
	kept, err := EncryptHeaders(kr, "ch-1", map[string]string{"Authorization": Mask, "X-New": "v"}, headers, Mask)
	if err != nil || kept["Authorization"] != headers["Authorization"] || !secrets.IsEncrypted(kept["X-New"]) {
		t.Fatalf("kept = %v, %v", kept, err)
	}
	if _, err := EncryptHeaders(kr, "ch-1", map[string]string{"X-Unknown": Mask}, headers, Mask); err == nil {
		t.Error("masked value without stored header accepted")
	}
}

type failKeyring struct {
	encErr error
	decErr map[string]error
}

func (f failKeyring) Encrypt([]byte, string) (string, error) {
	if f.encErr != nil {
		return "", f.encErr
	}
	return "enc:v1:stub:ok", nil
}

func (f failKeyring) Decrypt(_ context.Context, _ string, aad string) ([]byte, error) {
	if err := f.decErr[aad]; err != nil {
		return nil, err
	}
	return []byte("value"), nil
}

func TestEncryptTemplateSecretsAndErrors(t *testing.T) {
	ctx := context.Background()
	kr := testKeyring(t)

	urlEnc, err := EncryptURL(kr, "ch-1", "https://hooks.example.com/hook")
	if err != nil {
		t.Fatal(err)
	}
	secEnc, err := EncryptTemplateSecrets(kr, "ch-1", map[string]string{"token": "demo-val"}, nil, Mask)
	if err != nil {
		t.Fatal(err)
	}
	if !secrets.IsEncrypted(secEnc["token"]) {
		t.Fatalf("template secret not encrypted: %v", secEnc)
	}
	kept, err := EncryptTemplateSecrets(kr, "ch-1", map[string]string{"token": Mask}, secEnc, Mask)
	if err != nil || kept["token"] != secEnc["token"] {
		t.Fatalf("kept template secret = %v, %v", kept, err)
	}
	if _, err := EncryptTemplateSecrets(kr, "ch-1", map[string]string{"missing": Mask}, secEnc, Mask); err == nil {
		t.Error("masked value without stored template secret accepted")
	}

	ch := store.NotificationChannel{
		ID: "ch-1", Kind: store.ChannelWebhook, URLEnc: urlEnc, WebhookTemplateSecrets: secEnc,
	}
	target, err := DecryptTarget(ctx, kr, ch)
	if err != nil || target.TemplateSecrets["token"] != "demo-val" {
		t.Fatalf("DecryptTarget = %+v, %v", target, err)
	}

	boom := errors.New("boom")
	badEnc := failKeyring{encErr: boom}
	if _, err := EncryptURL(badEnc, "ch-1", "https://hooks.example.com"); !errors.Is(err, boom) {
		t.Errorf("EncryptURL err = %v, want boom", err)
	}
	if _, err := EncryptHeaders(badEnc, "ch-1", map[string]string{"X-A": "1"}, nil, Mask); !errors.Is(err, boom) {
		t.Errorf("EncryptHeaders err = %v, want boom", err)
	}
	if _, err := EncryptTemplateSecrets(badEnc, "ch-1", map[string]string{"t": "1"}, nil, Mask); !errors.Is(err, boom) {
		t.Errorf("EncryptTemplateSecrets err = %v, want boom", err)
	}

	chWithAll := store.NotificationChannel{
		ID: "ch-1", URLEnc: "u", WebhookHeaders: map[string]string{"X-A": "h"}, WebhookTemplateSecrets: map[string]string{"t": "s"},
	}
	for _, aad := range []string{urlAAD("ch-1"), headerAAD("ch-1", "X-A"), templateSecretAAD("ch-1", "t")} {
		badDec := failKeyring{decErr: map[string]error{aad: boom}}
		if _, err := DecryptTarget(ctx, badDec, chWithAll); !errors.Is(err, boom) {
			t.Errorf("DecryptTarget failed on %s: err = %v, want boom", aad, err)
		}
	}
	if _, err := DecryptURL(ctx, failKeyring{decErr: map[string]error{urlAAD("ch-1"): boom}}, "ch-1", "u"); !errors.Is(err, boom) {
		t.Errorf("DecryptURL err = %v, want boom", err)
	}
}

func TestSameURLOrigin(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"http://EXAMPLE.COM/a", "http://example.com:80/b", true},
		{"https://example.com", "https://example.com:443/x", true},
		{"https://example.com:8443/a", "https://example.com:8443/b", true},
		{"ntfy://ntfy.example.com/a", "ntfy://ntfy.example.com/b", true},
		{"http://example.com/a", "https://example.com/a", false},
		{"https://example.com/a", "https://other.example.com/a", false},
		{"https://example.com:8443/a", "https://example.com:9443/a", false},
		{"", "https://example.com", false},
		{"example.com/a", "https://example.com/a", false},
		{"://bad", "https://example.com", false},
		{"https:///path", "https://example.com", false},
	} {
		if got := SameURLOrigin(tc.a, tc.b); got != tc.want {
			t.Errorf("SameURLOrigin(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestRenewChannel(t *testing.T) {
	ctx := context.Background()
	kek, err := secrets.LoadKEK("", base64.StdEncoding.EncodeToString([]byte(strings.Repeat("k", 32))), "")
	if err != nil {
		t.Fatal(err)
	}
	dek1, err := secrets.NewDEK()
	if err != nil {
		t.Fatal(err)
	}
	dek2, err := secrets.NewDEK()
	if err != nil {
		t.Fatal(err)
	}
	wrap1, err := kek.Wrap("key-1", dek1)
	if err != nil {
		t.Fatal(err)
	}
	wrap2, err := kek.Wrap("key-2", dek2)
	if err != nil {
		t.Fatal(err)
	}
	keys := []store.SecretKey{{KeyID: "key-1", WrappedDEK: wrap1, KEKFingerprint: kek.Fingerprint}}
	kr := secrets.NewKeyring(kek, func(context.Context) ([]store.SecretKey, error) { return keys, nil })
	if err := kr.Reload(ctx); err != nil {
		t.Fatal(err)
	}

	urlEnc, err := EncryptURL(kr, "ch-1", "https://hooks.example.com/notify")
	if err != nil {
		t.Fatal(err)
	}
	headers, err := EncryptHeaders(kr, "ch-1", map[string]string{"X-Token": "hdr-val"}, nil, Mask)
	if err != nil {
		t.Fatal(err)
	}
	tplSecrets, err := EncryptTemplateSecrets(kr, "ch-1", map[string]string{"hookKey": "tpl-val"}, nil, Mask)
	if err != nil {
		t.Fatal(err)
	}
	ch := store.NotificationChannel{
		ID: "ch-1", Kind: store.ChannelWebhook, URLEnc: urlEnc, WebhookHeaders: headers, WebhookTemplateSecrets: tplSecrets,
	}

	// Already on active key: nothing to renew.
	changed, err := RenewChannel(ctx, kr, ch)
	if err != nil || len(changed) != 0 {
		t.Fatalf("RenewChannel on active key = %v, %v; want empty", changed, err)
	}

	// Rotate active key to key-2 (ordered by creation so the newest wins).
	keys = []store.SecretKey{
		{KeyID: "key-1", WrappedDEK: wrap1, KEKFingerprint: kek.Fingerprint, RetiredMs: 1},
		{KeyID: "key-2", WrappedDEK: wrap2, KEKFingerprint: kek.Fingerprint},
	}
	if err := kr.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	changed, err = RenewChannel(ctx, kr, ch)
	if err != nil || len(changed) != 3 {
		t.Fatalf("RenewChannel rotated = len %d, %v; want 3", len(changed), err)
	}
	renewed := store.NotificationChannel{
		ID:                     ch.ID,
		Kind:                   ch.Kind,
		URLEnc:                 changed[ch.URLEnc],
		WebhookHeaders:         map[string]string{"X-Token": changed[headers["X-Token"]]},
		WebhookTemplateSecrets: map[string]string{"hookKey": changed[tplSecrets["hookKey"]]},
	}
	target, err := DecryptTarget(ctx, kr, renewed)
	if err != nil || target.URL != "https://hooks.example.com/notify" || target.Headers["X-Token"] != "hdr-val" || target.TemplateSecrets["hookKey"] != "tpl-val" {
		t.Fatalf("renewed DecryptTarget = %+v, %v", target, err)
	}

	// Corrupted ciphertexts fail per field.
	badURL := ch
	badURL.URLEnc = "not-encrypted"
	if _, err := RenewChannel(ctx, kr, badURL); err == nil {
		t.Error("RenewChannel accepted invalid URL ciphertext")
	}
	badHdr := ch
	badHdr.WebhookHeaders = map[string]string{"X-Token": "not-encrypted"}
	if _, err := RenewChannel(ctx, kr, badHdr); err == nil {
		t.Error("RenewChannel accepted invalid header ciphertext")
	}
	badTpl := ch
	badTpl.WebhookTemplateSecrets = map[string]string{"hookKey": "not-encrypted"}
	if _, err := RenewChannel(ctx, kr, badTpl); err == nil {
		t.Error("RenewChannel accepted invalid template secret ciphertext")
	}
}
