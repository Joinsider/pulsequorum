// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package alert

import (
	"context"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/store"
)

func TestDispatcherAndSenderCoverageBranches(t *testing.T) {
	t.Parallel()

	// comparePendingReminder ordering branches.
	a := pendingReminder{m: store.Monitor{ID: "m1", State: store.MonitorState{SinceMs: 10}}}
	b := pendingReminder{m: store.Monitor{ID: "m2", State: store.MonitorState{SinceMs: 20}}}
	if comparePendingReminder(a, b) != -1 || comparePendingReminder(b, a) != 1 {
		t.Fatal("SinceMs ordering mismatch")
	}
	b.m.State.SinceMs = 10
	if comparePendingReminder(a, b) != -1 || comparePendingReminder(b, a) != 1 || comparePendingReminder(a, a) != 0 {
		t.Fatal("ID tie-breaker mismatch")
	}

	// localTenantCap and checkWebhookRedirect branches.
	if localTenantCap(1) < 1 || localTenantCap(2) < 1 {
		t.Fatal("invalid localTenantCap")
	}
	u := func(raw string) *url.URL {
		parsed, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		return parsed
	}
	if err := checkWebhookRedirect(&http.Request{URL: u("https://a.example/x")}, nil); err != nil {
		t.Fatalf("empty via: %v", err)
	}
	if err := checkWebhookRedirect(&http.Request{URL: u("http://a.example/x")}, []*http.Request{{URL: u("https://a.example/")}}); err == nil {
		t.Fatal("expected https->http refusal")
	}
	if err := checkWebhookRedirect(&http.Request{URL: u("https://b.example/x")}, []*http.Request{{URL: u("https://a.example/")}}); err == nil {
		t.Fatal("expected cross-host refusal")
	}
	if err := checkWebhookRedirect(&http.Request{URL: u("https://a.example:8443/x")}, []*http.Request{{URL: u("https://a.example/")}}); err == nil {
		t.Fatal("expected cross-port refusal")
	}
	if err := checkWebhookRedirect(&http.Request{URL: u("https://a.example/x")}, []*http.Request{{URL: u("http://a.example/")}}); err != nil {
		t.Fatalf("expected http:80->https:443 upgrade allowed: %v", err)
	}
	if got := effectiveURLPort(u("ftp://a.example/")); got != "" {
		t.Fatalf("effectiveURLPort(ftp) = %q", got)
	}

	// Renderer nested slice/map and legacy ${{name}} placeholder substitution.
	r := &renderer{vals: map[string]any{"monitor.name": "api", "foo": "bar"}}
	got := r.substitute(map[string]any{"k-{{monitor.name}}": []any{"x", "y ${{foo}}"}})
	m, ok := got.(map[string]any)
	if !ok {
		t.Fatalf("got = %#v", got)
	}
	arr, ok := m["k-api"].([]any)
	if !ok || len(arr) != 2 || arr[1] != "y $bar" {
		t.Fatalf("substituted = %#v", m)
	}

	// LocalDispatcher with canceled context exits loop cleanly.
	ld := NewLocalDispatcher(LocalDispatcherOptions{})
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	wg := ld.dispatchDue(cctx, time.Now())
	wg.Wait()
}
