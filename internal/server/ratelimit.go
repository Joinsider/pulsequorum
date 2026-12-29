// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package server

import (
	"math"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/joinsider/pulsequorum/internal/api"
	"github.com/joinsider/pulsequorum/internal/ratelimit"
)

// Rate limits per client IP (FA-API-07). Authentication endpoints are also
// throttled per account (FA-AUTH-04); this limit caps the request volume of a
// single address. Limits are per node.
const (
	authRate, authBurst     = 1.0, 10
	publicRate, publicBurst = 10.0, 50
	// Status pages come from a cache, and behind a reverse proxy all visitors
	// share one address, most of them during an outage (ADR 0046).
	pageRate, pageBurst = 100.0, 500
	rateLimitKeys       = 20_000
)

// limits holds the limiters for the unauthenticated endpoints.
type limits struct {
	auth, public, page *ratelimit.Limiter
	trustedProxies     []netip.Prefix
}

func newLimits(trustedProxies []netip.Prefix) *limits {
	l := &limits{
		auth:           ratelimit.New(authRate, authBurst),
		public:         ratelimit.New(publicRate, publicBurst),
		page:           ratelimit.New(pageRate, pageBurst),
		trustedProxies: trustedProxies,
	}
	l.auth.Limit, l.public.Limit, l.page.Limit = rateLimitKeys, rateLimitKeys, rateLimitKeys
	return l
}

// setClock sets the clock of all limiters; nil keeps time.Now.
func (l *limits) setClock(now func() time.Time) {
	l.auth.Now, l.public.Now, l.page.Now = now, now, now
}

// limiterFor returns the limiter of an endpoint, or nil.
// Liveness and readiness probes are never limited.
func (l *limits) limiterFor(r *http.Request) *ratelimit.Limiter {
	p := r.URL.Path
	switch {
	case strings.HasPrefix(p, api.BaseURL+"/auth/") && r.Method == http.MethodPost:
		return l.auth
	case p == api.BaseURL+"/me/password" && r.Method == http.MethodPut:
		return l.auth
	case strings.HasPrefix(p, api.PushPathPrefix), p == api.BaseURL+"/health", p == api.BaseURL+"/stream", p == api.BaseURL+"/cluster/nodes", p == "/config.json":
		return l.public
	case strings.HasPrefix(p, api.StatusPagePathPrefix), strings.HasPrefix(p, api.BaseURL+"/public/status/"):
		return l.page
	}
	return nil
}

func (l *limits) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if lim := l.limiterFor(r); lim != nil {
			if ok, wait := lim.Allow(ratelimit.ClientIP(r, l.trustedProxies)); !ok {
				w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
				api.WriteProblem(w, http.StatusTooManyRequests, "Too Many Requests", "rate limit exceeded, try again later")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
