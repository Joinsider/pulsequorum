// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package webfront

import "testing"

// TestValidResource checks the resource indicator rules of RFC 8707,
// section 2: an absolute URI without fragment and without whitespace.
func TestValidResource(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want bool
	}{
		{"https origin", "https://api.example.com", true},
		{"https with path and query", "https://api.example.com/v1/?tenant=1", true},
		{"ipv6 host with port", "https://[2001:db8::1]:8443", true},
		{"urn without host", "urn:pulsequorum:api", true},
		{"empty", "", false},
		{"relative path", "/api/v1", false},
		{"scheme-relative", "//api.example.com", false},
		{"scheme without host", "https:", false},
		{"fragment", "https://api.example.com/#top", false},
		{"fragment only", "#top", false},
		{"space inside", "https://api.example.com/a b", false},
		{"tab inside", "https://api.example.com/\t", false},
		{"unparsable escape", "https://api.example.com/%zz", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ValidResource(tt.raw); got != tt.want {
				t.Errorf("ValidResource(%q) = %v, want %v", tt.raw, got, tt.want)
			}
		})
	}
}
