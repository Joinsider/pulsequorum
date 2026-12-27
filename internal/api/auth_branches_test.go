// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/joinsider/pulsequorum/internal/api/gen"
)

// TestLocalAccountOperationsNeedLocalAuth: without local authentication the
// account operations answer 404, and the API does not reveal accounts.
func TestLocalAccountOperationsNeedLocalAuth(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tests := []struct {
		name, method, path, principal string
		headers                       []string
	}{
		{"setup", "POST", "/api/v1/auth/setup", "", nil},
		{"login", "POST", "/api/v1/auth/login", "", nil},
		{"refresh", "POST", "/api/v1/auth/refresh", "", []string{"X-Requested-With", csrfHeader}},
		{"logout", "POST", "/api/v1/auth/logout", "", []string{"X-Requested-With", csrfHeader}},
		{"change password", "PUT", "/api/v1/me/password", editor, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			body := map[string]any{"username": "someone", "password": testPassword, "setupToken": "x",
				"currentPassword": testPassword, "newPassword": testPassword}
			res := e.do(tt.method, tt.path, tt.principal, body, tt.headers...)
			if res.code != http.StatusNotFound {
				t.Fatalf("%s = %d %s, want 404", tt.name, res.code, res.body)
			}
			if !strings.Contains(string(res.body), "local authentication is not enabled") {
				t.Errorf("body = %s", res.body)
			}
		})
	}
}

// TestSessionEndpointsGuardAgainstCrossSiteRequests: refresh and logout need
// the custom header, and a refresh without a session cookie is refused.
func TestSessionEndpointsGuardAgainstCrossSiteRequests(t *testing.T) {
	t.Parallel()
	e, _ := newLocalAdminEnv(t)
	for _, path := range []string{"/api/v1/auth/refresh", "/api/v1/auth/logout"} {
		if res := e.do("POST", path, "", nil); res.code != http.StatusBadRequest {
			t.Errorf("POST %s without the header = %d %s, want 400", path, res.code, res.body)
		}
	}
	res := e.do("POST", "/api/v1/auth/refresh", "", nil, "X-Requested-With", csrfHeader)
	if res.code != http.StatusUnauthorized {
		t.Errorf("refresh without a cookie = %d %s, want 401", res.code, res.body)
	}
}

// TestLoginRefusals: a login without a body is a bad request, a wrong password
// is unauthorized, and a login into a suspended tenant is forbidden.
func TestLoginRefusals(t *testing.T) {
	t.Parallel()
	e, _ := newLocalAdminEnv(t)
	if res := e.do("POST", "/api/v1/auth/login", "", nil); res.code != http.StatusBadRequest {
		t.Errorf("login without body = %d %s, want 400", res.code, res.body)
	}
	if res := e.login("root-admin", "wrong password entirely"); res.code != http.StatusUnauthorized {
		t.Errorf("wrong password = %d %s, want 401", res.code, res.body)
	}
	suspendTenant(t, e, "default")
	res := e.login("root-admin", testPassword)
	if res.code != http.StatusForbidden || !strings.Contains(string(res.body), "tenant is suspended") {
		t.Errorf("login into a suspended tenant = %d %s, want 403", res.code, res.body)
	}
}

// TestSetupKeepsDisplayName: the display name given at setup is the name of the
// first admin, as /me shows it.
func TestSetupKeepsDisplayName(t *testing.T) {
	t.Parallel()
	e := newEnvWith(t, true)
	res := e.do("POST", "/api/v1/auth/setup", "", map[string]any{
		"setupToken": e.setupToken, "username": "root-admin", "password": testPassword, "displayName": "Root Admin",
	})
	if res.code != http.StatusCreated {
		t.Fatalf("setup = %d %s", res.code, res.body)
	}
	token := decode[gen.TokenResponse](t, res).AccessToken
	me := decode[gen.Me](t, e.do("GET", "/api/v1/me", "", nil, bearer(token)...))
	if me.DisplayName == nil || *me.DisplayName != "Root Admin" {
		t.Errorf("display name = %v, want Root Admin", me.DisplayName)
	}
	if me.Username != "root-admin" {
		t.Errorf("username = %q", me.Username)
	}
}
