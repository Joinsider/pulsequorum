// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/joinsider/pulsequorum/internal/store"
)

// metricsFault is the metrics store whose reads fail while armed is set.
type metricsFault struct {
	store.Metrics
	armed *bool
}

func (m metricsFault) ListHeartbeats(ctx context.Context, tenantID string, q store.HeartbeatQuery) (store.HeartbeatPage, error) {
	if *m.armed {
		return store.HeartbeatPage{}, errInjected
	}
	return m.Metrics.ListHeartbeats(ctx, tenantID, q)
}

func (m metricsFault) LatestHeartbeatsByMonitor(ctx context.Context, tenantID string, monitorIDs []string) (map[string]store.Heartbeat, error) {
	if *m.armed {
		return nil, errInjected
	}
	return m.Metrics.LatestHeartbeatsByMonitor(ctx, tenantID, monitorIDs)
}

func (m metricsFault) ListRollupsBatch(ctx context.Context, tenantID string, q store.RollupBatchQuery) ([]store.Rollup, error) {
	if *m.armed {
		return nil, errInjected
	}
	return m.Metrics.ListRollupsBatch(ctx, tenantID, q)
}

func (m metricsFault) ListRollups(ctx context.Context, tenantID string, q store.RollupQuery) ([]store.Rollup, error) {
	if *m.armed {
		return nil, errInjected
	}
	return m.Metrics.ListRollups(ctx, tenantID, q)
}

// TestMetricsReadFailuresAnswerInternalError: a failing metrics read answers 500
// on the heartbeat, uptime and monitor list reads, and never as empty data.
func TestMetricsReadFailuresAnswerInternalError(t *testing.T) {
	t.Parallel()
	armed := false
	e := newEnvTweaked(t, false, func(d *Deps) { d.Metrics = metricsFault{Metrics: d.Metrics, armed: &armed} })
	id := createMonitorAs(t, e, editor, "metrics")
	armed = true
	for _, path := range []string{
		"/api/v1/monitors/" + id + "/heartbeats",
		"/api/v1/monitors/" + id + "/uptime?range=24h",
		"/api/v1/monitors",
	} {
		res := e.do("GET", path, editor, nil)
		if res.code != http.StatusInternalServerError {
			t.Errorf("GET %s = %d %s, want 500", path, res.code, res.body)
		}
	}
}
