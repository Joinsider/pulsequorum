// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/joinsider/pulsequorum/internal/auth"
	"github.com/joinsider/pulsequorum/internal/cluster"
	"github.com/joinsider/pulsequorum/internal/config"
	"github.com/joinsider/pulsequorum/internal/store"
)

// TestStreamOriginRules: a browser origin is admitted only when it is the host
// of the request or an allowed frontend; requests without Origin are admitted.
func TestStreamOriginRules(t *testing.T) {
	t.Parallel()
	h := &Handlers{cfg: config.Config{CORSOrigins: []string{"https://ui.example.org"}}}
	tests := []struct {
		name, origin, host string
		want               bool
	}{
		{"no origin", "", "api.example.com", true},
		{"unparsable origin", "://bad", "api.example.com", false},
		{"origin without host", "https:///path", "api.example.com", false},
		{"same host", "https://API.example.com", "api.example.com", true},
		{"configured frontend", "https://ui.example.org", "api.example.com", true},
		{"other site", "https://evil.example.net", "api.example.com", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := httptest.NewRequest(http.MethodGet, "/api/v1/stream", nil)
			r.Host = tt.host
			if tt.origin != "" {
				r.Header.Set("Origin", tt.origin)
			}
			if got := h.allowedOrigin(r); got != tt.want {
				t.Errorf("allowedOrigin(%q, host %s) = %v, want %v", tt.origin, tt.host, got, tt.want)
			}
		})
	}
}

// TestStreamRevalidate: the stream stays open only while the tenant exists and
// is not suspended and, with local users, the user exists, is enabled and may read.
func TestStreamRevalidate(t *testing.T) {
	t.Parallel()
	e, admin := newLocalAdminEnv(t)
	h := &Handlers{deps: Deps{State: e.state, Local: e.local}}

	activeID, _ := e.addUser(admin, "stream-active", "tenant-viewer")
	disabledID, _ := e.addUser(admin, "stream-disabled", "tenant-viewer")
	if res := e.do("PUT", "/api/v1/users/"+disabledID, "", map[string]any{"disabled": true}, bearer(admin)...); res.code != http.StatusOK {
		t.Fatalf("disable user = %d %s", res.code, res.body)
	}

	principal := func(tenantID, userID string) auth.Principal {
		return auth.Principal{TenantID: tenantID, UserID: userID, Roles: []auth.Role{auth.RoleTenantViewer}}
	}
	tests := []struct {
		name string
		p    auth.Principal
		want bool
	}{
		{"active user", principal(cluster.DefaultTenantID, activeID), true},
		{"disabled user", principal(cluster.DefaultTenantID, disabledID), false},
		{"unknown user", principal(cluster.DefaultTenantID, uuid.NewString()), false},
		{"unknown tenant", principal("no-such-tenant", activeID), false},
		{"system tenant", principal(store.SystemTenantID, activeID), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := h.revalidate(t.Context(), tt.p); got != tt.want {
				t.Errorf("revalidate = %v, want %v", got, tt.want)
			}
		})
	}

	suspendTenant(t, e, cluster.DefaultTenantID)
	if h.revalidate(t.Context(), principal(cluster.DefaultTenantID, activeID)) {
		t.Error("a suspended tenant keeps its stream")
	}
}

func mustMarshal(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestStreamFilterMessages: a filter names at most streamMaxMonitors UUIDs.
func TestStreamFilterMessages(t *testing.T) {
	t.Parallel()
	valid := uuid.NewString()
	tooMany := make([]string, 0, streamMaxMonitors+1)
	for range streamMaxMonitors + 1 {
		tooMany = append(tooMany, valid)
	}
	tests := []struct {
		name, data, wantErr string
	}{
		{"not json", `{"monitorIds":`, "invalid filter message"},
		{"not a uuid", `{"monitorIds":["abc"]}`, "monitor IDs must be UUIDs"},
		{"too many", `{"monitorIds":` + mustMarshal(t, tooMany) + `}`, "too many monitor IDs"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := handleStreamFilterMessage([]byte(tt.data), nil)
			if err == nil || err.Error() != tt.wantErr {
				t.Errorf("error = %v, want %q", err, tt.wantErr)
			}
		})
	}
}
