// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package ratelimit

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
)

func TestClientIP(t *testing.T) {
	t.Parallel()
	trusted := []netip.Prefix{
		netip.MustParsePrefix("127.0.0.1/32"),
		netip.MustParsePrefix("10.0.0.0/8"),
	}

	reqWith := func(remote string, xff ...string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
		r.RemoteAddr = remote
		for _, v := range xff {
			r.Header.Add("X-Forwarded-For", v)
		}
		return r
	}

	tests := []struct {
		name    string
		remote  string
		xff     []string
		trusted []netip.Prefix
		want    string
	}{
		{
			name:    "untrusted peer ignores XFF",
			remote:  "198.51.100.10:5432",
			xff:     []string{"203.0.113.1"},
			trusted: trusted,
			want:    "198.51.100.10",
		},
		{
			name:    "trusted peer walks XFF right to left skipping trusted proxies",
			remote:  "127.0.0.1:1234",
			xff:     []string{"1.1.1.1, 203.0.113.9", "10.2.3.4"},
			trusted: trusted,
			want:    "203.0.113.9",
		},
		{
			name:    "malformed XFF stops safely at last valid IP",
			remote:  "127.0.0.1:1234",
			xff:     []string{"garbage, 10.2.3.4"},
			trusted: trusted,
			want:    "10.2.3.4",
		},
		{
			name:    "IPv6 masked to /64",
			remote:  "[2001:db8:1:2:aaaa:bbbb:cccc:dddd]:443",
			trusted: nil,
			want:    "2001:db8:1:2::/64",
		},
		{
			name:    "IPv6 in XFF masked to /64",
			remote:  "127.0.0.1:443",
			xff:     []string{"2001:db8:abcd:ef01::99"},
			trusted: trusted,
			want:    "2001:db8:abcd:ef01::/64",
		},
		{
			name:    "IPv4-mapped IPv6 unmapped",
			remote:  "[::ffff:198.51.100.7]:443",
			trusted: nil,
			want:    "198.51.100.7",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := ClientIP(reqWith(tt.remote, tt.xff...), tt.trusted); got != tt.want {
				t.Errorf("ClientIP = %q, want %q", got, tt.want)
			}
		})
	}
}
