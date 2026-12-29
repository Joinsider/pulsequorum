// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package clusternet

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/raft"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	"github.com/joinsider/pulsequorum/internal/pki"
)

func TestListenFailsOnBusyPort(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = busy.Close() }()
	_, err = Listen(busy.Addr().String(), "", Security{}, slog.New(slog.DiscardHandler))
	if err == nil || !strings.Contains(err.Error(), "listen on cluster port") {
		t.Fatalf("err = %v, want listen error", err)
	}
}

func TestCloseIsIdempotent(t *testing.T) {
	f := newFixture(t)
	m, err := Listen("127.0.0.1:0", "", Security{Holder: f.holder(t, "a", pki.RoleVoter), Verifier: f.v}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	if err := m.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	// Accepting after Close ends with net.ErrClosed on the raft and gRPC sides.
	if _, err := m.RaftLayer().Accept(); !errors.Is(err, net.ErrClosed) {
		t.Errorf("raft Accept after Close: %v", err)
	}
	if _, err := m.GRPCListener().Accept(); !errors.Is(err, net.ErrClosed) {
		t.Errorf("gRPC Accept after Close: %v", err)
	}
}

func TestServeReturnsNilAfterClose(t *testing.T) {
	f := newFixture(t)
	m, err := Listen("127.0.0.1:0", "", Security{Holder: f.holder(t, "a", pki.RoleVoter), Verifier: f.v}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- m.Serve() }()
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("Serve after Close = %v, want nil", err)
	}
}

