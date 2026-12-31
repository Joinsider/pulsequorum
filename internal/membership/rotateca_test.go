// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package membership

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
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

// rotNode is the cluster node of a RotateCA test: the fake Raft of the
// fixture with a known leader address.
type rotNode struct {
	caTestRaft
	leaderAddr string
}

func (n rotNode) Leader() (string, string) { return n.leaderAddr, caSelf }

func (n rotNode) ApplyLocal(ctx context.Context, cmd *pb.Command) (cluster.ApplyResult, error) {
	return n.Apply(ctx, cmd)
}

// rotClient is the leader as a follower reaches it: it records the forwarded
// calls and answers with resp or err.
type rotClient struct {
	pb.ClusterServiceClient
	calls []rotCall
	resp  *pb.RotateCAResponse
	err   error
}

type rotCall struct {
	forwarded bool
	req       *pb.RotateCARequest
}

func (c *rotClient) RotateCA(ctx context.Context, req *pb.RotateCARequest, _ ...grpc.CallOption) (*pb.RotateCAResponse, error) {
	md, _ := metadata.FromOutgoingContext(ctx)
	c.calls = append(c.calls, rotCall{forwarded: len(md.Get(forwardedKey)) > 0, req: req})
	return c.resp, c.err
}

// rotLeaf issues a voter certificate of the test cluster for nodeID.
func rotLeaf(t *testing.T, nodeID string) *x509.Certificate {
	t.Helper()
	ca, err := pki.NewCA(caTestClusterID, pki.DefaultAlgorithm, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	key, err := pki.NewKey(pki.DefaultAlgorithm)
	if err != nil {
		t.Fatal(err)
	}
	csr, err := pki.NewCSR(key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := ca.Issue(csr, pki.Identity{ClusterID: caTestClusterID, NodeID: nodeID, Role: pki.RoleVoter}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return leaf
}

// rotService wires a RotateCA service to the fixture. The fixture is the
// leader unless leader is false; forwarding goes to leaderAddr via client.
func rotService(f *caFixture, leader bool, client *rotClient) *Service {
	f.leader = leader
	svc := &Service{
		Node:    rotNode{caTestRaft: caTestRaft{f: f}, leaderAddr: "leader:9443"},
		State:   caTestState{f: f},
		Rotator: f.rot,
	}
	if client != nil {
		svc.DialLeader = func(address string) (pb.ClusterServiceClient, func(), error) {
			if address != "leader:9443" {
				return nil, nil, fmt.Errorf("unexpected address %s", address)
			}
			return client, func() {}, nil
		}
	}
	return svc
}

// TestRotateCADirectOnLeader: the audit actor is the certificate of the caller;
// a requested_by on a direct call is ignored.
func TestRotateCADirectOnLeader(t *testing.T) {
	t.Parallel()
	f := newCAFixture(t)
	svc := rotService(f, true, nil)
	caller := "v2"
	ctx := peerCtxWithCert(context.Background(), rotLeaf(t, caller))
	_, err := svc.RotateCA(ctx, &pb.RotateCARequest{
		Action: pb.RotateCARequest_ACTION_ROTATE, Manual: true, RequestedBy: uuid.NewString(),
	})
	if err != nil {
		t.Fatalf("RotateCA: %v", err)
	}
	last := f.applied[len(f.applied)-1]
	if got := last.GetActor().GetId(); got != "cli:"+caller {
		t.Errorf("actor = %q, want cli:%s", got, caller)
	}
}

// TestRotateCAForwardedByFollower: a follower forwards once, names the calling
// node and does not trust a requested_by from the caller.
func TestRotateCAForwardedByFollower(t *testing.T) {
	t.Parallel()
	f := newCAFixture(t)
	client := &rotClient{resp: &pb.RotateCAResponse{Phase: caPhaseTrust}}
	svc := rotService(f, false, client)
	caller := "v2"
	ctx := peerCtxWithCert(context.Background(), rotLeaf(t, caller))
	st, err := svc.RotateCA(ctx, &pb.RotateCARequest{
		Action: pb.RotateCARequest_ACTION_ROTATE, Force: true, Manual: true, RequestedBy: uuid.NewString(),
	})
	if err != nil {
		t.Fatalf("RotateCA: %v", err)
	}
	if st.GetPhase() != caPhaseTrust {
		t.Errorf("answer = %v, want the leader's answer", st.GetPhase())
	}
	if len(client.calls) != 1 {
		t.Fatalf("forwarded %d times, want once", len(client.calls))
	}
	call := client.calls[0]
	if !call.forwarded {
		t.Error("the leader got no forwarding marker")
	}
	if call.req.GetRequestedBy() != caller {
		t.Errorf("requested_by = %q, want the calling node %q", call.req.GetRequestedBy(), caller)
	}
	if call.req.GetAction() != pb.RotateCARequest_ACTION_ROTATE || !call.req.GetForce() || !call.req.GetManual() {
		t.Errorf("forwarded request lost its fields: %v", call.req)
	}
	if len(f.applied) != 0 {
		t.Error("the follower applied a command itself")
	}
}

// TestRotateCAForwardedOnNonLeader: a forwarded call never goes on, even
// when the node that receives it is not the leader.
func TestRotateCAForwardedOnNonLeader(t *testing.T) {
	t.Parallel()
	f := newCAFixture(t)
	client := &rotClient{}
	svc := rotService(f, false, client)
	ctx := metadata.NewIncomingContext(peerCtxWithCert(context.Background(), rotLeaf(t, "v2")),
		metadata.Pairs(forwardedKey, "1"))
	_, err := svc.RotateCA(ctx, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_STATUS, RequestedBy: uuid.NewString()})
	if status.Code(err) != codes.Unavailable {
		t.Errorf("code = %v (%v), want Unavailable", status.Code(err), err)
	}
	if len(client.calls) != 0 {
		t.Error("a forwarded call was forwarded again")
	}
}

// TestRotateCAForwardedRequestValidation: the request of a forwarding voter
// must name a node ID.
func TestRotateCAForwardedRequestValidation(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		requestedBy string
		want        codes.Code
	}{
		{name: "no requested_by", requestedBy: "", want: codes.InvalidArgument},
		{name: "not a node ID", requestedBy: "v2", want: codes.InvalidArgument},
		{name: "valid node ID", requestedBy: uuid.NewString(), want: codes.OK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newCAFixture(t)
			svc := rotService(f, true, nil)
			ctx := metadata.NewIncomingContext(peerCtxWithCert(context.Background(), rotLeaf(t, "v2")),
				metadata.Pairs(forwardedKey, "1"))
			_, err := svc.RotateCA(ctx, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_STATUS, RequestedBy: tt.requestedBy})
			if status.Code(err) != tt.want {
				t.Errorf("code = %v (%v), want %v", status.Code(err), err, tt.want)
			}
		})
	}
}

