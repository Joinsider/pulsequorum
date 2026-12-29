// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package alert

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/joinsider/pulsequorum/internal/placeholder"
	"github.com/joinsider/pulsequorum/internal/store"
)

// TestRenderSecrets covers audit #90: secrets are inserted JSON-safe in a
// single pass, next to the variables.
func TestRenderSecrets(t *testing.T) {
	t.Parallel()
	secrets := map[string]string{"Key": `a"b\c{{cause}}${{Other}}`, "Other": "other", "status": "own"}
	p := testPayload("name ${{Key}} {{cause}}")
	out, err := Render(`{"key":"${{Key}}","mix":"${{ Other }}/{{event}}","name":"{{monitor.name}}",`+
		`"${{Other}}":1,"var":"${{status}}","old":"${{event}} ${{monitor.type}}","n":"{{reminder}}"}`, p, secrets)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("invalid JSON %s: %v", out, err)
	}
	for k, want := range map[string]any{
		"key": secrets["Key"], "mix": "other/down", "name": "name ${{Key}} {{cause}}",
		"other": 1.0, "var": "own", "old": "$down $http", "n": 2.0,
	} {
		if got[k] != want {
			t.Errorf("%s = %v, want %v", k, got[k], want)
		}
	}
}

func TestRenderSecretsLimit(t *testing.T) {
	t.Parallel()
	secrets := map[string]string{"a": strings.Repeat("x", placeholder.MaxValueBytes)}
	tpl := `{"x":"` + strings.Repeat("${{a}}", placeholder.MaxExpandedBytes/placeholder.MaxValueBytes+1) + `"}`
	if _, err := Render(tpl, testPayload("web"), secrets); !errors.Is(err, placeholder.ErrTooLarge) {
		t.Errorf("Render = %v", err)
	}
}

func TestValidateTemplateSecrets(t *testing.T) {
	t.Parallel()
	secrets := map[string]string{"Key": Mask}
	for tpl, ok := range map[string]bool{
		`{"a":"${{Key}} {{event}} ${{event}}"}`: true,
		`{"a":"{{Key}}"}`:                       false, // a secret needs the dollar sign
		`{"a":"${{Missing}}"}`:                  false,
		`{"${{Missing}}":1}`:                    false,
	} {
		if err := ValidateTemplate(tpl, secrets); (err == nil) != ok {
			t.Errorf("ValidateTemplate(%s) = %v", tpl, err)
		}
	}
}

// TestWebhookTemplateSecrets: the receiver gets the secret, errors do not.
func TestWebhookTemplateSecrets(t *testing.T) {
	t.Parallel()
	const secret = "s3cret-value"
	kr := testKeyring(t)
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	urlEnc, err := EncryptURL(kr, "ch", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	enc, err := EncryptTemplateSecrets(kr, "ch", map[string]string{"Key": secret}, nil, Mask)
	if err != nil {
		t.Fatal(err)
	}
	ch := store.NotificationChannel{ID: "ch", Kind: store.ChannelWebhook, URLEnc: urlEnc,
		WebhookTemplate: `{"k":"${{Key}}"}`, WebhookTemplateSecrets: enc}
	target, err := DecryptTarget(t.Context(), kr, ch)
	if err != nil {
		t.Fatal(err)
	}
	s := webhookSender()
	if err := s.Send(t.Context(), target, testPayload("web")); err == nil {
		t.Error("HTTP 500 was reported as delivered")
	}
	if body != `{"k":"`+secret+`"}` {
		t.Errorf("body = %s", body)
	}
	if err := s.finish(target, errors.New("remote said "+secret)); strings.Contains(err.Error(), secret) {
		t.Errorf("error contains the secret: %v", err)
	}
	// The ciphertext is bound to the channel, the name and the kind of field.
	for name, change := range map[string]func(*store.NotificationChannel){
		"channel": func(c *store.NotificationChannel) { c.ID = "other"; c.URLEnc, _ = EncryptURL(kr, "other", srv.URL) },
		"name":    func(c *store.NotificationChannel) { c.WebhookTemplateSecrets = map[string]string{"Other": enc["Key"]} },
		"header":  func(c *store.NotificationChannel) { c.WebhookHeaders = enc },
	} {
		moved := ch
		change(&moved)
		if _, err := DecryptTarget(t.Context(), kr, moved); err == nil {
			t.Errorf("%s: the ciphertext was accepted", name)
		}
	}
}
