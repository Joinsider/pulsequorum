// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package checker

import (
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"testing"
)

func TestDownRedactsSensitiveAddresses(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		err        error
		details    map[string]any
		forbidden  []string
		wantSubstr string
		stripIP    bool
	}{
		{
			name:       "blocked error omits IP and strips resolvedIp",
			err:        &BlockedError{Addr: netip.MustParseAddr("10.20.30.40"), Reason: "private"},
			details:    map[string]any{"resolvedIp": "10.20.30.40"},
			forbidden:  []string{"10.20.30.40"},
			wantSubstr: "blocked by SSRF protection (private)",
			stripIP:    true,
		},
		{
			name:       "url error wrapping op error wrapping blocked error",
			err:        &url.Error{Op: "Get", URL: "http://secret.internal/path", Err: &net.OpError{Op: "dial", Net: "tcp", Err: &BlockedError{Addr: netip.MustParseAddr("169.254.169.254"), Reason: "link-local / cloud metadata"}}},
			details:    map[string]any{"resolvedIp": "169.254.169.254"},
			forbidden:  []string{"169.254.169.254", "secret.internal"},
			wantSubstr: "dial: blocked by SSRF protection",
			stripIP:    true,
		},
		{
			name: "op error omits local source and remote addr",
			err: &net.OpError{
				Op:     "read",
				Net:    "tcp",
				Source: &net.TCPAddr{IP: net.ParseIP("192.0.2.10"), Port: 54321},
				Addr:   &net.TCPAddr{IP: net.ParseIP("198.51.100.20"), Port: 443},
				Err:    syscall.ECONNRESET,
			},
			forbidden:  []string{"192.0.2.10", "54321", "198.51.100.20"},
			wantSubstr: "read:",
		},
		{
			name: "dns error omits system resolver address",
			err: &net.DNSError{
				Err:        "no such host",
				Name:       "missing.example",
				Server:     "10.96.0.10:53",
				IsNotFound: true,
			},
			forbidden:  []string{"10.96.0.10"},
			wantSubstr: "lookup missing.example: no such host",
		},
		{
			name: "dns error omits socket-level addresses in Err",
			err: &net.DNSError{
				Err:       "read udp 10.0.0.5:49152->10.96.0.10:53: i/o timeout",
				Name:      "slow.example",
				Server:    "10.96.0.10:53",
				IsTimeout: true,
			},
			forbidden:  []string{"10.0.0.5", "49152", "10.96.0.10"},
			wantSubstr: "lookup slow.example: dns lookup timed out",
		},
		{
			name: "dns error omits dial resolver address in Err",
			err: &net.DNSError{
				Err:  "dial udp 10.96.0.10:53: connect: connection refused",
				Name: "refused.example",
			},
			forbidden:  []string{"10.96.0.10"},
			wantSubstr: "lookup refused.example: dns lookup failed",
		},
		{
			name: "outer wrapper message is preserved while inner op error is redacted",
			err: &TLSError{Err: fmt.Errorf("server requested a client certificate, but none is configured (%w)", &net.OpError{
				Op:     "remote error",
				Source: &net.TCPAddr{IP: net.ParseIP("192.0.2.10"), Port: 54321},
				Addr:   &net.TCPAddr{IP: net.ParseIP("198.51.100.20"), Port: 443},
				Err:    syscall.ECONNRESET,
			})},
			forbidden:  []string{"192.0.2.10", "54321", "198.51.100.20"},
			wantSubstr: "none is configured",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			res := Down(tt.err, 5, tt.details)
			for _, bad := range tt.forbidden {
				if strings.Contains(res.Message, bad) {
					t.Errorf("message %q leaked %q", res.Message, bad)
				}
			}
			if !strings.Contains(res.Message, tt.wantSubstr) {
				t.Errorf("message %q missing %q", res.Message, tt.wantSubstr)
			}
			if tt.stripIP {
				if _, ok := res.Details["resolvedIp"]; ok {
					t.Errorf("details still contain resolvedIp: %v", res.Details)
				}
			}
		})
	}
}
