// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/alert"
	"github.com/joinsider/pulsequorum/internal/api/gen"
	"github.com/joinsider/pulsequorum/internal/auth"
	"github.com/joinsider/pulsequorum/internal/cluster"
	"github.com/joinsider/pulsequorum/internal/ratelimit"
	"github.com/joinsider/pulsequorum/internal/store"
	"github.com/joinsider/pulsequorum/internal/stream"
)

func TestAPIJoinTokensMiddlewareStreamAndLimitsCoverage(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	// Join token endpoints: unauthorized / empty / missing revoke.
	if res := e.do("GET", "/api/v1/admin/join-tokens", editor, nil); res.code != http.StatusForbidden {
		t.Fatalf("non-platform list join tokens = %d", res.code)
	}
	if res := e.do("GET", "/api/v1/admin/join-tokens", platformAdmin, nil); res.code != http.StatusOK {
		t.Fatalf("list join tokens = %d %s", res.code, res.body)
	}
	if res := e.do("DELETE", "/api/v1/admin/join-tokens/missing", platformAdmin, nil); res.code != http.StatusNotFound {
		t.Fatalf("revoke missing join token = %d %s", res.code, res.body)
	}
	if res := e.do("GET", "/api/v1/probes/join-tokens", admin, nil); res.code != http.StatusOK {
		t.Fatalf("list private join tokens = %d %s", res.code, res.body)
	}
	if res := e.do("DELETE", "/api/v1/probes/join-tokens/missing", admin, nil); res.code != http.StatusNotFound {
		t.Fatalf("revoke missing private join token = %d %s", res.code, res.body)
	}

	// checkWriteLimit per-principal and per-tenant 429 branches.
	h := &Handlers{
		writePrincipalLimiter: &ratelimit.Limiter{Rate: 0.001, Burst: 1, Limit: 4},
		writeTenantLimiter:    &ratelimit.Limiter{Rate: 0.001, Burst: 1, Limit: 4},
	}
	p := auth.Principal{TenantID: "t1", UserID: "u1"}
	if err := h.checkWriteLimit(p, 0); err != nil {
		t.Fatalf("cost 0 should pass: %v", err)
	}
	if err := h.checkWriteLimit(p, 1); err != nil {
		t.Fatalf("first write should pass: %v", err)
	}
	if err := h.checkWriteLimit(p, 1); err == nil {
		t.Fatal("expected principal write limit error")
	}
	h.writePrincipalLimiter = nil
	if err := h.checkWriteLimit(p, 1); err == nil {
		t.Fatal("expected tenant write limit error")
	}
	if got := lowerFirst(""); got != "" {
		t.Fatalf("lowerFirst empty = %q", got)
	}
	if got := lowerFirst("lower"); got != "lower" {
		t.Fatalf("lowerFirst lower = %q", got)
	}

	// acquireTestMonitorSlot global sem full & per-tenant cap.
	hm := &Handlers{testMonitorSem: make(chan struct{}, 1)}
	hm.testMonitorSem <- struct{}{}
	if _, err := hm.acquireTestMonitorSlot("t1"); err == nil {
		t.Fatal("expected global sem 429")
	}
	<-hm.testMonitorSem
	rel1, err := hm.acquireTestMonitorSlot("t1")
	if err != nil {
		t.Fatal(err)
	}
	hm.testMonitorSem = nil
	rel2, err := hm.acquireTestMonitorSlot("t1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hm.acquireTestMonitorSlot("t1"); err == nil {
		t.Fatal("expected per-tenant concurrent cap 429")
	}
	rel2()
	rel1()

	// acceptStream error branches: missing deps, bad origin, invalid ticket, too many subs.
	hs := &Handlers{deps: Deps{}}
	rr := httptest.NewRecorder()
	if _, _, _, _, ok := hs.acceptStream(rr, httptest.NewRequest(http.MethodGet, "/api/v1/stream", nil)); ok || rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("missing stream deps = %d %v", rr.Code, ok)
	}
	tk := auth.NewTickets()
	tk.TTL = time.Minute
	hub := &stream.Hub{MaxTotal: 0, MaxPerPrincipal: 1}
	hs = &Handlers{deps: Deps{Tickets: tk, Stream: hub}}
	rr = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/stream", nil)
	req.Header.Set("Origin", "https://evil.example")
	if _, _, _, _, ok := hs.acceptStream(rr, req); ok || rr.Code != http.StatusForbidden {
		t.Fatalf("bad origin = %d %v", rr.Code, ok)
	}
	rr = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/v1/stream?ticket=bad", nil)
	if _, _, _, _, ok := hs.acceptStream(rr, req); ok || rr.Code != http.StatusUnauthorized {
		t.Fatalf("bad ticket = %d %v", rr.Code, ok)
	}
	// Too many subscriptions returns 429.
	sub1, err := hub.SubscribePrincipal("t1", "u1")
	if err != nil {
		t.Fatal(err)
	}
	defer sub1.Close()
	tok, _, err := tk.Issue(auth.Principal{TenantID: "t1", UserID: "u1", Roles: []auth.Role{auth.RoleTenantViewer}}, time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	rr = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/v1/stream?ticket="+tok, nil)
	if _, _, _, _, ok := hs.acceptStream(rr, req); ok || rr.Code != http.StatusTooManyRequests {
		t.Fatalf("too many subs = %d %v", rr.Code, ok)
	}
	// revalidateUser with nil Local returns true.
	if !hs.revalidateUser(context.Background(), auth.Principal{}) {
		t.Fatal("nil Local should return true")
	}

	// statusTrackingWriter.Flush and sanitizeLogValue.
	rr = httptest.NewRecorder()
	stw := &statusTrackingWriter{ResponseWriter: rr}
	stw.Flush()
	if stw.Unwrap() != rr {
		t.Fatal("Unwrap mismatch")
	}
	if got := sanitizeLogValue("GET\r\n/evil"); got != "GET/evil" {
		t.Fatalf("sanitizeLogValue = %q", got)
	}

	// encryptWebhookHeaders & encryptTemplateSecrets & finalizeChannelDocument branches.
	if _, err := h.encryptWebhookHeaders("c1", map[string]string{"Content-Type": "text/plain"}, nil, false, false); err == nil {
		t.Fatal("expected Content-Type rejection")
	}
	if _, err := h.encryptWebhookHeaders("c1", map[string]string{"X-Big": strings.Repeat("a", maxWebhookHeaderValueBytes+1)}, nil, false, false); err == nil {
		t.Fatal("expected oversized header value rejection")
	}
	if _, err := h.encryptTemplateSecrets("c1", map[string]string{"bad name!": "v"}, nil, false, false); err == nil {
		t.Fatal("expected invalid template secret name")
	}
	if _, err := h.encryptTemplateSecrets("c1", map[string]string{"tok": alert.Mask}, &store.NotificationChannel{}, false, true); err == nil {
		t.Fatal("expected originChanged template secret rejection")
	}
	if _, err := h.encryptTemplateSecrets("c1", map[string]string{"tok": alert.Mask}, &store.NotificationChannel{}, false, false); err == nil {
		t.Fatal("expected unknown masked template secret rejection")
	}
	if _, err := h.finalizeChannelDocument(gen.Webhook, "c1", alert.Target{Template: "{bad"}, true, &store.NotificationChannel{URLEnc: "enc:k"}, cluster.ChannelDocument{}); err == nil {
		t.Fatal("expected invalid webhook template error")
	}

	// openJoinTokenViews with tenant and creator populated.
	views := openJoinTokenViews([]store.JoinToken{{
		ID: "jt-1", Role: store.NodeRoleProbe, TenantID: "t1", CreatedByUserID: "u1",
		CreatedMs: 1000, ExpiresMs: 5000,
	}})
	if len(views) != 1 || views[0].TenantId == nil || views[0].CreatedBy == nil {
		t.Fatalf("openJoinTokenViews = %+v", views)
	}

	// Private probe join token endpoints reject empty tenant with 404.
	emptyTenantCtx := auth.WithPrincipal(context.Background(), auth.Principal{UserID: "u1", Roles: []auth.Role{auth.RoleTenantAdmin}})
	if _, err := hs.ListPrivateProbeJoinTokens(emptyTenantCtx, gen.ListPrivateProbeJoinTokensRequestObject{}); err == nil {
		t.Fatal("expected 404 for empty tenant list")
	}
	if _, err := hs.RevokePrivateProbeJoinToken(emptyTenantCtx, gen.RevokePrivateProbeJoinTokenRequestObject{TokenId: "x"}); err == nil {
		t.Fatal("expected 404 for empty tenant revoke")
	}

	// revalidateUser with revoked session family and active user.
	hl := &Handlers{deps: Deps{State: e.state, Local: &auth.Local{}}}
	if hl.revalidateUser(context.Background(), auth.Principal{TenantID: "t1", UserID: "missing", SessionFamilyID: "fam1"}) {
		t.Fatal("expected false for missing user")
	}
}
