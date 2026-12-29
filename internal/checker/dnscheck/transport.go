// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package dnscheck

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/miekg/dns"

	"github.com/joinsider/pulsequorum/internal/checker"
)

const (
	dohContentType = "application/dns-message"
	// maxDoHBytes is the largest possible DNS message.
	maxDoHBytes = 64 << 10
	// failoverTimeout bounds one resolver while there is another one to try.
	failoverTimeout = 3 * time.Second
)

// exchange sends msg to server. Every transport connects through dialer, so the
// address policy applies to all of them.
func (c *Checker) exchange(ctx context.Context, dialer *checker.Dialer, server checker.DNSResolver, msg *dns.Msg) (*dns.Msg, error) {
	switch server.Transport {
	case checker.DNSOverHTTPS:
		return c.exchangeHTTPS(ctx, dialer, server.Address, msg)
	case checker.DNSOverTLS:
		return c.exchangeTLS(ctx, dialer, server, msg)
	}
	conn, err := dialer.DialContext(ctx, server.Transport, server.Address)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close() }()
	return query(ctx, &dns.Client{Net: server.Transport}, &dns.Conn{Conn: conn, UDPSize: 1232}, server, msg)
}

func query(ctx context.Context, client *dns.Client, conn *dns.Conn, server checker.DNSResolver, msg *dns.Msg) (*dns.Msg, error) {
	resp, _, err := client.ExchangeWithConnContext(ctx, msg, conn)
	if err != nil {
		return nil, fmt.Errorf("query %s over %s: %w", server.Address, server.Transport, err)
	}
	return resp, nil
}

func (c *Checker) tlsConfig(host string) *tls.Config {
	return &tls.Config{ServerName: strings.TrimSuffix(host, "."), MinVersion: tls.VersionTLS12, RootCAs: c.RootCAs}
}

func (c *Checker) exchangeTLS(ctx context.Context, dialer *checker.Dialer, server checker.DNSResolver, msg *dns.Msg) (*dns.Msg, error) {
	raw, err := dialer.DialContext(ctx, "tcp", server.Address)
	if err != nil {
		return nil, err
	}
	defer func() { _ = raw.Close() }()
	conn := tls.Client(raw, c.tlsConfig(server.Host()))
	if err := conn.HandshakeContext(ctx); err != nil {
		return nil, fmt.Errorf("TLS handshake with %s: %w", server.Address, err)
	}
	return query(ctx, &dns.Client{Net: "tcp-tls"}, &dns.Conn{Conn: conn}, server, msg)
}

func (c *Checker) exchangeHTTPS(ctx context.Context, dialer *checker.Dialer, url string, msg *dns.Msg) (*dns.Msg, error) {
	q := msg.Copy()
	q.Id = 0 // RFC 8484, section 4.1
	body, err := q.Pack()
	if err != nil {
		return nil, fmt.Errorf("pack query: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Content-Type", dohContentType)
	req.Header.Set("Accept", dohContentType)
	transport := &http.Transport{
		Proxy:                  nil, // ignore HTTP_PROXY & co. (FA-CHK-13)
		DialContext:            dialer.DialContext,
		TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: c.RootCAs},
		DisableKeepAlives:      true,
		ForceAttemptHTTP2:      true,
		MaxResponseHeaderBytes: 64 << 10,
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK { // also a redirect, which is not followed
		return nil, &checker.StatusCodeError{Code: resp.StatusCode, Expected: "200"}
	}
	if mt, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type")); err != nil || mt != dohContentType {
		return nil, &checker.AssertionError{Msg: "the resolver did not answer with " + dohContentType}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxDoHBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read answer: %w", err)
	}
	if len(raw) > maxDoHBytes {
		return nil, &checker.AssertionError{Msg: "the answer of the resolver is too large"}
	}
	out := new(dns.Msg)
	if err := out.Unpack(raw); err != nil || !out.Response {
		return nil, &checker.AssertionError{Msg: "the resolver sent an invalid DNS message"}
	}
	return out, nil
}

// errNoPublicResolver is the result of a check that would need the system
// resolver while SSRF protection is on.
var errNoPublicResolver = errors.New("SSRF protection is on: set a public resolver in the monitor, or DNS_PUBLIC_RESOLVER on the node")
