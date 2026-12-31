// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package clusternet

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/netip"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/tap"

	"github.com/joinsider/pulsequorum/internal/pki"
	"github.com/joinsider/pulsequorum/internal/ratelimit"
)

// handshaked are server credentials for connections the Mux has already
// handshaked: they expose the TLS state to gRPC without a second handshake.
type handshaked struct{}

func (handshaked) ClientHandshake(context.Context, string, net.Conn) (net.Conn, credentials.AuthInfo, error) {
	return nil, nil, errors.New("clusternet: server-only credentials")
}

func (handshaked) ServerHandshake(c net.Conn) (net.Conn, credentials.AuthInfo, error) {
	tc, ok := c.(*tls.Conn)
	if !ok {
		return nil, nil, errors.New("clusternet: connection is not TLS")
	}
	return c, credentials.TLSInfo{
		State:          tc.ConnectionState(),
		CommonAuthInfo: credentials.CommonAuthInfo{SecurityLevel: credentials.PrivacyAndIntegrity},
	}, nil
}

func (handshaked) Info() credentials.ProtocolInfo {
	return credentials.ProtocolInfo{SecurityProtocol: "tls"}
}
func (h handshaked) Clone() credentials.TransportCredentials { return h }
func (handshaked) OverrideServerName(string) error           { return nil }

const (
	defaultMaxConcurrentStreams = 128
	defaultMaxConnectionIdle    = 5 * time.Minute
	defaultJoinPerIPRate        = 1
	defaultJoinPerIPBurst       = 5
	defaultJoinPerIPLimit       = 10_000
	defaultJoinGlobalRate       = 5
	defaultJoinGlobalBurst      = 20
	defaultJoinGlobalLimit      = 16
)

// ServerOpt configures optional behavior of ServerOptions.
type ServerOpt func(*serverConfig)

type serverConfig struct {
	revoked      func(*x509.Certificate) bool
	joinPerIP    *ratelimit.Limiter
	joinGlobal   *ratelimit.Limiter
	joinLimitSet bool
}

// WithRevokedCheck checks each presented client certificate on every RPC
// (in addition to the TLS handshake) so revoked certificates lose access
// immediately on open connections (audit #48, #49, #56).
func WithRevokedCheck(fn func(*x509.Certificate) bool) ServerOpt {
	return func(c *serverConfig) { c.revoked = fn }
}

// WithJoinRateLimit overrides the per-IP and global rate limiters applied to
// unauthenticated Join calls in InTapHandle. Passing nil for both disables
// the limiter (intended for tests).
func WithJoinRateLimit(perIP, global *ratelimit.Limiter) ServerOpt {
	return func(c *serverConfig) {
		c.joinPerIP = perIP
		c.joinGlobal = global
		c.joinLimitSet = true
	}
}

// ServerOptions returns the gRPC server options of the cluster port
// (ADR 0006: keepalive, maximum connection age). levels says who may call
// each method, unary and streaming alike; unknown methods are denied.
// InTapHandle enforces authorization and revocation before protobuf decoding.
func ServerOptions(levels map[string]Access, opts ...ServerOpt) []grpc.ServerOption {
	cfg := &serverConfig{}
	for _, opt := range opts {
		if opt != nil {
			opt(cfg)
		}
	}
	if !cfg.joinLimitSet {
		cfg.joinPerIP = &ratelimit.Limiter{Rate: defaultJoinPerIPRate, Burst: defaultJoinPerIPBurst, Limit: defaultJoinPerIPLimit}
		cfg.joinGlobal = &ratelimit.Limiter{Rate: defaultJoinGlobalRate, Burst: defaultJoinGlobalBurst, Limit: defaultJoinGlobalLimit}
	}
	return []grpc.ServerOption{
		grpc.Creds(handshaked{}),
		grpc.ForceServerCodecV2(newGuardedProtoCodec()),
		grpc.InTapHandle(inTapAuthorize(levels, cfg)),
		grpc.UnaryInterceptor(authorizeUnary(levels, cfg.revoked)),
		grpc.StreamInterceptor(authorizeStream(levels, cfg.revoked)),
		grpc.MaxConcurrentStreams(defaultMaxConcurrentStreams),
		grpc.KeepaliveParams(keepalive.ServerParameters{
			MaxConnectionIdle:     defaultMaxConnectionIdle,
			MaxConnectionAge:      MaxConnectionAge,
			MaxConnectionAgeGrace: 30 * time.Second,
			Time:                  15 * time.Second,
			Timeout:               10 * time.Second,
		}),
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{MinTime: 10 * time.Second, PermitWithoutStream: true}),
		grpc.MaxRecvMsgSize(4 << 20),
	}
}

