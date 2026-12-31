// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package ratelimit

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// ClientIP returns a normalized rate-limit key for the client IP of r.
// X-Forwarded-For headers are consulted right-to-left only when the TCP peer
// matches one of the trusted proxy prefixes. IPv6 addresses are masked to /64
// so a single /64 allocation cannot bypass per-IP limits.
func ClientIP(r *http.Request, trusted []netip.Prefix) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	peer, ok := parseNormalizedAddr(host)
	if !ok {
		return host
	}
	selected := peer
	if isTrusted(peer, trusted) {
		selected = resolveForwardedIP(peer, forwardedHops(r), trusted)
	}
	return NormalizeIPKey(selected)
}

func forwardedHops(r *http.Request) []string {
	var hops []string
	for _, hdr := range r.Header.Values("X-Forwarded-For") {
		for _, part := range strings.Split(hdr, ",") {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				hops = append(hops, trimmed)
			}
		}
	}
	return hops
}

func resolveForwardedIP(peer netip.Addr, hops []string, trusted []netip.Prefix) netip.Addr {
	selected := peer
	for i := len(hops) - 1; i >= 0; i-- {
		addr, valid := parseNormalizedAddr(hops[i])
		if !valid {
			break
		}
		selected = addr
		if !isTrusted(addr, trusted) {
			break
		}
	}
	return selected
}

// NormalizeIPKey returns the rate-limit key for ip: IPv4 verbatim (after
// unmapping IPv4-mapped IPv6), IPv6 masked to /64.
func NormalizeIPKey(ip netip.Addr) string {
	if !ip.IsValid() {
		return ""
	}
	ip = ip.Unmap().WithZone("")
	if ip.Is6() {
		return netip.PrefixFrom(ip, 64).Masked().String()
	}
	return ip.String()
}

// NormalizeIPKeyString parses raw (stripping an optional port) and normalizes
// IPv6 addresses to /64. Unparsable values are returned unchanged.
func NormalizeIPKeyString(raw string) string {
	host := raw
	if h, _, err := net.SplitHostPort(raw); err == nil {
		host = h
	}
	ip, ok := parseNormalizedAddr(host)
	if !ok {
		return raw
	}
	return NormalizeIPKey(ip)
}

func parseNormalizedAddr(raw string) (netip.Addr, bool) {
	ip, err := netip.ParseAddr(strings.TrimSpace(raw))
	if err != nil {
		return netip.Addr{}, false
	}
	return ip.Unmap().WithZone(""), true
}

func isTrusted(ip netip.Addr, trusted []netip.Prefix) bool {
	for _, p := range trusted {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}
