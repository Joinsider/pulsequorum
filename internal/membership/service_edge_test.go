// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package membership

import (
	"context"
	"crypto/x509"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/joinsider/pulsequorum/internal/cluster"
	"github.com/joinsider/pulsequorum/internal/clusterpki"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/pki"
	"github.com/joinsider/pulsequorum/internal/store"
)

// hookNode is the real node, except for commands the hook answers itself.
type hookNode struct {
	*cluster.Node
	hook func(cmd *pb.Command) (cluster.ApplyResult, error, bool)
}

func (h hookNode) Apply(ctx context.Context, cmd *pb.Command) (cluster.ApplyResult, error) {
	if h.hook != nil {
		if res, err, handled := h.hook(cmd); handled {
			return res, err
		}
	}
	return h.Node.Apply(ctx, cmd)
}

// fakeServiceNode is a follower or leader with scripted behaviour for the
// forwarding and membership reads of Service.
type fakeServiceNode struct {
	*fakeRaft
	localErr error
}

func (f *fakeServiceNode) ApplyLocal(context.Context, *pb.Command) (cluster.ApplyResult, error) {
	return cluster.ApplyResult{}, f.localErr
}

// levelState reports a fixed command level and fails the reads it is told to.
type levelState struct {
	store.State
	level    uint32
	levelErr error
	nodes    []store.Node
	nodesErr error
	revoked  []store.RevokedNode
	revErr   error
}

func (l levelState) CommandLevel(context.Context) (uint32, error) { return l.level, l.levelErr }
func (l levelState) ListNodes(context.Context) ([]store.Node, error) {
	return l.nodes, l.nodesErr
}
func (l levelState) ListRevokedNodes(context.Context) ([]store.RevokedNode, error) {
	return l.revoked, l.revErr
}

// fakeClusterClient records Join and RenewCertificate calls.
type fakeClusterClient struct {
	pb.ClusterServiceClient
	joinResp  *pb.JoinResponse
	joinErr   error
	renewResp *pb.RenewCertificateResponse
	renewErr  error
	gotJoinMD metadata.MD
	gotRenew  *pb.RenewCertificateRequest
}

func (c *fakeClusterClient) Join(ctx context.Context, _ *pb.JoinRequest, _ ...grpc.CallOption) (*pb.JoinResponse, error) {
	c.gotJoinMD, _ = metadata.FromOutgoingContext(ctx)
	return c.joinResp, c.joinErr
}

func (c *fakeClusterClient) RenewCertificate(_ context.Context, req *pb.RenewCertificateRequest, _ ...grpc.CallOption) (*pb.RenewCertificateResponse, error) {
	c.gotRenew = req
	return c.renewResp, c.renewErr
}

func dialing(c pb.ClusterServiceClient, err error) func(string) (pb.ClusterServiceClient, func(), error) {
	return func(string) (pb.ClusterServiceClient, func(), error) { return c, func() {}, err }
}

// joinCSR returns a CSR of the default algorithm.
func joinCSR(t *testing.T) []byte {
	t.Helper()
	key, err := pki.NewKey(pki.DefaultAlgorithm)
	if err != nil {
		t.Fatal(err)
	}
	der, err := pki.NewCSR(key)
	if err != nil {
		t.Fatal(err)
	}
	return der
}

// tokenFor creates a join token for the role and returns its ID and secret.
func tokenFor(t *testing.T, e *probeJoinEnv, role pki.Role) (string, string) {
	t.Helper()
	tenant, actor := "", (*pb.Actor)(nil)
	if role == pki.RoleProbe {
		// Tenant-bound probe tokens are only created by a signed-in user (ADR 0035).
		tenant = cluster.DefaultTenantID
		actor = &pb.Actor{Kind: pb.Actor_KIND_USER, Id: "u-admin", Name: "Admin"}
	}
	raw, _, err := e.auth.CreateJoinTokenFor(e.ctx, role, tenant, time.Hour, actor)
	if err != nil {
		t.Fatal(err)
	}
	tok, err := pki.ParseJoinToken(raw)
	if err != nil {
		t.Fatal(err)
	}
	return tok.ID, tok.Secret
}

// leafOf issues a certificate for the identity and returns it for a peer context.
func leafOf(t *testing.T, e *probeJoinEnv, id pki.Identity) *x509.Certificate {
	t.Helper()
	if id.Role == pki.RoleVoter {
		issued, err := e.auth.IssueSelf(e.ctx, id.NodeID, joinCSR(t))
		if err != nil {
			t.Fatal(err)
		}
		return issued.Leaf
	}
	raw, _, err := e.auth.CreateJoinTokenFor(e.ctx, id.Role, id.TenantID, time.Hour,
		&pb.Actor{Kind: pb.Actor_KIND_USER, Id: "u-admin", Name: "Admin"})
	if err != nil {
		t.Fatal(err)
	}
	issued, err := e.auth.Redeem(e.ctx, raw, id.NodeID, joinCSR(t))
	if err != nil {
		t.Fatal(err)
	}
	return issued.Leaf
}

// newServiceEnv is the probe join environment with promotion polling wired
// the way the node sets it up: an unreachable nonvoter simply stays pending.
func newServiceEnv(t *testing.T) *probeJoinEnv {
	t.Helper()
	e := newProbeJoinEnv(t)
	e.mgr.Status = statusOf(nil)
	e.mgr.PromotePoll = time.Millisecond
	return e
}

