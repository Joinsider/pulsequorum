// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package api

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/joinsider/pulsequorum/internal/api/gen"
	"github.com/joinsider/pulsequorum/internal/checker/pushcheck"
	"github.com/joinsider/pulsequorum/internal/cluster"
	"github.com/joinsider/pulsequorum/internal/store"
)

// fakePushReceiver answers Accept with stored and keeps every push it gets.
// With apply set, a stored push is also written to the cluster, as a voter does.
type fakePushReceiver struct {
	stored bool
	apply  func(p store.Push)

	mu  sync.Mutex
	got []store.Push
}

func (f *fakePushReceiver) Accept(_ context.Context, p store.Push) bool {
	f.mu.Lock()
	f.got = append(f.got, p)
	f.mu.Unlock()
	if f.stored && f.apply != nil {
		f.apply(p)
	}
	return f.stored
}

// last returns the newest push the receiver got or fails the test.
func (f *fakePushReceiver) last(t *testing.T) store.Push {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.got) == 0 {
		t.Fatal("the receiver got no push")
	}
	return f.got[len(f.got)-1]
}

// pushEnv returns an env with a push receiver, the current command level and a voter
// that has the push capability, so that push monitors can be created.
func pushEnv(t *testing.T, stored bool) (*env, *fakePushReceiver) {
	t.Helper()
	recv := &fakePushReceiver{stored: stored}
	e := newEnvTweaked(t, false, func(d *Deps) { d.Pushes = recv })
	raiseCommandLevel(t, e, cluster.HardeningCommandLevel)
	registerClusterNode(t, e, "voter-a", store.NodeRoleVoter, pushcheck.Capability)
	recv.apply = func(p store.Push) {
		cmd := cluster.NewRecordPushes([]store.Push{p})
		if _, err := e.node.Apply(context.Background(), cmd); err != nil {
			t.Errorf("record push: %v", err)
		}
	}
	return e, recv
}

// createPushMonitor creates a push monitor as principal and returns its ID.
func createPushMonitor(t *testing.T, e *env, principal, name string) string {
	t.Helper()
	res := e.do("POST", "/api/v1/monitors", principal, map[string]any{
		"name": name, "type": "push", "intervalSeconds": 60, "config": map[string]any{"periodSeconds": 60},
	})
	if res.code != http.StatusCreated {
		t.Fatalf("create push monitor = %d %s", res.code, res.body)
	}
	return decode[gen.Monitor](t, res).Id.String()
}

// issuePushToken creates a push token for monitorID as principal and returns it.
func issuePushToken(t *testing.T, e *env, principal, monitorID string) string {
	t.Helper()
	res := e.do("POST", "/api/v1/monitors/"+monitorID+"/push-token", principal, nil)
	if res.code != http.StatusCreated {
		t.Fatalf("create push token = %d %s", res.code, res.body)
	}
	return decode[gen.PushToken](t, res).Token
}

// TestPushTokenCreate covers ADR 0045, section 1: an editor gets the token
// once, with the prefix that secret scanners know and no caching.
func TestPushTokenCreate(t *testing.T) {
	t.Parallel()
	e, _ := pushEnv(t, true)
	id := createPushMonitor(t, e, editor, "nightly")

	res := e.do("POST", "/api/v1/monitors/"+id+"/push-token", editor, nil)
	if res.code != http.StatusCreated {
		t.Fatalf("create = %d %s", res.code, res.body)
	}
	if got := res.hdr.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	token := decode[gen.PushToken](t, res).Token
	if !strings.HasPrefix(token, "ucp_") || len(token) != 47 {
		t.Errorf("token = %q, want ucp_ and 43 more characters", token)
	}
}