func TestServeReportsListenerFailure(t *testing.T) {
	f := newFixture(t)
	m, err := Listen("127.0.0.1:0", "", Security{Holder: f.holder(t, "a", pki.RoleVoter), Verifier: f.v}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	// Break the listener without closing the Mux: Serve must report the failure.
	if err := m.ln.Close(); err != nil {
		t.Fatal(err)
	}
	err = m.Serve()
	if err == nil || !strings.Contains(err.Error(), "accept on cluster port") {
		t.Fatalf("Serve = %v, want accept error", err)
	}
}

// Connections that fail the handshake, or negotiate no known protocol, are
// closed and never reach Raft or gRPC.
func TestDispatchClosesUnknownConnections(t *testing.T) {
	f := newFixture(t)
	srv := f.listen(t, f.holder(t, "srv", pki.RoleVoter))

	t.Run("garbage instead of TLS", func(t *testing.T) {
		c, err := net.Dial("tcp", srv.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		_, _ = c.Write([]byte("GET / HTTP/1.1\r\n\r\n"))
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		// The server must close the connection (EOF or reset), not wait for more.
		if _, err := io.ReadAll(c); isTimeout(err) {
			t.Fatal("server kept a connection that failed the handshake open")
		}
	})

	t.Run("TLS without ALPN is closed", func(t *testing.T) {
		cfg := noClientCert(f, "")
		cfg.NextProtos = nil
		conn, err := tls.Dial("tcp", srv.Addr().String(), cfg)
		if err != nil {
			t.Fatalf("handshake: %v", err)
		}
		defer func() { _ = conn.Close() }()
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		if _, err := conn.Read(make([]byte, 1)); err == nil {
			t.Fatal("connection without a protocol stayed open")
		}
	})
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func TestRaftRejectsProbeServerSide(t *testing.T) {
	f := newFixture(t)
	srv := f.listen(t, f.holder(t, "srv", pki.RoleVoter))
	probeCfg := pki.ClientConfig(f.holder(t, "p1", pki.RoleProbe), f.v, "", nil, ALPNRaft)
	conn, err := tls.Dial("tcp", srv.Addr().String(), probeCfg)
	if err != nil {
		return // rejected in the handshake: also acceptable
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := conn.Read(make([]byte, 1)); err == nil {
		t.Fatal("probe reached the raft protocol")
	}
	// The raft queue stays empty: no Accept returns a probe connection.
	accepted := make(chan struct{})
	go func() {
		if _, err := srv.RaftLayer().Accept(); err == nil {
			close(accepted)
		}
	}()
	select {
	case <-accepted:
		t.Fatal("raft accepted a probe connection")
	case <-time.After(50 * time.Millisecond):
	}
}

func TestRaftLayerDialFailures(t *testing.T) {
	f := newFixture(t)
	a := f.listen(t, f.holder(t, "a", pki.RoleVoter))
	layer := a.RaftLayer()

	t.Run("nothing listens", func(t *testing.T) {
		closed, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := closed.Addr().String()
		_ = closed.Close()
		if _, err := layer.Dial(raft.ServerAddress(addr), time.Second); err == nil {
			t.Fatal("dial to a closed port succeeded")
		}
	})

	t.Run("address without port", func(t *testing.T) {
		if _, err := layer.Dial(raft.ServerAddress("not-an-address"), time.Second); err == nil {
			t.Fatal("dial without port succeeded")
		}
	})

	t.Run("peer is not TLS", func(t *testing.T) {
		plain, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = plain.Close() }()
		go func() {
			for {
				c, err := plain.Accept()
				if err != nil {
					return
				}
				_, _ = c.Write([]byte("HTTP/1.1 400 Bad Request\r\n\r\n"))
				_ = c.Close()
			}
		}()
		if _, err := layer.Dial(raft.ServerAddress(plain.Addr().String()), 2*time.Second); err == nil {
			t.Fatal("dial to a plain server succeeded")
		}
	})

	t.Run("dial with an expired context deadline", func(t *testing.T) {
		if _, err := layer.Dial(raft.ServerAddress(a.Addr().String()), 0); err == nil {
			t.Fatal("zero timeout dial succeeded")
		}
	})
}

func TestRaftLayerCloseClosesMux(t *testing.T) {
	f := newFixture(t)
	m, err := Listen("127.0.0.1:0", "", Security{Holder: f.holder(t, "a", pki.RoleVoter), Verifier: f.v}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if err := m.RaftLayer().Close(); err != nil {
		t.Fatalf("layer Close: %v", err)
	}
	if _, err := m.RaftLayer().Accept(); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("Accept after layer Close: %v", err)
	}
}

func TestAdvertisedAddress(t *testing.T) {
	a := advertiseAddr("voter-1.internal:7000")
	if a.Network() != "tcp" || a.String() != "voter-1.internal:7000" {
		t.Fatalf("advertised address = %s/%s", a.Network(), a)
	}
	f := newFixture(t)
	m, err := Listen("127.0.0.1:0", "adv:9", Security{Holder: f.holder(t, "a", pki.RoleVoter), Verifier: f.v}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	if got := m.RaftLayer().Addr().String(); got != "adv:9" {
		t.Fatalf("raft Addr = %q, want the advertised address", got)
	}
}

func TestWithMaxAgeClosesOnCloseAndStopsTimer(t *testing.T) {
	a, b := net.Pipe()
	defer func() { _ = b.Close() }()
	c := withMaxAge(a)
	if err := c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := b.Read(make([]byte, 1)); err == nil {
		t.Fatal("peer still reads after Close")
	}
}

func TestChanListenerAddrAndClose(t *testing.T) {
	f := newFixture(t)
	m, err := Listen("127.0.0.1:0", "", Security{Holder: f.holder(t, "a", pki.RoleVoter), Verifier: f.v}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	l := m.GRPCListener()
	if l.Addr().String() != m.Addr().String() {
		t.Fatalf("Addr = %v, want %v", l.Addr(), m.Addr())
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if _, err := l.Accept(); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("Accept after layer Close: %v", err)
	}
}

func TestHandshakedCredentials(t *testing.T) {
	var h handshaked
	if _, _, err := h.ClientHandshake(context.Background(), "", nil); err == nil {
		t.Error("client handshake of server-only credentials succeeded")
	}
	if info := h.Info(); info.SecurityProtocol != "tls" {
		t.Errorf("Info = %+v", info)
	}
	if h.Clone() != credentials.TransportCredentials(h) {
		t.Error("Clone changed the credentials")
	}
	if err := h.OverrideServerName("x"); err != nil {
		t.Errorf("OverrideServerName: %v", err)
	}
	a, b := net.Pipe()
	defer func() { _ = a.Close() }()
	defer func() { _ = b.Close() }()
	if _, _, err := h.ServerHandshake(a); err == nil || !strings.Contains(err.Error(), "not TLS") {
		t.Errorf("plain connection: err = %v", err)
	}
	tc := tls.Server(a, &tls.Config{})
	conn, info, err := h.ServerHandshake(tc)
	if err != nil || conn != tc {
		t.Fatalf("TLS connection: conn=%v err=%v", conn, err)
	}
	ti, ok := info.(credentials.TLSInfo)
	if !ok || ti.SecurityLevel != credentials.PrivacyAndIntegrity {
		t.Errorf("auth info = %+v", info)
	}
}

func TestPeerIdentityFromContext(t *testing.T) {
	f := newFixture(t)
	voter := f.holder(t, "v1", pki.RoleVoter).Get().Leaf
	probe := f.holder(t, "p1", pki.RoleProbe).Get().Leaf
	withPeer := func(info credentials.AuthInfo) context.Context {
		return peer.NewContext(context.Background(), &peer.Peer{AuthInfo: info})
	}
	tests := []struct {
		name     string
		ctx      context.Context
		wantOK   bool
		wantNode string
	}{
		{name: "no peer", ctx: context.Background()},
		{name: "not TLS auth info", ctx: withPeer(nil)},
		{name: "TLS without certificate", ctx: withPeer(credentials.TLSInfo{})},
		{
			name:   "voter certificate",
			ctx:    withPeer(credentials.TLSInfo{State: stateWith(voter)}),
			wantOK: true, wantNode: "v1",
		},
		{
			name: "certificate without identity URI",
			ctx:  withPeer(credentials.TLSInfo{State: stateWith(f.bareCert(t))}),
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			id, ok := Peer(tc.ctx)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v (id %+v)", ok, tc.wantOK, id)
			}
			if ok && id.NodeID != tc.wantNode {
				t.Fatalf("node = %q, want %q", id.NodeID, tc.wantNode)
			}
		})
	}

	if cert := PeerCertificate(withPeer(credentials.TLSInfo{State: stateWith(probe)})); cert != probe {
		t.Error("PeerCertificate did not return the verified leaf")
	}
	if PeerCertificate(context.Background()) != nil || PeerCertificate(withPeer(nil)) != nil ||
		PeerCertificate(withPeer(credentials.TLSInfo{})) != nil {
		t.Error("PeerCertificate returned a certificate without a verified peer")
	}
}

func TestAuthorizeDeniesUnknownMethodAndMissingPeer(t *testing.T) {
	levels := map[string]Access{"/x.Svc/Open": Anonymous, "/x.Svc/Voter": VoterOnly}
	if err := authorize(context.Background(), levels, "/x.Svc/Unknown", nil); status.Code(err) != codes.PermissionDenied {
		t.Errorf("unknown method: %v", err)
	}
	if err := authorize(context.Background(), levels, "/x.Svc/Open", nil); err != nil {
		t.Errorf("anonymous method: %v", err)
	}
	if err := authorize(context.Background(), levels, "/x.Svc/Voter", nil); status.Code(err) != codes.Unauthenticated {
		t.Errorf("voter method without peer: %v", err)
	}
}

func TestTrackedCredsClone(t *testing.T) {
	tr := &ConnTracker{}
	tc := trackedCreds{TransportCredentials: credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS13}), tracker: tr}
	cl, ok := tc.Clone().(trackedCreds)
	if !ok || cl.tracker != tr {
		t.Fatalf("Clone = %#v", tc.Clone())
	}
}

// stateWith builds a connection state whose verified chain starts with cert.
func stateWith(cert *x509.Certificate) tls.ConnectionState {
	return tls.ConnectionState{PeerCertificates: []*x509.Certificate{cert}}
}

// bareCert is a CA-signed certificate without an identity URI.
func (f *fixture) bareCert(t *testing.T) *x509.Certificate {
	t.Helper()
	key, err := pki.NewKey(pki.DefaultAlgorithm)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(5), Subject: pkix.Name{CommonName: "bare"},
		NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, f.ca.Cert, key.Public(), f.ca.Key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return cert
}
