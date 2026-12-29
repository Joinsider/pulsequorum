// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package clusterhost

import (
	"context"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/joinsider/pulsequorum/internal/clusternet"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/pki"
)

// TestRemovedVoterLosesOpenConnectionAccess verifies audit #48, #49, #56, #144:
// a voter holding an already-open gRPC connection loses RPC access immediately
// after revocation and has its tracked connection closed by followCA.
func TestRemovedVoterLosesOpenConnectionAccess(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	n1, err := startNode(ctx, t, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "n1 leader", 10*time.Second, n1.host.Node.IsLeader)
	token := func() string {
		tok, _, err := n1.host.Authority.CreateJoinToken(ctx, pki.RoleVoter, "", 0)
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	n2, err := startNode(ctx, t, []string{n1.addr}, token())
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "n2 voter", 30*time.Second, func() bool { return isVoter(n1, n2.id) })
	n3, err := startNode(ctx, t, []string{n1.addr}, token())
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "n3 voter", 30*time.Second, func() bool { return isVoter(n1, n3.id) })

	// Open a persistent gRPC connection from n3 to n1 while n3 is still a member.
	conn, err := clusternet.DialVoter(n1.addr, n3.host.sec)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	client := pb.NewClusterServiceClient(conn)
	if _, err := client.GetStatus(ctx, &pb.GetStatusRequest{}); err != nil {
		t.Fatalf("GetStatus before removal: %v", err)
	}

	// Remove n3 on the leader; n3's open connection must be denied promptly.
	if _, err := n1.host.Manager.Remove(ctx, n3.id, "admin-user"); err != nil {
		t.Fatalf("remove n3: %v", err)
	}
	eventually(t, "n3 denied on open connection", 5*time.Second, func() bool {
		callCtx, callCancel := context.WithTimeout(ctx, time.Second)
		defer callCancel()
		_, err := client.GetStatus(callCtx, &pb.GetStatusRequest{})
		code := status.Code(err)
		return code == codes.PermissionDenied || code == codes.Unavailable
	})
}