// TestPushTokenRoles: only editors create tokens, viewers read the state, and
// anonymous callers are refused.
func TestPushTokenRoles(t *testing.T) {
	t.Parallel()
	e, _ := pushEnv(t, true)
	id := createPushMonitor(t, e, editor, "nightly")

	tests := []struct {
		name      string
		principal string
		code      int
	}{
		{"viewer may not create", viewer, http.StatusForbidden},
		{"anonymous may not create", "", http.StatusUnauthorized},
		{"editor of another tenant", other, http.StatusNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := e.do("POST", "/api/v1/monitors/"+id+"/push-token", tt.principal, nil)
			if res.code != tt.code {
				t.Errorf("status = %d %s, want %d", res.code, res.body, tt.code)
			}
		})
	}
	if res := e.do("GET", "/api/v1/monitors/"+id+"/push", viewer, nil); res.code != http.StatusOK {
		t.Errorf("viewer reads push state = %d %s", res.code, res.body)
	}
	if res := e.do("GET", "/api/v1/monitors/"+id+"/push", other, nil); res.code != http.StatusNotFound {
		t.Errorf("another tenant reads push state = %d %s, want 404", res.code, res.body)
	}
}

// TestPushTokenNeedsPushMonitor: only push monitors have tokens; the HTTP
// monitor is not found for either operation.
func TestPushTokenNeedsPushMonitor(t *testing.T) {
	t.Parallel()
	e, _ := pushEnv(t, true)
	target := "https://example.com/health"
	res := e.do("POST", "/api/v1/monitors", editor, httpMonitor("web", target))
	id := decode[gen.Monitor](t, res).Id.String()

	if res := e.do("POST", "/api/v1/monitors/"+id+"/push-token", editor, nil); res.code != http.StatusNotFound {
		t.Errorf("token for an HTTP monitor = %d %s, want 404", res.code, res.body)
	}
	if res := e.do("GET", "/api/v1/monitors/"+id+"/push", editor, nil); res.code != http.StatusNotFound {
		t.Errorf("push state of an HTTP monitor = %d %s, want 404", res.code, res.body)
	}
}

// TestPushStateFollowsToken covers the state before a token, after it and
// after a push, and that a replaced token is the only one that counts.
func TestPushStateFollowsToken(t *testing.T) {
	t.Parallel()
	e, recv := pushEnv(t, true)
	id := createPushMonitor(t, e, editor, "nightly")

	before := decode[gen.MonitorPush](t, e.do("GET", "/api/v1/monitors/"+id+"/push", viewer, nil))
	if before.HasToken || before.LastPushAt != nil {
		t.Errorf("state before the token = %+v", before)
	}

	token := issuePushToken(t, e, editor, id)
	after := decode[gen.MonitorPush](t, e.do("GET", "/api/v1/monitors/"+id+"/push", viewer, nil))
	if !after.HasToken || after.TokenCreatedAt == nil || after.LastPushAt != nil {
		t.Errorf("state after the token = %+v", after)
	}

	if res := e.do("POST", "/api/v1/push/"+token+"?status=down&msg=disk%20full", "", nil); res.code != http.StatusNoContent {
		t.Fatalf("push = %d %s", res.code, res.body)
	}
	pushed := decode[gen.MonitorPush](t, e.do("GET", "/api/v1/monitors/"+id+"/push", viewer, nil))
	if pushed.LastPushAt == nil || pushed.LastStatus == nil || *pushed.LastStatus != gen.PushStatusDown ||
		pushed.LastMessage == nil || *pushed.LastMessage != "disk full" {
		t.Errorf("state after a push = %+v", pushed)
	}
	if p := recv.last(t); p.TenantID != cluster.DefaultTenantID || p.MonitorID != id || !p.Down || p.Message != "disk full" {
		t.Errorf("receiver got %+v", p)
	}
}

