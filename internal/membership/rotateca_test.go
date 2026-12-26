// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package membership

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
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
	caller := uuid.NewString()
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
	caller := uuid.NewString()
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
	ctx := metadata.NewIncomingContext(peerCtxWithCert(context.Background(), rotLeaf(t, uuid.NewString())),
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
			ctx := metadata.NewIncomingContext(peerCtxWithCert(context.Background(), rotLeaf(t, uuid.NewString())),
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
	ctx := metadata.NewIncomingContext(peerCtxWithCert(context.Background(), rotLeaf(t, uuid.NewString())),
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
			ctx := peerCtxWithCert(context.Background(), rotLeaf(t, uuid.NewString()))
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
	ctx := peerCtxWithCert(context.Background(), rotLeaf(t, uuid.NewString()))
	if _, err := svc.RotateCA(ctx, &pb.RotateCARequest{}); status.Code(err) != codes.Unimplemented {
		t.Errorf("without rotator: %v, want Unimplemented", err)
	}

	svc = rotService(f, true, nil)
	if _, err := svc.RotateCA(context.Background(), &pb.RotateCARequest{}); status.Code(err) != codes.Unauthenticated {
		t.Errorf("without certificate: %v, want Unauthenticated", err)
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
	ctx := peerCtxWithCert(context.Background(), rotLeaf(t, uuid.NewString()))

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
