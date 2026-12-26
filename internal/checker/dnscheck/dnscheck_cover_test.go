// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package dnscheck

import (
	"encoding/json"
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
		got, err := resolverAddr(tc.in)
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

// TestServersChoice: a resolver of the monitor is used with the SSRF-checked
// dialer, a configured system resolver without it; a broken monitor resolver
// is refused before anything is contacted.
func TestServersChoice(t *testing.T) {
	env := &checker.Env{Dialer: &checker.Dialer{Policy: checker.BlockPrivate{}}}

	c := &Checker{}
	servers, dialer, err := c.servers(&Config{Resolver: "192.0.2.53"}, env)
	if err != nil || len(servers) != 1 || servers[0] != "192.0.2.53:53" || dialer != env.Dialer {
		t.Errorf("monitor resolver: servers %v, dialer %p, err %v", servers, dialer, err)
	}
	if _, _, err := c.servers(&Config{Resolver: "dns.google"}, env); err == nil {
		t.Error("a host name as resolver was accepted")
	}

	sys := &Checker{SystemResolvers: []string{"127.0.0.1:5300"}}
	servers, dialer, err = sys.servers(&Config{}, env)
	if err != nil || len(servers) != 1 || servers[0] != "127.0.0.1:5300" || dialer == env.Dialer || dialer.Policy != nil {
		t.Errorf("system resolver: servers %v, policy %v, err %v", servers, dialer, err)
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
