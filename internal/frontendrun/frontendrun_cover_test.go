// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package frontendrun

import (
	"io"
	"log/slog"
	"net"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joinsider/pulsequorum/internal/frontendcfg"
)

// TestRunReportsServeFailures: a listener that cannot be opened, or a TLS
// certificate that cannot be read, ends Run with the serve error instead of
// waiting for the context.
func TestRunReportsServeFailures(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = taken.Close() })

	tests := []struct {
		name  string
		setup func(cfg *frontendcfg.Config)
	}{
		{"address already in use", func(cfg *frontendcfg.Config) { cfg.Listen = taken.Addr().String() }},
		{"TLS certificate missing", func(cfg *frontendcfg.Config) {
			cfg.TLSCert = filepath.Join(t.TempDir(), "missing.pem")
			cfg.TLSKey = filepath.Join(t.TempDir(), "missing.key")
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig(t, map[string]string{"FRONTEND_LISTEN": "127.0.0.1:0"})
			tc.setup(&cfg)
			err := Run(t.Context(), cfg, log)
			if err == nil || !strings.Contains(err.Error(), "serve frontend") {
				t.Fatalf("Run = %v, want a serve error", err)
			}
		})
	}
}
