// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

// Package dnscheck implements the DNS monitor type (FA-CHK-40/41).
package dnscheck

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/miekg/dns"

	"github.com/joinsider/pulsequorum/internal/checker"
)

// Type is the monitor type key.
const Type = "dns"

// Capability is the node capability of binaries that support DNS over TLS and
// DNS over HTTPS (ADR 0049). Older ones reject the configuration.
const Capability = "dns-dot-doh"

// Config is the DNS monitor configuration.
type Config struct {
	Hostname   string `json:"hostname"`
	RecordType string `json:"recordType,omitempty"`
	// Resolver is "ip" or "ip:port", for dot also a host name, for doh an https
	// URL; empty uses the resolver of the node.
	Resolver string   `json:"resolver,omitempty"`
	Expected []string `json:"expected,omitempty"`
	// MatchMode "contains" (default): every expected value is present;
	// "equals": the answer set equals the expected set (order-insensitive).
	MatchMode string `json:"matchMode,omitempty"`
	Transport string `json:"transport,omitempty"` // udp (default) | tcp | dot | doh
}

var recordTypes = map[string]uint16{
	"A": dns.TypeA, "AAAA": dns.TypeAAAA, "CNAME": dns.TypeCNAME, "MX": dns.TypeMX, "TXT": dns.TypeTXT,
	"NS": dns.TypeNS, "SOA": dns.TypeSOA, "SRV": dns.TypeSRV, "CAA": dns.TypeCAA,
}

const schemaJSON = `{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "title": "DNS",
  "type": "object",
  "additionalProperties": false,
  "required": ["hostname"],
  "properties": {
    "hostname": {"type": "string", "minLength": 1, "maxLength": 253},
    "recordType": {"type": "string", "enum": ["A", "AAAA", "CNAME", "MX", "TXT", "NS", "SOA", "SRV", "CAA"], "default": "A"},
    "resolver": {"type": "string", "maxLength": 2048, "description": "IP or IP:port; host name or IP for dot; https URL for doh; empty = resolver of the node"},
    "expected": {"type": "array", "items": {"type": "string", "maxLength": 1024}, "maxItems": 50},
    "matchMode": {"type": "string", "enum": ["contains", "equals"], "default": "contains"},
    "transport": {"type": "string", "enum": ["udp", "tcp", "dot", "doh"], "default": "udp"}
  }
}`

// Checker runs DNS checks.
type Checker struct {
	// SystemResolvers overrides /etc/resolv.conf (tests only).
	SystemResolvers []string
	// RootCAs overrides the system trust store (tests only).
	RootCAs *x509.CertPool
	// publicDialer reaches the public resolvers (tests only).
	publicDialer *checker.Dialer
}

var (
	_ checker.Checker                   = (*Checker)(nil)
	_ checker.TargetLister              = (*Checker)(nil)
	_ checker.ClusterCapabilityRequirer = (*Checker)(nil)
	_ checker.PublicResolverUser        = (*Checker)(nil)
)

func init() { checker.Default.Register(&Checker{}) }

// Type implements checker.Checker.
func (*Checker) Type() string { return Type }

// Name implements checker.Checker.
func (*Checker) Name() string { return "DNS" }

// ConfigSchema implements checker.Checker.
func (*Checker) ConfigSchema() json.RawMessage { return json.RawMessage(schemaJSON) }

var hostnameRE = regexp.MustCompile(`^(?i)[a-z0-9_*]([a-z0-9_-]{0,62})(\.[a-z0-9_]([a-z0-9_-]{0,62}))*\.?$`)

const resolverField = "/resolver"

// Validate implements checker.Checker.
func (*Checker) Validate(raw json.RawMessage) error {
	cfg, err := parse(raw)
	if err != nil {
		return err
	}
	var fields []checker.FieldError
	if !hostnameRE.MatchString(cfg.Hostname) {
		fields = append(fields, checker.FieldError{Field: "/hostname", Message: "not a valid host name"})
	}
	switch {
	case cfg.Resolver != "":
		if _, err := checker.NewDNSResolver(cfg.Transport, cfg.Resolver); err != nil {
			fields = append(fields, checker.FieldError{Field: resolverField, Message: err.Error()})
		}
	case cfg.Transport == checker.DNSOverTLS || cfg.Transport == checker.DNSOverHTTPS:
		fields = append(fields, checker.FieldError{Field: resolverField, Message: "required for transport " + cfg.Transport})
	}
	if cfg.MatchMode == "equals" && len(cfg.Expected) == 0 {
		fields = append(fields, checker.FieldError{Field: "/expected", Message: "required for matchMode equals"})
	}
	if len(fields) > 0 {
		return &checker.ValidationError{Fields: fields}
	}
	return nil
}

