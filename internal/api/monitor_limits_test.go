// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/joinsider/pulsequorum/internal/api/gen"
)

func TestMonitorTimeoutCapAndTestRateLimit(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	// Explicit timeout above maxTimeoutSeconds (48) must be rejected with 422.
	res := e.do("POST", "/api/v1/monitors", editor, baseMonitor(map[string]any{
		"intervalSeconds": 100,
		"timeoutSeconds":  80,
	}))
	if res.code != http.StatusUnprocessableEntity {
		t.Fatalf("timeout=80 = %d %s, want 422", res.code, res.body)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	created := e.do("POST", "/api/v1/monitors", editor, baseMonitor(map[string]any{
		"config": map[string]any{"url": srv.URL},
	}))
	if created.code != http.StatusCreated {
		t.Fatalf("create monitor = %d %s", created.code, created.body)
	}
	mon := decode[gen.Monitor](t, created)
	path := "/api/v1/monitors/" + mon.Id.String() + "/test"

	for i := range 10 {
		r := e.do("POST", path, editor, nil)
		if r.code != http.StatusOK {
			t.Fatalf("test %d = %d %s, want 200", i+1, r.code, r.body)
		}
	}
	r := e.do("POST", path, editor, nil)
	if r.code != http.StatusTooManyRequests {
		t.Fatalf("11th test = %d %s, want 429", r.code, r.body)
	}
}
