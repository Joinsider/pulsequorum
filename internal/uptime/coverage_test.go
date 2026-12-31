// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package uptime

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/store"
)

type fakeRepMetrics struct {
	store.Replicated
	inc        string
	positions  []store.StreamPosition
	posErr     error
	hasHB      map[string]bool
	hasErr     error
	delErr     error
	deleted    []string
	heartbeats []store.Heartbeat
}

func (f *fakeRepMetrics) Incarnation() string { return f.inc }
func (f *fakeRepMetrics) StreamPositions(context.Context) ([]store.StreamPosition, error) {
	return f.positions, f.posErr
}
func (f *fakeRepMetrics) StreamHasHeartbeats(_ context.Context, nodeID, inc string) (bool, error) {
	if f.hasErr != nil {
		return false, f.hasErr
	}
	return f.hasHB[nodeID+"/"+inc], nil
}
func (f *fakeRepMetrics) DeleteStreamPosition(_ context.Context, nodeID, inc string) error {
	if f.delErr != nil {
		return f.delErr
	}
	f.deleted = append(f.deleted, nodeID+"/"+inc)
	return nil
}
func (f *fakeRepMetrics) RecordStreamPosition(context.Context, string, string, int64) error {
	return nil
}
func (f *fakeRepMetrics) RecordBatch(context.Context, []store.Heartbeat) error { return nil }
func (f *fakeRepMetrics) RecordStreamBatch(context.Context, string, string, int64, []store.Heartbeat) error {
	return nil
}
func (f *fakeRepMetrics) ListHeartbeats(context.Context, string, store.HeartbeatQuery) (store.HeartbeatPage, error) {
	return store.HeartbeatPage{Items: f.heartbeats}, nil
}

type fakeNodesState struct {
	store.State
	nodes []store.Node
	err   error
}

func (f fakeNodesState) ListNodes(context.Context) ([]store.Node, error) { return f.nodes, f.err }

type plainMetrics struct{ store.Metrics }

func TestPruneEmptyStreamPositionsCoverage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// Non-replicated metrics returns nil immediately.
	jPlain := NewJob(JobOptions{Metrics: plainMetrics{}})
	if err := jPlain.pruneEmptyStreamPositions(ctx); err != nil {
		t.Fatalf("plain metrics: %v", err)
	}

	// StreamPositions error.
	jErr := NewJob(JobOptions{
		Metrics: &fakeRepMetrics{posErr: errors.New("boom")},
		State:   fakeNodesState{},
	})
	if err := jErr.pruneEmptyStreamPositions(ctx); err == nil {
		t.Fatal("expected StreamPositions error")
	}

	// Empty positions list.
	jEmpty := NewJob(JobOptions{Metrics: &fakeRepMetrics{}, State: fakeNodesState{}})
	if err := jEmpty.pruneEmptyStreamPositions(ctx); err != nil {
		t.Fatalf("empty positions: %v", err)
	}

	// ListNodes error.
	jNodesErr := NewJob(JobOptions{
		Metrics: &fakeRepMetrics{positions: []store.StreamPosition{{NodeID: "n1", Incarnation: "i1"}}},
		State:   fakeNodesState{err: errors.New("nodes fail")},
	})
	if err := jNodesErr.pruneEmptyStreamPositions(ctx); err == nil {
		t.Fatal("expected ListNodes error")
	}

	// Active own, active peer, dead non-empty, dead empty (deleted).
	rep := &fakeRepMetrics{
		inc: "own-inc",
		positions: []store.StreamPosition{
			{NodeID: "self", Incarnation: "own-inc"},
			{NodeID: "peer", Incarnation: "peer-inc"},
			{NodeID: "dead", Incarnation: "old-with-hb"},
			{NodeID: "dead", Incarnation: "old-empty"},
		},
		hasHB: map[string]bool{"dead/old-with-hb": true, "dead/old-empty": false},
	}
	j := NewJob(JobOptions{
		NodeID:  "self",
		Metrics: rep,
		State:   fakeNodesState{nodes: []store.Node{{ID: "peer", Incarnation: "peer-inc"}}},
	})
	if err := j.pruneEmptyStreamPositions(ctx); err != nil {
		t.Fatalf("prune: %v", err)
	}
	if len(rep.deleted) != 1 || rep.deleted[0] != "dead/old-empty" {
		t.Fatalf("deleted = %v", rep.deleted)
	}

	// StreamHasHeartbeats and DeleteStreamPosition errors.
	repHasErr := &fakeRepMetrics{
		positions: []store.StreamPosition{{NodeID: "dead", Incarnation: "i"}},
		hasErr:    errors.New("has fail"),
	}
	if err := NewJob(JobOptions{Metrics: repHasErr, State: fakeNodesState{}}).pruneEmptyStreamPositions(ctx); err == nil {
		t.Fatal("expected StreamHasHeartbeats error")
	}
	repDelErr := &fakeRepMetrics{
		positions: []store.StreamPosition{{NodeID: "dead", Incarnation: "i"}},
		delErr:    errors.New("del fail"),
	}
	if err := NewJob(JobOptions{Metrics: repDelErr, State: fakeNodesState{}}).pruneEmptyStreamPositions(ctx); err == nil {
		t.Fatal("expected DeleteStreamPosition error")
	}
}

func TestHeartbeatSampleCapCoverage(t *testing.T) {
	t.Parallel()
	hbs := make([]store.Heartbeat, maxHeartbeatsPerNodeBucket+2)
	for i := range hbs {
		hbs[i] = store.Heartbeat{TenantID: "t1", MonitorID: "m1", NodeID: "n1", Status: store.CheckUp, TsMs: int64(i * 1000)}
	}
	calc := Calculator{Metrics: &fakeRepMetrics{heartbeats: hbs}}
	got, err := calc.heartbeats(context.Background(), store.Monitor{TenantID: "t1", ID: "m1"}, "", 0, int64(time.Hour/time.Millisecond))
	if err != nil {
		t.Fatalf("loadHeartbeats: %v", err)
	}
	if len(got["n1"]) != maxHeartbeatsPerNodeBucket {
		t.Fatalf("capped len = %d, want %d", len(got["n1"]), maxHeartbeatsPerNodeBucket)
	}
}