// Targets implements checker.TargetLister. Only a configured resolver is a
// destination; the queried hostname is only looked up and is not checked
// (ADR 0030). The address is not validated here: ValidateHost does that, so
// a non-canonical notation gets its own message.
func (*Checker) Targets(raw json.RawMessage) ([]checker.Target, error) {
	cfg, err := parse(raw)
	if err != nil {
		return nil, err
	}
	if cfg.Resolver == "" {
		return nil, nil
	}
	return []checker.Target{{Field: resolverField, Host: resolverHost(cfg.Transport, cfg.Resolver)}}, nil
}

// resolverHost returns the host part of a resolver without checking it.
func resolverHost(transport, s string) string {
	if transport == checker.DNSOverHTTPS {
		return checker.DNSResolver{Transport: transport, Address: s}.Host()
	}
	if host, _, err := net.SplitHostPort(s); err == nil {
		return host
	}
	return strings.TrimSuffix(strings.TrimPrefix(s, "["), "]")
}

// RequiredClusterCapabilities implements checker.ClusterCapabilityRequirer.
func (*Checker) RequiredClusterCapabilities(raw json.RawMessage) []string {
	cfg, err := parse(raw)
	if err != nil || (cfg.Transport != checker.DNSOverTLS && cfg.Transport != checker.DNSOverHTTPS) {
		return nil
	}
	return []string{Capability}
}

func parse(raw json.RawMessage) (*Config, error) {
	var c Config
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("decode configuration: %w", err)
	}
	if c.RecordType == "" {
		c.RecordType = "A"
	}
	if c.Transport == "" {
		c.Transport = "udp"
	}
	return &c, nil
}

// Check implements checker.Checker.
func (c *Checker) Check(ctx context.Context, env *checker.Env, raw json.RawMessage) checker.Result {
	start := time.Now()
	cfg, err := parse(raw)
	if err != nil {
		return checker.Result{Status: checker.StatusDown, Message: err.Error(), ErrorClass: checker.ClassInternal}
	}
	qtype, ok := recordTypes[cfg.RecordType]
	if !ok {
		return checker.Result{Status: checker.StatusDown, Message: "unsupported record type " + cfg.RecordType, ErrorClass: checker.ClassInternal}
	}

	use, err := c.resolvers(cfg, env)
	if err != nil {
		return checker.Down(err, 0, nil)
	}

	msg := new(dns.Msg)
	msg.SetQuestion(dns.Fqdn(cfg.Hostname), qtype)
	msg.RecursionDesired = true
	msg.AuthenticatedData = true // ask the resolver to report DNSSEC validation (AD bit)
	msg.SetEdns0(1232, false)

	details := map[string]any{}
	var resp *dns.Msg
	for i, server := range use.servers {
		if ctx.Err() != nil {
			if err == nil {
				err = ctx.Err()
			}
			break
		}
		details["resolver"] = server.Address
		if use.label != "" {
			details["resolver"] = use.label
		}
		resp, err = c.ask(ctx, use.dialer, server, msg, len(use.servers)-i, details)
		if err == nil {
			break
		}
	}
	latency := int(time.Since(start).Milliseconds())
	if err != nil {
		res := checker.Down(err, latency, details)
		if use.label != "" {
			// Network errors name the resolver's and the node's addresses.
			res.Message = use.label + " resolver failed (" + string(res.ErrorClass) + ")"
		}
		return res
	}

	details["rcode"] = dns.RcodeToString[resp.Rcode]
	details["authenticatedData"] = resp.AuthenticatedData
	if resp.Rcode != dns.RcodeSuccess {
		return checker.Result{Status: checker.StatusDown, LatencyMs: latency, ErrorClass: checker.ClassDNS,
			Message: fmt.Sprintf("%s for %s %s", dns.RcodeToString[resp.Rcode], cfg.RecordType, cfg.Hostname), Details: details}
	}

	// With SSRF protection on, an answer in a blocked range fails the check
	// and is not shown: otherwise a tenant could map internal names of the
	// operator through the system resolver (ADR 0030, FA-SEC-SSRF).
	if reason, blocked := blockedAnswer(env.Dialer, resp.Answer); blocked {
		delete(details, "authenticatedData")
		return checker.Result{Status: checker.StatusDown, LatencyMs: latency, ErrorClass: checker.ClassSSRFBlocked,
			Message: "answer in a blocked range: " + reason, Details: details}
	}

	answers := render(qtype, resp.Answer)
	stored, trimmed := boundedAnswers(answers)
	details["answers"] = stored
	if trimmed {
		details["answersTruncated"] = true
	}
	if len(answers) == 0 {
		return checker.Result{Status: checker.StatusDown, LatencyMs: latency, ErrorClass: checker.ClassDNS,
			Message: fmt.Sprintf("no %s records for %s", cfg.RecordType, cfg.Hostname), Details: details}
	}
	if err := match(qtype, cfg, answers); err != nil {
		return checker.Down(err, latency, details)
	}
	return checker.Result{Status: checker.StatusUp, LatencyMs: latency, Message: checker.SanitizeMessage(summarize(answers)), Details: details}
}

