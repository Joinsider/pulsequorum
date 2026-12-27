// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package alert

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/joinsider/pulsequorum/internal/checker"
	"github.com/joinsider/pulsequorum/internal/cluster"
	"github.com/joinsider/pulsequorum/internal/store"
)

// webhookSender is a sender that may reach the loopback test server.
func webhookSender() *Sender {
	return NewSender(&checker.Dialer{}, slog.New(slog.DiscardHandler))
}

// TestWebhookStatusClassification: the answer of a webhook decides whether the
// delivery is retried. 2xx delivers; 401, 403, 404 and 410 are permanent; other
// failures are retried.
func TestWebhookStatusClassification(t *testing.T) {
	t.Parallel()
	tests := []struct {
		status    int
		permanent bool
		delivered bool
	}{
		{http.StatusOK, false, true},
		{http.StatusNoContent, false, true},
		{http.StatusUnauthorized, true, false},
		{http.StatusForbidden, true, false},
		{http.StatusNotFound, true, false},
		{http.StatusGone, true, false},
		{http.StatusInternalServerError, false, false},
		{http.StatusBadRequest, false, false},
	}
	for _, tt := range tests {
		t.Run(http.StatusText(tt.status), func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.status)
			}))
			t.Cleanup(srv.Close)
			err := webhookSender().Send(t.Context(), Target{Kind: store.ChannelWebhook, URL: srv.URL},
				cluster.AlertPayload{Event: store.EventDown})
			if tt.delivered {
				if err != nil {
					t.Fatalf("status %d: error = %v, want delivery", tt.status, err)
				}
				return
			}
			var de *DeliveryError
			if !errors.As(err, &de) {
				t.Fatalf("status %d: error = %v, want *DeliveryError", tt.status, err)
			}
			if de.Permanent != tt.permanent {
				t.Errorf("status %d: permanent = %v, want %v", tt.status, de.Permanent, tt.permanent)
			}
			if !strings.Contains(de.Msg, http.StatusText(tt.status)) {
				t.Errorf("message %q does not name the answer", de.Msg)
			}
		})
	}
}

// TestWebhookRequest: the webhook receives the rendered payload with the
// configured method and headers, and the default method is POST.
func TestWebhookRequest(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var methods []string
	var headers []http.Header
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		methods = append(methods, r.Method)
		headers = append(headers, r.Header.Clone())
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(b))
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	s := webhookSender()
	p := testPayload("web")

	if err := s.Send(t.Context(), Target{Kind: store.ChannelWebhook, URL: srv.URL, Method: http.MethodPut,
		Headers: map[string]string{"X-Token": "abc"}}, p); err != nil {
		t.Fatal(err)
	}
	if err := s.Send(t.Context(), Target{Kind: store.ChannelWebhook, URL: srv.URL}, p); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(methods) != 2 || methods[0] != http.MethodPut || methods[1] != http.MethodPost {
		t.Fatalf("methods = %v, want [PUT POST]", methods)
	}
	if headers[0].Get("X-Token") != "abc" {
		t.Errorf("configured header not sent: %v", headers[0])
	}
	if headers[1].Get("X-Token") != "" {
		t.Errorf("header of another target sent: %v", headers[1])
	}
	for i, h := range headers {
		if h.Get("User-Agent") != "Pulsequorum" || h.Get("Content-Type") != "application/json" {
			t.Errorf("request %d headers = %v", i, h)
		}
	}
	if !strings.Contains(bodies[0], "web") {
		t.Errorf("body = %s, want the rendered alert", bodies[0])
	}
}

// TestWebhookDeliveryRefusals: targets and deliveries that cannot succeed are
// refused as permanent errors, without contacting anyone.
func TestWebhookDeliveryRefusals(t *testing.T) {
	t.Parallel()
	s := webhookSender()
	p := testPayload("web")
	tests := []struct {
		name   string
		target Target
		want   string
	}{
		{"unknown kind", Target{Kind: "sms", URL: "x"}, `unknown channel kind "sms"`},
		{"unparsable URL", Target{Kind: store.ChannelWebhook, URL: "http://[::1"}, "invalid webhook URL"},
		{"broken template", Target{Kind: store.ChannelWebhook, URL: "http://127.0.0.1:1/", Template: "{{"}, "template:"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := s.Send(t.Context(), tt.target, p)
			var de *DeliveryError
			if !errors.As(err, &de) || !de.Permanent || !strings.Contains(de.Msg, tt.want) {
				t.Errorf("error = %#v, want a permanent error containing %q", err, tt.want)
			}
		})
	}
}

// TestWebhookRedirectsAreLimited: a redirect loop ends after three redirects
// with a retryable error.
func TestWebhookRedirectsAreLimited(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/loop", http.StatusFound)
	}))
	t.Cleanup(srv.Close)
	err := webhookSender().Send(t.Context(), Target{Kind: store.ChannelWebhook, URL: srv.URL}, testPayload("web"))
	var de *DeliveryError
	if !errors.As(err, &de) || de.Permanent || !strings.Contains(de.Msg, "too many redirects") {
		t.Errorf("error = %#v, want a retryable too many redirects error", err)
	}
}

// TestSendAndBundleKinds: a bundle goes only to a Shoutrrr channel, and an
// unknown kind is refused by Send.
func TestSendAndBundleKinds(t *testing.T) {
	t.Parallel()
	s := webhookSender()
	err := s.SendBundle(t.Context(), Target{Kind: store.ChannelWebhook, URL: "https://example.com"}, []cluster.AlertPayload{testPayload("web")})
	var de *DeliveryError
	if !errors.As(err, &de) || !de.Permanent || de.Msg != "only Shoutrrr channels take bundles" {
		t.Errorf("bundle to a webhook = %#v", err)
	}
	if err := s.Send(context.Background(), Target{Kind: "nope"}, testPayload("web")); err == nil {
		t.Error("Send accepted an unknown kind")
	}
}

// TestValidateTargets: a webhook target is saved only with an absolute URL, a
// POST or PUT method and a valid template.
func TestValidateTargets(t *testing.T) {
	t.Parallel()
	s := webhookSender()
	tests := []struct {
		name   string
		target Target
		ok     bool
	}{
		{"empty method", Target{Kind: store.ChannelWebhook, URL: "https://hooks.example.com/x"}, true},
		{"PUT", Target{Kind: store.ChannelWebhook, URL: "https://hooks.example.com/x", Method: http.MethodPut}, true},
		{"GET", Target{Kind: store.ChannelWebhook, URL: "https://hooks.example.com/x", Method: http.MethodGet}, false},
		{"no scheme", Target{Kind: store.ChannelWebhook, URL: "hooks.example.com/x"}, false},
		{"unknown kind", Target{Kind: "carrier-pigeon"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := s.Validate(tt.target)
			if (err == nil) != tt.ok {
				t.Errorf("Validate = %v, want ok=%v", err, tt.ok)
			}
		})
	}
}
