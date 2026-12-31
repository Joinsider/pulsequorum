// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package ratelimit

import (
	"net/http"
	"net/netip"
	"testing"
)

func TestClientIPAndNormalizeCoverage(t *testing.T) {
	t.Parallel()

	req := &http.Request{RemoteAddr: "not-an-ip", Header: http.Header{}}
	if got := ClientIP(req, nil); got != "not-an-ip" {
		t.Fatalf("unparseable peer = %q", got)
	}

	reqNoPort := &http.Request{
		RemoteAddr: "127.0.0.1",
		Header:     http.Header{"X-Forwarded-For": {"203.0.113.5"}},
	}
	trusted := []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}
	if got := ClientIP(reqNoPort, trusted); got != "203.0.113.5" {
		t.Fatalf("trusted peer without port = %q", got)
	}

	if got := NormalizeIPKey(netip.Addr{}); got != "" {
		t.Fatalf("invalid addr = %q", got)
	}
	if got := NormalizeIPKeyString("[2001:db8:1:2:3::9]:443"); got != "2001:db8:1:2::/64" {
		t.Fatalf("ipv6 with port = %q", got)
	}
	if got := NormalizeIPKeyString("198.51.100.7:8080"); got != "198.51.100.7" {
		t.Fatalf("ipv4 with port = %q", got)
	}
	if got := NormalizeIPKeyString("invalid-host"); got != "invalid-host" {
		t.Fatalf("invalid host = %q", got)
	}
}