// ask queries one server. remaining bounds the time when further servers follow,
// so earlier slow servers do not starve later fallbacks.
func (c *Checker) ask(ctx context.Context, dialer *checker.Dialer, server checker.DNSResolver, msg *dns.Msg, remaining int, details map[string]any) (*dns.Msg, error) {
	if remaining > 1 {
		budget := failoverTimeout
		if deadline, ok := ctx.Deadline(); ok {
			if share := time.Until(deadline) / time.Duration(remaining); share > 0 && share < budget {
				budget = share
			}
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, budget)
		defer cancel()
	}
	resp, err := c.exchange(ctx, dialer, server, msg)
	if err == nil && resp.Truncated && server.Transport == checker.DNSOverUDP {
		// Large answers are cut off over UDP; repeat over TCP (FA-CHK-41).
		details["truncatedRetry"] = true
		server.Transport = checker.DNSOverTCP
		resp, err = c.exchange(ctx, dialer, server, msg)
	}
	return resp, err
}

const (
	maxAnswerEntryBytes  = 512
	maxAnswerEntries     = 64
	maxAnswersTotalBytes = 10 << 10
)

func boundedAnswers(answers []string) ([]string, bool) {
	if len(answers) == 0 {
		return nil, false
	}
	out := make([]string, 0, min(len(answers), maxAnswerEntries))
	total := 0
	trimmed := false
	for _, a := range answers {
		if len(out) >= maxAnswerEntries {
			trimmed = true
			break
		}
		entry := checker.SanitizeString(a, maxAnswerEntryBytes)
		if len(entry) != len(a) {
			trimmed = true
		}
		if total+len(entry) > maxAnswersTotalBytes {
			trimmed = true
			break
		}
		out = append(out, entry)
		total += len(entry)
	}
	return out, trimmed
}

// summarize lists up to five answers for the result message.
func summarize(answers []string) string {
	const shown = 5
	if len(answers) <= shown {
		return strings.Join(answers, ", ")
	}
	return fmt.Sprintf("%s (+%d more)", strings.Join(answers[:shown], ", "), len(answers)-shown)
}

// blockedAnswer reports whether an A or AAAA record of the answer section is
// denied by the dialer's address policy, and the reason without the address.
// All address records count, not only those of the queried type, because a
// CNAME query can carry the target's addresses as well.
func blockedAnswer(d *checker.Dialer, rrs []dns.RR) (string, bool) {
	for _, rr := range rrs {
		var ip net.IP
		switch r := rr.(type) {
		case *dns.A:
			ip = r.A
		case *dns.AAAA:
			ip = r.AAAA
		default:
			continue
		}
		addr, ok := netip.AddrFromSlice(ip)
		if !ok {
			return "invalid address", true
		}
		var berr *checker.BlockedError
		if err := d.Allow(addr); errors.As(err, &berr) {
			return berr.Reason, true
		} else if err != nil {
			return "address rejected", true
		}
	}
	return "", false
}

// resolvers is the choice of the servers to ask and the dialer to use.
type resolvers struct {
	servers []checker.DNSResolver
	dialer  *checker.Dialer
	// label replaces the address in results; empty shows it.
	label string
}

// needsPublicResolver reports whether the check must not use the system
// resolver while SSRF protection is on. Answers with addresses are filtered
// (blockedAnswer), but other records can describe the operator's network, too
// (ADR 0049, audit #111).
func needsPublicResolver(cfg *Config) bool {
	return cfg.Resolver == "" && cfg.RecordType != "A" && cfg.RecordType != "AAAA"
}

// NeedsPublicResolver implements checker.PublicResolverUser.
func (*Checker) NeedsPublicResolver(raw []byte) bool {
	cfg, err := parse(raw)
	return err == nil && needsPublicResolver(cfg)
}

// resolvers selects the servers. A resolver set in the monitor is tenant input
// and goes through the policy of the node. The public resolvers of the operator
// must be public whatever that policy is. The system resolver is often private
// (e.g. 127.0.0.11 in Docker) and is contacted without a policy.
func (c *Checker) resolvers(cfg *Config, env *checker.Env) (resolvers, error) {
	if cfg.Resolver != "" {
		r, err := checker.NewDNSResolver(cfg.Transport, cfg.Resolver)
		if err != nil {
			return resolvers{}, err
		}
		return resolvers{servers: []checker.DNSResolver{r}, dialer: env.Dialer}, nil
	}
	if cfg.Transport != checker.DNSOverUDP && cfg.Transport != checker.DNSOverTCP {
		return resolvers{}, errors.New("transport " + cfg.Transport + " needs a resolver")
	}
	if checker.SSRFActive(env.Dialer) && needsPublicResolver(cfg) {
		return c.publicResolvers(cfg, env)
	}
	return c.systemResolvers(cfg, env)
}

