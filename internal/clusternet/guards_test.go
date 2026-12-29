// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package clusternet

import (
	"context"
	"crypto/tls"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/encoding"
	"google.golang.org/grpc/mem"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"

	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/pki"
	"github.com/joinsider/pulsequorum/internal/ratelimit"
)

type spyCodec struct {
	inner     encoding.CodecV2
	unmarshal atomic.Int32
}

func (s *spyCodec) Name() string                           { return s.inner.Name() }
func (s *spyCodec) Marshal(v any) (mem.BufferSlice, error) { return s.inner.Marshal(v) }
func (s *spyCodec) Unmarshal(data mem.BufferSlice, v any) error {
	s.unmarshal.Add(1)
	return s.inner.Unmarshal(data, v)
}

func TestInTapHandleRejectsBeforeUnmarshal(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	m := f.listen(t, f.holder(t, "srv", pki.RoleVoter))
	spy := &spyCodec{inner: newGuardedProtoCodec()}
	opts := append(ServerOptions(map[string]Access{
		pb.ClusterService_Apply_FullMethodName: VoterOnly,
	}), grpc.ForceServerCodecV2(spy))
	srv := grpc.NewServer(opts...)
	pb.RegisterClusterServiceServer(srv, stubCluster{})
	go func() { _ = srv.Serve(m.GRPCListener()) }()
	t.Cleanup(srv.Stop)

	conn, err := grpc.NewClient(m.Addr().String(), grpc.WithTransportCredentials(credentials.NewTLS(noClientCert(f, ALPNGRPC))))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()

	// Build a large ApplyRequest payload (~1 MiB) to confirm unauthenticated callers never reach Unmarshal.
	entries := make([]*pb.DegradedAlertEntry, 0, 50000)
	for range 50000 {
		entries = append(entries, &pb.DegradedAlertEntry{})
	}
	req := &pb.ApplyRequest{Command: &pb.Command{
		Payload: &pb.Command_ReportDegradedAlerts{ReportDegradedAlerts: &pb.ReportDegradedAlerts{Entries: entries}},
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err = pb.NewClusterServiceClient(conn).Apply(ctx, req)
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("code = %v (err %v), want Unauthenticated", status.Code(err), err)
	}
	if got := spy.unmarshal.Load(); got != 0 {
		t.Fatalf("Unmarshal called %d times for unauthenticated Apply, want 0", got)
	}
}

func TestInTapHandleJoinRateLimit(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	m := f.listen(t, f.holder(t, "srv", pki.RoleVoter))
	perIP := &ratelimit.Limiter{Rate: 0.01, Burst: 2, Limit: 100}
	global := &ratelimit.Limiter{Rate: 100, Burst: 100, Limit: 16}
	srv := grpc.NewServer(ServerOptions(map[string]Access{
		pb.ClusterService_Join_FullMethodName: Anonymous,
	}, WithJoinRateLimit(perIP, global))...)
	pb.RegisterClusterServiceServer(srv, stubCluster{})
	go func() { _ = srv.Serve(m.GRPCListener()) }()
	t.Cleanup(srv.Stop)

	conn, err := grpc.NewClient(m.Addr().String(), grpc.WithTransportCredentials(credentials.NewTLS(noClientCert(f, ALPNGRPC))))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	client := pb.NewClusterServiceClient(conn)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	for i := range 2 {
		if _, err := client.Join(ctx, &pb.JoinRequest{}); err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
	}
	if _, err := client.Join(ctx, &pb.JoinRequest{}); status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("3rd call code = %v (err %v), want ResourceExhausted", status.Code(err), err)
	}
}

func TestGuardedProtoCodec(t *testing.T) {
	t.Parallel()
	codec := newGuardedProtoCodec()

	repeatedEmpty := func(field protowire.Number, count int) mem.BufferSlice {
		var buf []byte
		for range count {
			buf = protowire.AppendTag(buf, field, protowire.BytesType)
			buf = protowire.AppendBytes(buf, nil)
		}
		return mem.BufferSlice{mem.SliceBuffer(buf)}
	}

	t.Run("upload heartbeats 500 ok, 501 rejected", func(t *testing.T) {
		var okMsg pb.UploadHeartbeatsRequest
		if err := codec.Unmarshal(repeatedEmpty(1, 500), &okMsg); err != nil {
			t.Fatalf("500 entries rejected: %v", err)
		}
		var badMsg pb.UploadHeartbeatsRequest
		err := codec.Unmarshal(repeatedEmpty(1, 501), &badMsg)
		if status.Code(err) != codes.InvalidArgument {
			t.Fatalf("501 entries err = %v, want InvalidArgument", err)
		}
	})

	t.Run("stream heartbeats 1000 ok, 1001 rejected", func(t *testing.T) {
		var okMsg pb.StreamHeartbeatsRequest
		if err := codec.Unmarshal(repeatedEmpty(1, 1000), &okMsg); err != nil {
			t.Fatalf("1000 entries rejected: %v", err)
		}
		var badMsg pb.StreamHeartbeatsRequest
		err := codec.Unmarshal(repeatedEmpty(1, 1001), &badMsg)
		if status.Code(err) != codes.InvalidArgument {
			t.Fatalf("1001 entries err = %v, want InvalidArgument", err)
		}
	})

	t.Run("oversized JoinRequest and SubscribeRequest rejected", func(t *testing.T) {
		big := mem.BufferSlice{mem.SliceBuffer(make([]byte, (32<<10)+1))}
		var j pb.JoinRequest
		if status.Code(codec.Unmarshal(big, &j)) != codes.InvalidArgument {
			t.Fatal("oversized JoinRequest not rejected")
		}
		var s pb.SubscribeRequest
		if status.Code(codec.Unmarshal(big, &s)) != codes.InvalidArgument {
			t.Fatal("oversized SubscribeRequest not rejected")
		}
	})
}

