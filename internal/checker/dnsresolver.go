// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package checker

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

// DefaultPublicDNSResolver is the default value of DNS_PUBLIC_RESOLVER
// (ADR 0049): Cloudflare and Google DoH first, with 1.1.1.1 and 8.8.8.8 as
// UDP/TCP fallbacks. Set DNS_PUBLIC_RESOLVER=off to disable.
const DefaultPublicDNSResolver = "https://cloudflare-dns.com/dns-query,https://dns.google/dns-query,1.1.1.1,8.8.8.8"

// Transports of DNS checks (ADR 0049).
const (
	DNSOverUDP   = "udp"
	DNSOverTCP   = "tcp"
	DNSOverTLS   = "dot" // RFC 7858
	DNSOverHTTPS = "doh" // RFC 8484
)

// DNSResolver is a DNS server and how to reach it.
type DNSResolver struct {
	Transport string
	// Address is host:port, or the URL for DNSOverHTTPS.
	Address string
}

// NewDNSResolver checks the address for the transport and adds the default
// port. Plain DNS needs an IP address. The encrypted transports also accept a
// name, because the certificate has to match it.
func NewDNSResolver(transport, address string) (DNSResolver, error) {
	r := DNSResolver{Transport: transport, Address: address}
	switch transport {
	case DNSOverUDP, DNSOverTCP:
		ap, err := netip.ParseAddrPort(address)
		if err != nil {
			ip, err := netip.ParseAddr(address)
			if err != nil {
				return DNSResolver{}, errors.New("resolver must be an IP address with optional port")
			}
			ap = netip.AddrPortFrom(ip, 53)
		}
		r.Address = ap.String()
	case DNSOverTLS:
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			host, port = strings.TrimSuffix(strings.TrimPrefix(address, "["), "]"), "853"
		}
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return DNSResolver{}, errors.New("resolver has an invalid port")
		}
		r.Address = net.JoinHostPort(host, port)
	case DNSOverHTTPS:
		u, err := url.Parse(address)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
			return DNSResolver{}, errors.New("resolver must be an https URL without credentials, e.g. https://dns.example.com/dns-query")
		}
	default:
		return DNSResolver{}, fmt.Errorf("unknown DNS transport %q", transport)
	}
	if err := ValidateHost(r.Host(), nil); err != nil {
		return DNSResolver{}, fmt.Errorf("resolver: %w", err)
	}
	return r, nil
}

// Host returns the host that is contacted, without brackets.
func (r DNSResolver) Host() string {
	if r.Transport == DNSOverHTTPS {
		if u, err := url.Parse(r.Address); err == nil {
			return u.Hostname()
		}
		return ""
	}
	host, _, err := net.SplitHostPort(r.Address)
	if err != nil {
		return ""
	}
	return host
}

// String formats the resolver in the DNS_PUBLIC_RESOLVER syntax.
func (r DNSResolver) String() string {
	switch r.Transport {
	case DNSOverHTTPS:
		return r.Address
	case DNSOverTLS:
		return "tls://" + r.Address
	case DNSOverTCP:
		return "tcp://" + r.Address
	default:
		return r.Address
	}
}

// ParsePublicDNSResolvers reads DNS_PUBLIC_RESOLVER: a comma-separated list of
// IP addresses or of udp://, tcp://, tls:// and https:// URLs, or "off" to
// disable public fallback resolvers. Addresses in blocked ranges are refused,
// because the resolvers are used only while SSRF protection is on.
func ParsePublicDNSResolvers(s string) ([]DNSResolver, error) {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" || strings.EqualFold(trimmed, "off") {
		return nil, nil
	}
	var out []DNSResolver
	for part := range strings.SplitSeq(trimmed, ",") {
		if part = strings.TrimSpace(part); part == "" {
			continue
		}
		transport, address := DNSOverUDP, part
		if scheme, rest, ok := strings.Cut(part, "://"); ok {
			switch scheme {
			case "udp":
				address = rest
			case "tcp":
				transport, address = DNSOverTCP, rest
			case "tls":
				transport, address = DNSOverTLS, rest
			case "https":
				transport = DNSOverHTTPS
			default:
				return nil, fmt.Errorf("unknown scheme %q; use udp, tcp, tls or https", scheme)
			}
		}
		r, err := NewDNSResolver(transport, address)
		if err != nil {
			return nil, err
		}
		if err := ValidateHost(r.Host(), BlockPrivate{}); err != nil {
			return nil, fmt.Errorf("the resolver must be public: %w", err)
		}
		out = append(out, r)
	}
	if len(out) == 0 {
		return nil, errors.New(`at least one resolver is required, or "off" to disable`)
	}
	return out, nil
}

// SSRFReporter is implemented by address policies that can be in place while
// SSRF protection is off, such as the policy of a probe.
type SSRFReporter interface {
	SSRFActive() bool
}

// SSRFActive reports whether SSRF protection applies to connections of d.
func SSRFActive(d *Dialer) bool {
	if d == nil || d.Policy == nil {
		return false
	}
	if r, ok := d.Policy.(SSRFReporter); ok {
		return r.SSRFActive()
	}
	return true
}

// PublicResolverUser is implemented by checkers that may need a public DNS
// resolver while SSRF protection is on (ADR 0049).
type PublicResolverUser interface {
	// NeedsPublicResolver reports whether cfg depends on DNS_PUBLIC_RESOLVER.
	NeedsPublicResolver(cfg []byte) bool
}
