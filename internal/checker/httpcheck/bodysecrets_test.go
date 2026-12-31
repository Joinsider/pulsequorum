// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package httpcheck

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/checker"
	"github.com/joinsider/pulsequorum/internal/placeholder"
)

// TestBodySecrets covers audit #42: the server gets the secrets, but a message
// never contains them, even if the server sends them back.
func TestBodySecrets(t *testing.T) {
	const secret = "s3cret-value"
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_ = json.NewEncoder(w).Encode(map[string]string{"echo": strings.Repeat("x", 95) + string(b), "raw": string(b)})
	})
	cfg := map[string]any{
		"url": srv.URL, "method": "POST", "body": "u=${{User}}&p=${{Pass}}",
		"bodySecrets": map[string]string{"User": "${{Pass}}", "Pass": secret},
		"jsonPath":    map[string]string{"path": "$.raw", "expected": "u=${{Pass}}&p=" + secret},
	}
	expect(t, run(t, &Checker{}, 5*time.Second, cfg), checker.StatusUp, checker.ClassNone)
	for _, path := range []string{"$.raw", "$.echo"} {
		cfg["jsonPath"] = map[string]string{"path": path, "expected": "x"}
		res := run(t, &Checker{}, 5*time.Second, cfg)
		expect(t, res, checker.StatusDown, checker.ClassAssertion)
		if strings.Contains(res.Message, secret[:4]) {
			t.Errorf("%s: message contains the secret: %s", path, res.Message)
		}
	}
	// Without secrets the text stays as it is.
	delete(cfg, "bodySecrets")
	cfg["jsonPath"] = map[string]string{"path": "$.raw", "expected": "u=${{User}}&p=${{Pass}}"}
	expect(t, run(t, &Checker{}, 5*time.Second, cfg), checker.StatusUp, checker.ClassNone)
}

func TestBodySecretsRedirect(t *testing.T) {
	var hits atomic.Int32
	other := newServer(t, func(http.ResponseWriter, *http.Request) { hits.Add(1) })
	var body atomic.Value
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/same":
			http.Redirect(w, r, "/end", http.StatusTemporaryRedirect)
		case "/other307":
			http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
		case "/other302":
			http.Redirect(w, r, other.URL, http.StatusFound)
		default:
			b, _ := io.ReadAll(r.Body)
			body.Store(string(b))
		}
	})
	cfg := map[string]any{"method": "POST", "body": "${{P}}", "bodySecrets": map[string]string{"P": "pass"}}
	cfg["url"] = srv.URL + "/same"
	expect(t, run(t, &Checker{}, 5*time.Second, cfg), checker.StatusUp, checker.ClassNone)
	if body.Load() != "pass" {
		t.Errorf("body after a redirect to the same origin = %v", body.Load())
	}
	for _, path := range []string{"/other307", "/other302"} {
		cfg["url"] = srv.URL + path
		expect(t, run(t, &Checker{}, 5*time.Second, cfg), checker.StatusDown, checker.ClassAssertion)
	}
	if hits.Load() != 0 {
		t.Errorf("the other origin got %d requests", hits.Load())
	}
}

func TestBodySecretsValidation(t *testing.T) {
	many := map[string]string{}
	for i := range placeholder.MaxSecrets + 1 {
		many["n"+strings.Repeat("a", i)] = "v"
	}
	for name, tt := range map[string]struct {
		body    string
		secrets map[string]string
		field   string // empty: valid
	}{
		"valid":              {"${{A}}", map[string]string{"A": "***"}, ""},
		"unused secret":      {"x", map[string]string{"A": "v"}, ""},
		"no secrets":         {"${{A}}", nil, ""},
		"missing":            {"${{A}} ${{B}}", map[string]string{"A": "v"}, "/body"},
		"bad name":           {"x", map[string]string{"a b": "v"}, "/bodySecrets"},
		"empty":              {"${{A}}", map[string]string{"A": ""}, "/bodySecrets/A"},
		"too many":           {"x", many, "/bodySecrets"},
		"too many bytes":     {"${{A}}", map[string]string{"A": strings.Repeat("ä", 2049)}, "/bodySecrets"},
		"too large expanded": {strings.Repeat("${{A}}", 300), map[string]string{"A": strings.Repeat("v", 4096)}, "/body"},
	} {
		cfg := map[string]any{"url": "https://example.com", "method": "POST", "body": tt.body}
		if tt.secrets != nil {
			cfg["bodySecrets"] = tt.secrets
		}
		raw, err := json.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		err = checker.Default.Validate(Type, raw)
		if tt.field == "" {
			if err != nil {
				t.Errorf("%s = %v", name, err)
			}
			continue
		}
		verr, ok := err.(*checker.ValidationError) //nolint:errorlint // Validate returns it unwrapped
		if !ok || !slices.ContainsFunc(verr.Fields, func(f checker.FieldError) bool { return strings.HasPrefix(f.Field, tt.field) }) {
			t.Errorf("%s = %v, want an error at %s", name, err, tt.field)
		}
	}
	got := (&Checker{}).RequiredClusterCapabilities(json.RawMessage(`{"url":"https://example.com","bodySecrets":{"A":"***"}}`))
	if !slices.Equal(got, []string{"http-body-secrets"}) {
		t.Errorf("capabilities = %v", got)
	}
}
