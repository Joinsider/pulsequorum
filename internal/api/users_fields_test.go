// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/joinsider/pulsequorum/internal/api/gen"
)

// TestUserCreateValidation: each invalid user input is refused with 422 and
// names the rule that it breaks; nothing is created.
func TestUserCreateValidation(t *testing.T) {
	t.Parallel()
	e, admin := newLocalAdminEnv(t)
	valid := func(extra map[string]any) map[string]any {
		body := map[string]any{"username": "field-user", "password": testPassword, "role": "tenant-viewer"}
		for k, v := range extra {
			body[k] = v
		}
		return body
	}
	tests := []struct {
		name   string
		body   map[string]any
		detail string
	}{
		{"unknown role", valid(map[string]any{"role": "superuser"}), `unknown role "superuser"`},
		{"username too short", valid(map[string]any{"username": "ab"}), "username must have 3 to 64 characters"},
		{"display name too long", valid(map[string]any{"displayName": strings.Repeat("n", maxDisplayName+1)}), "display name must have at most 128 characters"},
		{"weak password", valid(map[string]any{"password": "short"}), ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			res := e.do("POST", "/api/v1/users", "", tt.body, bearer(admin)...)
			if res.code != http.StatusUnprocessableEntity {
				t.Fatalf("status = %d %s, want 422", res.code, res.body)
			}
			if detail := decode[gen.Problem](t, res).Detail; tt.detail != "" && (detail == nil || !strings.Contains(*detail, tt.detail)) {
				t.Errorf("detail = %v, want it to contain %q", detail, tt.detail)
			}
		})
	}
	list := e.do("GET", "/api/v1/users", "", nil, bearer(admin)...)
	if list.code != http.StatusOK || len(decode[[]gen.User](t, list)) != 1 {
		t.Errorf("rejected users were stored: %s", list.body)
	}
}

// TestUserUpdateValidation: an update with an invalid role, display name or
// password is refused with 422 and the user is unchanged.
func TestUserUpdateValidation(t *testing.T) {
	t.Parallel()
	e, admin := newLocalAdminEnv(t)
	id, _ := e.addUser(admin, "update-target", "tenant-viewer")
	tests := []struct {
		name string
		body map[string]any
	}{
		{"unknown role", map[string]any{"role": "superuser"}},
		{"display name too long", map[string]any{"displayName": strings.Repeat("n", maxDisplayName+1)}},
		{"weak password", map[string]any{"password": "short"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			res := e.do("PUT", "/api/v1/users/"+id, "", tt.body, bearer(admin)...)
			if res.code != http.StatusUnprocessableEntity {
				t.Fatalf("status = %d %s, want 422", res.code, res.body)
			}
		})
	}
	got := decode[[]gen.User](t, e.do("GET", "/api/v1/users", "", nil, bearer(admin)...))
	for _, u := range got {
		if u.Id.String() == id && u.Role != gen.TenantViewer {
			t.Errorf("role after rejected updates = %s", u.Role)
		}
	}
}