// TestRotateCAForwardedActor: a forwarded rotation is recorded with the node
// that the forwarding voter named.
func TestRotateCAForwardedActor(t *testing.T) {
	t.Parallel()
	f := newCAFixture(t)
	svc := rotService(f, true, nil)
	named := uuid.NewString()
	ctx := metadata.NewIncomingContext(peerCtxWithCert(context.Background(), rotLeaf(t, "v2")),
		metadata.Pairs(forwardedKey, "1"))
	if _, err := svc.RotateCA(ctx, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_ROTATE, RequestedBy: named}); err != nil {
		t.Fatal(err)
	}
	if got := f.applied[len(f.applied)-1].GetActor().GetId(); got != "cli:"+named {
		t.Errorf("actor = %q, want cli:%s", got, named)
	}
}

// TestRotateCAFollowerWithoutLeader: a follower that knows no leader or cannot
// reach it answers Unavailable.
func TestRotateCAFollowerWithoutLeader(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		dial bool
	}{
		{name: "no DialLeader", dial: false},
		{name: "leader cannot be dialed", dial: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newCAFixture(t)
			svc := rotService(f, false, nil)
			if tt.dial {
				svc.DialLeader = func(string) (pb.ClusterServiceClient, func(), error) {
					return nil, nil, errors.New("connection refused")
				}
			}
			ctx := peerCtxWithCert(context.Background(), rotLeaf(t, "v2"))
			_, err := svc.RotateCA(ctx, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_STATUS})
			if status.Code(err) != codes.Unavailable {
				t.Errorf("code = %v (%v), want Unavailable", status.Code(err), err)
			}
		})
	}
}

// TestRotateCAPreconditions: a node without rotator and a call without
// certificate are refused before anything else happens.
func TestRotateCAPreconditions(t *testing.T) {
	t.Parallel()
	f := newCAFixture(t)
	svc := rotService(f, true, nil)
	svc.Rotator = nil
	ctx := peerCtxWithCert(context.Background(), rotLeaf(t, "v2"))
	if _, err := svc.RotateCA(ctx, &pb.RotateCARequest{}); status.Code(err) != codes.Unimplemented {
		t.Errorf("without rotator: %v, want Unimplemented", err)
	}

	svc = rotService(f, true, nil)
	if _, err := svc.RotateCA(context.Background(), &pb.RotateCARequest{}); status.Code(err) != codes.Unauthenticated {
		t.Errorf("without certificate: %v, want Unauthenticated", err)
	}

	revokedCtx := peerCtxWithCert(context.Background(), rotLeaf(t, "v2"))
	f.revoked = []store.RevokedNode{{NodeID: "v2"}}
	if _, err := svc.RotateCA(revokedCtx, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_STATUS}); status.Code(err) != codes.PermissionDenied {
		t.Errorf("revoked voter: %v, want PermissionDenied", err)
	}
	f.revoked = nil
	if _, err := svc.RotateCA(peerCtxWithCert(context.Background(), rotLeaf(t, uuid.NewString())), &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_STATUS}); status.Code(err) != codes.PermissionDenied {
		t.Errorf("non-member voter: %v, want PermissionDenied", err)
	}
}

