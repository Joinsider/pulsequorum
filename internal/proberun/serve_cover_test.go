// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package proberun

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/checker/dnscheck"
	"github.com/joinsider/pulsequorum/internal/checker/httpcheck"
	"github.com/joinsider/pulsequorum/internal/checker/icmpcheck"
	"github.com/joinsider/pulsequorum/internal/config"
)

// TestServeProbeHTTPReadiness: /healthz always answers, /readyz follows the
// readiness function, and the server stops when its context ends.
func TestServeProbeHTTPReadiness(t *testing.T) {
	addr := freeAddr(t)
	var ready atomic.Bool
	readyFn := func() error {
		if ready.Load() {
			return nil
		}
		return errors.New("no voter session")
	}
	cfg := config.Config{HTTPAddr: addr, ShutdownTimeout: 5 * time.Second}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- serveProbeHTTP(ctx, cfg, readyFn, slog.New(slog.NewTextHandler(io.Discard, nil))) }()

	get := func(path string) (int, string) {
		t.Helper()
		var lastErr error
		for range 200 { // wait until the listener accepts; no fixed sleep
			resp, err := http.Get("http://" + addr + path) //nolint:noctx // test against localhost
			if err != nil {
				lastErr = err
				select {
				case <-t.Context().Done():
					t.Fatal(t.Context().Err())
				case <-time.After(10 * time.Millisecond):
				}
				continue
			}
			defer func() { _ = resp.Body.Close() }()
			body, _ := io.ReadAll(resp.Body)
			return resp.StatusCode, string(body)
		}
		t.Fatalf("GET %s: %v", path, lastErr)
		return 0, ""
	}

	if code, body := get("/healthz"); code != http.StatusOK || !strings.Contains(body, `"ok"`) {
		t.Errorf("/healthz = %d %q", code, body)
	}
	if code, body := get("/readyz"); code != http.StatusServiceUnavailable || !strings.Contains(body, "no voter session") {
		t.Errorf("/readyz before a session = %d %q", code, body)
	}
	ready.Store(true)
	if code, body := get("/readyz"); code != http.StatusOK || !strings.Contains(body, "ready") {
		t.Errorf("/readyz with a session = %d %q", code, body)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("serveProbeHTTP after cancel = %v, want nil", err)
		}
	case <-t.Context().Done():
		t.Fatal("serveProbeHTTP did not stop after cancel")
	}
}

// TestServeProbeHTTPListenFailure: an address that is already in use stops the
// probe before it reports ready.
func TestServeProbeHTTPListenFailure(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = taken.Close() })
	cfg := config.Config{HTTPAddr: taken.Addr().String()}
	err = serveProbeHTTP(t.Context(), cfg, func() error { return nil }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err == nil || !strings.Contains(err.Error(), "listen on") {
		t.Fatalf("serveProbeHTTP = %v, want a listen error", err)
	}
}

// TestDetectProbeCapabilitiesFollowsICMPMode: the capabilities announced to
// the cluster include ICMP only when an ICMP mode is usable on this probe.
func TestDetectProbeCapabilitiesFollowsICMPMode(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	mode, caps := detectProbeCapabilities(t.Context(), config.Config{ICMPMode: icmpcheck.ModeOff}, log)
	if mode != icmpcheck.ModeOff {
		t.Errorf("mode = %q, want off", mode)
	}
	if !slices.Equal(caps, []string{httpcheck.ClientCertCapability, httpcheck.BodySecretsCapability, dnscheck.Capability}) {
		t.Errorf("capabilities = %v, want only those without ICMP", caps)
	}

	mode, caps = detectProbeCapabilities(t.Context(), config.Config{ICMPMode: icmpcheck.ModeAuto}, log)
	hasICMP := false
	for _, c := range caps {
		hasICMP = hasICMP || c == icmpcheck.Capability
	}
	if hasICMP != (mode != icmpcheck.ModeOff) {
		t.Errorf("mode %q with capabilities %v: ICMP capability must follow the mode", mode, caps)
	}
}