type emfileListener struct {
	mu       sync.Mutex
	failures int
	accepted chan net.Conn
	closed   chan struct{}
	once     sync.Once
}

func (l *emfileListener) Accept() (net.Conn, error) {
	l.mu.Lock()
	if l.failures > 0 {
		l.failures--
		l.mu.Unlock()
		return nil, syscall.EMFILE
	}
	l.mu.Unlock()
	select {
	case c := <-l.accepted:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *emfileListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *emfileListener) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8443}
}

func TestMuxServeRetriesEMFILE(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ln := &emfileListener{
		failures: 2,
		accepted: make(chan net.Conn, 1),
		closed:   make(chan struct{}),
	}
	m := &Mux{
		ln:           ln,
		sec:          Security{Holder: f.holder(t, "srv", pki.RoleVoter), Verifier: f.v},
		log:          slog.New(slog.DiscardHandler),
		raft:         make(chan net.Conn, acceptQueue),
		grpc:         make(chan net.Conn, acceptQueue),
		handshakeSem: make(chan struct{}, maxConcurrentHandshakes),
		anonPerIP:    make(map[string]int),
		done:         make(chan struct{}),
	}
	serveDone := make(chan error, 1)
	go func() { serveDone <- m.Serve() }()
	t.Cleanup(func() { _ = m.Close() })

	clientRaw, serverRaw := net.Pipe()
	defer func() { _ = clientRaw.Close() }()
	ln.accepted <- serverRaw

	clientTLS := tls.Client(clientRaw, noClientCert(f, ALPNGRPC))
	defer func() { _ = clientTLS.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := clientTLS.HandshakeContext(ctx); err != nil {
		t.Fatalf("handshake after EMFILE retries failed: %v", err)
	}
	select {
	case c := <-m.grpc:
		_ = c.Close()
	case <-time.After(2 * time.Second):
		t.Fatal("accepted connection after EMFILE retries never reached grpc channel")
	}
	_ = m.Close()
	if err := <-serveDone; err != nil {
		t.Fatalf("Serve returned unexpected error: %v", err)
	}
}

func TestMuxAnonymousAndHandshakeLimits(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	m := f.listen(t, f.holder(t, "srv", pki.RoleVoter))
	t.Run("per-IP and total caps with release", func(t *testing.T) {
		for range maxAnonymousConnsPerIP {
			if !m.acquireAnon("10.0.0.1") {
				t.Fatal("acquireAnon denied within per-IP limit")
			}
		}
		if m.acquireAnon("10.0.0.1") {
			t.Fatal("acquireAnon exceeded per-IP limit")
		}
		m.releaseAnon("10.0.0.1")
		if !m.acquireAnon("10.0.0.1") {
			t.Fatal("acquireAnon failed after releaseAnon")
		}
		m.releaseAnon("10.0.0.1")
		m.releaseAnon("10.0.0.1")
		m.releaseAnon("10.0.0.1")
		m.releaseAnon("10.0.0.1")
	})

	t.Run("addrIPKey masks IPv6 to /64", func(t *testing.T) {
		a := &net.TCPAddr{IP: net.ParseIP("2001:db8:1:2::1"), Port: 1234}
		b := &net.TCPAddr{IP: net.ParseIP("2001:db8:1:2:ffff::9"), Port: 5678}
		if addrIPKey(a) != addrIPKey(b) {
			t.Fatalf("expected same /64 key, got %q and %q", addrIPKey(a), addrIPKey(b))
		}
		v4 := &net.TCPAddr{IP: net.ParseIP("192.0.2.5"), Port: 443}
		if got := addrIPKey(v4); got != "192.0.2.5" {
			t.Fatalf("v4 key = %q, want 192.0.2.5", got)
		}
	})

	t.Run("handshake semaphore drops excess connections", func(t *testing.T) {
		for range maxConcurrentHandshakes {
			m.handshakeSem <- struct{}{}
		}
		c, err := net.DialTimeout("tcp", m.Addr().String(), time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		if !closedByPeer(c) {
			t.Fatal("excess connection was not closed when handshake limit was full")
		}
		for range maxConcurrentHandshakes {
			<-m.handshakeSem
		}
	})
}
