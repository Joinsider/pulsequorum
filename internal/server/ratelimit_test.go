// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/api"
	"github.com/joinsider/pulsequorum/internal/ratelimit"
)

// FA-API-07: login and public endpoints are limited per client IP.
func TestRateLimit(t *testing.T) {
	h := testServer().Handler()
	do := func(method, path, ip string) int {
		req := httptest.NewRequest(method, path, nil)
		req.RemoteAddr = ip + ":1234"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code == http.StatusTooManyRequests && rec.Header().Get("Retry-After") == "" {
			t.Errorf("%s %s: 429 without Retry-After", method, path)
		}
		return rec.Code
	}
	count := func(method, path, ip string, n int) (limited int) {
		for range n {
			if do(method, path, ip) == http.StatusTooManyRequests {
				limited++
			}
		}
		return limited
	}

	if got := count(http.MethodPost, "/api/v1/auth/login", "192.0.2.1", authBurst+5); got != 5 {
		t.Errorf("login: %d of %d requests limited, want 5", got, authBurst+5)
	}
	// Another address has its own budget.
	if code := do(http.MethodPost, "/api/v1/auth/login", "192.0.2.2"); code == http.StatusTooManyRequests {
		t.Error("second address limited")
	}
	if got := count(http.MethodGet, "/api/v1/health", "192.0.2.3", publicBurst+3); got != 3 {
		t.Errorf("health: %d limited, want 3", got)
	}
	// Probes and authenticated endpoints are not limited here.
	if got := count(http.MethodGet, "/healthz", "192.0.2.3", publicBurst+3); got != 0 {
		t.Errorf("healthz: %d limited", got)
	}
	if got := count(http.MethodGet, "/api/v1/cluster/nodes", "192.0.2.4", publicBurst+3); got != 3 {
		t.Errorf("cluster/nodes: %d limited, want 3", got)
	}
	if got := count(http.MethodGet, "/api/v1/monitors", "192.0.2.3", publicBurst+3); got != 0 {
		t.Errorf("monitors: %d limited", got)
	}
	// Senders of push monitors share the public budget per address, for both
	// methods (ADR 0045). The token is well-formed but unknown: the refusal is
	// fast and needs no state.
	token := api.PushPathPrefix + "ucp_" + strings.Repeat("A", 43)
	if got := count(http.MethodPost, token, "192.0.2.6", publicBurst+3); got != 3 {
		t.Errorf("push POST: %d limited, want 3", got)
	}
	if got := count(http.MethodGet, token, "192.0.2.7", publicBurst+3); got != 3 {
		t.Errorf("push GET: %d limited, want 3", got)
	}
}

// limiterFor names the limiter of each path. Status pages have their own
// budget (ADR 0046); the web interface route /status is not limited.
func TestLimiterForStatusPages(t *testing.T) {
	t.Parallel()
	l := newLimits(nil)
	tests := []struct {
		name, method, path string
		want               *ratelimit.Limiter
	}{
		{"public page", http.MethodGet, "/status/acme", l.page},
		{"public page HEAD", http.MethodHead, "/status/acme", l.page},
		{"public page JSON", http.MethodGet, "/api/v1/public/status/acme", l.page},
		{"web interface route", http.MethodGet, "/status", nil},
		{"authenticated status pages", http.MethodGet, "/api/v1/status-pages", nil},
		{"public status without slug", http.MethodGet, "/api/v1/public/status", nil},
		{"login keeps its own limiter", http.MethodPost, "/api/v1/auth/login", l.auth},
		{"password change uses auth limiter", http.MethodPut, "/api/v1/me/password", l.auth},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(tt.method, tt.path, nil)
			if got := l.limiterFor(req); got != tt.want {
				t.Errorf("limiterFor(%s %s) = %p, want %p", tt.method, tt.path, got, tt.want)
			}
		})
	}
}

// TestRateLimitStatusPages: the public pages are limited per address with
// their own budget, separate from the public endpoints; /status is not.
func TestRateLimitStatusPages(t *testing.T) {
	// A fixed clock: the budget does not refill while the requests run.
	srv := testServer()
	srv.limits.setClock(func() time.Time { return time.Date(2026, time.June, 20, 12, 0, 0, 0, time.UTC) })
	h := srv.Handler()
	do := func(method, path, ip string) int {
		req := httptest.NewRequest(method, path, nil)
		req.RemoteAddr = ip + ":1234"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code == http.StatusTooManyRequests && rec.Header().Get("Retry-After") == "" {
			t.Errorf("%s %s: 429 without Retry-After", method, path)
		}
		return rec.Code
	}
	count := func(method, path, ip string, n int) (limited int) {
		for range n {
			if do(method, path, ip) == http.StatusTooManyRequests {
				limited++
			}
		}
		return limited
	}

	if got := count(http.MethodGet, "/status/acme", "198.51.100.1", pageBurst+3); got != 3 {
		t.Errorf("status page: %d limited, want 3", got)
	}
	if got := count(http.MethodGet, "/api/v1/public/status/acme", "198.51.100.2", pageBurst+3); got != 3 {
		t.Errorf("public status JSON: %d limited, want 3", got)
	}
	// The page budget is spent, the public budget of the same address is not.
	if code := do(http.MethodGet, "/api/v1/health", "198.51.100.1"); code == http.StatusTooManyRequests {
		t.Error("health limited by the exhausted status page budget")
	}
	if got := count(http.MethodGet, "/status", "198.51.100.3", pageBurst+3); got != 0 {
		t.Errorf("web interface route /status: %d limited, want 0", got)
	}
}