// Peer returns the verified identity of the caller, or ok=false if it
// presented no certificate. Certificates were verified during the handshake
// (chain, expiry, revocation, cluster).
func Peer(ctx context.Context) (pki.Identity, bool) {
	p, ok := peer.FromContext(ctx)
	if !ok {
		return pki.Identity{}, false
	}
	info, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok || len(info.State.PeerCertificates) == 0 {
		return pki.Identity{}, false
	}
	id, err := pki.IdentityOf(info.State.PeerCertificates[0])
	if err != nil {
		return pki.Identity{}, false
	}
	return id, true
}

// PeerCertificate returns the verified certificate of the caller, or nil.
func PeerCertificate(ctx context.Context) *x509.Certificate {
	p, ok := peer.FromContext(ctx)
	if !ok {
		return nil
	}
	info, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok || len(info.State.PeerCertificates) == 0 {
		return nil
	}
	return info.State.PeerCertificates[0]
}

// Access says who may call an RPC.
type Access int

// Access levels of cluster RPCs.
const (
	// Anonymous allows callers without certificate (Join only).
	Anonymous Access = iota
	// AnyNode requires a valid certificate of any role (RenewCertificate).
	AnyNode
	// VoterOnly requires a voter certificate (Apply, GetStatus, replication).
	VoterOnly
	// ProbeOnly requires a probe certificate (ProbeService RPCs).
	ProbeOnly
)

// Authorize returns a unary interceptor that enforces the access level of
// each method; unknown methods are denied.
func Authorize(levels map[string]Access) grpc.UnaryServerInterceptor {
	return authorizeUnary(levels, nil)
}

func authorizeUnary(levels map[string]Access, revoked func(*x509.Certificate) bool) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		if err := authorize(ctx, levels, info.FullMethod, revoked); err != nil {
			return nil, err
		}
		return handler(ctx, req)
	}
}

// AuthorizeStream is Authorize for streaming methods: the caller is checked
// once when the stream opens, before the handler runs.
func AuthorizeStream(levels map[string]Access) grpc.StreamServerInterceptor {
	return authorizeStream(levels, nil)
}

func authorizeStream(levels map[string]Access, revoked func(*x509.Certificate) bool) grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		if err := authorize(ss.Context(), levels, info.FullMethod, revoked); err != nil {
			return err
		}
		return handler(srv, ss)
	}
}

// inTapAuthorize runs before stream activation and protobuf decoding. It must
// stay strictly in-memory and non-blocking because grpc-go calls it under the
// HTTP/2 server mutex.
func inTapAuthorize(levels map[string]Access, cfg *serverConfig) tap.ServerInHandle {
	return func(ctx context.Context, info *tap.Info) (context.Context, error) {
		if err := authorize(ctx, levels, info.FullMethodName, cfg.revoked); err != nil {
			return nil, err
		}
		if err := limitAnonymousJoin(ctx, levels[info.FullMethodName], cfg); err != nil {
			return nil, err
		}
		return ctx, nil
	}
}

