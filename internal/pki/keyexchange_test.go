// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package pki

import (
	"crypto/tls"
	"slices"
	"testing"
)

// TestKeyExchangeIsPostQuantum covers ADR 0048 and NFA-SEC-01: every TLS
// configuration of the cluster port negotiates a hybrid with ML-KEM, even if
// the Go default is switched off, and refuses a peer that only offers
// classical key exchanges.
func TestKeyExchangeIsPostQuantum(t *testing.T) {
	c := &cluster{ca: newCA(t, "c1"), now: now}
	srv := issue(t, c.ca, voter("c1", "srv"), now)
	cli := issue(t, c.ca, voter("c1", "cli"), now)
	// The join client has no certificate, so the server must not require one.
	server := func() *tls.Config { return ServerConfig(holder(srv, c.ca), c.verifier(), false, nil) }
	clients := map[string]func() *tls.Config{
		"client": func() *tls.Config { return ClientConfig(holder(cli, c.ca), c.verifier(), "srv", OnlyVoters) },
		"join":   func() *tls.Config { return JoinClientConfig(Fingerprint(c.ca.Cert), nil) },
	}
	hybrids := []tls.CurveID{tls.X25519MLKEM768, tls.SecP256r1MLKEM768, tls.SecP384r1MLKEM1024}
	classical := []tls.CurveID{tls.X25519, tls.CurveP256, tls.CurveP384, tls.CurveP521}

	for _, godebug := range []string{"", "tlsmlkem=0"} {
		t.Run("GODEBUG="+godebug, func(t *testing.T) {
			t.Setenv("GODEBUG", godebug)
			for name, client := range clients {
				var got tls.CurveID
				cfg := client()
				verify := cfg.VerifyConnection
				cfg.VerifyConnection = func(cs tls.ConnectionState) error {
					got = cs.CurveID
					return verify(cs)
				}
				if s, cl := handshake(t, server(), cfg); s != nil || cl != nil {
					t.Errorf("%s: server %v, client %v", name, s, cl)
				}
				if !slices.Contains(hybrids, got) {
					t.Errorf("%s: negotiated %v, want a hybrid with ML-KEM", name, got)
				}
			}
		})
	}

	for name, client := range clients {
		old := client()
		old.CurvePreferences = classical
		if s, cl := handshake(t, server(), old); s == nil || cl == nil {
			t.Errorf("server accepted a classical %s: server %v, client %v", name, s, cl)
		}
		oldServer := server()
		oldServer.CurvePreferences = classical
		if s, cl := handshake(t, oldServer, client()); s == nil || cl == nil {
			t.Errorf("%s accepted a classical server: server %v, client %v", name, s, cl)
		}
	}
}
