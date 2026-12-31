// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package sqlite

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/joinsider/pulsequorum/internal/store"
)

func TestListHeartbeatSamplesOmitsMessageAndDetails(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m, err := OpenMetrics(ctx, t.TempDir(), MetricsOptions{})
	if err != nil {
		t.Fatalf("OpenMetrics: %v", err)
	}
	t.Cleanup(func() { _ = m.Close() })

	if _, err := m.InsertHeartbeats(ctx, []store.Heartbeat{
		{NodeID: "n1", Incarnation: "i1", Seq: 1, TenantID: "t1", MonitorID: "m1", TsMs: 1000, Status: store.CheckUp, LatencyMs: 12, Message: "secret-msg", Details: json.RawMessage(`{"k":"v"}`)},
		{NodeID: "n1", Incarnation: "i1", Seq: 2, TenantID: "t1", MonitorID: "m1", TsMs: 2000, Status: store.CheckDown, LatencyMs: 50, Message: "err-msg", Details: json.RawMessage(`{"e":1}`)},
	}); err != nil {
		t.Fatalf("InsertHeartbeats: %v", err)
	}
	page, err := m.ListHeartbeatSamples(ctx, "t1", store.HeartbeatQuery{MonitorID: "m1", FromMs: 1000, ToMs: 2000, Limit: 1})
	if err != nil {
		t.Fatalf("ListHeartbeatSamples: %v", err)
	}
	if len(page.Items) != 1 || page.Next == nil {
		t.Fatalf("page1 = (%d items, next=%v), want 1 with cursor", len(page.Items), page.Next)
	}
	hb := page.Items[0]
	if hb.Message != "" || hb.Details != nil || hb.LatencyMs != 12 || hb.Status != store.CheckUp {
		t.Fatalf("sample = %+v, want empty Message/Details and LatencyMs=12", hb)
	}
	page2, err := m.ListHeartbeatSamples(ctx, "t1", store.HeartbeatQuery{MonitorID: "m1", FromMs: 1000, ToMs: 2000, Limit: 1, After: page.Next})
	if err != nil || len(page2.Items) != 1 || page2.Next != nil || page2.Items[0].Seq != 2 {
		t.Fatalf("page2 = (%+v, next=%v, err=%v), want seq 2 final page", page2.Items, page2.Next, err)
	}
}
