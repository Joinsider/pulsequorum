// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package auth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPrincipalPermissions(t *testing.T) {
	tests := []struct {
		role    Role
		canRead bool
		canEdit bool
	}{
		{RoleTenantViewer, true, false},
		{RoleTenantEditor, true, true},
		{RoleTenantAdmin, true, true},
		{RolePlatformAdmin, true, true},
		{Role("nobody"), false, false},
	}
	for _, tc := range tests {
		p := Principal{Roles: []Role{tc.role}}
		if p.CanRead() != tc.canRead || p.CanEdit() != tc.canEdit {
			t.Errorf("%s: read=%v edit=%v, want %v %v", tc.role, p.CanRead(), p.CanEdit(), tc.canRead, tc.canEdit)
		}
	}
	if (Principal{}).CanRead() {
		t.Error("principal without roles can read")
	}
}

func TestDenyAllRejectsEveryRequest(t *testing.T) {
	p, err := DenyAll{}.Authenticate(httptest.NewRequest(http.MethodGet, "/", nil))
	if err == nil || p.UserID != "" || len(p.Roles) != 0 {
		t.Fatalf("DenyAll admitted a request: %+v, %v", p, err)
	}
}

func TestPushTokenFormat(t *testing.T) {
	tok, hash, err := NewPushToken()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(tok, PushTokenPrefix) || len(tok) != pushTokenLen {
		t.Fatalf("token %q has wrong shape", tok)
	}
	if hash != HashToken(tok) || strings.Contains(hash, tok) {
		t.Fatal("stored hash is not the hash of the token")
	}
	lookup, ok := PushTokenHash(tok)
	if !ok || lookup != hash {
		t.Fatalf("PushTokenHash = %q, %v", lookup, ok)
	}
	for _, bad := range []string{"", "ucp_", "api_" + tok[len(PushTokenPrefix):], tok + "x", tok[:len(tok)-1]} {
		if h, ok := PushTokenHash(bad); ok || h != "" {
			t.Errorf("PushTokenHash(%q) = %q, %v; want no lookup", bad, h, ok)
		}
	}
}
