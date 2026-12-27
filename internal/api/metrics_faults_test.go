// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/joinsider/pulsequorum/internal/api/gen"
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

// TestCommittedMonitorWritesSurviveMetricsFailures: with the metrics reads
// failing, writes that are already committed still answer success and carry no
// metrics. The monitor is stored once, so a retried create would not duplicate it.
func TestCommittedMonitorWritesSurviveMetricsFailures(t *testing.T) {
	t.Parallel()
	armed := false
	e := newEnvTweaked(t, false, func(d *Deps) { d.Metrics = metricsFault{Metrics: d.Metrics, armed: &armed} })
	armed = true

	created := e.do("POST", "/api/v1/monitors", editor, httpMonitor("committed", "https://example.com"))
	if created.code != http.StatusCreated {
		t.Fatalf("create = %d %s, want 201", created.code, created.body)
	}
	assertNoMetricsFields(t, created)
	id := decode[gen.Monitor](t, created).Id.String()

	stored, err := e.state.ListMonitors(t.Context(), "default", store.MonitorQuery{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(stored.Items) != 1 {
		t.Fatalf("stored monitors after create = %d, want 1", len(stored.Items))
	}

	steps := []struct {
		name, method, path string
		body               any
		want               int
	}{
		{"update", "PUT", "/api/v1/monitors/" + id, httpMonitor("committed v2", "https://example.com/v2"), http.StatusOK},
		{"pause", "POST", "/api/v1/monitors/" + id + "/pause", nil, http.StatusOK},
		{"resume", "POST", "/api/v1/monitors/" + id + "/resume", nil, http.StatusOK},
		{"clone", "POST", "/api/v1/monitors/" + id + "/clone", nil, http.StatusCreated},
	}
	for _, s := range steps {
		res := e.do(s.method, s.path, editor, s.body)
		if res.code != s.want {
			t.Errorf("%s = %d %s, want %d", s.name, res.code, res.body, s.want)
			continue
		}
		assertNoMetricsFields(t, res)
	}

	if res := e.do("GET", "/api/v1/monitors/"+id, editor, nil); res.code != http.StatusInternalServerError {
		t.Errorf("GET monitor = %d %s, want 500", res.code, res.body)
	}
}

// assertNoMetricsFields fails if a monitor response carries a value for
// lastCheckAt or uptime24h. A null value, as the API sends it without metrics,
// counts as no value.
func assertNoMetricsFields(t *testing.T, res response) {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(res.body, &fields); err != nil {
		t.Fatalf("decode %s: %v", res.body, err)
	}
	for _, key := range []string{"lastCheckAt", "uptime24h"} {
		if v, ok := fields[key]; ok && string(v) != "null" {
			t.Errorf("response has %s, want none: %s", key, res.body)
		}
	}
}
