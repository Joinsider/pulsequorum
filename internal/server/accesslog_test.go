// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package server

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/joinsider/pulsequorum/internal/api"
)

func accessLogged(t *testing.T, status int, target string) string {
	t.Helper()
	var buf bytes.Buffer
	s := New(testConfig(), slog.New(slog.NewJSONHandler(&buf, nil)), http.NotFoundHandler())
	h := s.accessLog(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, "x")
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, target, nil))
	return buf.String()
}

func TestAccessLog(t *testing.T) {
	tests := []struct {
		name   string
		status int
		target string
		logged bool
	}{
		{"api", http.StatusOK, "/api/v1/monitors", true},
		{"status page", http.StatusOK, "/status/acme", true},
		{"health", http.StatusOK, "/healthz", false},
		{"api health", http.StatusOK, "/api/v1/health", false},
		{"failing health", http.StatusServiceUnavailable, "/readyz", true},
		{"asset", http.StatusOK, "/main.js", false},
		{"missing asset", http.StatusNotFound, "/.env", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := accessLogged(t, tt.status, tt.target) != ""; got != tt.logged {
				t.Errorf("logged = %v, want %v", got, tt.logged)
			}
		})
	}
}

func TestAccessLogHidesSecrets(t *testing.T) {
	line := accessLogged(t, http.StatusOK, api.PushPathPrefix+"s3cret?token=other")
	for _, secret := range []string{"s3cret", "other"} {
		if strings.Contains(line, secret) {
			t.Errorf("log contains %q: %s", secret, line)
		}
	}
	for _, want := range []string{`"status":200`, `"method":"GET"`, `"client_ip":"192.0.2.1"`, api.PushPathPrefix + "***"} {
		if !strings.Contains(line, want) {
			t.Errorf("log lacks %s: %s", want, line)
		}
	}
}

func TestAccessLogOfPanic(t *testing.T) {
	var buf bytes.Buffer
	s := New(testConfig(), slog.New(slog.NewJSONHandler(&buf, nil)), http.NotFoundHandler())
	h := s.recoverPanics(s.accessLog(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") })))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/monitors", nil))
	if !strings.Contains(buf.String(), `"status":500`) {
		t.Errorf("no access line with status 500: %s", buf.String())
	}
}

// The WebSocket stream upgrades through the wrapper.
func TestAccessLogAllowsHijack(t *testing.T) {
	s := testServer()
	done := make(chan error, 1)
	srv := httptest.NewServer(s.accessLog(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := http.NewResponseController(w).Hijack()
		if err == nil {
			err = conn.Close()
		}
		done <- err
	})))
	defer srv.Close()
	if res, err := http.Get(srv.URL); err == nil {
		_ = res.Body.Close()
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
