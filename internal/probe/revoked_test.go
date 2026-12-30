// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package probe

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"

	"github.com/joinsider/pulsequorum/internal/checker"
	"github.com/joinsider/pulsequorum/internal/clusternet"
	"github.com/joinsider/pulsequorum/internal/clusterpki"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/pki"
)

func TestRevokedVotersPersist(t *testing.T) {
	dir := t.TempDir()
	now := time.UnixMilli(1_000_000)
	r, err := NewRevokedVoters(dir)
	if err != nil {
		t.Fatal(err)
	}
	add := func(id string, at int64) {
		t.Helper()
		if err := r.Add([]*pb.RevokedVoter{{NodeId: id, RevokedMs: at}}, now); err != nil {
			t.Fatal(err)
		}
	}
	add("v1", 500)
	add("v1", 400)       // an older time does not weaken the entry
	add("v2", 9_000_000) // in the future: counts as now
	add("", 500)
	if r, err = NewRevokedVoters(dir); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]int64{"v1": 500, "v2": 1_000_000} {
		if at, ok := r.RevokedNode(id); !ok || at.UnixMilli() != want {
			t.Errorf("%s = %v %v, want %d", id, at, ok, want)
		}
	}
	if _, ok := r.RevokedNode("v3"); ok || len(r.nodes) != 2 {
		t.Errorf("nodes = %v", r.nodes)
	}

	many := make([]*pb.RevokedVoter, maxRevokedVoters)
	for i := range many {
		many[i] = &pb.RevokedVoter{NodeId: fmt.Sprintf("n%d", i), RevokedMs: 1000 + int64(i)}
	}
	if err := r.Add(many, now); err != nil {
		t.Fatal(err)
	}
	if _, ok := r.RevokedNode("v1"); !ok {
		t.Error("existing entry v1 was evicted under flood")
	}
	if _, ok := r.RevokedNode("v2"); !ok || len(r.nodes) != maxRevokedVoters {
		t.Errorf("existing entry v2 was dropped or list grew to %d", len(r.nodes))
	}

	// Expired node with NotAfterMs past grace is pruned, freeing room.
	now2 := time.Unix(1_800_000_000, 0)
	r2, err := NewRevokedVoters(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := r2.Add([]*pb.RevokedVoter{
		{NodeId: "exp", RevokedMs: now2.Add(-48 * time.Hour).UnixMilli(), NotAfterMs: now2.Add(-25 * time.Hour).UnixMilli()},
		{NodeId: "live", RevokedMs: now2.Add(-time.Hour).UnixMilli(), NotAfterMs: now2.Add(time.Hour).UnixMilli()},
	}, now2); err != nil {
		t.Fatal(err)
	}
	if _, ok := r2.RevokedNode("exp"); ok {
		t.Error("expired revoked voter was stored")
	}
	if _, ok := r2.RevokedNode("live"); !ok {
		t.Error("live revoked voter was dropped")
	}

	// Revoked certificate serials persist across reload and never evict under flood.
	if err := r2.AddCerts([]*pb.RevokedCert{
		{Serial: "aa01", NotAfterMs: now2.Add(time.Hour).UnixMilli()},
		{Serial: "expired", NotAfterMs: now2.Add(-25 * time.Hour).UnixMilli()},
	}, now2); err != nil {
		t.Fatal(err)
	}
	reloaded, err := NewRevokedVoters(filepath.Dir(filepath.Dir(r2.path)))
	if err != nil {
		t.Fatal(err)
	}
	if !reloaded.RevokedSerial("aa01") || reloaded.RevokedSerial("expired") {
		t.Errorf("reloaded serials wrong: aa01=%v expired=%v", reloaded.RevokedSerial("aa01"), reloaded.RevokedSerial("expired"))
	}
	floodCerts := make([]*pb.RevokedCert, maxRevokedCerts+10)
	for i := range floodCerts {
		floodCerts[i] = &pb.RevokedCert{Serial: fmt.Sprintf("f%04d", i), NotAfterMs: now2.Add(time.Hour).UnixMilli()}
	}
	if err := reloaded.AddCerts(floodCerts, now2); err != nil {
		t.Fatal(err)
	}
	if !reloaded.RevokedSerial("aa01") || len(reloaded.certs) != maxRevokedCerts {
		t.Errorf("existing serial aa01 evicted or certs grew to %d", len(reloaded.certs))
	}
	// Advancing past NotAfterMs + grace prunes expired entries from both maps.
	later := now2.Add(26 * time.Hour)
	if err := reloaded.Add(nil, later); err != nil {
		t.Fatal(err)
	}
	if _, ok := reloaded.RevokedNode("live"); ok {
		t.Error("expired node live was not pruned after grace")
	}
	if err := reloaded.AddCerts(nil, later); err != nil {
		t.Fatal(err)
	}
	if reloaded.RevokedSerial("aa01") || len(reloaded.certs) != 0 {
		t.Errorf("expired certs were not pruned after grace: left=%d", len(reloaded.certs))
	}

	if err := os.WriteFile(filepath.Join(dir, "probe", revokedFileName), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewRevokedVoters(dir); err == nil {
		t.Error("a damaged file must stop the probe")
	}
}

func TestPeerRevokedIsNotOwnRejection(t *testing.T) {
	handshake := status.Error(codes.Unavailable, `connection error: desc = "transport: authentication handshake failed: `+pki.ErrPeerRevoked.Error()+`"`)
	for _, tt := range []struct {
		err  error
		want bool
	}{
		{pki.ErrPeerRevoked, false},
		{handshake, false},
		{pki.ErrRevoked, true},
		{status.Error(codes.PermissionDenied, "node revoked"), true},
		{errors.New("remote error: tls: bad certificate"), true},
	} {
		if got := isCertRejected(tt.err); got != tt.want {
			t.Errorf("isCertRejected(%v) = %v, want %v", tt.err, got, tt.want)
		}
	}
}

// tlsVoter serves v on loopback with a voter certificate from ca.
func tlsVoter(t *testing.T, ca *pki.CA, nodeID string, v *fakeProbeVoter) string {
	t.Helper()
	nc := testCert(t, ca, nodeID, pki.RoleVoter)
	roots := func() []*x509.Certificate { return []*x509.Certificate{ca.Cert} }
	cfg := pki.ServerConfig(&nc.Holder, &pki.Verifier{ClusterID: "cluster-test", Roots: roots}, true, nil, clusternet.ALPNGRPC)
	srv := grpc.NewServer(grpc.Creds(credentials.NewTLS(cfg)))
	pb.RegisterProbeServiceServer(srv, v)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	return lis.Addr().String()
}

func testCert(t *testing.T, ca *pki.CA, nodeID string, role pki.Role) *clusterpki.NodeCert {
	t.Helper()
	nc := &clusterpki.NodeCert{DataDir: t.TempDir(), NodeID: nodeID}
	key, csr, err := nc.NewCSR(pki.DefaultAlgorithm)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := ca.Issue(csr, pki.Identity{ClusterID: "cluster-test", NodeID: nodeID, Role: role}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := nc.Install(key, clusterpki.Issued{ChainDER: [][]byte{leaf.Raw, ca.Cert.Raw}, BundleDER: [][]byte{ca.Cert.Raw}}); err != nil {
		t.Fatal(err)
	}
	return nc
}

// TestProbeLeavesRemovedVoter covers audit #59. The removed voter keeps its
// certificate and keeps serving. The probe learns of the removal from the other
// voter, does not go back, and does not take it for its own rejection.
func TestProbeLeavesRemovedVoter(t *testing.T) {
	ca, err := pki.NewCA("cluster-test", pki.DefaultAlgorithm, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	serve := func(v *fakeProbeVoter, revoked ...*pb.RevokedVoter) {
		v.onSubscribe = func(_ *pb.SubscribeRequest, stream grpc.ServerStreamingServer[pb.SubscribeResponse]) error {
			resp := &pb.SubscribeResponse{FullSnapshot: true, RevokedVoters: revoked}
			for {
				if err := stream.Send(resp); err != nil {
					return err
				}
				select {
				case <-stream.Context().Done():
					return nil
				case <-time.After(20 * time.Millisecond):
				}
			}
		}
	}
	removed, healthy := newFakeProbeVoter(t), newFakeProbeVoter(t)
	serve(removed)
	serve(healthy, &pb.RevokedVoter{NodeId: "removed", RevokedMs: time.Now().Add(time.Minute).UnixMilli()})
	removedAddr, healthyAddr := tlsVoter(t, ca, "removed", removed), tlsVoter(t, ca, "healthy", healthy)

	revoked := &RevokedVoters{}
	metrics, buffer := newTestBuffer(t, "p1")
	c, err := NewClient(ClientOptions{
		NodeID: "p1", Cert: testCert(t, ca, "p1", pki.RoleProbe), Voters: newTestVoterList(t, removedAddr, healthyAddr),
		Revoked: revoked, Buffer: buffer, Metrics: metrics, BackoffMin: time.Millisecond, BackoffMax: 10 * time.Millisecond,
		MaxSessionAge: 100 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx) }()

	deadline := time.Now().Add(20 * time.Second)
	for healthy.SubscribeCount() < 4 {
		if time.Now().After(deadline) {
			t.Fatalf("sessions: removed %d, healthy %d", removed.SubscribeCount(), healthy.SubscribeCount())
		}
		select {
		case err := <-done:
			t.Fatalf("the probe stopped: %v", err)
		case <-time.After(10 * time.Millisecond):
		}
	}
	cancel()
	if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
		t.Logf("stopped with: %v", err)
	}
	if n := removed.SubscribeCount(); n != 1 {
		t.Errorf("sessions with the removed voter = %d, want only the first", n)
	}
}

// TestOpenSessionWithRemovedVoterEnds: the check also applies to the voter the
// probe is connected to.
func TestOpenSessionWithRemovedVoterEnds(t *testing.T) {
	ca, err := pki.NewCA("cluster-test", pki.DefaultAlgorithm, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	voter := newFakeProbeVoter(t)
	voter.onSubscribe = func(_ *pb.SubscribeRequest, stream grpc.ServerStreamingServer[pb.SubscribeResponse]) error {
		err := stream.Send(&pb.SubscribeResponse{FullSnapshot: true,
			RevokedVoters: []*pb.RevokedVoter{{NodeId: "v1", RevokedMs: time.Now().Add(time.Minute).UnixMilli()}}})
		<-stream.Context().Done()
		return err
	}
	addr := tlsVoter(t, ca, "v1", voter)
	metrics, buffer := newTestBuffer(t, "p1")
	c, err := NewClient(ClientOptions{NodeID: "p1", Cert: testCert(t, ca, "p1", pki.RoleProbe), Voters: newTestVoterList(t, addr), Buffer: buffer, Metrics: metrics})
	if err != nil {
		t.Fatal(err)
	}
	if established, err := c.runSession(t.Context(), addr); !established || !errors.Is(err, pki.ErrPeerRevoked) {
		t.Errorf("session = %v %v, want ErrPeerRevoked", established, err)
	}
	if established, err := c.runSession(t.Context(), addr); established || !isPeerRevoked(err) {
		t.Errorf("next session = %v %v, want a refused handshake", established, err)
	}
}

func TestRevokedSerialFailsOverWithoutCertRejection(t *testing.T) {
	ca, err := pki.NewCA("cluster-test", pki.DefaultAlgorithm, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	voterNC := testCert(t, ca, "v1", pki.RoleVoter)
	voterSerial := pki.SerialString(voterNC.Leaf())
	roots := func() []*x509.Certificate { return []*x509.Certificate{ca.Cert} }
	cfg := pki.ServerConfig(&voterNC.Holder, &pki.Verifier{ClusterID: "cluster-test", Roots: roots}, true, nil, clusternet.ALPNGRPC)
	srv := grpc.NewServer(grpc.Creds(credentials.NewTLS(cfg)))
	pb.RegisterProbeServiceServer(srv, newFakeProbeVoter(t))
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	revoked := &RevokedVoters{}
	if err := revoked.AddCerts([]*pb.RevokedCert{{Serial: voterSerial, NotAfterMs: voterNC.Leaf().NotAfter.UnixMilli()}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	metrics, buffer := newTestBuffer(t, "p1")
	c, err := NewClient(ClientOptions{
		NodeID: "p1", Cert: testCert(t, ca, "p1", pki.RoleProbe),
		Voters: newTestVoterList(t, lis.Addr().String()), Revoked: revoked, Buffer: buffer, Metrics: metrics,
	})
	if err != nil {
		t.Fatal(err)
	}
	established, err := c.runSession(t.Context(), lis.Addr().String())
	if established || !isPeerRevoked(err) || isCertRejected(err) {
		t.Fatalf("serial-revoked voter session = established=%v err=%v (peerRevoked=%v certRejected=%v)",
			established, err, isPeerRevoked(err), isCertRejected(err))
	}
}

func TestClientDialLearnedPolicy(t *testing.T) {
	ca, err := pki.NewCA("cluster-test", pki.DefaultAlgorithm, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	voter := newFakeProbeVoter(t)
	voter.onSubscribe = func(_ *pb.SubscribeRequest, stream grpc.ServerStreamingServer[pb.SubscribeResponse]) error {
		return stream.Send(&pb.SubscribeResponse{FullSnapshot: true})
	}
	addr := tlsVoter(t, ca, "v1", voter)
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	metrics, buffer := newTestBuffer(t, "p1")
	vl := newTestVoterList(t, addr)
	c, err := NewClient(ClientOptions{
		NodeID: "p1", Cert: testCert(t, ca, "p1", pki.RoleProbe),
		Voters: vl, LearnedPolicy: checker.BlockPrivate{}, Buffer: buffer, Metrics: metrics,
		ConnectTimeout: 2 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Configured seed bypasses LearnedPolicy and connects.
	if established, err := c.runSession(t.Context(), addr); !established || err != nil {
		t.Fatalf("seed session failed: established=%v err=%v", established, err)
	}
	// Learned hostname resolving to 127.0.0.1 is blocked at dial time post-DNS.
	learnedLocalhost := net.JoinHostPort("localhost", port)
	if established, err := c.runSession(t.Context(), learnedLocalhost); established || err == nil {
		t.Fatalf("learned localhost session succeeded: established=%v err=%v", established, err)
	}
}
