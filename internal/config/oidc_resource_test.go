// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package config

import "testing"

// ADR 0050, OIDC mode: OIDC_RESOURCE is an optional RFC 8707 resource
// indicator; when set it must be a valid URI and equal OIDC_AUDIENCE.
func TestOIDCResource(t *testing.T) {
	const api = "https://api.example.com/pulsequorum"
	tests := []struct {
		name     string
		resource string
		audience string
		want     string // expected Resource on success
		wantErr  string
	}{
		{name: "unset", audience: "pulsequorum"},
		{name: "valid and equal to audience", resource: api, audience: api, want: api},
		{name: "relative", resource: "/pulsequorum", audience: "/pulsequorum", wantErr: "OIDC_RESOURCE"},
		{name: "with fragment", resource: api + "#frag", audience: api + "#frag", wantErr: "OIDC_RESOURCE"},
		{name: "with spaces", resource: "https://api.example.com/pq x", audience: "https://api.example.com/pq x", wantErr: "OIDC_RESOURCE"},
		{name: "differs from audience", resource: api, audience: "https://api.example.com/other", wantErr: "OIDC_AUDIENCE: must equal OIDC_RESOURCE"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := with(genericOIDC(), "OIDC_AUDIENCE", tt.audience, "OIDC_RESOURCE", tt.resource)
			cfg := expectErr(t, m, tt.wantErr)
			if tt.wantErr == "" && cfg.OIDC.Resource != tt.want {
				t.Errorf("Resource = %q, want %q", cfg.OIDC.Resource, tt.want)
			}
		})
	}
}
