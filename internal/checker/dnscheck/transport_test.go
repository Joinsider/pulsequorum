// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package dnscheck

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/miekg/dns"

	"github.com/joinsider/pulsequorum/internal/checker"
)

func answer(t *testing.T, req *dns.Msg) *dns.Msg {
	t.Helper()
	m := new(dns.Msg)
	m.SetReply(req)
	rr, err := dns.NewRR("mx.test. 60 IN MX 10 mail.test.")
	if err != nil {
		t.Error(err)
	}
	m.Answer = append(m.Answer, rr)
	return m
}

// secureServers starts a DoH server with the handler, and a DoT server with the
// same certificate. It returns the checker that trusts them.
func secureServers(t *testing.T, doh http.HandlerFunc) (c *Checker, url, dot string) {
	t.Helper()
	srv := httptest.NewTLSServer(doh)
	t.Cleanup(srv.Close)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: srv.TLS.Certificates, MinVersion: tls.VersionTLS12})
	if err != nil {
		t.Fatal(err)
	}
	ds := &dns.Server{Listener: ln, Handler: dns.HandlerFunc(func(w dns.ResponseWriter, req *dns.Msg) {
		_ = w.WriteMsg(answer(t, req))
	})}
	go func() { _ = ds.ActivateAndServe() }()
	t.Cleanup(func() { _ = ds.Shutdown() })
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	return &Checker{RootCAs: pool}, srv.URL, ln.Addr().String()
}

func dohAnswer(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		req := new(dns.Msg)
		if err := req.Unpack(raw); err != nil || req.Id != 0 || r.Method != http.MethodPost || r.Header.Get("Content-Type") != dohContentType {
			t.Errorf("request %s %v: %v", r.Method, r.Header, err)
		}
		out, _ := answer(t, req).Pack()
		w.Header().Set("Content-Type", dohContentType)
		_, _ = w.Write(out)
	}
}

func TestEncryptedDNS(t *testing.T) {
	c, url, dot := secureServers(t, dohAnswer(t))
	open := &checker.Env{Dialer: &checker.Dialer{}}
	guarded := &checker.Env{Dialer: &checker.Dialer{Policy: checker.BlockPrivate{}}}
	_, port, _ := net.SplitHostPort(dot)
	for transport, resolver := range map[string]string{"doh": url + "/dns-query", "dot": dot} {
		cfg := map[string]any{"hostname": "mx.test", "recordType": "MX", "transport": transport, "resolver": resolver, "expected": []string{"10 mail.test"}}
		if res := check(t, c, open, cfg); res.Status != checker.StatusUp {
			t.Errorf("%s = %+v", transport, res)
		}
		if res := check(t, c, guarded, cfg); res.ErrorClass != checker.ClassSSRFBlocked {
			t.Errorf("%s to a private address with protection = %+v", transport, res)
		}
		if res := check(t, &Checker{}, open, cfg); res.ErrorClass != checker.ClassTLS {
			t.Errorf("%s with an unknown certificate = %+v", transport, res)
		}
	}
	// The certificate has to match the name of the resolver.
	res := check(t, c, open, map[string]any{"hostname": "mx.test", "recordType": "MX", "transport": "dot", "resolver": net.JoinHostPort("localhost", port)})
	if res.ErrorClass != checker.ClassTLS {
		t.Errorf("dot with another name = %+v", res)
	}
}

// TestDoHBadAnswers: a DoH server can neither redirect the query nor make the
// node read without limit.
func TestDoHBadAnswers(t *testing.T) {
	var redirected atomic.Bool
	var mode atomic.Value
	c, url, _ := secureServers(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", dohContentType)
		switch mode.Load() {
		case "redirect":
			if r.URL.Path == "/other" {
				redirected.Store(true)
			}
			http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
		case "type":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<html>"))
		case "large":
			_, _ = w.Write(make([]byte, maxDoHBytes+1))
		case "garbage":
			_, _ = w.Write([]byte("no"))
		case "query": // not a response
			raw, _ := io.ReadAll(r.Body)
			_, _ = w.Write(raw)
		}
	})
	for m, class := range map[string]checker.ErrorClass{
		"redirect": checker.ClassHTTPStatus, "type": checker.ClassAssertion, "large": checker.ClassAssertion,
		"garbage": checker.ClassAssertion, "query": checker.ClassAssertion,
	} {
		mode.Store(m)
		res := check(t, c, &checker.Env{Dialer: &checker.Dialer{}}, map[string]any{"hostname": "mx.test", "transport": "doh", "resolver": url})
		if res.Status != checker.StatusDown || res.ErrorClass != class {
			t.Errorf("%s = %+v, want class %s", m, res, class)
		}
	}
	if redirected.Load() {
		t.Error("the redirect was followed")
	}
}

func TestEncryptedDNSRequirements(t *testing.T) {
	c := &Checker{}
	need := []string{"dns-dot-doh"}
	for cfg, want := range map[string][]string{
		`{"hostname":"a.test"}`: nil,
		`{"hostname":"a.test","transport":"dot","resolver":"9.9.9.9"}`:               need,
		`{"hostname":"a.test","transport":"doh","resolver":"https://9.9.9.9/query"}`: need,
	} {
		if got := c.RequiredClusterCapabilities(json.RawMessage(cfg)); !slices.Equal(got, want) {
			t.Errorf("%s = %v, want %v", cfg, got, want)
		}
	}
	for cfg, want := range map[string]bool{
		`{"hostname":"a.test"}`: false, `{"hostname":"a.test","recordType":"AAAA"}`: false,
		`{"hostname":"a.test","recordType":"TXT"}`:                      true,
		`{"hostname":"a.test","recordType":"TXT","resolver":"9.9.9.9"}`: false,
	} {
		if got := c.NeedsPublicResolver([]byte(cfg)); got != want {
			t.Errorf("NeedsPublicResolver(%s) = %v", cfg, got)
		}
	}
	targets, err := c.Targets(json.RawMessage(`{"hostname":"a.test","transport":"doh","resolver":"https://169.254.169.254/q"}`))
	if err != nil || len(targets) != 1 || targets[0].Host != "169.254.169.254" {
		t.Errorf("targets = %v %v", targets, err)
	}
}
