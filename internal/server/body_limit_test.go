// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package server

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/joinsider/pulsequorum/internal/config"
)

func TestOversizedUnauthenticatedRequestBodyRejectedWith413(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	h := New(config.Config{}, log, http.NotFoundHandler()).Handler()

	big := bytes.Repeat([]byte("a"), maxRequestBodyBytes+1024)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/monitors", bytes.NewReader(append([]byte(`{"name":"`), append(big, []byte(`"}`)...)...)))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d body=%s, want 413", rec.Code, rec.Body.String())
	}
}
