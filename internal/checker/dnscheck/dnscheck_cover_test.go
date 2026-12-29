// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package dnscheck

import (
	"encoding/json"
	"errors"
	"net/netip"
	"slices"
	"testing"

	"github.com/joinsider/pulsequorum/internal/checker"
)

func TestCheckerName(t *testing.T) {
	if got := (&Checker{}).Name(); got != "DNS" {
		t.Errorf("Name() = %q, want DNS", got)
	}
}

// TestResolverAddr: a resolver is an IP address with an optional port; the
// default port is 53, and names are refused (no lookup of a resolver).
func TestResolverAddr(t *testing.T) {
	tests := []struct {
		in, want string
		wantErr  bool
	}{
		{in: "192.0.2.1", want: "192.0.2.1:53"},
		{in: "192.0.2.1:5353", want: "192.0.2.1:5353"},
		{in: "2001:db8::1", want: "[2001:db8::1]:53"},
		{in: "[2001:db8::1]:5353", want: "[2001:db8::1]:5353"},
		{in: "dns.google", wantErr: true},
		{in: "0x08080808", wantErr: true},
		{in: "", wantErr: true},
	}
	for _, tc := range tests {
		r, err := checker.NewDNSResolver(checker.DNSOverUDP, tc.in)
		got := r.Address
		if tc.wantErr {
			if err == nil {
				t.Errorf("resolverAddr(%q) = %q, want an error", tc.in, got)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("resolverAddr(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
		}
	}
}

// localPolicy is an address policy without SSRF protection, as on a private probe.
type localPolicy struct{}

func (localPolicy) Check(netip.Addr) error { return nil }
func (localPolicy) SSRFActive() bool       { return false }

// TestServersChoice: a resolver of the monitor is used with the SSRF-checked
// dialer, a configured system resolver without it; a broken monitor resolver
// is refused before anything is contacted.
func TestServersChoice(t *testing.T) {
	env := &checker.Env{Dialer: &checker.Dialer{Policy: checker.BlockPrivate{}}}

	c := &Checker{}
	udp := func(addr string) []checker.DNSResolver {
		return []checker.DNSResolver{{Transport: checker.DNSOverUDP, Address: addr}}
	}
	got, err := c.resolvers(&Config{Resolver: "192.0.2.53", Transport: "udp"}, env)
	if err != nil || !slices.Equal(got.servers, udp("192.0.2.53:53")) || got.dialer != env.Dialer {
		t.Errorf("monitor resolver: %+v, err %v", got, err)
	}
	if _, err := c.resolvers(&Config{Resolver: "dns.google", Transport: "udp"}, env); err == nil {
		t.Error("a host name as resolver was accepted")
	}

	sys := &Checker{SystemResolvers: []string{"127.0.0.1:5300"}}
	got, err = sys.resolvers(&Config{RecordType: "A", Transport: "udp"}, env)
	if err != nil || !slices.Equal(got.servers, udp("127.0.0.1:5300")) || got.dialer.Policy != nil {
		t.Errorf("system resolver: %+v, err %v", got, err)
	}

	// Other records never reach the system resolver with protection on, and the
	// operator's resolver has to be public (ADR 0049).
	mx := &Config{RecordType: "MX", Transport: "tcp"}
	if _, err := sys.resolvers(mx, env); !errors.Is(err, errNoPublicResolver) {
		t.Errorf("MX without a public resolver: err %v", err)
	}
	env.DNSPublicResolvers = udp("192.0.2.53:53")
	got, err = sys.resolvers(mx, env)
	if err != nil || len(got.servers) != 1 || got.servers[0].Transport != "tcp" || got.dialer.Policy != (checker.BlockPrivate{}) {
		t.Errorf("MX with a public resolver: %+v, err %v", got, err)
	}
	if env.DNSPublicResolvers[0].Transport != "udp" {
		t.Error("the shared configuration was changed")
	}
	env.Dialer = &checker.Dialer{Policy: localPolicy{}}
	got, err = sys.resolvers(mx, env)
	if err != nil || got.servers[0].Address != "127.0.0.1:5300" {
		t.Errorf("MX on a private probe without protection: %+v, err %v", got, err)
	}
}

// TestCheckRefusesBrokenConfig: an unknown record type or a malformed
// configuration is DOWN with an internal class and no network traffic.
func TestCheckRefusesBrokenConfig(t *testing.T) {
	env := &checker.Env{Dialer: &checker.Dialer{}}
	tests := []struct {
		name string
		cfg  string
	}{
		{"unknown record type", `{"hostname":"a.test","recordType":"PTR"}`},
		{"unknown field", `{"hostname":"a.test","hots":"x"}`},
		{"not an object", `[]`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res := (&Checker{}).Check(t.Context(), env, json.RawMessage(tc.cfg))
			if res.Status != checker.StatusDown || res.ErrorClass != checker.ClassInternal || res.Message == "" {
				t.Errorf("result = %s/%s %q", res.Status, res.ErrorClass, res.Message)
			}
		})
	}
}
