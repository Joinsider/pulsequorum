// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package sqlite

import (
	"reflect"
	"strings"
	"testing"

	"github.com/joinsider/pulsequorum/internal/store"
)

// droppedStateCases are state reads and writes with arguments that pass their
// checks, so that the first statement on the dropped table is what fails.
var droppedStateCases = []struct {
	table, method string
	args          []any
}{
	{"notification_channels", "GetChannel", []any{"t1", "c1"}},
	{"notification_channels", "ListChannels", []any{"t1"}},
	{"notification_channels", "PutChannel", []any{store.NotificationChannel{TenantID: "t1", ID: "c1", Name: "c", Kind: "webhook", Events: []string{"down"}}, uint64(0)}},
	{"monitors", "GetMonitor", []any{"t1", "m1"}},
	{"monitors", "ListMonitors", []any{"t1", store.MonitorQuery{}}},
	{"monitors", "PutMonitor", []any{store.Monitor{TenantID: "t1", ID: "m1", Name: "m", Type: "http", IntervalSeconds: 60,
		TimeoutSeconds: 10, Assignment: store.Assignment{Mode: "all"}, ConsensusPolicy: "majority"}, uint64(0)}},
	{"incidents", "GetIncident", []any{"t1", "i1"}},
	{"incidents", "ListIncidents", []any{"t1", store.IncidentQuery{}}},
	{"incidents", "OpenIncident", []any{store.Incident{TenantID: "t1", ID: "i1", MonitorID: "m1", StartedMs: 1, Cause: "x", ErrorClass: "connect"}}},
	{"maintenance_windows", "GetMaintenanceWindow", []any{"t1", "w1"}},
	{"maintenance_windows", "ListMaintenanceWindows", []any{"t1"}},
	{"maintenance_windows", "PutMaintenanceWindow", []any{store.MaintenanceWindow{TenantID: "t1", ID: "w1", Name: "w",
		Schedule: store.MaintenanceSchedule{Kind: "once", StartsMs: 1, EndsMs: 2}}, uint64(0)}},
	{"status_pages", "GetStatusPage", []any{"t1", "p1"}},
	{"status_pages", "ListStatusPages", []any{"t1"}},
	{"status_pages", "PutStatusPage", []any{store.StatusPage{TenantID: "t1", ID: "p1", Slug: "page-one", Title: "P",
		Language: "en", Timezone: "UTC"}, uint64(0)}},
	{"tenants", "ListTenants", nil},
	{"plans", "ListPlans", nil},
	{"plans", "GetPlan", []any{"default"}},
	{"nodes", "ListNodes", nil},
	{"system_alerts", "ListSystemAlerts", []any{false}},
	{"users", "GetUser", []any{"t1", "u1"}},
	{"users", "ListUsers", []any{"t1"}},
	{"api_tokens", "ListAPITokens", []any{"t1"}},
	{"audit_log", "ListAudit", []any{store.AuditQuery{TenantID: "t1"}}},
	{"alert_outbox", "DueAlerts", []any{int64(1), 10}},
	{"alert_outbox", "GetAlert", []any{"k1", "c1"}},
	{"cluster_ca", "ListClusterCAs", nil},
	{"join_tokens", "GetJoinToken", []any{"j1"}},
	{"join_tokens", "ListJoinTokens", nil},
	{"join_tokens", "CountOpenTenantJoinTokens", []any{"t1", int64(1)}},
	{"join_tokens", "InsertJoinToken", []any{store.JoinToken{ID: "j1", SecretHash: "h", Role: "voter", TenantID: "t1", ExpiresMs: 1}}},
	{"revoked_certs", "ListRevokedCerts", nil},
	{"revoked_nodes", "ListRevokedNodes", nil},
	{"revoked_nodes", "GetRevokedNode", []any{"n1"}},
	{"issued_certs", "ListIssuedCerts", nil},
	{"issued_certs", "GetIssuedCert", []any{"serial-1"}},
	{"signing_keys", "ListSigningKeys", nil},
	{"refresh_sessions", "GetSession", []any{"hash"}},
	{"refresh_sessions", "IsSessionFamilyRevoked", []any{"fam-1"}},
	{"refresh_sessions", "ListUnrevokedSessionUsers", nil},
	{"secret_keys", "ListSecretKeys", nil},
	{"unconfirmed_alerts", "ListOpenUnconfirmedAlerts", []any{10}},
	{"probe_alerts", "ListProbeAlerts", []any{"t1", false}},
	{"probe_alerts", "ListAllProbeAlerts", []any{false}},
	{"maintenance_windows", "ListAllMaintenanceWindows", nil},
	{"push_monitors", "GetPushMonitor", []any{"t1", "m1"}},
	{"push_monitors", "GetPushMonitorByToken", []any{"hash"}},
	{"node_incarnations", "ListNodeIncarnations", nil},
	{"api_tokens", "GetAPIToken", []any{"t1", "tok_1"}},
	{"api_tokens", "GetAPITokenBySecretHash", []any{"hash"}},
	{"monitor_status_history", "StatusHistory", []any{"t1", "m1", int64(0), int64(10)}},
	{"monitor_status_history", "StatusHistoryBatch", []any{"t1", []string{"m1"}, int64(0), int64(10)}},
	{"deleted_tenants", "ListDeletedTenants", nil},
	{"deleted_tenants", "IsTenantDeleted", []any{"t1"}},
	{"tenants", "GetTenantByOrg", []any{"org-1"}},
	{"tenants", "CountTenants", []any{"all"}},
	{"plans", "DeletePlan", []any{"starter"}},
}

// TestStateMethodsFailWithoutTheirTable: a state method that reads or writes a
// dropped table returns that database failure, not an empty answer. The method
// is called on the store and, as the state machine does, inside a transaction.
func TestStateMethodsFailWithoutTheirTable(t *testing.T) {
	t.Parallel()
	for _, tc := range droppedStateCases {
		t.Run(tc.table+"/"+tc.method, func(t *testing.T) {
			t.Parallel()
			s := openState(t, t.TempDir())
			stDropTable(t, s, tc.table)
			args := make([]reflect.Value, 0, len(tc.args)+1)
			args = append(args, reflect.ValueOf(t.Context()))
			for _, a := range tc.args {
				args = append(args, reflect.ValueOf(a))
			}
			if m := reflect.ValueOf(s).MethodByName(tc.method); m.IsValid() {
				out := m.Call(args)
				checkDroppedErr(t, tc.method+" on the store", out[len(out)-1], tc.table)
			}
			err := s.Update(t.Context(), func(tx store.StateTx) error {
				m := reflect.ValueOf(tx).MethodByName(tc.method)
				if !m.IsValid() {
					return nil
				}
				out := m.Call(args)
				checkDroppedErr(t, tc.method+" in a transaction", out[len(out)-1], tc.table)
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

// checkDroppedErr reports whether a method result is the failure of the dropped table.
func checkDroppedErr(t *testing.T, what string, result reflect.Value, table string) {
	t.Helper()
	err, _ := result.Interface().(error)
	if err == nil || !strings.Contains(err.Error(), "no such table") {
		t.Errorf("%s without %s = %v, want a no such table failure", what, table, err)
	}
}
