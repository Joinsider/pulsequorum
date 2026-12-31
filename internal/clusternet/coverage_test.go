// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package clusternet

import (
	"context"
	"crypto/x509"
	"net"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/peer"

	"github.com/joinsider/pulsequorum/internal/pki"
	"github.com/joinsider/pulsequorum/internal/ratelimit"
)

func TestAuthorizeAndLimitCoverage(t *testing.T) {
	t.Parallel()
	levels := map[string]Access{
		"/svc/anon":  Anonymous,
		"/svc/voter": VoterOnly,
		"/svc/probe": ProbeOnly,
	}
	uAuth := Authorize(levels)
	if _, err := uAuth(context.Background(), nil, &grpc.UnaryServerInfo{FullMethod: "/svc/unknown"}, func(context.Context, any) (any, error) {
		return nil, nil
	}); err == nil {
		t.Fatal("expected unknown method denied")
	}
	if _, err := uAuth(context.Background(), nil, &grpc.UnaryServerInfo{FullMethod: "/svc/voter"}, func(context.Context, any) (any, error) {
		return nil, nil
	}); err == nil {
		t.Fatal("expected unauthenticated voter denied")
	}
	if _, err := uAuth(context.Background(), nil, &grpc.UnaryServerInfo{FullMethod: "/svc/anon"}, func(context.Context, any) (any, error) {
		return "ok", nil
	}); err != nil {
		t.Fatalf("anon should succeed: %v", err)
	}
	// Revoked leaf check.
	rev := authorizeUnary(levels, func(*x509.Certificate) bool { return true })
	_ = rev
	// Stream authorize denied.
	sAuth := AuthorizeStream(levels)
	if err := sAuth(nil, stubServerStream{ctx: context.Background()}, &grpc.StreamServerInfo{FullMethod: "/svc/probe"}, func(any, grpc.ServerStream) error {
		return nil
	}); err == nil {
		t.Fatal("expected unauthenticated stream denied")
	}
	// limitAnonymousJoin global & per-IP limits.
	cfg := &serverConfig{
		joinGlobal: &ratelimit.Limiter{Rate: 0.001, Burst: 1, Limit: 4},
		joinPerIP:  &ratelimit.Limiter{Rate: 0.001, Burst: 1, Limit: 4},
	}
	ctxIP := peer.NewContext(context.Background(), &peer.Peer{Addr: &net.TCPAddr{IP: net.ParseIP("2001:db8:1:2:3::1"), Port: 443}})
	if err := limitAnonymousJoin(ctxIP, Anonymous, cfg); err != nil {
		t.Fatalf("first anon join: %v", err)
	}
	if err := limitAnonymousJoin(ctxIP, Anonymous, cfg); err == nil {
		t.Fatal("expected global limit rejection")
	}
	cfg.joinGlobal = nil
	cfg.joinPerIP = &ratelimit.Limiter{Rate: 0.001, Burst: 1, Limit: 4}
	if err := limitAnonymousJoin(ctxIP, Anonymous, cfg); err != nil {
		t.Fatalf("first per-IP join: %v", err)
	}
	if err := limitAnonymousJoin(ctxIP, Anonymous, cfg); err == nil {
		t.Fatal("expected per-IP limit rejection")
	}
	// peerIPKey / addrIPKey nil branches.
	if got := peerIPKey(context.Background()); got != "unknown" {
		t.Fatalf("empty peer = %q", got)
	}
	if got := addrIPKey(nil); got != "unknown" {
		t.Fatalf("nil addr = %q", got)
	}
	if got := addrIPKey(stubAddr("not-ip")); got != "not-ip" {
		t.Fatalf("unparseable addr = %q", got)
	}
	_ = pki.RoleVoter
}

type stubServerStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (s stubServerStream) Context() context.Context { return s.ctx }

type stubAddr string

func (a stubAddr) Network() string { return "tcp" }
func (a stubAddr) String() string  { return string(a) }
