// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package alert

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/joinsider/pulsequorum/internal/secrets"
	"github.com/joinsider/pulsequorum/internal/store"
)

// Keyring encrypts and decrypts channel secrets (*secrets.Keyring, ADR 0011).
type Keyring interface {
	Encrypt(plaintext []byte, aad string) (string, error)
	Decrypt(ctx context.Context, ciphertext, aad string) ([]byte, error)
}

var _ Keyring = (*secrets.Keyring)(nil)

const channelAADPrefix = "notification_channels/"

// The AAD binds each ciphertext to its channel and field, so it cannot be
// copied to another record (ADR 0011).
func urlAAD(channelID string) string { return channelAADPrefix + channelID + "/url" }

func headerAAD(channelID, name string) string {
	return channelAADPrefix + channelID + "/header/" + name
}

func templateSecretAAD(channelID, name string) string {
	return channelAADPrefix + channelID + "/template-secret/" + name
}

// EncryptURL encrypts a channel URL for the channel ID.
func EncryptURL(kr Keyring, channelID, plainURL string) (string, error) {
	enc, err := kr.Encrypt([]byte(plainURL), urlAAD(channelID))
	if err != nil {
		return "", fmt.Errorf("encrypt channel URL: %w", err)
	}
	return enc, nil
}

// EncryptHeaders encrypts webhook header values. Values equal to keep are
// taken from previous (already encrypted), so an update can leave masked
// headers unchanged.
func EncryptHeaders(kr Keyring, channelID string, plain, previous map[string]string, keep string) (map[string]string, error) {
	return encryptValues(kr, plain, previous, keep, "header", func(name string) string { return headerAAD(channelID, name) })
}

// EncryptTemplateSecrets encrypts the secrets of a webhook template (ADR
// 0049). Values equal to keep are taken from previous, as in EncryptHeaders.
func EncryptTemplateSecrets(kr Keyring, channelID string, plain, previous map[string]string, keep string) (map[string]string, error) {
	return encryptValues(kr, plain, previous, keep, "template secret", func(name string) string { return templateSecretAAD(channelID, name) })
}

func encryptValues(kr Keyring, plain, previous map[string]string, keep, what string, aad func(name string) string) (map[string]string, error) {
	out := make(map[string]string, len(plain))
	for name, v := range plain {
		if v == keep {
			old, ok := previous[name]
			if !ok {
				return nil, fmt.Errorf("%s %q: no stored value to keep", what, name)
			}
			out[name] = old
			continue
		}
		enc, err := kr.Encrypt([]byte(v), aad(name))
		if err != nil {
			return nil, fmt.Errorf("encrypt %s %q: %w", what, name, err)
		}
		out[name] = enc
	}
	return out, nil
}

// DecryptURL decrypts a stored channel URL using the channel's AAD.
func DecryptURL(ctx context.Context, kr Keyring, channelID, urlEnc string) (string, error) {
	u, err := kr.Decrypt(ctx, urlEnc, urlAAD(channelID))
	if err != nil {
		return "", fmt.Errorf("decrypt URL of channel %s: %w", channelID, err)
	}
	return string(u), nil
}

// SameURLOrigin reports whether a and b share the same normalized scheme,
// lowercase hostname, and effective port (defaulting http to 80 and https to 443).
func SameURLOrigin(a, b string) bool {
	oa, oka := normalizedOrigin(a)
	ob, okb := normalizedOrigin(b)
	return oka && okb && oa == ob
}

func normalizedOrigin(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	if scheme == "" || host == "" {
		return "", false
	}
	port := u.Port()
	if port == "" {
		switch scheme {
		case "http":
			port = "80"
		case "https":
			port = "443"
		}
	}
	return scheme + "://" + host + ":" + port, true
}

// DecryptTarget turns a stored channel into a Target with plaintext secrets.
// The result must only be used for one delivery and never be logged.
func DecryptTarget(ctx context.Context, kr Keyring, ch store.NotificationChannel) (Target, error) {
	rawURL, err := DecryptURL(ctx, kr, ch.ID, ch.URLEnc)
	if err != nil {
		return Target{}, err
	}
	t := Target{Kind: ch.Kind, URL: rawURL, Method: ch.WebhookMethod, Template: ch.WebhookTemplate}
	t.Headers, err = decryptValues(ctx, kr, ch.WebhookHeaders, func(name string) string { return headerAAD(ch.ID, name) })
	if err != nil {
		return Target{}, fmt.Errorf("headers of channel %s: %w", ch.ID, err)
	}
	t.TemplateSecrets, err = decryptValues(ctx, kr, ch.WebhookTemplateSecrets, func(name string) string { return templateSecretAAD(ch.ID, name) })
	if err != nil {
		return Target{}, fmt.Errorf("template secrets of channel %s: %w", ch.ID, err)
	}
	return t, nil
}

func decryptValues(ctx context.Context, kr Keyring, enc map[string]string, aad func(name string) string) (map[string]string, error) {
	if len(enc) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(enc))
	for name, c := range enc {
		v, err := kr.Decrypt(ctx, c, aad(name))
		if err != nil {
			return nil, fmt.Errorf("decrypt %q: %w", name, err)
		}
		out[name] = string(v)
	}
	return out, nil
}

// RenewChannel encrypts the secrets of a channel again with the active data key
// (ADR 0049). It maps the stored ciphertexts to the new ones and leaves out
// values that already use the key.
func RenewChannel(ctx context.Context, kr *secrets.Keyring, ch store.NotificationChannel) (map[string]string, error) {
	out := map[string]string{}
	renew := func(enc, aad string) error {
		n, changed, err := kr.Renew(ctx, enc, aad)
		if err != nil {
			return fmt.Errorf("channel %s: %w", ch.ID, err)
		}
		if changed {
			out[enc] = n
		}
		return nil
	}
	if err := renew(ch.URLEnc, urlAAD(ch.ID)); err != nil {
		return nil, err
	}
	for name, enc := range ch.WebhookHeaders {
		if err := renew(enc, headerAAD(ch.ID, name)); err != nil {
			return nil, err
		}
	}
	for name, enc := range ch.WebhookTemplateSecrets {
		if err := renew(enc, templateSecretAAD(ch.ID, name)); err != nil {
			return nil, err
		}
	}
	return out, nil
}
