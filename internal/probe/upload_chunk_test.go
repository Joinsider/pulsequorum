// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package probe

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"

	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/store"
)

type recordingUploadStream struct {
	grpc.ClientStream
	sent []*pb.UploadHeartbeatsRequest
}

func (r *recordingUploadStream) Send(req *pb.UploadHeartbeatsRequest) error {
	r.sent = append(r.sent, req)
	return nil
}

func (r *recordingUploadStream) Recv() (*pb.UploadHeartbeatsResponse, error) {
	return nil, io.EOF
}

func (r *recordingUploadStream) CloseSend() error { return nil }

func TestSendUploadBatchSplitsByByteBudget(t *testing.T) {
	t.Parallel()
	c := &Client{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	details, _ := json.Marshal(map[string]string{"d": strings.Repeat("x", 15000)})
	hbs := make([]store.Heartbeat, 300)
	for i := range hbs {
		hbs[i] = store.Heartbeat{
			NodeID: "p1", Incarnation: "inc-1", Seq: uint64(i + 1),
			TenantID: "t1", MonitorID: "m1", Status: store.CheckUp, Details: details,
		}
	}
	stream := &recordingUploadStream{}
	lostSent := false
	var sentUpTo uint64
	_, cancel := context.WithCancel(context.Background())
	defer cancel()
	if !c.sendUploadBatch(context.Background(), stream, hbs, 5, &lostSent, &sentUpTo, cancel) {
		t.Fatal("sendUploadBatch returned false")
	}
	if len(stream.sent) != 1 {
		t.Fatalf("sent %d messages, want 1", len(stream.sent))
	}
	req := stream.sent[0]
	if !lostSent || req.GetLostBelow() != 5 {
		t.Fatalf("expected LostBelow=5 and lostSent=true, got %d/%v", req.GetLostBelow(), lostSent)
	}
	if proto.Size(req) > maxUploadBatchBytes {
		t.Fatalf("upload size %d exceeds %d", proto.Size(req), maxUploadBatchBytes)
	}
	if len(req.GetHeartbeats()) == 0 || len(req.GetHeartbeats()) >= len(hbs) {
		t.Fatalf("expected partial batch, got %d of %d", len(req.GetHeartbeats()), len(hbs))
	}
	if sentUpTo != uint64(len(req.GetHeartbeats())) {
		t.Fatalf("sentUpTo = %d, want %d", sentUpTo, len(req.GetHeartbeats()))
	}
}
