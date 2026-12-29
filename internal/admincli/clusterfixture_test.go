// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package admincli

import (
	"context"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"net"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"

	"github.com/joinsider/pulsequorum/internal/cluster"
	"github.com/joinsider/pulsequorum/internal/clusternet"
	"github.com/joinsider/pulsequorum/internal/clusterpki"
	"github.com/joinsider/pulsequorum/internal/config"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/pki"
	"github.com/joinsider/pulsequorum/internal/secrets"
	"github.com/joinsider/pulsequorum/internal/store/sqlite"
)

// voter is a data directory of a stopped single-node cluster: state, node ID
// and the voter certificate issued by the cluster CA. The certificate is what
// voterSecurity loads, so the admin commands dial the fake cluster port with
// the same mutual TLS as in production.
type voter struct {
	dir       string
	nodeID    string
	masterKey string // base64 KEK, passed as MASTER_KEY
	holder    *pki.Holder
	verifier  *pki.Verifier
}

// newVoterDataDir starts a single-node cluster in a new data directory, lets
// it issue its own voter certificate and stops it again. The master key is
// random for every test.
func newVoterDataDir(t *testing.T) voter {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	dir := t.TempDir()
	nodeID := uuid.NewString()
	writeNodeID(t, dir, nodeID)

	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	masterKey := base64.StdEncoding.EncodeToString(raw)
	kek, err := secrets.LoadKEK("", masterKey, "")
	if err != nil {
		t.Fatal(err)
	}
	state, err := sqlite.OpenState(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	node, err := cluster.Start(ctx, cluster.Config{NodeID: nodeID, Advertise: "n1:9443", DataDir: dir,
		Timeout: 200 * time.Millisecond, Logger: slog.New(slog.DiscardHandler), RaftLogLevel: "error"}, state, nil)
	if err != nil {
		_ = state.Close()
		t.Fatal(err)
	}
	stopped := false
	t.Cleanup(func() {
		if !stopped {
			_ = node.Shutdown()
			_ = state.Close()
		}
	})
	if err := cluster.EnsureDefaultTenant(ctx, node, state); err != nil {
		t.Fatal(err)
	}
	if err := cluster.EnsureSecretKey(ctx, node, state, kek); err != nil {
		t.Fatal(err)
	}
	kr := secrets.NewKeyring(kek, state.ListSecretKeys)
	if err := kr.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	auth := &clusterpki.Authority{State: state, Cluster: node, Keyring: kr}
	if err := auth.Ensure(ctx, true); err != nil {
		t.Fatal(err)
	}
	nc := &clusterpki.NodeCert{DataDir: dir, NodeID: nodeID}
	if err := nc.EnsureSelf(ctx, auth, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	bundle, clusterID, err := auth.Bundle(ctx)
	if err != nil {
		t.Fatal(err)
	}
	stopped = true
	if err := node.Shutdown(); err != nil {
		t.Fatal(err)
	}
	if err := state.Close(); err != nil {
		t.Fatal(err)
	}
	return voter{
		dir:       dir,
		nodeID:    nodeID,
		masterKey: masterKey,
		holder:    &nc.Holder,
		verifier:  &pki.Verifier{ClusterID: clusterID, Roots: func() []*x509.Certificate { return bundle }},
	}
}

// securityFor is the cluster-port security of the node: its own voter
// certificate and the cluster CA.
func (v voter) securityFor() clusternet.Security {
	return clusternet.Security{Holder: v.holder, Verifier: v.verifier}
}

// at is the node as the admin commands see it, reached and known at addr.
func (v voter) at(addr string) localNode {
	return localNode{id: v.nodeID, addr: addr, advertise: addr, sec: v.securityFor()}
}

// config returns the configuration of a command run against v, with the
// cluster port at advertise.
func (v voter) config(advertise string) config.Config {
	return config.Config{
		DataDir:          v.dir,
		AuthMode:         config.AuthLocal,
		ClusterAdvertise: advertise,
		MasterKey:        v.masterKey,
	}
}

// selfLeader, as LeaderAddress of a fake status, stands for the fake itself.
const selfLeader = "<self>"

// fakeCluster implements the cluster RPCs the admin commands use. Its fields
// are set before the server starts; the recorded calls are read through
// snapshot.
type fakeCluster struct {
	pb.UnimplementedClusterServiceServer

	// addr is the address of the fake; it is set by startFakeCluster.
	addr string
	// status answers GetStatus; nil means "this node leads, nothing applied".
	status *pb.GetStatusResponse
	// statusErr, if set, fails GetStatus.
	statusErr error
	// applyCode is the error code Apply answers with; empty means success.
	applyCode string
	// restoreErr, if set, fails RestoreBackup before it reads the stream.
	restoreErr error
	// restoreResp answers a complete RestoreBackup stream; nil means empty.
	restoreResp *pb.RestoreBackupResponse
	// rotateResp answers RotateCA; nil means an empty response. rotateErr, if
	// set, fails RotateCA.
	rotateResp *pb.RotateCAResponse
	rotateErr  error

	// onApply, onStatus and onRotate, if set, answer instead of the fields above.
	onApply  func(*pb.Command) *pb.ApplyResponse
	onStatus func() *pb.GetStatusResponse
	onRotate func() *pb.RotateCAResponse

	mu       sync.Mutex
	applied  []*pb.Command
	start    *pb.RestoreBackupStart
	received []byte
	rotates  []*pb.RotateCARequest
}

// RotateCA records the request and answers with rotateResp or rotateErr.
func (f *fakeCluster) RotateCA(_ context.Context, req *pb.RotateCARequest) (*pb.RotateCAResponse, error) {
	f.mu.Lock()
	f.rotates = append(f.rotates, req)
	f.mu.Unlock()
	if f.onRotate != nil {
		return f.onRotate(), nil
	}
	if f.rotateErr != nil {
		return nil, f.rotateErr
	}
	if f.rotateResp == nil {
		return &pb.RotateCAResponse{}, nil
	}
	return f.rotateResp, nil
}

// rotateRequests returns the RotateCA requests the fake received, in order.
func (f *fakeCluster) rotateRequests() []*pb.RotateCARequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.rotates
}

func (f *fakeCluster) GetStatus(context.Context, *pb.GetStatusRequest) (*pb.GetStatusResponse, error) {
	if f.onStatus != nil {
		return f.onStatus(), nil
	}
	if f.statusErr != nil {
		return nil, f.statusErr
	}
	if f.status != nil {
		st := proto.Clone(f.status).(*pb.GetStatusResponse)
		if st.GetLeaderAddress() == selfLeader {
			st.LeaderAddress = f.addr
		}
		return st, nil
	}
	return &pb.GetStatusResponse{NodeId: "fake", RaftState: "Leader", LeaderId: "fake", LeaderAddress: f.addr}, nil
}

func (f *fakeCluster) Apply(_ context.Context, req *pb.ApplyRequest) (*pb.ApplyResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.applied = append(f.applied, req.GetCommand())
	if f.onApply != nil {
		return f.onApply(req.GetCommand()), nil
	}
	return &pb.ApplyResponse{ErrorCode: f.applyCode}, nil
}

func (f *fakeCluster) RestoreBackup(s grpc.ClientStreamingServer[pb.RestoreBackupRequest, pb.RestoreBackupResponse]) error {
	if f.restoreErr != nil {
		return f.restoreErr
	}
	for {
		req, err := s.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		f.mu.Lock()
		switch part := req.GetPart().(type) {
		case *pb.RestoreBackupRequest_Start:
			f.start = part.Start
		case *pb.RestoreBackupRequest_Chunk:
			f.received = append(f.received, part.Chunk...)
		}
		f.mu.Unlock()
	}
	resp := f.restoreResp
	if resp == nil {
		resp = &pb.RestoreBackupResponse{}
	}
	return s.SendAndClose(resp)
}

// snapshot returns what the fake recorded: the commands of Apply, the start
// message and the bytes of RestoreBackup.
func (f *fakeCluster) snapshot() ([]*pb.Command, *pb.RestoreBackupStart, []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.applied, f.start, f.received
}

// startFakeCluster serves f on a loopback cluster port with the mutual TLS of
// production. It sets f.addr and returns it. Only voter certificates may call
// the RPCs, as on a real node.
func startFakeCluster(t *testing.T, v voter, f *fakeCluster) string {
	t.Helper()
	m, err := clusternet.Listen("127.0.0.1:0", "", v.securityFor(), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	f.addr = m.Addr().String()
	levels := map[string]clusternet.Access{
		pb.ClusterService_GetStatus_FullMethodName:     clusternet.VoterOnly,
		pb.ClusterService_Apply_FullMethodName:         clusternet.VoterOnly,
		pb.ClusterService_RestoreBackup_FullMethodName: clusternet.VoterOnly,
		pb.ClusterService_RotateCA_FullMethodName:      clusternet.VoterOnly,
	}
	srv := grpc.NewServer(clusternet.ServerOptions(levels)...)
	pb.RegisterClusterServiceServer(srv, f)
	go func() { _ = m.Serve() }()
	go func() { _ = srv.Serve(m.GRPCListener()) }()
	t.Cleanup(func() {
		srv.Stop()
		_ = m.Close()
	})
	return f.addr
}

// closedAddr returns a loopback address on which nothing listens.
func closedAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	return addr
}

// errReader fails every read with err.
type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

// setCommandLevel sets the command level of the stopped node's state, which
// decides whether an export is recorded in the cluster audit log.
func (v voter) setCommandLevel(t *testing.T, level uint32) {
	t.Helper()
	db := rmOpenDB(t, filepath.Join(v.dir, sqlite.StateFile))
	rmExec(t, db, `INSERT OR REPLACE INTO fsm_meta (key, value) VALUES ('command_level', ?)`, level)
}