func limitAnonymousJoin(ctx context.Context, level Access, cfg *serverConfig) error {
	if level != Anonymous {
		return nil
	}
	if _, ok := Peer(ctx); ok {
		return nil
	}
	if cfg.joinGlobal != nil {
		if ok, _ := cfg.joinGlobal.Allow("global"); !ok {
			return status.Error(codes.ResourceExhausted, "too many join attempts")
		}
	}
	if cfg.joinPerIP != nil {
		if ok, _ := cfg.joinPerIP.Allow(peerIPKey(ctx)); !ok {
			return status.Error(codes.ResourceExhausted, "too many join attempts")
		}
	}
	return nil
}

func authorize(ctx context.Context, levels map[string]Access, method string, revoked func(*x509.Certificate) bool) error {
	level, known := levels[method]
	if !known {
		return status.Error(codes.PermissionDenied, "method not allowed on the cluster port")
	}
	if revoked != nil {
		if leaf := PeerCertificate(ctx); leaf != nil && revoked(leaf) {
			return status.Error(codes.PermissionDenied, "client certificate has been revoked")
		}
	}
	if level == Anonymous {
		return nil
	}
	id, ok := Peer(ctx)
	if !ok {
		return status.Error(codes.Unauthenticated, "client certificate required")
	}
	if level == VoterOnly && id.Role != pki.RoleVoter {
		return status.Error(codes.PermissionDenied, "voter certificate required")
	}
	if level == ProbeOnly && id.Role != pki.RoleProbe {
		return status.Error(codes.PermissionDenied, "probe certificate required")
	}
	return nil
}

func peerIPKey(ctx context.Context) string {
	p, ok := peer.FromContext(ctx)
	if !ok || p.Addr == nil {
		return "unknown"
	}
	return addrIPKey(p.Addr)
}

func addrIPKey(addr net.Addr) string {
	if addr == nil {
		return "unknown"
	}
	host := addr.String()
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}
	ip = ip.Unmap()
	if ip.Is6() {
		return netip.PrefixFrom(ip, 64).Masked().String()
	}
	return ip.String()
}

// DialVoter opens a gRPC connection to another voter with this node's
// certificate; the server must be a voter of this cluster.
func DialVoter(address string, sec Security) (*grpc.ClientConn, error) {
	return DialVoterNode(address, "", sec)
}

// DialVoterNode is DialVoter for one particular voter: with nodeID set, a
// server with the certificate of another node is rejected.
func DialVoterNode(address, nodeID string, sec Security) (*grpc.ClientConn, error) {
	cfg := pki.ClientConfig(sec.Holder, sec.Verifier, nodeID, pki.OnlyVoters, ALPNGRPC)
	return grpc.NewClient(address,
		grpc.WithTransportCredentials(trackedCreds{TransportCredentials: credentials.NewTLS(cfg), tracker: sec.Conns}),
		grpc.WithKeepaliveParams(keepalive.ClientParameters{Time: 15 * time.Second, Timeout: 10 * time.Second, PermitWithoutStream: true}),
	)
}

// DialProbe opens a gRPC connection from a probe to a voter using the probe
// keepalive parameters from ADR 0034 (30 s ping, 10 s timeout, permit without stream).
func DialProbe(address string, sec Security, opts ...grpc.DialOption) (*grpc.ClientConn, error) {
	cfg := pki.ClientConfig(sec.Holder, sec.Verifier, "", pki.OnlyVoters, ALPNGRPC)
	dialOpts := make([]grpc.DialOption, 0, 2+len(opts))
	dialOpts = append(dialOpts,
		grpc.WithTransportCredentials(credentials.NewTLS(cfg)),
		grpc.WithKeepaliveParams(keepalive.ClientParameters{Time: 30 * time.Second, Timeout: 10 * time.Second, PermitWithoutStream: true}),
	)
	dialOpts = append(dialOpts, opts...)
	return grpc.NewClient(address, dialOpts...)
}