// noCAState reports that no cluster CA exists yet.
type noCAState struct{ store.State }

func (noCAState) ListClusterCAs(context.Context) ([]store.ClusterCA, error) { return nil, nil }

// ecCSR returns a CSR with a classical key, which the cluster CA rejects.
func ecCSR(t *testing.T) []byte {
	t.Helper()
	key, err := pki.NewKey(pki.ECDSAP256)
	if err != nil {
		t.Fatal(err)
	}
	der, err := pki.NewCSR(key)
	if err != nil {
		t.Fatal(err)
	}
	return der
}

// fakeLeaderService is a service on a scripted leader: membership and the
// promotion of nonvoters run against the fake configuration.
func fakeLeaderService(t *testing.T, e *probeJoinEnv, raft *fakeRaft) *Service {
	t.Helper()
	raft.leader.Store(true)
	t.Cleanup(func() { raft.leader.Store(false) }) // ends background promotions
	mgr := &Manager{Raft: raft, State: e.state, Log: quietLog(), PromotePoll: time.Millisecond,
		Status: statusOf(nil)}
	return &Service{Node: &fakeServiceNode{fakeRaft: raft}, State: e.state, Authority: e.auth,
		Manager: mgr, KEK: e.svc.KEK, KEKFingerprint: e.svc.KEKFingerprint, Log: quietLog()}
}

func codeOf(err error) codes.Code { return status.Code(err) }

