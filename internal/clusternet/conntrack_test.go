// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package clusternet

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"log/slog"
	"net"
	"testing"
	"time"

	"github.com/hashicorp/raft"
	"google.golang.org/grpc"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/credentials"

	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/pki"
)

// listenTracked is fixture.listen with a connection tracker on the server.
func (f *fixture) listenTracked(t *testing.T, h *pki.Holder, tr *ConnTracker) *Mux {
	t.Helper()
	m, err := Listen("127.0.0.1:0", "", Security{Holder: h, Verifier: f.v, Conns: tr}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	m.advertise = m.Addr().String()
	go func() { _ = m.Serve() }()
	t.Cleanup(func() { _ = m.Close() })
	return m
}

// keepOnly trusts the certificates of node id and no other.
func keepOnly(t *testing.T, id string) func(*x509.Certificate) bool {
	t.Helper()
	return func(leaf *x509.Certificate) bool {
		got, err := pki.IdentityOf(leaf)
		return err == nil && got.NodeID == id
	}
}

func trackedCount(tr *ConnTracker) int {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return len(tr.conns)
}

// closedByPeer reports whether a read on c ends with an error that is not a
// timeout, which means that the connection was closed.
func closedByPeer(c net.Conn) bool {
	_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, err := c.Read(make([]byte, 1))
	var ne net.Error
	return err != nil && (!errors.As(err, &ne) || !ne.Timeout())
}

// stillOpen reports whether a write from the peer reaches c.
func stillOpen(t *testing.T, peer net.Conn, c net.Conn, msg string) bool {
	t.Helper()
	go func() { _, _ = peer.Write([]byte(msg)) }()
	_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, len(msg))
	_, err := io.ReadFull(c, buf)
	return err == nil && string(buf) == msg
}

