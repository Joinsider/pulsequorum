// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package admincli

import (
	"context"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/store/sqlite"
)

// TestNewReadIndexSourceLocalLeader: a node that leads answers for itself. The
// commit index comes from its status, the node index from the same status, and
// the FSM index from the state store.
func TestNewReadIndexSourceLocalLeader(t *testing.T) {
	v := newVoterDataDir(t)
	addr := startFakeCluster(t, v, &fakeCluster{status: &pb.GetStatusResponse{NodeId: "fake", RaftState: "Leader",
		LeaderAddress: selfLeader, CommitIndex: 9, AppliedIndex: 8}})

	ctx := context.Background()
	state, err := sqlite.OpenState(ctx, v.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = state.Close() }()
	src, closeConn, err := newReadIndexSource(addr, v.securityFor(), state)
	if err != nil {
		t.Fatal(err)
	}
	defer closeConn()

	commit, err := src.Commit(ctx)
	if err != nil || commit != 9 {
		t.Errorf("Commit = %d, %v; want 9", commit, err)
	}
	node, err := src.NodeApplied(ctx)
	if err != nil || node != 8 {
		t.Errorf("NodeApplied = %d, %v; want 8", node, err)
	}
	fsm, err := src.FSMApplied(ctx)
	want, _ := state.AppliedIndex(ctx)
	if err != nil || fsm != want {
		t.Errorf("FSMApplied = %d, %v; want the state index %d", fsm, err, want)
	}
}

// TestReadIndexSourceRemoteLeader: a follower asks the leader it names for the
// commit index.
func TestReadIndexSourceRemoteLeader(t *testing.T) {
	v := newVoterDataDir(t)
	leader := &fakeCluster{status: &pb.GetStatusResponse{NodeId: "leader", RaftState: "Leader", LeaderAddress: selfLeader, CommitIndex: 42}}
	leaderAddr := startFakeCluster(t, v, leader)
	follower := &fakeCluster{status: &pb.GetStatusResponse{NodeId: "follower", RaftState: "Follower", LeaderAddress: leaderAddr, AppliedIndex: 3}}
	followerAddr := startFakeCluster(t, v, follower)

	ctx := context.Background()
	state, err := sqlite.OpenState(ctx, v.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = state.Close() }()
	src, closeConn, err := newReadIndexSource(followerAddr, v.securityFor(), state)
	if err != nil {
		t.Fatal(err)
	}
	defer closeConn()

	commit, err := src.Commit(ctx)
	if err != nil || commit != 42 {
		t.Errorf("Commit = %d, %v; want the leader's 42", commit, err)
	}
	if node, err := src.NodeApplied(ctx); err != nil || node != 3 {
		t.Errorf("NodeApplied = %d, %v; want the follower's 3", node, err)
	}
}

// TestLeaderCommitIndexErrors: without a leader, with an unreachable leader or
// an unreachable local node, the error names the cause.
func TestLeaderCommitIndexErrors(t *testing.T) {
	v := newVoterDataDir(t)
	tests := []struct {
		name    string
		local   func(t *testing.T) string
		wantErr string
	}{
		{"no leader", func(t *testing.T) string {
			return startFakeCluster(t, v, &fakeCluster{status: &pb.GetStatusResponse{NodeId: "f", RaftState: "Candidate"}})
		}, "the cluster has no leader"},
		{"leader unreachable", func(t *testing.T) string {
			return startFakeCluster(t, v, &fakeCluster{status: &pb.GetStatusResponse{NodeId: "f", LeaderAddress: closedAddr(t)}})
		}, "leader: get status of"},
		{"local node unreachable", func(t *testing.T) string { return closedAddr(t) }, "get status of"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			local := tc.local(t)
			_, err := leaderCommitIndex(context.Background(), local, v.securityFor())
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want %q", err, tc.wantErr)
			}
		})
	}
}

// TestStatusOfErrors: a canceled context and a status error are reported, the
// status of a running node is returned.
func TestStatusOfErrors(t *testing.T) {
	v := newVoterDataDir(t)
	addr := startFakeCluster(t, v, &fakeCluster{status: &pb.GetStatusResponse{NodeId: "n", RaftState: "Leader", CommitIndex: 5}})

	st, err := statusOf(context.Background(), addr, v.securityFor())
	if err != nil || st.GetCommitIndex() != 5 {
		t.Fatalf("statusOf = %v, %v; want commit 5", st, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := statusOf(ctx, addr, v.securityFor()); err == nil || !strings.Contains(err.Error(), "context canceled") {
		t.Errorf("canceled: err = %v, want the cancellation", err)
	}

	failing := &fakeCluster{statusErr: status.Error(codes.Unavailable, "busy")}
	failAddr := startFakeCluster(t, v, failing)
	if _, err := statusOf(context.Background(), failAddr, v.securityFor()); err == nil || !strings.Contains(err.Error(), "get status of") {
		t.Errorf("status error: err = %v", err)
	}
}

// TestNewReadIndexSourceNodeErrors: a status error of the local node fails
// both the commit and the node index.
func TestNewReadIndexSourceNodeErrors(t *testing.T) {
	v := newVoterDataDir(t)
	addr := startFakeCluster(t, v, &fakeCluster{statusErr: status.Error(codes.Unavailable, "busy")})
	ctx := context.Background()
	state, err := sqlite.OpenState(ctx, v.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = state.Close() }()
	src, closeConn, err := newReadIndexSource(addr, v.securityFor(), state)
	if err != nil {
		t.Fatal(err)
	}
	defer closeConn()
	if _, err := src.Commit(ctx); err == nil {
		t.Error("Commit succeeded with a failing node")
	}
	if _, err := src.NodeApplied(ctx); err == nil || !strings.Contains(err.Error(), "get status of") {
		t.Errorf("NodeApplied: err = %v", err)
	}
}

// TestWaitReadIndexAgainstCluster: the read index of a caught-up node is the
// commit index of the leader, after the state store has settled.
func TestWaitReadIndexAgainstCluster(t *testing.T) {
	v := newVoterDataDir(t)
	addr := startFakeCluster(t, v, &fakeCluster{status: &pb.GetStatusResponse{NodeId: "n", RaftState: "Leader", LeaderAddress: selfLeader, CommitIndex: 5, AppliedIndex: 5}})
	ctx := context.Background()
	state, err := sqlite.OpenState(ctx, v.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = state.Close() }()
	src, closeConn, err := newReadIndexSource(addr, v.securityFor(), state)
	if err != nil {
		t.Fatal(err)
	}
	defer closeConn()

	got, err := waitReadIndex(ctx, src, 10*time.Second)
	if err != nil || got != 5 {
		t.Fatalf("waitReadIndex = %d, %v; want 5", got, err)
	}
}