// TestRotateCAErrorCodes: the operator sees the reason of a rejection as a gRPC
// code the CLI can act on.
func TestRotateCAErrorCodes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		err  error
		want codes.Code
	}{
		{"invalid phase", ErrCARotationInvalid, codes.FailedPrecondition},
		{"wrapped invalid phase", fmt.Errorf("activate: %w", ErrCARotationInvalid), codes.FailedPrecondition},
		{"blocked", fmt.Errorf("%w: voter v2 is not reachable", ErrCARotationBlocked), codes.FailedPrecondition},
		{"command rejected by the FSM", &cluster.CommandError{Code: cluster.CodeConflict, Message: "in progress"}, codes.FailedPrecondition},
		{"cluster being updated", ErrCARotationLevel, codes.Unavailable},
		{"not the leader", ErrNotLeader, codes.Unavailable},
		{"no CA yet", clusterpki.ErrNoCA, codes.Unavailable},
		{"command not applied", cluster.ErrNotApplied, codes.Unavailable},
		{"command outcome unknown", cluster.ErrUnknownOutcome, codes.Unavailable},
		{"unexpected", errors.New("disk on fire"), codes.Internal},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := status.Code(rotateCAError(tt.err)); got != tt.want {
				t.Errorf("code = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestRotateCAServiceMapsRejections: a rejection of the rotator reaches the
// caller with the mapped code.
func TestRotateCAServiceMapsRejections(t *testing.T) {
	t.Parallel()
	f := newCAFixture(t)
	svc := rotService(f, true, nil)
	ctx := peerCtxWithCert(context.Background(), rotLeaf(t, "v2"))

	f.level = cluster.CARotationCommandLevel - 1
	_, err := svc.RotateCA(ctx, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_ROTATE})
	if status.Code(err) != codes.Unavailable {
		t.Errorf("rotate below the level: %v, want Unavailable", err)
	}
	f.level = cluster.CARotationCommandLevel

	_, err = svc.RotateCA(ctx, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_ABORT})
	if status.Code(err) != codes.FailedPrecondition {
		t.Errorf("abort without rotation: %v, want FailedPrecondition", err)
	}
}

// TestCAView: every voter shows the wait of the leader. A follower that cannot
// ask it names no time, because its own guess would move with every request.
func TestCAView(t *testing.T) {
	t.Parallel()
	const fromLeader = "connections of the old CA may be open until 2026-12-27T12:00:30Z"
	issuePhase := func(t *testing.T) *caFixture {
		f := newCAFixture(t)
		next := caTestCA(t, f.now)
		next.ActivatedMs = f.now.UnixMilli()
		f.cas[0].State = store.CAStatePrevious
		f.cas = []store.ClusterCA{next, f.cas[0]}
		for _, id := range []string{caSelf, "v2", "v3"} {
			f.setStatus(id, next.Fingerprint, next.Fingerprint, f.oldFP)
		}
		return f
	}
	view := func(t *testing.T, svc *Service) string {
		t.Helper()
		st, err := svc.CAView(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(st.GetBlockers(), "; ")
	}

	t.Run("leader", func(t *testing.T) {
		t.Parallel()
		f := issuePhase(t)
		svc := rotService(f, true, nil)
		first := view(t, svc)
		f.advance(time.Minute)
		if second := view(t, svc); !strings.Contains(first, "may be open until") || second != first {
			t.Errorf("blockers = %q, then %q; want the same time", first, second)
		}
	})
	t.Run("follower asks the leader", func(t *testing.T) {
		t.Parallel()
		client := &rotClient{resp: &pb.RotateCAResponse{Phase: caPhaseIssue, Blockers: []string{fromLeader}}}
		if got := view(t, rotService(issuePhase(t), false, client)); got != fromLeader {
			t.Errorf("blockers = %q, want those of the leader", got)
		}
		if len(client.calls) != 1 || !client.calls[0].forwarded || client.calls[0].req.GetAction() != pb.RotateCARequest_ACTION_STATUS {
			t.Errorf("calls = %v, want one forwarded STATUS", client.calls)
		}
	})
	t.Run("follower without leader", func(t *testing.T) {
		t.Parallel()
		client := &rotClient{err: status.Error(codes.Unavailable, "no leader")}
		got := view(t, rotService(issuePhase(t), false, client))
		if !strings.Contains(got, "only the leader knows until when") {
			t.Errorf("blockers = %q, want no time", got)
		}
	})
}
