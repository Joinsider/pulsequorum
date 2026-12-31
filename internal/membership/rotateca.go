// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package membership

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/joinsider/pulsequorum/internal/cluster"
	"github.com/joinsider/pulsequorum/internal/clusternet"
	"github.com/joinsider/pulsequorum/internal/clusterpki"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
)

// RotateCA runs an action of "admin ca" on the leader (ADR 0039, 5). A
// follower forwards it once. The actor in the audit log is the node whose
// certificate made the call, not a name from the request; only a forwarding
// voter names the original caller.
func (s *Service) RotateCA(ctx context.Context, req *pb.RotateCARequest) (*pb.RotateCAResponse, error) {
	if s.Rotator == nil {
		return nil, status.Error(codes.Unimplemented, "this node cannot rotate the cluster CA")
	}
	peer, ok := clusternet.Peer(ctx)
	if !ok {
		return nil, status.Error(codes.Unauthenticated, "client certificate required")
	}
	if err := s.stillMember(ctx, peer); err != nil {
		return nil, err
	}
	md, _ := metadata.FromIncomingContext(ctx)
	forwarded := len(md.Get(forwardedKey)) > 0
	caller := peer.NodeID
	if forwarded {
		if _, err := uuid.Parse(req.GetRequestedBy()); err != nil {
			return nil, status.Error(codes.InvalidArgument, "a forwarded request must name the calling node")
		}
		caller = req.GetRequestedBy()
	}
	if !s.Node.IsLeader() {
		if forwarded {
			return nil, status.Error(codes.Unavailable, errNoLeaderAvailable)
		}
		return s.forwardRotateCA(ctx, req, caller)
	}
	resp, err := s.Rotator.Do(ctx, req, &pb.Actor{Kind: pb.Actor_KIND_SYSTEM, Id: "cli:" + caller})
	if err != nil {
		return nil, rotateCAError(err)
	}
	return resp, nil
}

func (s *Service) forwardRotateCA(ctx context.Context, req *pb.RotateCARequest, caller string) (*pb.RotateCAResponse, error) {
	addr, _ := s.Node.Leader()
	if addr == "" || s.DialLeader == nil {
		return nil, status.Error(codes.Unavailable, errNoLeaderAvailable)
	}
	client, done, err := s.DialLeader(addr)
	if err != nil {
		return nil, status.Errorf(codes.Unavailable, "connect to leader: %v", err)
	}
	defer done()
	return client.RotateCA(metadata.AppendToOutgoingContext(ctx, forwardedKey, "1"), &pb.RotateCARequest{
		Action: req.GetAction(), Force: req.GetForce(), Emergency: req.GetEmergency(), Manual: req.GetManual(),
		RequestedBy: caller, Algorithm: req.GetAlgorithm(),
	})
}

// CAView returns the state of the rotation for display on any voter. Only the
// leader knows how long the old CA is still kept, so a follower asks it. If the
// leader does not answer, the follower shows what it sees itself.
func (s *Service) CAView(ctx context.Context) (*pb.RotateCAResponse, error) {
	if !s.Node.IsLeader() {
		callCtx, cancel := context.WithTimeout(ctx, caViewTimeout)
		defer cancel()
		st, err := s.forwardRotateCA(callCtx, &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_STATUS}, s.Node.ID())
		if err == nil {
			return st, nil
		}
	}
	return s.Rotator.View(ctx)
}

func rotateCAError(err error) error {
	var cmdErr *cluster.CommandError
	switch {
	case errors.Is(err, ErrCARotationInvalid), errors.Is(err, ErrCARotationBlocked), errors.As(err, &cmdErr):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, ErrCARotationLevel), errors.Is(err, ErrMLDSALevel), errors.Is(err, ErrNotLeader), errors.Is(err, clusterpki.ErrNoCA),
		errors.Is(err, cluster.ErrNotApplied), errors.Is(err, cluster.ErrUnknownOutcome):
		return status.Error(codes.Unavailable, err.Error())
	default:
		return status.Error(codes.Internal, err.Error())
	}
}
