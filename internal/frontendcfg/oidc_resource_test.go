// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package frontendcfg

import (
	"strings"
	"testing"
)

// ADR 0050: OIDC_RESOURCE is passed to the SPA as auth.resource in OIDC mode
// only; invalid values are rejected at startup.
func TestLoadOIDCResource(t *testing.T) {
	base := map[string]string{
		"FRONTEND_NODES": validNodes,
		"AUTH_MODE":      "oidc",
		"OIDC_ISSUER":    "https://idp.example.com/realms/main",
		"OIDC_CLIENT_ID": "pulsequorum-spa",
	}
	with := func(resource string) map[string]string {
		m := map[string]string{}
		for k, v := range base {
			m[k] = v
		}
		if resource != "" {
			m["OIDC_RESOURCE"] = resource
		}
		return m
	}
	tests := []struct {
		name    string
		env     map[string]string
		want    string
		wantErr string
	}{
		{name: "unset", env: with("")},
		{name: "absolute URI passed through", env: with("https://api.example.com/pulsequorum"), want: "https://api.example.com/pulsequorum"},
		{name: "relative", env: with("/pulsequorum"), wantErr: "OIDC_RESOURCE: must be an absolute URI"},
		{name: "with fragment", env: with("https://api.example.com/pq#frag"), wantErr: "OIDC_RESOURCE: must be an absolute URI"},
		{name: "with spaces", env: with("https://api.example.com/pq x"), wantErr: "OIDC_RESOURCE: must be an absolute URI"},
		{
			name:    "local mode rejects it",
			env:     map[string]string{"FRONTEND_NODES": validNodes, "OIDC_RESOURCE": "https://api.example.com/pq"},
			wantErr: "OIDC_RESOURCE: must be empty when AUTH_MODE is local",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, err := Load(env(tt.env))
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if c.Auth.Resource != tt.want {
				t.Errorf("Auth.Resource = %q, want %q", c.Auth.Resource, tt.want)
			}
		})
	}
}
