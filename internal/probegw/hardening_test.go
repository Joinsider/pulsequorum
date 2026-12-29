// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package probegw

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/store"
)

type ctxSubStream struct {
	grpc.ServerStream
	ctx    context.Context
	mu     sync.Mutex
	sent   []*pb.SubscribeResponse
	onSend func() error
}

func (s *ctxSubStream) Context() context.Context { return s.ctx }
func (s *ctxSubStream) Send(r *pb.SubscribeResponse) error {
	s.mu.Lock()
	s.sent = append(s.sent, r)
	fn := s.onSend
	s.mu.Unlock()
	if fn != nil {
		return fn()
	}
	return nil
}
func (s *ctxSubStream) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sent)
}

func TestValidateSubscribeRequestAndRateLimit(t *testing.T) {
	t.Parallel()
	env := seededGapEnv(t)
	ctx := context.WithValue(context.Background(), gapIdentityKey{}, gapProbe("p1", ""))

	badReqs := []*pb.SubscribeRequest{
		{ProtocolVersion: probeProtocolVersion, Incarnation: ""},
		{ProtocolVersion: probeProtocolVersion, Incarnation: strings.Repeat("a", maxIncarnationBytes+1)},
		{ProtocolVersion: probeProtocolVersion, Incarnation: "bad inc"},
		{ProtocolVersion: probeProtocolVersion, Incarnation: "ok", Name: strings.Repeat("n", maxSubNameBytes+1)},
		{ProtocolVersion: probeProtocolVersion, Incarnation: "ok", Labels: map[string]string{"k": strings.Repeat("v", maxSubLabelValBytes+1)}},
	}
	for i, req := range badReqs {
		st := &ctxSubStream{ctx: ctx}
		if err := env.srv.Subscribe(req, st); status.Code(err) != codes.InvalidArgument {
			t.Fatalf("case %d: Subscribe err = %v, want InvalidArgument", i, err)
		}
	}

	// Exhaust default burst (5) on Subscribe; 6th returns ResourceExhausted.
	stopSend := func() error { return status.Error(codes.Canceled, "stop") }
	for i := range defaultSubscribeBurst {
		err := env.srv.Subscribe(&pb.SubscribeRequest{ProtocolVersion: probeProtocolVersion, Incarnation: "inc-1"}, &ctxSubStream{ctx: ctx, onSend: stopSend})
		if status.Code(err) != codes.Canceled {
			t.Fatalf("Subscribe %d err = %v, want Canceled from send", i+1, err)
		}
	}
	err := env.srv.Subscribe(&pb.SubscribeRequest{ProtocolVersion: probeProtocolVersion, Incarnation: "inc-1"}, &ctxSubStream{ctx: ctx, onSend: stopSend})
	if status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("6th Subscribe err = %v, want ResourceExhausted", err)
	}
}

func TestRegistrationSyncCooldownAllowsIncarnationChange(t *testing.T) {
	t.Parallel()
	env := seededGapEnv(t)
	if err := env.state.Update(context.Background(), func(tx store.StateTx) error {
		return tx.PutNode(context.Background(), store.Node{ID: "p1", Name: "p1", Role: store.NodeRoleProbe, Incarnation: "inc-1"})
	}); err != nil {
		t.Fatalf("update probe incarnation: %v", err)
	}
	fc := env.srv.opts.Cluster.(*fakeCluster)
	caller := gapProbe("p1", "")

	env.srv.syncProbeRegistration(context.Background(), caller, &pb.SubscribeRequest{Incarnation: "inc-1", Name: "first"})
	env.srv.syncProbeRegistration(context.Background(), caller, &pb.SubscribeRequest{Incarnation: "inc-1", Name: "second"})
	if len(fc.applied) != 1 {
		t.Fatalf("commands within cooldown = %d, want 1", len(fc.applied))
	}
	// Incarnation change bypasses the metadata cooldown.
	env.srv.syncProbeRegistration(context.Background(), caller, &pb.SubscribeRequest{Incarnation: "inc-2", Name: "second"})
	if len(fc.applied) != 2 {
		t.Fatalf("commands after incarnation change = %d, want 2", len(fc.applied))
	}
}

func TestUploadIncarnationBindingAndStreamQuota(t *testing.T) {
	t.Parallel()
	env := seededGapEnv(t)
	caller := gapProbe("p1", "")
	env.srv.sessions.registerSubscribe("p1", "inc-1", env.now.UnixMilli(), nil, func() {})

	// Mismatched incarnation against active Subscribe session is rejected.
	hb := env.hb(1, "m1")
	hb.Incarnation = "inc-other"
	if _, err := env.srv.processBatch(context.Background(), caller, &pb.UploadHeartbeatsRequest{Heartbeats: []*pb.Heartbeat{hb}}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("mismatched incarnation err = %v, want InvalidArgument", err)
	}

	// Reclaim empty streams when hitting maxStreamsPerProbe, then reject once full of non-empty streams.
	env2 := seededGapEnv(t)
	ctx := context.Background()
	for i := range maxStreamsPerProbe {
		inc := fmt.Sprintf("old-%d", i)
		if err := env2.metrics.AdvanceStreamPosition(ctx, store.StreamPosition{NodeID: "p1", Incarnation: inc, Seq: 1}); err != nil {
			t.Fatalf("seed pos: %v", err)
		}
	}
	// One empty stream is reclaimed so new stream succeeds.
	if err := env2.srv.ensureStreamQuota(ctx, "p1", "inc-new"); err != nil {
		t.Fatalf("ensureStreamQuota with empty streams = %v, want nil", err)
	}
	// Fill all maxStreamsPerProbe slots with real heartbeats.
	for i := range maxStreamsPerProbe {
		inc := fmt.Sprintf("full-%d", i)
		if _, err := env2.metrics.InsertHeartbeats(ctx, []store.Heartbeat{
			{NodeID: "p1", Incarnation: inc, Seq: 1, TenantID: "t1", MonitorID: "m1", TsMs: env2.now.UnixMilli(), Status: store.CheckUp, Details: []byte("{}")},
		}); err != nil {
			t.Fatalf("insert hb: %v", err)
		}
	}
	if err := env2.srv.ensureStreamQuota(ctx, "p1", "inc-overflow"); status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("ensureStreamQuota full = %v, want ResourceExhausted", err)
	}
}