func TestServiceJoinFollowerForwardsOnce(t *testing.T) {
	e := newServiceEnv(t)
	raft := &fakeRaft{selfID: "f1", leaderAddr: "10.0.0.1:8443"}
	node := &fakeServiceNode{fakeRaft: raft}
	svc := &Service{Node: node, State: e.state, Authority: e.auth, Manager: e.mgr, KEK: e.svc.KEK, Log: quietLog()}
	req := &pb.JoinRequest{TokenId: "t", Node: &pb.NodeInfo{Id: uuid.NewString(), AdvertiseAddr: "10.0.0.9:8443"}}

	t.Run("forwarded to the leader", func(t *testing.T) {
		c := &fakeClusterClient{joinResp: &pb.JoinResponse{ClusterId: "c"}}
		svc.DialLeader = dialing(c, nil)
		resp, err := svc.Join(e.ctx, req)
		if err != nil || resp.GetClusterId() != "c" {
			t.Fatalf("resp=%v err=%v", resp, err)
		}
		if vals := c.gotJoinMD.Get(forwardedKey); len(vals) != 1 {
			t.Fatalf("forwarded marker missing: %v", c.gotJoinMD)
		}
	})

	t.Run("a second hop is refused", func(t *testing.T) {
		ctx := metadata.NewIncomingContext(e.ctx, metadata.Pairs(forwardedKey, "1"))
		if _, err := svc.Join(ctx, req); codeOf(err) != codes.Unavailable {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("no leader known", func(t *testing.T) {
		raft.leaderAddr = ""
		defer func() { raft.leaderAddr = "10.0.0.1:8443" }()
		if _, err := svc.Join(e.ctx, req); codeOf(err) != codes.Unavailable {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("leader cannot be dialed", func(t *testing.T) {
		svc.DialLeader = dialing(nil, errors.New("refused"))
		if _, err := svc.Join(e.ctx, req); codeOf(err) != codes.Unavailable {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("leader rejects the join", func(t *testing.T) {
		c := &fakeClusterClient{joinErr: status.Error(codes.PermissionDenied, "invalid join token")}
		svc.DialLeader = dialing(c, nil)
		if _, err := svc.Join(e.ctx, req); codeOf(err) != codes.PermissionDenied {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("anonymous tokenless join is rejected before forwarding", func(t *testing.T) {
		c := &fakeClusterClient{joinResp: &pb.JoinResponse{ClusterId: "c"}}
		svc.DialLeader = dialing(c, nil)
		tokenless := &pb.JoinRequest{Node: &pb.NodeInfo{Id: "f1", AdvertiseAddr: "10.9.9.9:8443", Role: pb.NodeInfo_ROLE_VOTER}}
		if _, err := svc.Join(e.ctx, tokenless); codeOf(err) != codes.PermissionDenied {
			t.Fatalf("err = %v, want PermissionDenied", err)
		}
		if c.gotJoinMD != nil {
			t.Fatal("anonymous tokenless join was forwarded to leader")
		}
	})

	t.Run("follower with nil DialLeader returns Unavailable", func(t *testing.T) {
		s := *svc
		s.DialLeader = nil
		if _, err := s.Join(e.ctx, req); codeOf(err) != codes.Unavailable {
			t.Fatalf("err = %v, want Unavailable", err)
		}
	})
}

func TestServiceJoinLeaderValidation(t *testing.T) {
	e := newServiceEnv(t)
	voterNode := func() *fakeRaft { return &fakeRaft{leaderAddr: "x"} }
	raft := voterNode()
	svc := fakeLeaderService(t, e, raft)
	tokID, tokSecret := tokenFor(t, e, pki.RoleVoter)
	validVoter := func(id string) *pb.JoinRequest {
		return &pb.JoinRequest{TokenId: tokID, TokenSecret: tokSecret, CsrDer: joinCSR(t),
			Node: &pb.NodeInfo{Id: id, AdvertiseAddr: "10.0.0.20:8443", Role: pb.NodeInfo_ROLE_VOTER, MaxCommandVersion: 99}}
	}

	t.Run("node ID is not a UUID", func(t *testing.T) {
		if _, err := svc.Join(e.ctx, validVoter("not-a-uuid")); codeOf(err) != codes.InvalidArgument {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("voter address without port", func(t *testing.T) {
		req := validVoter(uuid.NewString())
		req.Node.AdvertiseAddr = "10.0.0.20"
		if _, err := svc.Join(e.ctx, req); codeOf(err) != codes.InvalidArgument {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("address used by another node", func(t *testing.T) {
		before, _, _ := raft.Members()
		raft.setMembers(append(before, cluster.Member{ID: "other", Address: "10.0.0.20:8443", Voter: true})...)
		defer raft.setMembers(before...)
		if _, err := svc.Join(e.ctx, validVoter(uuid.NewString())); codeOf(err) != codes.AlreadyExists {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("membership cannot be read", func(t *testing.T) {
		raft.membersErr = errors.New("config unreadable")
		defer func() { raft.membersErr = nil }()
		if _, err := svc.Join(e.ctx, validVoter(uuid.NewString())); codeOf(err) != codes.Unavailable {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("binary below the cluster command level", func(t *testing.T) {
		req := validVoter(uuid.NewString())
		req.Node.MaxCommandVersion = 1
		_, err := svc.Join(e.ctx, req)
		if codeOf(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), upgradeRequiredText) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("binary without a version counts as the base level", func(t *testing.T) {
		req := validVoter(uuid.NewString())
		req.Node.MaxCommandVersion = 0
		if _, err := svc.Join(e.ctx, req); codeOf(err) != codes.FailedPrecondition {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("command level cannot be read", func(t *testing.T) {
		s := *svc
		s.State = levelState{State: e.state, levelErr: errors.New("db")}
		if _, err := s.Join(e.ctx, validVoter(uuid.NewString())); codeOf(err) != codes.Unavailable {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("token of another role", func(t *testing.T) {
		probeTok, probeSecret := tokenFor(t, e, pki.RoleProbe)
		req := validVoter(uuid.NewString())
		req.TokenId, req.TokenSecret = probeTok, probeSecret
		if _, err := svc.Join(e.ctx, req); codeOf(err) != codes.PermissionDenied || !strings.Contains(err.Error(), "another role") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("wrong token secret", func(t *testing.T) {
		req := validVoter(uuid.NewString())
		req.TokenSecret = strings.Repeat("A", len(tokSecret))
		if _, err := svc.Join(e.ctx, req); codeOf(err) != codes.PermissionDenied {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("CSR of another algorithm is an argument error", func(t *testing.T) {
		req := validVoter(uuid.NewString())
		req.CsrDer = ecCSR(t)
		if _, err := svc.Join(e.ctx, req); codeOf(err) != codes.InvalidArgument {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("cluster CA not ready", func(t *testing.T) {
		s := *svc
		s.Authority = &clusterpki.Authority{State: noCAState{State: e.state}, Cluster: e.node, Keyring: e.auth.Keyring}
		if _, err := s.Join(e.ctx, validVoter(uuid.NewString())); codeOf(err) != codes.Unavailable {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("invalid token does not leak in-use address or command level", func(t *testing.T) {
		before, _, _ := raft.Members()
		raft.setMembers(append(before, cluster.Member{ID: "secret-member-id", Address: "10.0.0.20:8443", Voter: true})...)
		defer raft.setMembers(before...)
		req := &pb.JoinRequest{
			TokenId: "bad-id", TokenSecret: "bad-secret", CsrDer: joinCSR(t),
			Node: &pb.NodeInfo{Id: uuid.NewString(), AdvertiseAddr: "10.0.0.20:8443", Role: pb.NodeInfo_ROLE_VOTER, MaxCommandVersion: 1},
		}
		_, err := svc.Join(e.ctx, req)
		if codeOf(err) != codes.PermissionDenied || strings.Contains(err.Error(), "secret-member-id") || strings.Contains(err.Error(), upgradeRequiredText) {
			t.Fatalf("err = %v, want PermissionDenied without leaking member ID or command level", err)
		}
	})

	t.Run("probe token on voter join does not leak in-use address", func(t *testing.T) {
		before, _, _ := raft.Members()
		raft.setMembers(append(before, cluster.Member{ID: "secret-member-id", Address: "10.0.0.20:8443", Voter: true})...)
		defer raft.setMembers(before...)
		probeTok, probeSecret := tokenFor(t, e, pki.RoleProbe)
		req := validVoter(uuid.NewString())
		req.TokenId, req.TokenSecret = probeTok, probeSecret
		_, err := svc.Join(e.ctx, req)
		if codeOf(err) != codes.PermissionDenied || strings.Contains(err.Error(), "secret-member-id") {
			t.Fatalf("err = %v, want PermissionDenied without leaking member ID", err)
		}
	})

	t.Run("oversized join request fields rejected", func(t *testing.T) {
		cases := []*pb.JoinRequest{
			{TokenId: strings.Repeat("a", 129), Node: &pb.NodeInfo{Id: uuid.NewString()}},
			{TokenId: tokID, TokenSecret: strings.Repeat("a", 257), Node: &pb.NodeInfo{Id: uuid.NewString()}},
			{TokenId: tokID, TokenSecret: tokSecret, CsrDer: make([]byte, 16385), Node: &pb.NodeInfo{Id: uuid.NewString()}},
			{TokenId: tokID, TokenSecret: tokSecret, Node: &pb.NodeInfo{Id: uuid.NewString(), AdvertiseAddr: strings.Repeat("a", 257)}},
			{TokenId: tokID, TokenSecret: tokSecret, Node: &pb.NodeInfo{Id: uuid.NewString(), Name: strings.Repeat("a", 257)}},
			{TokenId: tokID, TokenSecret: tokSecret, Node: &pb.NodeInfo{Id: uuid.NewString(), Incarnation: strings.Repeat("a", 65)}},
			{TokenId: tokID, TokenSecret: tokSecret, Node: &pb.NodeInfo{Id: uuid.NewString(), Region: strings.Repeat("a", 65)}},
			{TokenId: tokID, TokenSecret: tokSecret, Node: &pb.NodeInfo{Id: uuid.NewString(), Version: strings.Repeat("a", 65)}},
			{TokenId: tokID, TokenSecret: tokSecret, Node: &pb.NodeInfo{Id: uuid.NewString(), Capabilities: make([]string, 33)}},
			{TokenId: tokID, TokenSecret: tokSecret, Node: &pb.NodeInfo{Id: uuid.NewString(), Capabilities: []string{strings.Repeat("a", 65)}}},
			{TokenId: tokID, TokenSecret: tokSecret, Node: &pb.NodeInfo{Id: uuid.NewString(), Labels: map[string]string{"k": strings.Repeat("v", 129)}}},
		}
		for i, c := range cases {
			if _, err := svc.Join(e.ctx, c); codeOf(err) != codes.InvalidArgument {
				t.Errorf("case %d: err = %v, want InvalidArgument", i, err)
			}
		}
	})

	t.Run("probe join with existing raft member ID is rejected and token stays unspent", func(t *testing.T) {
		memberID := uuid.NewString()
		before, _, _ := raft.Members()
		raft.setMembers(append(before, cluster.Member{ID: memberID, Address: "10.0.0.99:8443", Voter: true})...)
		defer raft.setMembers(before...)
		probeTok, probeSecret := tokenFor(t, e, pki.RoleProbe)
		req := &pb.JoinRequest{
			TokenId: probeTok, TokenSecret: probeSecret, CsrDer: joinCSR(t),
			Node: &pb.NodeInfo{Id: memberID, Name: "collision", Role: pb.NodeInfo_ROLE_PROBE},
		}
		if _, err := svc.Join(e.ctx, req); codeOf(err) != codes.AlreadyExists {
			t.Fatalf("err = %v, want AlreadyExists", err)
		}
		stored, err := e.state.GetJoinToken(e.ctx, probeTok)
		if err != nil {
			t.Fatal(err)
		}
		if stored.UsedMs != 0 {
			t.Fatalf("join token was spent despite rejected member ID collision")
		}
	})
}

func TestServiceJoinVoterEnrollment(t *testing.T) {
	e := newServiceEnv(t)
	raft := &fakeRaft{leaderAddr: "x"}
	svc := fakeLeaderService(t, e, raft)
	keys, err := e.state.ListSecretKeys(e.ctx)
	if err != nil || len(keys) == 0 {
		t.Fatalf("data keys = %v, %v", keys, err)
	}
	svc.KEKFingerprint = keys[0].KEKFingerprint
	tokID, tokSecret := tokenFor(t, e, pki.RoleVoter)
	id := uuid.NewString()
	req := &pb.JoinRequest{TokenId: tokID, TokenSecret: tokSecret, CsrDer: joinCSR(t),
		Node: &pb.NodeInfo{Id: id, AdvertiseAddr: "10.0.0.30:8443", Role: pb.NodeInfo_ROLE_VOTER, MaxCommandVersion: 99}}

	resp, err := svc.Join(e.ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.GetClusterId() == "" || len(resp.GetCertificateChainDer()) != 2 || len(resp.GetCaBundleDer()) == 0 {
		t.Fatalf("response lacks certificate material: %+v", resp)
	}
	if resp.GetKekFingerprint() != svc.KEKFingerprint {
		t.Errorf("KEK fingerprint = %q", resp.GetKekFingerprint())
	}
	if len(resp.GetKek()) != 0 {
		t.Error("an external master key was handed to a joiner")
	}
	members, _, err := raft.Members()
	if err != nil {
		t.Fatal(err)
	}
	if len(members) != 1 || members[0].ID != id {
		t.Fatalf("members = %+v, want the joined node", members)
	}

	// The same token cannot join twice.
	if _, err := svc.Join(e.ctx, req); codeOf(err) != codes.PermissionDenied {
		t.Fatalf("second join with the token: err = %v", err)
	}

	// A voter whose enrollment fails in the cluster gets Unavailable.
	tokID2, tokSecret2 := tokenFor(t, e, pki.RoleVoter)
	raft.addNonvoterErr = errors.New("timeout")
	defer func() { raft.addNonvoterErr = nil }()
	req2 := &pb.JoinRequest{TokenId: tokID2, TokenSecret: tokSecret2, CsrDer: joinCSR(t),
		Node: &pb.NodeInfo{Id: uuid.NewString(), AdvertiseAddr: "10.0.0.31:8443", Role: pb.NodeInfo_ROLE_VOTER, MaxCommandVersion: 99}}
	if _, err := svc.Join(e.ctx, req2); codeOf(err) != codes.Unavailable {
		t.Fatalf("enrollment failure: err = %v", err)
	}
}

func TestServiceJoinProbeEnrollment(t *testing.T) {
	e := newServiceEnv(t)
	raft := &fakeServiceNode{fakeRaft: &fakeRaft{leaderAddr: "x"}}
	raft.leader.Store(true)
	svc := &Service{Node: hookNode{Node: e.node}, State: e.state, Authority: e.auth, Manager: e.mgr, KEK: e.svc.KEK, Log: quietLog()}
	probeReq := func() *pb.JoinRequest {
		tokID, tokSecret := tokenFor(t, e, pki.RoleProbe)
		return &pb.JoinRequest{TokenId: tokID, TokenSecret: tokSecret, CsrDer: joinCSR(t),
			Node: &pb.NodeInfo{Id: uuid.NewString(), Name: "p", Role: pb.NodeInfo_ROLE_PROBE, MaxCommandVersion: 1}}
	}

	t.Run("registration fails in the cluster", func(t *testing.T) {
		s := *svc
		s.Node = hookNode{Node: e.node, hook: func(cmd *pb.Command) (cluster.ApplyResult, error, bool) {
			return cluster.ApplyResult{}, cluster.ErrNotApplied, cmd.GetRegisterProbe() != nil
		}}
		if _, err := s.Join(e.ctx, probeReq()); codeOf(err) != codes.Unavailable {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("registration result carries a command error", func(t *testing.T) {
		s := *svc
		s.Node = hookNode{Node: e.node, hook: func(cmd *pb.Command) (cluster.ApplyResult, error, bool) {
			return cluster.ApplyResult{Err: &cluster.CommandError{Code: "invalid", Message: "bad"}}, nil, cmd.GetRegisterProbe() != nil
		}}
		if _, err := s.Join(e.ctx, probeReq()); codeOf(err) != codes.Unavailable {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("registration not enabled yet is deferred", func(t *testing.T) {
		s := *svc
		s.Node = hookNode{Node: e.node, hook: func(cmd *pb.Command) (cluster.ApplyResult, error, bool) {
			if cmd.GetRegisterProbe() == nil {
				return cluster.ApplyResult{}, nil, false
			}
			return cluster.ApplyResult{Err: &cluster.CommandError{Code: cluster.CodeNotEnabled, Message: "later"}}, nil, true
		}}
		resp, err := s.Join(e.ctx, probeReq())
		if err != nil || len(resp.GetCertificateChainDer()) != 2 {
			t.Fatalf("resp=%v err=%v", resp, err)
		}
	})

	t.Run("command level below the probe level defers registration", func(t *testing.T) {
		s := *svc
		s.State = levelState{State: e.state, level: 1}
		resp, err := s.Join(e.ctx, probeReq())
		if err != nil || resp == nil {
			t.Fatalf("resp=%v err=%v", resp, err)
		}
	})

	t.Run("command level cannot be read", func(t *testing.T) {
		s := *svc
		s.State = levelState{State: e.state, levelErr: errors.New("db")}
		if _, err := s.Join(e.ctx, probeReq()); codeOf(err) != codes.Unavailable {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("a probe is registered in the cluster", func(t *testing.T) {
		req := probeReq()
		resp, err := svc.Join(e.ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		nodes, err := e.state.ListNodes(e.ctx)
		if err != nil {
			t.Fatal(err)
		}
		var found bool
		for _, n := range nodes {
			found = found || (n.ID == req.GetNode().GetId() && n.Role == store.NodeRoleProbe)
		}
		if !found || len(resp.GetVoters()) == 0 {
			t.Fatalf("registered = %v, voters = %d", found, len(resp.GetVoters()))
		}
	})
}

func TestServiceRenewCertificate(t *testing.T) {
	e := newServiceEnv(t)
	probeID := uuid.NewString()
	registerProbe(t, e, probeID)
	probeLeaf := leafOf(t, e, pki.Identity{ClusterID: e.clusterID(t), NodeID: probeID, Role: pki.RoleProbe, TenantID: cluster.DefaultTenantID})
	voterID := uuid.NewString()
	voterLeaf := leafOf(t, e, pki.Identity{ClusterID: e.clusterID(t), NodeID: voterID, Role: pki.RoleVoter})

	leader := &fakeServiceNode{fakeRaft: &fakeRaft{leaderAddr: "10.0.0.1:8443", members: []cluster.Member{{ID: voterID, Address: "v", Voter: true}}}}
	leader.leader.Store(true)
	follower := &fakeServiceNode{fakeRaft: &fakeRaft{leaderAddr: "10.0.0.1:8443", selfID: "f"}}
	csr := joinCSR(t)
	base := func(n Node) *Service {
		return &Service{Node: n, State: e.state, Authority: e.auth, Manager: e.mgr, Log: quietLog()}
	}

	t.Run("no client certificate", func(t *testing.T) {
		if _, err := base(leader).RenewCertificate(e.ctx, &pb.RenewCertificateRequest{CsrDer: csr}); codeOf(err) != codes.Unauthenticated {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("leader renews a probe", func(t *testing.T) {
		resp, err := base(leader).RenewCertificate(peerCtxWithCert(e.ctx, probeLeaf), &pb.RenewCertificateRequest{CsrDer: csr})
		if err != nil || len(resp.GetCertificateChainDer()) != 2 {
			t.Fatalf("resp=%v err=%v", resp, err)
		}
	})

	t.Run("leader renews a voter", func(t *testing.T) {
		if _, err := base(leader).RenewCertificate(peerCtxWithCert(e.ctx, voterLeaf), &pb.RenewCertificateRequest{CsrDer: csr}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("invalid CSR is an argument error", func(t *testing.T) {
		if _, err := base(leader).RenewCertificate(peerCtxWithCert(e.ctx, voterLeaf), &pb.RenewCertificateRequest{CsrDer: []byte("x")}); codeOf(err) != codes.InvalidArgument {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("follower refuses a voter and points to the leader", func(t *testing.T) {
		_, err := base(follower).RenewCertificate(peerCtxWithCert(e.ctx, voterLeaf), &pb.RenewCertificateRequest{CsrDer: csr})
		if codeOf(err) != codes.FailedPrecondition {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("follower forwards a probe renewal once", func(t *testing.T) {
		c := &fakeClusterClient{renewResp: &pb.RenewCertificateResponse{CertificateChainDer: [][]byte{{1}, {2}}}}
		s := base(follower)
		s.DialLeader = dialing(c, nil)
		resp, err := s.RenewCertificate(peerCtxWithCert(e.ctx, probeLeaf), &pb.RenewCertificateRequest{CsrDer: csr})
		if err != nil || len(resp.GetCertificateChainDer()) != 2 {
			t.Fatalf("resp=%v err=%v", resp, err)
		}
		if c.gotRenew.GetForwardNodeId() != probeID || c.gotRenew.GetForwardTenantId() != cluster.DefaultTenantID || len(c.gotRenew.GetForwardCertificateDer()) == 0 {
			t.Fatalf("forwarded request = %+v", c.gotRenew)
		}
	})

	t.Run("forwarded probe renewal without a reachable leader", func(t *testing.T) {
		s := base(follower)
		if _, err := s.RenewCertificate(peerCtxWithCert(e.ctx, probeLeaf), &pb.RenewCertificateRequest{CsrDer: csr}); codeOf(err) != codes.Unavailable {
			t.Fatalf("no DialLeader: err = %v", err)
		}
		s.DialLeader = dialing(nil, errors.New("refused"))
		if _, err := s.RenewCertificate(peerCtxWithCert(e.ctx, probeLeaf), &pb.RenewCertificateRequest{CsrDer: csr}); codeOf(err) != codes.Unavailable {
			t.Fatalf("dial failure: err = %v", err)
		}
	})

	t.Run("forwarding loop is refused", func(t *testing.T) {
		s := base(follower)
		s.DialLeader = dialing(&fakeClusterClient{}, nil)
		ctx := metadata.NewIncomingContext(peerCtxWithCert(e.ctx, probeLeaf), metadata.Pairs(forwardedKey, "1"))
		if _, err := s.RenewCertificate(ctx, &pb.RenewCertificateRequest{CsrDer: csr}); codeOf(err) != codes.Unavailable {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("probe forwarded by a probe is refused", func(t *testing.T) {
		_, err := base(leader).RenewCertificate(peerCtxWithCert(e.ctx, probeLeaf),
			&pb.RenewCertificateRequest{CsrDer: csr, ForwardNodeId: "other"})
		if codeOf(err) != codes.PermissionDenied {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("voter forwards a probe renewal to a follower", func(t *testing.T) {
		_, err := base(follower).RenewCertificate(peerCtxWithCert(e.ctx, voterLeaf),
			&pb.RenewCertificateRequest{CsrDer: csr, ForwardNodeId: probeID})
		if codeOf(err) != codes.FailedPrecondition {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("voter forwards a probe renewal with a broken certificate", func(t *testing.T) {
		_, err := base(leader).RenewCertificate(peerCtxWithCert(e.ctx, voterLeaf),
			&pb.RenewCertificateRequest{CsrDer: csr, ForwardNodeId: probeID, ForwardCertificateDer: []byte("junk")})
		if codeOf(err) != codes.InvalidArgument {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("non-member voter cannot forward a probe renewal", func(t *testing.T) {
		removedLeaf := leafOf(t, e, pki.Identity{ClusterID: e.clusterID(t), NodeID: uuid.NewString(), Role: pki.RoleVoter})
		_, err := base(leader).RenewCertificate(peerCtxWithCert(e.ctx, removedLeaf),
			&pb.RenewCertificateRequest{CsrDer: csr, ForwardNodeId: probeID, ForwardTenantId: cluster.DefaultTenantID, ForwardCertificateDer: probeLeaf.Raw})
		if codeOf(err) != codes.PermissionDenied {
			t.Fatalf("err = %v, want PermissionDenied", err)
		}
	})

	t.Run("renewal racing node removal revokes newly issued leaf", func(t *testing.T) {
		if _, err := e.node.Apply(e.ctx, cluster.NewSetFeatureLevel(uuid.NewString(), cluster.CommandVersion)); err != nil {
			t.Fatal(err)
		}
		raceProbe := uuid.NewString()
		registerProbe(t, e, raceProbe)
		raceLeaf := leafOf(t, e, pki.Identity{ClusterID: e.clusterID(t), NodeID: raceProbe, Role: pki.RoleProbe, TenantID: cluster.DefaultTenantID})
		s := base(leader)
		revoked := false
		// Simulate RevokeNode landing after the initial stillMember check and before the post-issue check.
		st := &raceRevokeState{State: e.state, target: raceProbe}
		s.State = st
		s.Authority = &clusterpki.Authority{State: st, Cluster: hookNode{Node: e.node, hook: func(cmd *pb.Command) (cluster.ApplyResult, error, bool) {
			if cmd.GetRecordIssuedCertificate() != nil {
				st.triggerRevoke = true
			}
			if cmd.GetRevokeCertificate() != nil {
				revoked = true
			}
			return cluster.ApplyResult{}, nil, false
		}}, Keyring: e.auth.Keyring}
		if _, err := s.RenewCertificate(peerCtxWithCert(e.ctx, raceLeaf), &pb.RenewCertificateRequest{CsrDer: csr}); codeOf(err) != codes.PermissionDenied {
			t.Fatalf("err = %v, want PermissionDenied", err)
		}
		if !revoked {
			t.Fatal("expected newly issued certificate to be revoked after racing removal")
		}
	})

	t.Run("voter forwards a probe renewal on the leader", func(t *testing.T) {
		_, err := base(leader).RenewCertificate(peerCtxWithCert(e.ctx, voterLeaf),
			&pb.RenewCertificateRequest{CsrDer: csr, ForwardNodeId: probeID, ForwardTenantId: cluster.DefaultTenantID, ForwardCertificateDer: probeLeaf.Raw})
		if err != nil {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("a removed node is refused", func(t *testing.T) {
		revoked := levelState{State: e.state, revoked: []store.RevokedNode{{NodeID: probeID}}}
		s := base(leader)
		s.State = revoked
		if _, err := s.RenewCertificate(peerCtxWithCert(e.ctx, probeLeaf), &pb.RenewCertificateRequest{CsrDer: csr}); codeOf(err) != codes.PermissionDenied {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("revocation list cannot be read", func(t *testing.T) {
		s := base(leader)
		s.State = levelState{State: e.state, revErr: errors.New("db")}
		if _, err := s.RenewCertificate(peerCtxWithCert(e.ctx, probeLeaf), &pb.RenewCertificateRequest{CsrDer: csr}); codeOf(err) != codes.Unavailable {
			t.Fatalf("err = %v", err)
		}
	})
}

// registerProbe stores a probe of the default tenant in the cluster state.
func registerProbe(t *testing.T, e *probeJoinEnv, id string) {
	t.Helper()
	res, err := e.node.Apply(e.ctx, cluster.NewRegisterProbe(uuid.NewString(), store.Node{
		ID: id, Name: "probe", Role: store.NodeRoleProbe, OwnerTenantID: cluster.DefaultTenantID}))
	if err == nil {
		err = res.Err
	}
	if err != nil {
		t.Fatal(err)
	}
}

// clusterID returns the cluster ID of the fixture's CA.
func (e *probeJoinEnv) clusterID(t *testing.T) string {
	t.Helper()
	bundle, id, err := e.auth.Bundle(e.ctx)
	if err != nil || len(bundle) == 0 {
		t.Fatal(err)
	}
	return id
}

func TestServiceStillMemberRules(t *testing.T) {
	e := newServiceEnv(t)
	voterID := uuid.NewString()
	leader := &fakeServiceNode{fakeRaft: &fakeRaft{members: []cluster.Member{{ID: voterID, Voter: true}}}}
	leader.leader.Store(true)
	s := &Service{Node: leader, State: e.state, Authority: e.auth, Manager: e.mgr, Log: quietLog()}
	unknownRole := pki.Identity{NodeID: "x", Role: pki.Role("admin")}

	if err := s.stillMember(e.ctx, unknownRole); codeOf(err) != codes.PermissionDenied {
		t.Fatalf("unknown role: %v", err)
	}
	if err := s.stillMember(e.ctx, pki.Identity{NodeID: voterID, Role: pki.RoleVoter}); err != nil {
		t.Fatalf("voter member: %v", err)
	}
	if err := s.stillMember(e.ctx, pki.Identity{NodeID: "gone", Role: pki.RoleVoter}); codeOf(err) != codes.PermissionDenied {
		t.Fatalf("voter not in configuration: %v", err)
	}
	leader.membersErr = errors.New("raft")
	if err := s.stillMember(e.ctx, pki.Identity{NodeID: voterID, Role: pki.RoleVoter}); codeOf(err) != codes.Unavailable {
		t.Fatalf("configuration unreadable: %v", err)
	}
	leader.membersErr = nil

	probe := pki.Identity{NodeID: "p1", Role: pki.RoleProbe, TenantID: "t1"}
	s2 := *s
	s2.State = levelState{State: e.state, levelErr: errors.New("db")}
	if err := s2.stillMember(e.ctx, probe); codeOf(err) != codes.Unavailable {
		t.Fatalf("level unreadable: %v", err)
	}
	s2.State = levelState{State: e.state, level: 1}
	if err := s2.stillMember(e.ctx, probe); err != nil {
		t.Fatalf("below probe level the probe is accepted: %v", err)
	}
	s2.State = levelState{State: e.state, level: cluster.ProbeCommandLevel, nodesErr: errors.New("db")}
	if err := s2.stillMember(e.ctx, probe); codeOf(err) != codes.Unavailable {
		t.Fatalf("nodes unreadable: %v", err)
	}
	s2.State = levelState{State: e.state, level: cluster.ProbeCommandLevel, nodes: []store.Node{
		{ID: "p1", Role: store.NodeRoleProbe, OwnerTenantID: "t1"}}}
	if err := s2.stillMember(e.ctx, probe); err != nil {
		t.Fatalf("registered probe: %v", err)
	}
	if err := s2.stillMember(e.ctx, pki.Identity{NodeID: "p1", Role: pki.RoleProbe, TenantID: "other"}); codeOf(err) != codes.PermissionDenied {
		t.Fatalf("probe of another tenant: %v", err)
	}
}

func TestServiceUpdateAddress(t *testing.T) {
	e := newServiceEnv(t)
	voterID := uuid.NewString()
	raft := &fakeRaft{leaderAddr: "x", members: []cluster.Member{{ID: voterID, Address: "old:1", Voter: true}}}
	voterLeaf := leafOf(t, e, pki.Identity{ClusterID: e.clusterID(t), NodeID: voterID, Role: pki.RoleVoter})
	probeID := uuid.NewString()
	registerProbe(t, e, probeID)
	probeLeaf := leafOf(t, e, pki.Identity{ClusterID: e.clusterID(t), NodeID: probeID, Role: pki.RoleProbe, TenantID: cluster.DefaultTenantID})
	move := func(id, addr string) *pb.JoinRequest {
		return &pb.JoinRequest{Node: &pb.NodeInfo{Id: id, AdvertiseAddr: addr, Role: pb.NodeInfo_ROLE_VOTER}}
	}
	s := fakeLeaderService(t, e, raft)

	t.Run("a probe cannot move a voter", func(t *testing.T) {
		if _, err := s.Join(peerCtxWithCert(e.ctx, probeLeaf), move(voterID, "10.1.1.1:1")); codeOf(err) != codes.PermissionDenied {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("a voter cannot move another node", func(t *testing.T) {
		if _, err := s.Join(peerCtxWithCert(e.ctx, voterLeaf), move(uuid.NewString(), "10.1.1.1:1")); codeOf(err) != codes.PermissionDenied {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("follower points to the leader", func(t *testing.T) {
		f := &fakeServiceNode{fakeRaft: &fakeRaft{leaderAddr: "x", selfID: "f"}}
		fs := &Service{Node: f, State: e.state, Authority: e.auth, Manager: e.mgr, Log: quietLog()}
		if _, err := fs.Join(peerCtxWithCert(e.ctx, voterLeaf), move(voterID, "10.1.1.1:1")); codeOf(err) != codes.FailedPrecondition {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("address without port", func(t *testing.T) {
		if _, err := s.Join(peerCtxWithCert(e.ctx, voterLeaf), move(voterID, "10.1.1.1")); codeOf(err) != codes.InvalidArgument {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("address held by another node", func(t *testing.T) {
		before, _, _ := raft.Members()
		raft.setMembers(append(before, cluster.Member{ID: "other", Address: "10.2.2.2:1", Voter: true})...)
		defer raft.setMembers(before...)
		if _, err := s.Join(peerCtxWithCert(e.ctx, voterLeaf), move(voterID, "10.2.2.2:1")); codeOf(err) != codes.AlreadyExists {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("cluster refuses the change", func(t *testing.T) {
		raft.addVoterErr = errors.New("conflict")
		defer func() { raft.addVoterErr = nil }()
		if _, err := s.Join(peerCtxWithCert(e.ctx, voterLeaf), move(voterID, "10.3.3.3:1")); codeOf(err) != codes.Unavailable {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("forwarded self address move is rejected", func(t *testing.T) {
		ctx := metadata.NewIncomingContext(peerCtxWithCert(e.ctx, voterLeaf), metadata.Pairs(forwardedKey, "1"))
		if _, err := s.Join(ctx, move(voterID, "10.5.5.5:1")); codeOf(err) != codes.PermissionDenied {
			t.Fatalf("err = %v, want PermissionDenied", err)
		}
		members, _, _ := raft.Members()
		if members[0].Address == "10.5.5.5:1" {
			t.Fatalf("follower address was changed by forwarded self-move: %+v", members[0])
		}
	})

	t.Run("the voter's own move succeeds", func(t *testing.T) {
		resp, err := s.Join(peerCtxWithCert(e.ctx, voterLeaf), move(voterID, "10.4.4.4:1"))
		if err != nil || resp.GetClusterId() == "" {
			t.Fatalf("resp=%v err=%v", resp, err)
		}
		members, _, _ := raft.Members()
		if members[0].Address != "10.4.4.4:1" || !members[0].Voter {
			t.Fatalf("member = %+v", members[0])
		}
	})
}

type raceRevokeState struct {
	store.State
	target        string
	triggerRevoke bool
}

func (s *raceRevokeState) ListRevokedNodes(ctx context.Context) ([]store.RevokedNode, error) {
	list, err := s.State.ListRevokedNodes(ctx)
	if err != nil {
		return nil, err
	}
	if s.triggerRevoke {
		list = append(list, store.RevokedNode{NodeID: s.target, RevokedMs: time.Now().UnixMilli()})
	}
	return list, nil
}
