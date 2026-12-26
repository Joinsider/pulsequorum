// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package server

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/joinsider/pulsequorum/internal/api"
	"github.com/joinsider/pulsequorum/internal/store"
)

// acceptingReceiver stands in for the push receiver of a voter.
type acceptingReceiver struct{}

func (acceptingReceiver) Accept(context.Context, store.Push) bool { return true }

// TestPushPathIsNotLogged covers ADR 0045, section 6: a panic under the push
// path logs the path without the token. The API has no state here, so a
// well-formed token makes the handler panic on its first lookup.
func TestPushPathIsNotLogged(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	ui := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("spa")) })
	s := New(testConfig(), slog.New(slog.NewTextHandler(&logs, nil)), ui)
	s.WithAPI(api.Deps{Pushes: acceptingReceiver{}})

	token := "ucp_" + strings.Repeat("Q", 43)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, api.PushPathPrefix+token+"?status=down", nil))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500 from the recovered panic", rec.Code)
	}
	if !strings.Contains(logs.String(), "panic in http handler") {
		t.Fatalf("no panic was logged: %s", logs.String())
	}
	if strings.Contains(logs.String(), token[4:]) || strings.Contains(logs.String(), token) {
		t.Errorf("the log contains the push token: %s", logs.String())
	}
	if !strings.Contains(logs.String(), "path="+api.PushPathPrefix+"***") {
		t.Errorf("the log does not name the masked push path: %s", logs.String())
	}
}

// TestLogPath checks which paths are masked before they reach a log line.
func TestLogPath(t *testing.T) {
	t.Parallel()
	tests := []struct {
		path string
		want string
	}{
		{api.PushPathPrefix + "ucp_secret", api.PushPathPrefix + "***"},
		{api.PushPathPrefix, api.PushPathPrefix + "***"},
		{api.BaseURL + "/monitors/42", api.BaseURL + "/monitors/42"},
		{api.BaseURL + "/pushed", api.BaseURL + "/pushed"},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			t.Parallel()
			if got := logPath(httptest.NewRequest(http.MethodGet, tt.path, nil)); got != tt.want {
				t.Errorf("logPath(%q) = %q, want %q", tt.path, got, tt.want)
			}
		})
	}
}

// TestPushPathOtherMethods checks that a method the push path does not have is
// refused without echoing the token.
func TestPushPathOtherMethods(t *testing.T) {
	t.Parallel()
	token := "ucp_" + strings.Repeat("Q", 43)
	h := testServer().Handler()
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(method, api.PushPathPrefix+token, nil))
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s: status = %d, want 404", method, rec.Code)
		}
		if strings.Contains(rec.Body.String(), token) {
			t.Errorf("%s: the response echoes the push token: %s", method, rec.Body)
		}
	}
}
