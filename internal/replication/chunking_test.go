// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package replication

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"

	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/store"
)

func TestFetchRangeSplitsByByteBudget(t *testing.T) {
	t.Parallel()
	m := newFakeMetrics("inc-a")
	details, _ := json.Marshal(map[string]string{"d": strings.Repeat("z", 15000)})
	hbs := make([]store.Heartbeat, 300)
	for i := range hbs {
		hb := makeHB("c", "inc-c", uint64(i+1))
		hb.Details = details
		hbs[i] = hb
	}
	if _, err := m.InsertHeartbeats(context.Background(), hbs); err != nil {
		t.Fatalf("insert: %v", err)
	}
	srv := &Server{NodeID: "a", Metrics: m, identity: fixedIdentity("b")}
	resp, err := srv.FetchRange(context.Background(), &pb.FetchRangeRequest{
		NodeId: "c", Incarnation: "inc-c", AfterSeq: 0, Limit: 300,
	})
	if err != nil {
		t.Fatalf("FetchRange: %v", err)
	}
	if !resp.GetMore() {
		t.Fatal("expected More=true when capped by byte budget")
	}
	if proto.Size(resp) > maxFetchResponseBytes {
		t.Fatalf("FetchRange response size %d exceeds %d", proto.Size(resp), maxFetchResponseBytes)
	}
	if len(resp.GetHeartbeats()) == 0 || len(resp.GetHeartbeats()) >= 300 {
		t.Fatalf("got %d heartbeats, want strict partial page", len(resp.GetHeartbeats()))
	}
}

type stubCatchUpClient struct {
	pb.ReplicationServiceClient
	wm       *pb.GetWatermarksResponse
	failNode string
	fetched  []string
}

func (c *stubCatchUpClient) GetWatermarks(context.Context, *pb.GetWatermarksRequest, ...grpc.CallOption) (*pb.GetWatermarksResponse, error) {
	return c.wm, nil
}

func (c *stubCatchUpClient) FetchRange(_ context.Context, req *pb.FetchRangeRequest, _ ...grpc.CallOption) (*pb.FetchRangeResponse, error) {
	c.fetched = append(c.fetched, req.GetNodeId())
	if req.GetNodeId() == c.failNode {
		return nil, errors.New("boom")
	}
	return &pb.FetchRangeResponse{Heartbeats: []*pb.Heartbeat{heartbeatToPB(makeHB(req.GetNodeId(), req.GetIncarnation(), 1))}}, nil
}

func TestCatchUpContinuesPastFailedStream(t *testing.T) {
	t.Parallel()
	m := newFakeMetrics("inc-a")
	r := New(Options{
		NodeID:  "a",
		Metrics: m,
		Peers:   func() []Peer { return nil },
		Dial:    func(string) (*grpc.ClientConn, error) { return nil, errors.New("unused") },
		Now:     time.Now,
	})
	w := newWorker(r, Peer{ID: "b", Address: "unused"}, func() {})
	client := &stubCatchUpClient{
		failNode: "bad",
		wm: &pb.GetWatermarksResponse{Positions: []*pb.StreamPosition{
			{NodeId: "bad", Incarnation: "inc-1", Seq: 1},
			{NodeId: "good", Incarnation: "inc-2", Seq: 1},
		}},
	}
	err := w.catchUp(context.Background(), client)
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("catchUp err = %v, want boom", err)
	}
	if strings.Join(client.fetched, ",") != "bad,good" {
		t.Fatalf("fetched streams = %v, want [bad good]", client.fetched)
	}
	if got := m.seqs("good", "inc-2"); len(got) != 1 || got[0] != 1 {
		t.Fatalf("good stream not caught up: %v", got)
	}
}

type stubPushStream struct {
	grpc.ClientStream
	ctx  context.Context
	sent []*pb.StreamHeartbeatsRequest
}

func (s *stubPushStream) Context() context.Context { return s.ctx }
func (s *stubPushStream) Send(req *pb.StreamHeartbeatsRequest) error {
	s.sent = append(s.sent, req)
	return nil
}
func (s *stubPushStream) Recv() (*pb.StreamHeartbeatsResponse, error) {
	<-s.ctx.Done()
	return nil, s.ctx.Err()
}

type stubPushClient struct {
	pb.ReplicationServiceClient
	stream *stubPushStream
}

func (c *stubPushClient) StreamHeartbeats(ctx context.Context, _ ...grpc.CallOption) (pb.ReplicationService_StreamHeartbeatsClient, error) {
	c.stream.ctx = ctx
	return c.stream, nil
}

func TestPushStreamSplitsLargeBatchByByteBudget(t *testing.T) {
	t.Parallel()
	m := newFakeMetrics("inc-a")
	r := New(Options{
		NodeID:  "a",
		Metrics: m,
		Peers:   func() []Peer { return nil },
		Dial:    func(string) (*grpc.ClientConn, error) { return nil, errors.New("unused") },
		Now:     time.Now,
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := newWorker(r, Peer{ID: "b", Address: "unused"}, cancel)
	details, _ := json.Marshal(map[string]string{"d": strings.Repeat("p", 15000)})
	batch := make([]store.Heartbeat, 300)
	for i := range batch {
		hb := makeHB("c", "inc-c", uint64(i+1))
		hb.Details = details
		batch[i] = hb
	}
	w.batches <- batch
	st := &stubPushStream{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = w.pushStream(ctx, &stubPushClient{stream: st})
	}()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(w.batches) == 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(25 * time.Millisecond)
	cancel()
	<-done
	if len(st.sent) < 2 {
		t.Fatalf("expected >= 2 push frames, got %d", len(st.sent))
	}
	total := 0
	for i, req := range st.sent {
		if proto.Size(req) > maxPushBatchBytes {
			t.Fatalf("push frame %d size %d exceeds %d", i, proto.Size(req), maxPushBatchBytes)
		}
		total += len(req.GetHeartbeats())
	}
	if total != len(batch) {
		t.Fatalf("pushed %d heartbeats, want %d", total, len(batch))
	}
}
