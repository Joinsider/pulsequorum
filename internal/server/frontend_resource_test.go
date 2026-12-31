// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package server

import (
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/joinsider/pulsequorum/internal/config"
)

// ADR 0050: config.json carries auth.resource only in OIDC mode and only when
// OIDC_RESOURCE is set.
func TestFrontendConfigResourceOnlyWhenSet(t *testing.T) {
	const resource = "https://api.example.com/pulsequorum"
	tests := []struct {
		name     string
		mode     config.AuthMode
		resource string
		want     bool
	}{
		{name: "oidc without resource omits the field", mode: config.AuthOIDC},
		{name: "oidc with resource sends it", mode: config.AuthOIDC, resource: resource, want: true},
		{name: "local mode never sends it", mode: config.AuthLocal, resource: resource},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := testConfig()
			cfg.AuthMode = tt.mode
			cfg.OIDC = config.OIDCConfig{
				Profile:   config.ProfileGeneric,
				Issuer:    "https://idp.example.com",
				ClientIDs: []string{"spa-client"},
				Scopes:    []string{"openid"},
				Audience:  tt.resource,
				Resource:  tt.resource,
			}
			ui := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "spa") })
			s := New(cfg, slog.New(slog.DiscardHandler), ui)

			body := get(t, s.Handler(), "/config.json").Body.String()
			has := strings.Contains(body, `"resource":`)
			if has != tt.want {
				t.Fatalf("body = %q, resource present = %v, want %v", body, has, tt.want)
			}
			if tt.want && !strings.Contains(body, `"resource":"`+resource+`"`) {
				t.Errorf("body = %q, want resource %q", body, resource)
			}
		})
	}
}
