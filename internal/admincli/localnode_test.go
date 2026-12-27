// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package admincli

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/joinsider/pulsequorum/internal/clusternet"
	"github.com/joinsider/pulsequorum/internal/config"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
)

func TestListenAddress(t *testing.T) {
	t.Parallel()
	tests := []struct{ listen, want string }{
		{":9443", "127.0.0.1:9443"},
		{"0.0.0.0:9443", "127.0.0.1:9443"},
		{"[::]:9443", "127.0.0.1:9443"},
		{"10.0.0.5:9443", "10.0.0.5:9443"},
		{"[fd00::5]:9443", "[fd00::5]:9443"},
		{"node1:9443", "node1:9443"},
		{"", ""},
		{"9443", ""},
		{"10.0.0.5:", ""},
	}
	for _, tt := range tests {
		if got := listenAddress(tt.listen); got != tt.want {
			t.Errorf("listenAddress(%q) = %q, want %q", tt.listen, got, tt.want)
		}
	}
}

// TestFindLocalNodeFallsBack: a command in a container of its own finds no
// listener on this host and uses the advertised address.
func TestFindLocalNodeFallsBack(t *testing.T) {
	t.Parallel()
	for _, listen := range []string{"", closedAddr(t)} {
		cfg := config.Config{ClusterAddr: listen, ClusterAdvertise: "n1:9443"}
		if n := findLocalNode(context.Background(), cfg, "id", clusternet.Security{}); n.addr != "n1:9443" {
			t.Errorf("listen %q: addr = %q, want the advertised address", listen, n.addr)
		}
	}
}

// TestCommandsReachNodeWithoutAdvertisedAddress: a container often cannot
// reach itself through the address of its host. All commands use the listen
// address then, also if this node is the leader.
func TestCommandsReachNodeWithoutAdvertisedAddress(t *testing.T) {
	v := newVoterDataDir(t)
	advertise := closedAddr(t)
	fake := &fakeCluster{
		status:     &pb.GetStatusResponse{NodeId: v.nodeID, RaftState: "Leader", LeaderAddress: advertise, CommitIndex: 7},
		rotateResp: caSampleStatus(),
	}
	cfg := v.config(advertise)
	cfg.ClusterAddr = startFakeCluster(t, v, fake)
	ctx := context.Background()

	env, _, _ := backupEnv("")
	if err := runCA(ctx, cfg, []string{"status"}, env); err != nil {
		t.Errorf("ca status: %v", err)
	}
	node := findLocalNode(ctx, cfg, v.nodeID, v.securityFor())
	if got, err := leaderCommitIndex(ctx, node); err != nil || got != 7 {
		t.Errorf("leaderCommitIndex = %d, %v; want 7", got, err)
	}
	if err := applyOnLeader(ctx, node, &pb.Command{}); err != nil {
		t.Errorf("applyOnLeader: %v", err)
	}
	if applied, _, _ := fake.snapshot(); len(applied) != 1 {
		t.Errorf("applied %d commands, want 1", len(applied))
	}
}

// TestLocalNodeRejectsAnotherNode: another voter of the cluster that listens at
// the local address must not get the command.
func TestLocalNodeRejectsAnotherNode(t *testing.T) {
	v := newVoterDataDir(t)
	fake := &fakeCluster{}
	node := v.at(startFakeCluster(t, v, fake))
	node.id = uuid.NewString()
	err := applyOnLeader(context.Background(), node, &pb.Command{})
	if err == nil || !strings.Contains(err.Error(), "does not answer") {
		t.Fatalf("err = %v, want a failed connection", err)
	}
	if applied, _, _ := fake.snapshot(); len(applied) != 0 {
		t.Errorf("another node received %d commands", len(applied))
	}
}