func TestUploadDuplicateNoOpAndUnassignedMonitorGrace(t *testing.T) {
	t.Parallel()
	env := seededGapEnv(t)
	var stored, published int
	env.srv.opts.OnStored = func(hbs []store.Heartbeat) { stored += len(hbs) }
	env.srv.opts.Publish = func(hbs []store.Heartbeat) { published += len(hbs) }

	// First insert publishes; duplicate does not.
	if _, err := env.upload(env.hb(1, "m1")); err != nil {
		t.Fatalf("first upload: %v", err)
	}
	if _, err := env.upload(env.hb(1, "m1")); err != nil {
		t.Fatalf("duplicate upload: %v", err)
	}
	if stored != 1 || published != 1 {
		t.Fatalf("OnStored=%d Publish=%d, want 1 and 1", stored, published)
	}

	// Paused monitor is silently discarded and advances seq.
	env.seedMonitor(store.Monitor{TenantID: "t1", ID: "m-paused", Name: "paused", Paused: true})
	resp, err := env.upload(env.hb(2, "m-paused"))
	if err != nil {
		t.Fatalf("paused upload: %v", err)
	}
	if resp.GetPersisted().GetSeq() != 2 {
		t.Fatalf("persisted seq after paused = %d, want 2", resp.GetPersisted().GetSeq())
	}

	// Unassigned monitor is silently discarded unless recently removed within 60s.
	env.seedMonitor(store.Monitor{TenantID: "t1", ID: "m-other", Name: "other", Assignment: store.Assignment{Mode: "nodes", Nodes: []string{"p2"}}})
	resp, err = env.upload(env.hb(3, "m-other"))
	if err != nil || resp.GetPersisted().GetSeq() != 3 {
		t.Fatalf("unassigned upload = (%+v, %v), want seq 3", resp, err)
	}
	if stored != 1 {
		t.Fatalf("unassigned monitor should not store, stored=%d", stored)
	}
	env.srv.sessions.recordRemoved("p1", []string{"m-other"}, env.now)
	if _, err := env.upload(env.hb(4, "m-other")); err != nil {
		t.Fatalf("grace window upload: %v", err)
	}
	if stored != 2 {
		t.Fatalf("recently removed monitor within grace should store, stored=%d", stored)
	}
	env.now = env.now.Add(removedGraceWindow + time.Second)
	if env.srv.sessions.wasRecentlyRemoved("p1", "m-other", env.now) {
		t.Fatal("grace window did not expire")
	}
}

func TestPersistentProbeBucketAndEviction(t *testing.T) {
	t.Parallel()
	env := seededGapEnv(t)
	b1 := env.srv.probeBucket("p1", 10)
	b2 := env.srv.probeBucket("p1", 10)
	if b1 != b2 {
		t.Fatal("expected probeBucket to persist across reconnects")
	}
	env.srv.evictProbeState("p1")
	b3 := env.srv.probeBucket("p1", 10)
	if b1 == b3 {
		t.Fatal("expected evictProbeState to drop bucket")
	}
}

func TestRunSubscribeLoopDebounceMaxWait(t *testing.T) {
	t.Parallel()
	env := seededGapEnv(t)
	var clk atomic.Int64
	clk.Store(env.now.UnixNano())
	env.srv.opts.Clock = func() time.Time { return time.Unix(0, clk.Load()) }
	env.srv.opts.DebounceInterval = 25 * time.Millisecond
	env.seedMonitor(store.Monitor{TenantID: "t1", ID: "m-new", Name: "new"})

	ch := make(chan struct{}, 1)
	env.srv.opts.SubscribeChanges = func() (<-chan struct{}, func()) {
		return ch, func() {}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx = context.WithValue(ctx, gapIdentityKey{}, gapProbe("p1", ""))
	stream := &ctxSubStream{ctx: ctx}
	done := make(chan error, 1)
	go func() {
		done <- env.srv.runSubscribeLoop(ctx, gapProbe("p1", ""), map[string]string{}, "", stream)
	}()

	// Advance clock past 4 * DebounceInterval across two change notifications
	// so debounce hits maxWait and flushes immediately instead of starving.
	ch <- struct{}{}
	time.Sleep(10 * time.Millisecond)
	clk.Add(int64(5 * env.srv.opts.DebounceInterval))
	ch <- struct{}{}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if stream.count() > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
		t.Logf("stopped with: %v", err)
	}
	if stream.count() == 0 {
		t.Fatal("expected runSubscribeLoop to flush after hitting maxWait")
	}
}
