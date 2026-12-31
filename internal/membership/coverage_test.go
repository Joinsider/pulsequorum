// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package membership

import (
	"context"
	"errors"
	"testing"

	"google.golang.org/grpc/metadata"

	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/store"
)

type stubMemState struct {
	store.State
	keys []store.SecretKey
	err  error
}

func (s stubMemState) ListSecretKeys(context.Context) ([]store.SecretKey, error) {
	return s.keys, s.err
}

func TestCheckMasterKeySettledAndForwardJoinCoverage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	s := &Service{State: stubMemState{err: errors.New("boom")}}
	if err := s.checkMasterKeySettled(ctx); err == nil {
		t.Fatal("expected unreadable data keys error")
	}
	s.State = stubMemState{keys: []store.SecretKey{{KeyID: "k1", KEKFingerprint: "old"}}}
	s.KEKFingerprint = "new"
	if err := s.checkMasterKeySettled(ctx); err == nil {
		t.Fatal("expected rotation in progress error")
	}
	s.KEKFingerprint = "old"
	if err := s.checkMasterKeySettled(ctx); err != nil {
		t.Fatalf("matching KEK should pass: %v", err)
	}

	// forwardJoin edge cases.
	if _, err := s.forwardJoin(ctx, &pb.JoinRequest{}); err == nil {
		t.Fatal("expected join token required error")
	}
	fwdCtx := metadata.NewIncomingContext(ctx, metadata.Pairs(forwardedKey, "1"))
	if _, err := s.forwardJoin(fwdCtx, &pb.JoinRequest{TokenId: "t1"}); err == nil {
		t.Fatal("expected forwarded loop rejection")
	}
}