// TestPushReceiverAnswers covers ADR 0045, section 4: 204 when the push is
// stored, 202 when the cluster has not stored it yet, 400 for an unknown
// status. GET and POST are the same.
func TestPushReceiverAnswers(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		method string
		query  string
		stored bool
		code   int
	}{
		{"GET stored", "GET", "", true, http.StatusNoContent},
		{"POST stored", "POST", "", true, http.StatusNoContent},
		{"explicit up", "POST", "?status=up", true, http.StatusNoContent},
		{"down", "POST", "?status=down", true, http.StatusNoContent},
		{"not stored yet", "POST", "", false, http.StatusAccepted},
		{"status x", "POST", "?status=x", true, http.StatusBadRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e, _ := pushEnv(t, tt.stored)
			id := createPushMonitor(t, e, editor, "nightly")
			token := issuePushToken(t, e, editor, id)
			res := e.do(tt.method, "/api/v1/push/"+token+tt.query, "", nil)
			if res.code != tt.code {
				t.Errorf("status = %d %s, want %d", res.code, res.body, tt.code)
			}
			if got := res.hdr.Get("Cache-Control"); got != "no-store" {
				t.Errorf("Cache-Control = %q, want no-store", got)
			}
		})
	}
}

// TestPushReceiverRefusesAlike checks that every reason to refuse a token
// looks the same to the sender: the same 404 with the same body, so that a
// sender cannot tell a wrong token from a suspended tenant.
func TestPushReceiverRefusesAlike(t *testing.T) {
	t.Parallel()
	e, _ := pushEnv(t, true)
	id := createPushMonitor(t, e, editor, "nightly")
	replaced := issuePushToken(t, e, editor, id)
	current := issuePushToken(t, e, editor, id)

	bID := createPushMonitor(t, e, other, "b-nightly")
	suspendedToken := issuePushToken(t, e, other, bID)
	cmd, _ := cluster.NewPutTenant("suspend-tenant-b", "tenant-b", cluster.TenantDocument{Name: "B", Plan: "default", Suspended: true})
	if _, err := e.node.Apply(context.Background(), cmd); err != nil {
		t.Fatal(err)
	}

	wrong := "ucp_" + strings.Repeat("A", 43)
	refusals := map[string]string{
		"wrong token":      wrong,
		"malformed token":  "not-a-push-token",
		"replaced token":   replaced,
		"suspended tenant": suspendedToken,
	}
	var reference []byte
	for name, token := range refusals {
		res := e.do("POST", "/api/v1/push/"+token, "", nil)
		if res.code != http.StatusNotFound {
			t.Errorf("%s: status = %d %s, want 404", name, res.code, res.body)
		}
		if got := res.hdr.Get("Cache-Control"); got != "no-store" {
			t.Errorf("%s: Cache-Control = %q, want no-store", name, got)
		}
		if reference == nil {
			reference = res.body
		} else if !bytes.Equal(res.body, reference) {
			t.Errorf("%s: body %s differs from %s", name, res.body, reference)
		}
	}

	// The current token of the same monitor still works, so the refusals are
	// not caused by the monitor itself.
	if res := e.do("POST", "/api/v1/push/"+current, "", nil); res.code != http.StatusNoContent {
		t.Errorf("current token = %d %s, want 204", res.code, res.body)
	}
}

// TestPushMessageIsCleaned checks the message a sender gets stored: no control
// characters, valid UTF-8, at most 250 characters, trimmed.
func TestPushMessageIsCleaned(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		query string
		want  string
	}{
		{"absent", "", ""},
		{"control characters become spaces", "msg=ok%09fine%01", "ok fine"},
		{"surrounding spaces are trimmed", "msg=%20padded%20", "padded"},
		{"invalid UTF-8 is replaced", "msg=%FF", "\uFFFD"},
		{"300 characters are cut to 250", "msg=" + strings.Repeat("x", 300), strings.Repeat("x", 250)},
		{"300 multi-byte characters are cut to 250", "msg=" + strings.Repeat("%C3%A4", 300), strings.Repeat("ä", 250)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e, recv := pushEnv(t, true)
			id := createPushMonitor(t, e, editor, "nightly")
			token := issuePushToken(t, e, editor, id)
			path := "/api/v1/push/" + token
			if tt.query != "" {
				path += "?" + tt.query
			}
			if res := e.do("POST", path, "", nil); res.code != http.StatusNoContent {
				t.Fatalf("push = %d %s", res.code, res.body)
			}
			if got := recv.last(t).Message; got != tt.want {
				t.Errorf("message = %q, want %q", got, tt.want)
			}
		})
	}
}
