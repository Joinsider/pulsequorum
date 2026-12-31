// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package dnscheck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/miekg/dns"

	"github.com/joinsider/pulsequorum/internal/checker"
)

type denyAllPolicy struct{}

func (denyAllPolicy) Check(netip.Addr) error { return errors.New("custom deny") }

func TestDNSCheckHelperCoverage(t *testing.T) {
	t.Parallel()
	c := &Checker{}

	// NeedsPublicResolver interface.
	if !c.NeedsPublicResolver(json.RawMessage(`{"hostname":"example.com","recordType":"TXT"}`)) {
		t.Fatal("expected TXT without resolver to need public resolver")
	}
	if c.NeedsPublicResolver(json.RawMessage(`{"hostname":"example.com","recordType":"A"}`)) {
		t.Fatal("expected A not to need public resolver")
	}

	// Canceled context before server loop.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	env := &checker.Env{
		Dialer:             &checker.Dialer{Policy: checker.BlockPrivate{}},
		DNSPublicResolvers: []checker.DNSResolver{{Transport: checker.DNSOverUDP, Address: "1.1.1.1:53"}},
	}
	res := c.Check(ctx, env, json.RawMessage(`{"hostname":"example.com","recordType":"TXT"}`))
	if res.Status != checker.StatusDown || !strings.Contains(res.Message, "public resolver failed") {
		t.Fatalf("canceled public check = %+v", res)
	}

	// resolvers error branches.
	if _, err := c.resolvers(&Config{Hostname: "example.com", RecordType: "A", Resolver: "invalid", Transport: checker.DNSOverUDP}, env); err == nil {
		t.Fatal("expected bad resolver error")
	}
	if _, err := c.resolvers(&Config{Hostname: "example.com", RecordType: "A", Transport: checker.DNSOverTLS}, env); err == nil {
		t.Fatal("expected dot without resolver error")
	}
	if _, err := c.publicResolvers(&Config{Hostname: "example.com", RecordType: "TXT", Transport: checker.DNSOverUDP}, &checker.Env{}); !errors.Is(err, errNoPublicResolver) {
		t.Fatalf("expected errNoPublicResolver, got %v", err)
	}

	// systemResolvers with policy sets label="system".
	sysRes, err := (&Checker{SystemResolvers: []string{"127.0.0.1:53"}}).systemResolvers(&Config{Transport: checker.DNSOverUDP}, env)
	if err != nil || sysRes.label != "system" {
		t.Fatalf("systemResolvers = %+v %v", sysRes, err)
	}
	// systemResolvers fallback to /etc/resolv.conf.
	if _, err := c.systemResolvers(&Config{Transport: checker.DNSOverUDP}, &checker.Env{}); err != nil {
		t.Logf("no /etc/resolv.conf in env: %v", err)
	}

	// boundedAnswers empty, entry cap, and summarize > 5.
	if out, trimmed := boundedAnswers(nil); out != nil || trimmed {
		t.Fatalf("boundedAnswers(nil) = %v %v", out, trimmed)
	}
	many := make([]string, maxAnswerEntries+2)
	for i := range many {
		many[i] = fmt.Sprintf("r%d", i)
	}
	if out, trimmed := boundedAnswers(many); len(out) != maxAnswerEntries || !trimmed {
		t.Fatalf("boundedAnswers cap = %d %v", len(out), trimmed)
	}
	huge := []string{strings.Repeat("x", maxAnswerEntryBytes), strings.Repeat("y", maxAnswerEntryBytes)}
	if _, trimmed := boundedAnswers(huge); !trimmed {
		t.Logf("huge answers below total cap")
	}
	bigList := make([]string, 30)
	for i := range bigList {
		bigList[i] = strings.Repeat("z", maxAnswerEntryBytes-1)
	}
	if _, trimmed := boundedAnswers(bigList); !trimmed {
		t.Fatal("expected total bytes cap trimming")
	}
	if got := summarize([]string{"a", "b", "c", "d", "e", "f"}); !strings.Contains(got, "(+1 more)") {
		t.Fatalf("summarize = %q", got)
	}

	// blockedAnswer with invalid IP bytes and non-BlockedError policy error.
	badA := &dns.A{A: net.IP{1, 2, 3}}
	if reason, blocked := blockedAnswer(&checker.Dialer{}, []dns.RR{badA}); !blocked || reason != "invalid address" {
		t.Fatalf("badA = %q %v", reason, blocked)
	}
	goodA := &dns.A{A: net.IPv4(1, 1, 1, 1)}
	if reason, blocked := blockedAnswer(&checker.Dialer{Policy: denyAllPolicy{}}, []dns.RR{goodA}); !blocked || reason != "address rejected" {
		t.Fatalf("denyAll = %q %v", reason, blocked)
	}
}

func TestDoHAndDoTErrorCoverage(t *testing.T) {
	t.Parallel()
	c := &Checker{}
	dialer := &checker.Dialer{}
	q := new(dns.Msg)
	q.SetQuestion("example.com.", dns.TypeA)

	// Invalid DoH URL.
	if _, err := c.exchangeHTTPS(context.Background(), dialer, "http://[::1", q); err == nil {
		t.Fatal("expected invalid URL error")
	}

	// Non-200, wrong Content-Type, oversized body, invalid DNS wire message.
	var mode string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		switch mode {
		case "status":
			w.WriteHeader(http.StatusBadGateway)
		case "ctype":
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("hi"))
		case "large":
			w.Header().Set("Content-Type", dohContentType)
			_, _ = w.Write(make([]byte, maxDoHBytes+2))
		case "corrupt":
			w.Header().Set("Content-Type", dohContentType)
			_, _ = w.Write([]byte("not-dns"))
		}
	}))
	t.Cleanup(srv.Close)

	for _, m := range []string{"status", "ctype", "large", "corrupt"} {
		mode = m
		if _, err := c.exchangeHTTPS(context.Background(), dialer, srv.URL, q); err == nil {
			t.Fatalf("mode %s: expected error", m)
		}
	}

	// DoT handshake failure against plain TCP listener that closes immediately.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		conn, err := ln.Accept()
		if err == nil {
			_ = conn.Close()
		}
	}()
	if _, err := c.exchangeTLS(context.Background(), dialer, checker.DNSResolver{Transport: checker.DNSOverTLS, Address: ln.Addr().String()}, q); err == nil {
		t.Fatal("expected TLS handshake error")
	}
}
