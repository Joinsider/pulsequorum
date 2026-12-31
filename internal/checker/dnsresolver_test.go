// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package checker

import (
	"net/netip"
	"slices"
	"testing"
)

func TestNewDNSResolver(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ transport, in, address, host string }{ // empty address: refused
		{"udp", "9.9.9.9", "9.9.9.9:53", "9.9.9.9"},
		{"tcp", "[2620:fe::fe]:5353", "[2620:fe::fe]:5353", "2620:fe::fe"},
		{"udp", "dns.quad9.net", "", ""},
		{"dot", "dns.quad9.net", "dns.quad9.net:853", "dns.quad9.net"},
		{"dot", "2620:fe::fe", "[2620:fe::fe]:853", "2620:fe::fe"},
		{"dot", "9.9.9.9:8853", "9.9.9.9:8853", "9.9.9.9"},
		{"dot", "0x7f.1", "", ""},
		{"dot", "a.test:0", "", ""},
		{"dot", "a.test:99999", "", ""},
		{"dot", "a.test/path", "", ""},
		{"dot", "", "", ""},
		{"doh", "https://dns.quad9.net/dns-query", "https://dns.quad9.net/dns-query", "dns.quad9.net"},
		{"doh", "https://[2620:fe::fe]:5053/q", "https://[2620:fe::fe]:5053/q", "2620:fe::fe"},
		{"doh", "http://dns.quad9.net/dns-query", "", ""},
		{"doh", "https://user:pass@dns.quad9.net/", "", ""},
		{"doh", "https://0177.0.0.1/", "", ""},
		{"doh", "9.9.9.9", "", ""},
		{"sctp", "9.9.9.9", "", ""},
	} {
		r, err := NewDNSResolver(tt.transport, tt.in)
		if (err != nil) != (tt.address == "") || r.Address != tt.address || (err == nil && r.Host() != tt.host) {
			t.Errorf("NewDNSResolver(%s, %q) = %+v %v", tt.transport, tt.in, r, err)
		}
	}
}

func TestParsePublicDNSResolvers(t *testing.T) {
	t.Parallel()
	got, err := ParsePublicDNSResolvers(" 9.9.9.9, tcp://1.1.1.1:53,tls://dns.quad9.net,https://dns.quad9.net/dns-query,")
	want := []DNSResolver{{"udp", "9.9.9.9:53"}, {"tcp", "1.1.1.1:53"}, {"dot", "dns.quad9.net:853"}, {"doh", "https://dns.quad9.net/dns-query"}}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("got %+v %v", got, err)
	}
	gotDef, err := ParsePublicDNSResolvers(DefaultPublicDNSResolver)
	wantDef := []DNSResolver{
		{DNSOverHTTPS, "https://cloudflare-dns.com/dns-query"},
		{DNSOverHTTPS, "https://dns.google/dns-query"},
		{DNSOverUDP, "1.1.1.1:53"},
		{DNSOverUDP, "8.8.8.8:53"},
	}
	if err != nil || !slices.Equal(gotDef, wantDef) {
		t.Errorf("default = %+v %v, want %+v", gotDef, err, wantDef)
	}
	for _, empty := range []string{"", "off", "OFF", " off "} {
		if got, err := ParsePublicDNSResolvers(empty); err != nil || got != nil {
			t.Errorf("%q = %v %v, want nil, nil", empty, got, err)
		}
	}
	for _, in := range []string{"off,1.1.1.1", ",", " , ", "127.0.0.11", "tls://10.0.0.1", "https://169.254.169.254/", "tcp://[::1]:53", "quic://9.9.9.9", "dns.quad9.net"} {
		if _, err := ParsePublicDNSResolvers(in); err == nil {
			t.Errorf("%s was accepted", in)
		}
	}
}

func TestDNSResolverString(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		r    DNSResolver
		want string
	}{
		{DNSResolver{DNSOverUDP, "1.1.1.1:53"}, "1.1.1.1:53"},
		{DNSResolver{DNSOverTCP, "1.1.1.1:53"}, "tcp://1.1.1.1:53"},
		{DNSResolver{DNSOverTLS, "dns.quad9.net:853"}, "tls://dns.quad9.net:853"},
		{DNSResolver{DNSOverHTTPS, "https://dns.google/dns-query"}, "https://dns.google/dns-query"},
	} {
		if got := tt.r.String(); got != tt.want {
			t.Errorf("%+v.String() = %q, want %q", tt.r, got, tt.want)
		}
	}
}

type reportingPolicy bool

func (reportingPolicy) Check(netip.Addr) error { return nil }
func (p reportingPolicy) SSRFActive() bool     { return bool(p) }

func TestSSRFActive(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		d    *Dialer
		want bool
	}{
		"nil": {nil, false}, "no policy": {&Dialer{}, false}, "block private": {&Dialer{Policy: BlockPrivate{}}, true},
		"reports on": {&Dialer{Policy: reportingPolicy(true)}, true}, "reports off": {&Dialer{Policy: reportingPolicy(false)}, false},
	} {
		if got := SSRFActive(tt.d); got != tt.want {
			t.Errorf("%s = %v", name, got)
		}
	}
}