func (c *Checker) publicResolvers(cfg *Config, env *checker.Env) (resolvers, error) {
	if len(env.DNSPublicResolvers) == 0 {
		return resolvers{}, errNoPublicResolver
	}
	out := resolvers{servers: slices.Clone(env.DNSPublicResolvers), dialer: &checker.Dialer{Policy: checker.BlockPrivate{}}, label: "public"}
	if c.publicDialer != nil {
		out.dialer = c.publicDialer
	}
	for i := range out.servers {
		if out.servers[i].Transport == checker.DNSOverUDP {
			out.servers[i].Transport = cfg.Transport
		}
	}
	return out, nil
}

func (c *Checker) systemResolvers(cfg *Config, env *checker.Env) (resolvers, error) {
	out := resolvers{dialer: &checker.Dialer{}}
	// With an address policy, tenants only learn that it was used.
	if env.Dialer != nil && env.Dialer.Policy != nil {
		out.label = "system"
	}
	addrs := c.SystemResolvers
	if len(addrs) == 0 {
		conf, err := dns.ClientConfigFromFile("/etc/resolv.conf")
		if err != nil || len(conf.Servers) == 0 {
			return resolvers{}, fmt.Errorf("no system resolver configured: %w", errors.Join(err, errors.New("empty /etc/resolv.conf")))
		}
		for _, s := range conf.Servers {
			addrs = append(addrs, net.JoinHostPort(s, conf.Port))
		}
	}
	for _, a := range addrs {
		out.servers = append(out.servers, checker.DNSResolver{Transport: cfg.Transport, Address: a})
	}
	return out, nil
}

// render turns the answers of the queried type into comparable strings.
func render(qtype uint16, rrs []dns.RR) []string {
	var out []string
	for _, rr := range rrs {
		if rr.Header().Rrtype != qtype {
			continue // e.g. CNAME records in an A answer
		}
		var v string
		switch r := rr.(type) {
		case *dns.A:
			v = r.A.String()
		case *dns.AAAA:
			v = r.AAAA.String()
		case *dns.CNAME:
			v = r.Target
		case *dns.NS:
			v = r.Ns
		case *dns.MX:
			v = fmt.Sprintf("%d %s", r.Preference, r.Mx)
		case *dns.TXT:
			v = strings.Join(r.Txt, "")
		case *dns.SRV:
			v = fmt.Sprintf("%d %d %d %s", r.Priority, r.Weight, r.Port, r.Target)
		case *dns.SOA:
			v = fmt.Sprintf("%s %s %d", r.Ns, r.Mbox, r.Serial)
		case *dns.CAA:
			v = fmt.Sprintf("%d %s %s", r.Flag, r.Tag, r.Value)
		default:
			continue
		}
		v = strings.ToValidUTF8(v, "\uFFFD")
		out = append(out, normalize(qtype, v))
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// normalize makes names case-insensitive and strips trailing dots; TXT and CAA
// values are compared exactly.
func normalize(qtype uint16, v string) string {
	v = strings.TrimSpace(v)
	switch qtype {
	case dns.TypeTXT, dns.TypeCAA:
		return v
	case dns.TypeAAAA:
		if ip, err := netip.ParseAddr(v); err == nil {
			return ip.String()
		}
	}
	fields := strings.Fields(strings.ToLower(v))
	for i, f := range fields {
		fields[i] = strings.TrimSuffix(f, ".")
	}
	return strings.Join(fields, " ")
}

func match(qtype uint16, cfg *Config, answers []string) error {
	if len(cfg.Expected) == 0 {
		return nil
	}
	expected := make([]string, 0, len(cfg.Expected))
	for _, e := range cfg.Expected {
		expected = append(expected, normalize(qtype, e))
	}
	slices.Sort(expected)
	expected = slices.Compact(expected)

	var missing []string
	for _, e := range expected {
		if !slices.Contains(answers, e) {
			missing = append(missing, e)
		}
	}
	if len(missing) > 0 {
		return &checker.AssertionError{Msg: fmt.Sprintf("expected %s not in answer [%s]", strings.Join(missing, ", "), strings.Join(answers, ", "))}
	}
	if cfg.MatchMode == "equals" && len(answers) != len(expected) {
		return &checker.AssertionError{Msg: fmt.Sprintf("answer [%s] has additional records", strings.Join(answers, ", "))}
	}
	return nil
}
