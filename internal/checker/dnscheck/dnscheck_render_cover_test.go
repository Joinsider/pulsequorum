// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package dnscheck

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/miekg/dns"
)

// TestTargetsNamesTheResolver: the resolver of a monitor is the one target it
// connects to; without a resolver the check uses the system resolver and has
// no target of its own.
func TestTargetsNamesTheResolver(t *testing.T) {
	c := &Checker{}
	tests := []struct {
		name string
		cfg  string
		want []string // hosts; nil means no target
	}{
		{"system resolver", `{"hostname":"a.test"}`, nil},
		{"IPv4 without port", `{"hostname":"a.test","resolver":"192.0.2.53"}`, []string{"192.0.2.53"}},
		{"IPv4 with port", `{"hostname":"a.test","resolver":"192.0.2.53:5353"}`, []string{"192.0.2.53"}},
		{"IPv6 with port", `{"hostname":"a.test","resolver":"[2001:db8::53]:5353"}`, []string{"2001:db8::53"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			targets, err := c.Targets(json.RawMessage(tc.cfg))
			if err != nil {
				t.Fatalf("Targets: %v", err)
			}
			var hosts []string
			for _, tg := range targets {
				if tg.Field != "/resolver" {
					t.Errorf("target field = %q, want /resolver", tg.Field)
				}
				hosts = append(hosts, tg.Host)
			}
			if !reflect.DeepEqual(hosts, tc.want) {
				t.Errorf("hosts = %v, want %v", hosts, tc.want)
			}
		})
	}
	if _, err := c.Targets(json.RawMessage(`{"hostname":"a.test","bogus":1}`)); err == nil {
		t.Error("Targets of a broken configuration did not fail")
	}
}

// TestRenderAnswerTypes: the answers of the queried type are rendered in their
// comparable form, sorted and without duplicates; records of other types are
// ignored.
func TestRenderAnswerTypes(t *testing.T) {
	rr := func(s string) dns.RR {
		t.Helper()
		r, err := dns.NewRR(s)
		if err != nil {
			t.Fatalf("NewRR(%q): %v", s, err)
		}
		return r
	}
	tests := []struct {
		name  string
		qtype uint16
		rrs   []dns.RR
		want  []string
	}{
		{
			name:  "name servers",
			qtype: dns.TypeNS,
			rrs:   []dns.RR{rr("a.test. 60 IN NS NS2.Example.test."), rr("a.test. 60 IN NS ns1.example.test.")},
			want:  []string{"ns1.example.test", "ns2.example.test"},
		},
		{
			name:  "start of authority",
			qtype: dns.TypeSOA,
			rrs:   []dns.RR{rr("a.test. 60 IN SOA ns1.a.test. hostmaster.a.test. 2026010101 3600 600 86400 60")},
			want:  []string{"ns1.a.test hostmaster.a.test 2026010101"},
		},
		{
			name:  "CNAME ignored for an address query, kept for CNAME",
			qtype: dns.TypeCNAME,
			rrs:   []dns.RR{rr("alias.test. 60 IN CNAME target.test."), rr("alias.test. 60 IN A 192.0.2.1")},
			want:  []string{"target.test"},
		},
		{
			name:  "duplicates collapse, other types skipped",
			qtype: dns.TypeA,
			rrs: []dns.RR{rr("a.test. 60 IN A 192.0.2.1"), rr("a.test. 60 IN A 192.0.2.1"),
				rr("a.test. 60 IN TXT \"unrelated\"")},
			want: []string{"192.0.2.1"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := render(tc.qtype, tc.rrs); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("render = %q, want %q", got, tc.want)
			}
		})
	}
}
