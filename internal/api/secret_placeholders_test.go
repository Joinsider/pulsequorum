// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/joinsider/pulsequorum/internal/api/gen"
	"github.com/joinsider/pulsequorum/internal/cluster"
	"github.com/joinsider/pulsequorum/internal/store"
)

const placeholderSecret = "s3cret-value" //nolint:gosec // G101: test fixture, not a credential

func templateSecretBody(url string, secrets map[string]string) map[string]any {
	b := webhookBody("hook", url, nil)
	wh := b["webhook"].(map[string]any)
	wh["bodyTemplate"] = `{"key":"${{Key}}","event":"{{event}}"}`
	if secrets != nil {
		wh["templateSecrets"] = secrets
	}
	return b
}

// TestWebhookTemplateSecrets covers audit #90.
func TestWebhookTemplateSecrets(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	srv, rec := newRecorder(t, http.StatusOK)
	other, _ := newRecorder(t, http.StatusOK)
	in := templateSecretBody(srv.URL+"/a", map[string]string{"Key": placeholderSecret})

	raiseCommandLevel(t, e, cluster.HardeningCommandLevel-1)
	if res := e.do("POST", channelsPath, admin, in); res.code != http.StatusServiceUnavailable {
		t.Errorf("below command level 17 = %d %s", res.code, res.body)
	}
	raiseCommandLevel(t, e, cluster.HardeningCommandLevel)

	res := e.do("POST", channelsPath, admin, in)
	if res.code != http.StatusCreated {
		t.Fatalf("create = %d %s", res.code, res.body)
	}
	ch := decode[gen.NotificationChannel](t, res)
	path := channelsPath + "/" + ch.Id.String()
	for _, body := range [][]byte{res.body, e.do("GET", path, admin, nil).body, e.do("GET", channelsPath, admin, nil).body} {
		assertNoPlaintext(t, "channel response", body, placeholderSecret)
		if !strings.Contains(string(body), `"templateSecrets":{"Key":"***"}`) {
			t.Errorf("no masked secret in %s", body)
		}
	}
	stored, err := e.state.GetChannel(t.Context(), "default", ch.Id.String())
	if err != nil {
		t.Fatal(err)
	}
	assertNoPlaintext(t, "stored secret", []byte(stored.WebhookTemplateSecrets["Key"]), placeholderSecret)

	// The mask keeps the value while the origin stays the same.
	if res := e.do("PUT", path, admin, templateSecretBody(srv.URL+"/b", map[string]string{"Key": "***"})); res.code != http.StatusOK {
		t.Fatalf("update with mask = %d %s", res.code, res.body)
	}
	if res := e.do("POST", path+"/test", admin, nil); res.code != http.StatusOK {
		t.Fatalf("test = %d %s", res.code, res.body)
	}
	got := rec.received()
	if len(got) != 1 || !strings.Contains(string(got[0].body), `"key":"`+placeholderSecret+`"`) {
		t.Errorf("received = %+v", got)
	}

	for name, in := range map[string]map[string]any{
		"other origin":   templateSecretBody(other.URL, map[string]string{"Key": "***"}),
		"unknown mask":   templateSecretBody(srv.URL, map[string]string{"Key": placeholderSecret, "New": "***"}),
		"missing secret": templateSecretBody(srv.URL, map[string]string{"Other": placeholderSecret}),
		"left out":       templateSecretBody(srv.URL, nil),
		"empty value":    templateSecretBody(srv.URL, map[string]string{"Key": ""}),
		"bad name":       templateSecretBody(srv.URL, map[string]string{"Key": "v", "a b": placeholderSecret}),
	} {
		res := e.do("PUT", path, admin, in)
		if res.code != http.StatusUnprocessableEntity {
			t.Errorf("%s = %d %s, want 422", name, res.code, res.body)
		}
		assertNoPlaintext(t, name, res.body, placeholderSecret)
	}
	// Leaving out the secrets deletes them.
	if res := e.do("PUT", path, admin, webhookBody("hook", srv.URL, nil)); res.code != http.StatusOK || strings.Contains(string(res.body), "templateSecrets") {
		t.Errorf("update without secrets = %d %s", res.code, res.body)
	}
}

// TestMonitorBodySecrets covers audit #42.
func TestMonitorBodySecrets(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	registerClusterNode(t, e, "voter", store.NodeRoleVoter, "http-body-secrets")
	monitor := func(url, body string, secrets map[string]string) map[string]any {
		cfg := map[string]any{"url": url, "method": "POST", "body": body}
		if secrets != nil {
			cfg["bodySecrets"] = secrets
		}
		return map[string]any{"name": "login", "type": "http", "intervalSeconds": 60, "config": cfg}
	}
	const url = "https://example.com/login"
	res := e.do("POST", "/api/v1/monitors", editor, monitor(url, "p=${{Pass}}", map[string]string{"Pass": placeholderSecret}))
	if res.code != http.StatusCreated {
		t.Fatalf("create = %d %s", res.code, res.body)
	}
	assertNoPlaintext(t, "create", res.body, placeholderSecret)
	path := "/api/v1/monitors/" + decode[gen.Monitor](t, res).Id.String()

	for _, tt := range []struct {
		name string
		in   map[string]any
		code int
	}{
		{"mask", monitor(url+"?x=1", "q=${{Pass}}", map[string]string{"Pass": "***"}), http.StatusOK},
		{"mask for another origin", monitor("https://example.org/", "p=${{Pass}}", map[string]string{"Pass": "***"}), http.StatusUnprocessableEntity},
		{"placeholder without secret", monitor(url, "${{Pass}}${{User}}", map[string]string{"Pass": "***"}), http.StatusUnprocessableEntity},
		{"mask without stored value", monitor(url, "${{User}}", map[string]string{"User": "***"}), http.StatusUnprocessableEntity},
		{"plain text", monitor(url, "${{Pass}}", nil), http.StatusOK},
		{"the value is gone", monitor(url, "${{Pass}}", map[string]string{"Pass": "***"}), http.StatusUnprocessableEntity},
	} {
		if res := e.do("PUT", path, editor, tt.in); res.code != tt.code {
			t.Errorf("%s = %d %s, want %d", tt.name, res.code, res.body, tt.code)
		}
	}

	registerClusterNode(t, e, "voter-old", store.NodeRoleVoter, clientCapability)
	res = e.do("POST", "/api/v1/monitors", editor, monitor(url, "${{Pass}}", map[string]string{"Pass": "v"}))
	if res.code != http.StatusUnprocessableEntity || !strings.Contains(string(res.body), "voter-old") {
		t.Errorf("with an old voter = %d %s", res.code, res.body)
	}
}
