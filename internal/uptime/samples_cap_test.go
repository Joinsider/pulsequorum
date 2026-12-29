// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package uptime

import (
	"context"
	"testing"

	"github.com/joinsider/pulsequorum/internal/store"
)

type sampleCapMetrics struct {
	store.Metrics
	rows []store.Heartbeat
}

func (m *sampleCapMetrics) ListHeartbeatSamples(_ context.Context, _ string, q store.HeartbeatQuery) (store.HeartbeatPage, error) {
	if q.After != nil {
		return store.HeartbeatPage{}, nil
	}
	return store.HeartbeatPage{Items: m.rows}, nil
}

func TestCalculatorCapsHeartbeatsPerNode(t *testing.T) {
	t.Parallel()
	rows := make([]store.Heartbeat, maxHeartbeatsPerNodeBucket+50)
	for i := range rows {
		rows[i] = store.Heartbeat{NodeID: "n1", Seq: uint64(i + 1), TsMs: int64(i + 1), Status: store.CheckUp, Message: "m", Details: []byte("{}")}
	}
	calc := Calculator{Metrics: &sampleCapMetrics{rows: rows}}
	byNode, err := calc.heartbeats(context.Background(), store.Monitor{TenantID: "t1", ID: "m1"}, "", 0, 100000)
	if err != nil {
		t.Fatalf("heartbeats: %v", err)
	}
	if len(byNode["n1"]) != maxHeartbeatsPerNodeBucket {
		t.Fatalf("len = %d, want capped at %d", len(byNode["n1"]), maxHeartbeatsPerNodeBucket)
	}
	if byNode["n1"][0].Message != "" || byNode["n1"][0].Details != nil {
		t.Fatalf("expected stripped Message and Details, got %+v", byNode["n1"][0])
	}
}
