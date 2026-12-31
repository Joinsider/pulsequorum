// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package checker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"testing"
)

type plainChecker struct{ typ string }

func (p plainChecker) Type() string                   { return p.typ }
func (p plainChecker) Name() string                   { return p.typ }
func (p plainChecker) ConfigSchema() json.RawMessage  { return json.RawMessage(`{"type":"object"}`) }
func (p plainChecker) Validate(json.RawMessage) error { return nil }
func (p plainChecker) Check(context.Context, *Env, json.RawMessage) Result {
	return Result{Status: StatusUp}
}

type richChecker struct {
	plainChecker
	caps       []string
	needPublic bool
	origin     string
	originErr  error
}

func (r richChecker) RequiredClusterCapabilities(json.RawMessage) []string { return r.caps }
func (r richChecker) NeedsPublicResolver([]byte) bool                      { return r.needPublic }
func (r richChecker) SecretOrigin(json.RawMessage) (string, error)         { return r.origin, r.originErr }

func TestRegistryOptionalInterfacesCoverage(t *testing.T) {
	t.Parallel()
	reg := NewRegistry()
	reg.Register(plainChecker{typ: "plain"})
	reg.Register(richChecker{
		plainChecker: plainChecker{typ: "rich"},
		caps:         []string{"cap-a"},
		needPublic:   true,
		origin:       "https://example.com:443",
	})
	reg.Register(richChecker{
		plainChecker: plainChecker{typ: "rich-err"},
		originErr:    errors.New("bad origin"),
	})

	if got := reg.ClusterCapabilities("missing", nil); got != nil {
		t.Fatalf("missing caps = %v", got)
	}
	if got := reg.ClusterCapabilities("plain", nil); got != nil {
		t.Fatalf("plain caps = %v", got)
	}
	if got := reg.ClusterCapabilities("rich", nil); len(got) != 1 || got[0] != "cap-a" {
		t.Fatalf("rich caps = %v", got)
	}

	if reg.NeedsPublicResolver("missing", nil) {
		t.Fatal("missing should not need public resolver")
	}
	if reg.NeedsPublicResolver("plain", nil) {
		t.Fatal("plain should not need public resolver")
	}
	if !reg.NeedsPublicResolver("rich", nil) {
		t.Fatal("rich should need public resolver")
	}

	if _, ok, err := reg.SecretOrigin("missing", nil); ok || err != nil {
		t.Fatalf("missing SecretOrigin = %v %v", ok, err)
	}
	if _, ok, err := reg.SecretOrigin("plain", nil); ok || err != nil {
		t.Fatalf("plain SecretOrigin = %v %v", ok, err)
	}
	if origin, ok, err := reg.SecretOrigin("rich", nil); !ok || err != nil || origin != "https://example.com:443" {
		t.Fatalf("rich SecretOrigin = %q %v %v", origin, ok, err)
	}
	if _, ok, err := reg.SecretOrigin("rich-err", nil); !ok || err == nil {
		t.Fatalf("rich-err SecretOrigin = %v %v", ok, err)
	}
}

func TestFormatDownMessageAndSanitizeCoverage(t *testing.T) {
	t.Parallel()
	details := map[string]any{"resolvedIp": "10.0.0.1"}
	res := Down(&BlockedError{Reason: "private"}, 5, details)
	if res.ErrorClass != ClassSSRFBlocked {
		t.Fatalf("class = %s", res.ErrorClass)
	}
	if _, exists := res.Details["resolvedIp"]; exists {
		t.Fatal("resolvedIp should be removed on SSRF block")
	}

	if got := formatDownMessage(nil); got != "" {
		t.Fatalf("nil = %q", got)
	}
	if got := formatDownMessage(&url.Error{Op: "Get"}); got != "Get failed" {
		t.Fatalf("url.Error nil Err = %q", got)
	}
	if got := formatDownMessage(&net.DNSError{Name: "h", IsTimeout: true}); !strings.Contains(got, "timed out") {
		t.Fatalf("dns timeout = %q", got)
	}
	if got := formatDownMessage(&net.DNSError{Name: "h", IsTemporary: true}); !strings.Contains(got, "temporary") {
		t.Fatalf("dns temp = %q", got)
	}
	if got := formatDownMessage(&net.DNSError{IsNotFound: true}); got != "no such host" {
		t.Fatalf("dns empty name = %q", got)
	}
	if got := formatDownMessage(&net.OpError{Op: "dial"}); got != "dial failed" {
		t.Fatalf("opError nil Err = %q", got)
	}
	if got := formatDownMessage(&net.OpError{Op: "dial", Err: &BlockedError{Reason: "loopback"}}); !strings.Contains(got, "loopback") {
		t.Fatalf("opError wrapped = %q", got)
	}
	wrapped := fmt.Errorf("outer: %w", &net.DNSError{Name: "h", IsTimeout: true})
	if got := formatDownMessage(wrapped); !strings.Contains(got, "dns lookup timed out") {
		t.Fatalf("wrapped dns = %q", got)
	}
	if got := formatDownMessage(altWrap{inner: &net.DNSError{Name: "h", IsTimeout: true}, msg: "custom"}); got != "lookup h: dns lookup timed out" {
		t.Fatalf("altWrap = %q", got)
	}
	if got := formatDownMessage(altWrap{inner: ErrSSRFBlocked, msg: "custom"}); got != ErrSSRFBlocked.Error() {
		t.Fatalf("altWrap ErrSSRFBlocked = %q", got)
	}
	if got := SanitizeString("hello", 0); got != "" {
		t.Fatalf("SanitizeString(0) = %q", got)
	}
}

type altWrap struct {
	inner error
	msg   string
}

func (a altWrap) Error() string { return a.msg }
func (a altWrap) Unwrap() error { return a.inner }

func TestDNSResolverEdgeCoverage(t *testing.T) {
	t.Parallel()
	if got := (DNSResolver{Transport: DNSOverHTTPS, Address: "://bad"}).Host(); got != "" {
		t.Fatalf("invalid DoH host = %q", got)
	}
	if got := (DNSResolver{Transport: DNSOverUDP, Address: "missing-port"}).Host(); got != "" {
		t.Fatalf("invalid UDP host = %q", got)
	}
	if got := (DNSResolver{Transport: DNSOverHTTPS, Address: "https://dns.google/dns-query"}).String(); got != "https://dns.google/dns-query" {
		t.Fatalf("DoH String = %q", got)
	}
	list, err := ParsePublicDNSResolvers("1.1.1.1, ,8.8.8.8")
	if err != nil || len(list) != 2 {
		t.Fatalf("ParsePublicDNSResolvers = %v %v", list, err)
	}
}
