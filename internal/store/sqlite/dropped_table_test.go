// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package sqlite

import (
	"reflect"
	"strings"
	"testing"

	"github.com/joinsider/pulsequorum/internal/store"
)

// droppedTableCases pair a table with the methods that read or write it. Each
// method must fail when the table is gone: the statement that uses the table
// reports the failure, and the method does not answer as if the table were empty.
var droppedMetricsCases = []struct {
	table   string
	methods []string
}{
	{"heartbeats", []string{"InsertHeartbeats", "ListHeartbeats", "LatestHeartbeats", "LatestHeartbeatsByMonitor",
		"DeleteHeartbeatsBefore", "HeartbeatsAfter", "MinSeq", "UnackedStats", "DeleteStreamHeartbeatsUpTo",
		"DeleteStreamHeartbeatsOlderThan", "DeleteOldestStreamHeartbeats"}},
	{"stream_positions", []string{"StreamPositions", "AdvanceStreamPosition", "LastSeq"}},
	{"rollups", []string{"PutRollups", "ListRollups", "DeleteRollupsBefore"}},
	{"degraded_alerts", []string{"InsertDegradedAlert", "ListUnreportedDegradedAlerts", "PruneDegradedAlerts", "MarkDegradedAlertsReported"}},
	{"purged_tenants", []string{"PurgedTenants", "MarkTenantPurged"}},
	{"meta", []string{"Watermark", "SetWatermark"}},
}

// droppedArgs gives the arguments of the methods whose zero values fail a check
// before any table is read; the others take the arguments of closedArgs.
func droppedArgs(t *testing.T, m reflect.Method) []reflect.Value {
	t.Helper()
	ctx := reflect.ValueOf(t.Context())
	v := reflect.ValueOf
	switch m.Name {
	case "DeleteRollupsBefore":
		return []reflect.Value{ctx, v(int64(60_000)), v(int64(1_000)), v(10)}
	case "DeleteHeartbeatsBefore":
		return []reflect.Value{ctx, v(int64(1_000)), v(10)}
	case "MarkTenantPurged":
		return []reflect.Value{ctx, v("t1"), v(int64(1))}
	case "DeleteStreamHeartbeatsUpTo":
		return []reflect.Value{ctx, v("n1"), v("i1"), v(uint64(1)), v(10)}
	case "DeleteStreamHeartbeatsOlderThan":
		return []reflect.Value{ctx, v("n1"), v("i1"), v(uint64(0)), v(int64(1_000)), v(10)}
	case "DeleteOldestStreamHeartbeats":
		return []reflect.Value{ctx, v("n1"), v("i1"), v(uint64(1)), v(10)}
	case "ListUnreportedDegradedAlerts":
		return []reflect.Value{ctx, v(10)}
	case "AdvanceStreamPosition":
		return []reflect.Value{ctx, v(store.StreamPosition{NodeID: "n1", Incarnation: "i1", Seq: 1})}
	case "PutRollups":
		rollups := []store.Rollup{{TenantID: "t1", MonitorID: "m1", NodeID: "n1", BucketMs: 60_000, StartMs: 0}}
		return []reflect.Value{ctx, v(rollups), v(map[string]int64(nil))}
	}
	return closedArgs(t, m)
}

// callByName calls the method with its arguments and returns its error.
func callByName(t *testing.T, target any, name string) error {
	t.Helper()
	v := reflect.ValueOf(target)
	m, ok := v.Type().MethodByName(name)
	if !ok {
		t.Fatalf("%s has no method %s", v.Type(), name)
	}
	out := v.MethodByName(name).Call(droppedArgs(t, m))
	err, _ := out[len(out)-1].Interface().(error)
	return err
}

// TestMetricsMethodsFailWithoutTheirTable: each metrics method that uses a
// dropped table returns the failure.
func TestMetricsMethodsFailWithoutTheirTable(t *testing.T) {
	t.Parallel()
	for _, tc := range droppedMetricsCases {
		for _, name := range tc.methods {
			t.Run(tc.table+"/"+name, func(t *testing.T) {
				t.Parallel()
				m := openMetrics(t, t.TempDir())
				if tc.table == "rollups" {
					// Deleting rollups walks the series that have rollups, so one must exist.
					if err := callByName(t, m, "PutRollups"); err != nil {
						t.Fatal(err)
					}
				}
				dropMetricsTable(t, m, tc.table)
				if err := callByName(t, m, name); err == nil {
					t.Errorf("%s without table %s returned no error", name, tc.table)
				} else if !strings.Contains(err.Error(), "no such table") {
					t.Errorf("%s without table %s failed for another reason: %v", name, tc.table, err)
				}
			})
		}
	}
}

// dropMetricsTable removes a table from the metrics database, with foreign
// keys off so that the drop does not depend on other rows.
func dropMetricsTable(t *testing.T, m *MetricsStore, table string) {
	t.Helper()
	ctx := t.Context()
	conn, err := m.db.writer.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys = OFF"); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, "DROP TABLE "+table); err != nil {
		t.Fatalf("drop %s: %v", table, err)
	}
}