// dialRaft opens a Raft connection from a to the Mux b.
func dialRaft(t *testing.T, a, b *Mux) net.Conn {
	t.Helper()
	c, err := a.RaftLayer().Dial(raft.ServerAddress(b.Addr().String()), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// acceptRaft collects the Raft connections accepted by m, keyed by the node
// ID of the peer.
func acceptRaft(t *testing.T, m *Mux, n int) map[string]net.Conn {
	t.Helper()
	out := make(map[string]net.Conn, n)
	for range n {
		c, err := m.RaftLayer().Accept()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		// Raft wraps the TLS connection in agedConn.
		tc := c.(*agedConn).Conn.(*tls.Conn)
		out[nodeOf(t, tc.ConnectionState().PeerCertificates[0])] = c
	}
	return out
}

func nodeOf(t *testing.T, leaf *x509.Certificate) string {
	t.Helper()
	id, err := pki.IdentityOf(leaf)
	if err != nil {
		t.Fatal(err)
	}
	return id.NodeID
}

// TestCloseUntrustedRaftServerSide: the accepting side closes only the Raft
// connections of peers it does not trust any more.
func TestCloseUntrustedRaftServerSide(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	tr := &ConnTracker{}
	srv := f.listenTracked(t, f.holder(t, "srv", pki.RoleVoter), tr)
	x := f.listen(t, f.holder(t, "x", pki.RoleVoter))
	y := f.listen(t, f.holder(t, "y", pki.RoleVoter))

	cx := dialRaft(t, x, srv)
	cy := dialRaft(t, y, srv)
	accepted := acceptRaft(t, srv, 2)
	eventually(t, "two tracked connections", 5*time.Second, func() bool { return trackedCount(tr) == 2 })

	if n := tr.CloseUntrusted(keepOnly(t, "y")); n != 1 {
		t.Fatalf("CloseUntrusted closed %d, want 1", n)
	}
	if !closedByPeer(cx) {
		t.Error("connection of the untrusted peer x stayed open")
	}
	if !stillOpen(t, cy, accepted["y"], "ok") {
		t.Error("connection of the trusted peer y was closed")
	}
	if got := trackedCount(tr); got != 1 {
		t.Errorf("tracked connections after closing = %d, want 1", got)
	}
	if n := tr.CloseUntrusted(keepOnly(t, "y")); n != 0 {
		t.Errorf("second CloseUntrusted closed %d, want 0", n)
	}
}

// TestCloseUntrustedRaftDialSide: the dialing side tracks the certificate of
// the server it connected to.
func TestCloseUntrustedRaftDialSide(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	tr := &ConnTracker{}
	a := f.listenTracked(t, f.holder(t, "a", pki.RoleVoter), tr)
	// The server does not accept: the handshake completes anyway.
	b := f.listen(t, f.holder(t, "b", pki.RoleVoter))
	c := dialRaft(t, a, b)
	if got := trackedCount(tr); got != 1 {
		t.Fatalf("dialed connection not tracked: %d", got)
	}
	if n := tr.CloseUntrusted(keepOnly(t, "a")); n != 1 {
		t.Fatalf("CloseUntrusted closed %d, want 1", n)
	}
	if !closedByPeer(c) {
		t.Error("dialed connection to the untrusted server stayed open")
	}
	if got := trackedCount(tr); got != 0 {
		t.Errorf("tracked after closing = %d, want 0", got)
	}
}

// grpcClient dials the cluster port of m as a voter with holder h.
func grpcClient(t *testing.T, m *Mux, h *pki.Holder, f *fixture) (*grpc.ClientConn, error) {
	t.Helper()
	conn, err := DialVoter(m.Addr().String(), Security{Holder: h, Verifier: f.v})
	if err != nil {
		return nil, err
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn, nil
}

// eventually polls cond until it holds or the timeout ends the test.
func eventually(t *testing.T, what string, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestCloseUntrustedGRPCServerSide: gRPC connections are closed on the server
// side the same way; the client sees its connection go away.
func TestCloseUntrustedGRPCServerSide(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	tr := &ConnTracker{}
	m := f.listenTracked(t, f.holder(t, "srv", pki.RoleVoter), tr)
	srv := grpc.NewServer(ServerOptions(map[string]Access{
		pb.ClusterService_GetStatus_FullMethodName: VoterOnly,
	})...)
	pb.RegisterClusterServiceServer(srv, stubCluster{})
	go func() { _ = srv.Serve(m.GRPCListener()) }()
	t.Cleanup(srv.Stop)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cx, err := grpcClient(t, m, f.holder(t, "x", pki.RoleVoter), f)
	if err != nil {
		t.Fatal(err)
	}
	cy, err := grpcClient(t, m, f.holder(t, "y", pki.RoleVoter), f)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []*grpc.ClientConn{cx, cy} {
		if _, err := pb.NewClusterServiceClient(c).GetStatus(ctx, &pb.GetStatusRequest{}); err != nil {
			t.Fatalf("GetStatus before the rotation: %v", err)
		}
	}
	eventually(t, "two tracked gRPC connections", 5*time.Second, func() bool { return trackedCount(tr) == 2 })

	if n := tr.CloseUntrusted(keepOnly(t, "y")); n != 1 {
		t.Fatalf("CloseUntrusted closed %d, want 1", n)
	}
	waitNotReady(t, cx)
	if got := trackedCount(tr); got != 1 {
		t.Errorf("tracked after closing = %d, want 1", got)
	}
	if _, err := pb.NewClusterServiceClient(cy).GetStatus(ctx, &pb.GetStatusRequest{}); err != nil {
		t.Errorf("trusted client y lost its connection: %v", err)
	}
}

// waitNotReady waits until the client connection leaves the READY state.
func waitNotReady(t *testing.T, c *grpc.ClientConn) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if !c.WaitForStateChange(ctx, connectivity.Ready) {
		t.Fatalf("connection stayed %s", connectivity.Ready)
	}
	if c.GetState() == connectivity.Ready {
		t.Error("connection is still ready after it was closed")
	}
}

// TestCloseUntrustedDialVoterSide: the client side of gRPC tracks the
// certificate of the voter it dialed.
func TestCloseUntrustedDialVoterSide(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	srvMux := f.listen(t, f.holder(t, "srv", pki.RoleVoter))
	srv := grpc.NewServer(ServerOptions(map[string]Access{
		pb.ClusterService_GetStatus_FullMethodName: VoterOnly,
	})...)
	pb.RegisterClusterServiceServer(srv, stubCluster{})
	go func() { _ = srv.Serve(srvMux.GRPCListener()) }()
	t.Cleanup(srv.Stop)

	tr := &ConnTracker{}
	conn, err := DialVoter(srvMux.Addr().String(), Security{Holder: f.holder(t, "x", pki.RoleVoter), Verifier: f.v, Conns: tr})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := pb.NewClusterServiceClient(conn).GetStatus(ctx, &pb.GetStatusRequest{}); err != nil {
		t.Fatalf("GetStatus: %v", err)
	}
	eventually(t, "dialed connection tracked", 5*time.Second, func() bool { return trackedCount(tr) == 1 })

	// Trust only some other voter: the server we dialed is untrusted now.
	if n := tr.CloseUntrusted(keepOnly(t, "someone-else")); n != 1 {
		t.Fatalf("CloseUntrusted closed %d, want 1", n)
	}
	waitNotReady(t, conn)
	if got := trackedCount(tr); got != 0 {
		t.Errorf("tracked after closing = %d, want 0", got)
	}
}

// TestCloseUntrustedNilTracker: without a tracker nothing is tracked, nothing
// is closed and connections work as before.
func TestCloseUntrustedNilTracker(t *testing.T) {
	t.Parallel()
	var tr *ConnTracker
	if n := tr.CloseUntrusted(func(*x509.Certificate) bool { return false }); n != 0 {
		t.Errorf("nil tracker closed %d connections", n)
	}
	tr.add(&trackedConn{}, nil) // must not panic
	tr.remove(&trackedConn{})

	f := newFixture(t)
	a := f.listen(t, f.holder(t, "a", pki.RoleVoter))
	b := f.listen(t, f.holder(t, "b", pki.RoleVoter))
	accepted := make(chan net.Conn, 1)
	go func() {
		c, err := b.RaftLayer().Accept()
		if err == nil {
			accepted <- c
		}
	}()
	c := dialRaft(t, a, b)
	server := <-accepted
	t.Cleanup(func() { _ = server.Close() })
	if !stillOpen(t, server, c, "ping") {
		t.Error("connection without tracker does not work")
	}
	if n := tr.CloseUntrusted(func(*x509.Certificate) bool { return false }); n != 0 {
		t.Errorf("nil tracker closed %d connections", n)
	}
	if !stillOpen(t, server, c, "pong") {
		t.Error("nil tracker closed a connection")
	}
}

// TestTrackerIgnoresPeerWithoutCertificate: a client without certificate
// (Join) has no trust to lose and is not tracked; a probe is.
func TestTrackerIgnoresPeerWithoutCertificate(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	tr := &ConnTracker{}
	m := f.listenTracked(t, f.holder(t, "srv", pki.RoleVoter), tr)
	srv := grpc.NewServer(ServerOptions(map[string]Access{
		pb.ClusterService_Join_FullMethodName: Anonymous,
	})...)
	pb.RegisterClusterServiceServer(srv, stubCluster{})
	go func() { _ = srv.Serve(m.GRPCListener()) }()
	t.Cleanup(srv.Stop)

	probe := f.holder(t, "p", pki.RoleProbe)
	tests := []struct {
		name string
		cfg  *tls.Config
		want int
	}{
		{"no certificate", noClientCert(f, ALPNGRPC), 0},
		{"probe certificate", pki.ClientConfig(probe, f.v, "", nil, ALPNGRPC), 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			conn, err := grpc.NewClient(m.Addr().String(), grpc.WithTransportCredentials(credentials.NewTLS(tt.cfg)))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = conn.Close() }()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if _, err := pb.NewClusterServiceClient(conn).Join(ctx, &pb.JoinRequest{}); err != nil {
				t.Fatalf("Join: %v", err)
			}
			eventually(t, "tracked connections", 5*time.Second, func() bool { return trackedCount(tr) == tt.want })
		})
	}
}
