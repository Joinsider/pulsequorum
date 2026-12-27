// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/joinsider/pulsequorum/internal/cluster"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/store"
)

// errInjected is the read failure a faultState returns for its failing method.
var errInjected = errors.New("injected store read failure")

// faultState is the store with one read method that fails on its nth call
// after arm. Every call is recorded, so a sweep can find the reads of an
// operation and fail each of them in turn.
type faultState struct {
	store.State
	fail    string
	nth     int
	count   int
	tripped bool
	calls   []string
}

// arm resets the recording and makes the nth call of method fail; method ""
// records only.
func (f *faultState) arm(method string, nth int) {
	f.fail, f.nth, f.count, f.tripped, f.calls = method, nth, 0, false, nil
}

// hit records a call of name and reports whether it must fail.
func (f *faultState) hit(name string) bool {
	f.calls = append(f.calls, name)
	if f.fail != name {
		return false
	}
	f.count++
	if f.count == f.nth {
		f.tripped = true
		return true
	}
	return false
}

func (f *faultState) GetTenant(ctx context.Context, id string) (store.Tenant, error) {
	if f.hit("GetTenant") {
		return store.Tenant{}, errInjected
	}
	return f.State.GetTenant(ctx, id)
}

func (f *faultState) GetPlan(ctx context.Context, id string) (store.Plan, error) {
	if f.hit("GetPlan") {
		return store.Plan{}, errInjected
	}
	return f.State.GetPlan(ctx, id)
}

func (f *faultState) ListPlans(ctx context.Context) ([]store.Plan, error) {
	if f.hit("ListPlans") {
		return nil, errInjected
	}
	return f.State.ListPlans(ctx)
}

func (f *faultState) ListTenants(ctx context.Context) ([]store.Tenant, error) {
	if f.hit("ListTenants") {
		return nil, errInjected
	}
	return f.State.ListTenants(ctx)
}

func (f *faultState) TenantUsage(ctx context.Context, tenantID string) (store.TenantUsage, error) {
	if f.hit("TenantUsage") {
		return store.TenantUsage{}, errInjected
	}
	return f.State.TenantUsage(ctx, tenantID)
}

func (f *faultState) CountTenantPrivateProbes(ctx context.Context, tenantID string) (int, error) {
	if f.hit("CountTenantPrivateProbes") {
		return 0, errInjected
	}
	return f.State.CountTenantPrivateProbes(ctx, tenantID)
}

func (f *faultState) CountOpenTenantJoinTokens(ctx context.Context, tenantID string, nowMs int64) (int, error) {
	if f.hit("CountOpenTenantJoinTokens") {
		return 0, errInjected
	}
	return f.State.CountOpenTenantJoinTokens(ctx, tenantID, nowMs)
}

func (f *faultState) GetMonitor(ctx context.Context, tenantID, id string) (store.Monitor, error) {
	if f.hit("GetMonitor") {
		return store.Monitor{}, errInjected
	}
	return f.State.GetMonitor(ctx, tenantID, id)
}

func (f *faultState) ListMonitors(ctx context.Context, tenantID string, q store.MonitorQuery) (store.MonitorPage, error) {
	if f.hit("ListMonitors") {
		return store.MonitorPage{}, errInjected
	}
	return f.State.ListMonitors(ctx, tenantID, q)
}

func (f *faultState) GetIncident(ctx context.Context, tenantID, id string) (store.Incident, error) {
	if f.hit("GetIncident") {
		return store.Incident{}, errInjected
	}
	return f.State.GetIncident(ctx, tenantID, id)
}

func (f *faultState) ListIncidents(ctx context.Context, tenantID string, q store.IncidentQuery) (store.IncidentPage, error) {
	if f.hit("ListIncidents") {
		return store.IncidentPage{}, errInjected
	}
	return f.State.ListIncidents(ctx, tenantID, q)
}

func (f *faultState) GetChannel(ctx context.Context, tenantID, id string) (store.NotificationChannel, error) {
	if f.hit("GetChannel") {
		return store.NotificationChannel{}, errInjected
	}
	return f.State.GetChannel(ctx, tenantID, id)
}

func (f *faultState) ListChannels(ctx context.Context, tenantID string) ([]store.NotificationChannel, error) {
	if f.hit("ListChannels") {
		return nil, errInjected
	}
	return f.State.ListChannels(ctx, tenantID)
}

func (f *faultState) GetMaintenanceWindow(ctx context.Context, tenantID, id string) (store.MaintenanceWindow, error) {
	if f.hit("GetMaintenanceWindow") {
		return store.MaintenanceWindow{}, errInjected
	}
	return f.State.GetMaintenanceWindow(ctx, tenantID, id)
}

func (f *faultState) ListMaintenanceWindows(ctx context.Context, tenantID string) ([]store.MaintenanceWindow, error) {
	if f.hit("ListMaintenanceWindows") {
		return nil, errInjected
	}
	return f.State.ListMaintenanceWindows(ctx, tenantID)
}

func (f *faultState) GetStatusPage(ctx context.Context, tenantID, id string) (store.StatusPage, error) {
	if f.hit("GetStatusPage") {
		return store.StatusPage{}, errInjected
	}
	return f.State.GetStatusPage(ctx, tenantID, id)
}

func (f *faultState) ListStatusPages(ctx context.Context, tenantID string) ([]store.StatusPage, error) {
	if f.hit("ListStatusPages") {
		return nil, errInjected
	}
	return f.State.ListStatusPages(ctx, tenantID)
}

func (f *faultState) GetUser(ctx context.Context, tenantID, id string) (store.User, error) {
	if f.hit("GetUser") {
		return store.User{}, errInjected
	}
	return f.State.GetUser(ctx, tenantID, id)
}

func (f *faultState) ListUsers(ctx context.Context, tenantID string) ([]store.User, error) {
	if f.hit("ListUsers") {
		return nil, errInjected
	}
	return f.State.ListUsers(ctx, tenantID)
}

func (f *faultState) ListNodes(ctx context.Context) ([]store.Node, error) {
	if f.hit("ListNodes") {
		return nil, errInjected
	}
	return f.State.ListNodes(ctx)
}

func (f *faultState) ListAPITokens(ctx context.Context, tenantID string) ([]store.APIToken, error) {
	if f.hit("ListAPITokens") {
		return nil, errInjected
	}
	return f.State.ListAPITokens(ctx, tenantID)
}

func (f *faultState) ListAudit(ctx context.Context, q store.AuditQuery) (store.AuditPage, error) {
	if f.hit("ListAudit") {
		return store.AuditPage{}, errInjected
	}
	return f.State.ListAudit(ctx, q)
}

func (f *faultState) StatusHistory(ctx context.Context, tenantID, monitorID string, fromMs, toMs int64) ([]store.StatusChange, error) {
	if f.hit("StatusHistory") {
		return nil, errInjected
	}
	return f.State.StatusHistory(ctx, tenantID, monitorID, fromMs, toMs)
}

func (f *faultState) ListProbeAlerts(ctx context.Context, tenantID string, activeOnly bool) ([]store.ProbeAlert, error) {
	if f.hit("ListProbeAlerts") {
		return nil, errInjected
	}
	return f.State.ListProbeAlerts(ctx, tenantID, activeOnly)
}

func (f *faultState) ListSystemAlerts(ctx context.Context, activeOnly bool) ([]store.SystemAlert, error) {
	if f.hit("ListSystemAlerts") {
		return nil, errInjected
	}
	return f.State.ListSystemAlerts(ctx, activeOnly)
}

func (f *faultState) CommandLevel(ctx context.Context) (uint32, error) {
	if f.hit("CommandLevel") {
		return 0, errInjected
	}
	return f.State.CommandLevel(ctx)
}

// faultEnv returns an env whose state is a faultState. Until arm is called it
// records nothing and fails nothing, so the setup of a test runs against the
// real store.
func faultEnv(t *testing.T) (*env, *faultState) {
	t.Helper()
	fs := &faultState{}
	e := newEnvTweaked(t, false, func(d *Deps) {
		fs.State = d.State
		d.State = fs
	})
	return e, fs
}

// sweepMonitorID is a monitor ID that the store does not hold.
var sweepMonitorID = uuid.NewString()

// readSweepCases are the operations of the sweep. A %s in the path is the ID
// of a monitor that the setup creates.
var readSweepCases = []struct {
	name, method, path, principal string
	body                          any
	// limitCheck marks the operations that pre-check the plan limits (ADR 0029).
	limitCheck bool
}{
	{"plans list", "GET", plansPath, platformAdmin, nil, false},
	{"plan get", "GET", plansPath + "/starter", platformAdmin, nil, false},
	{"tenants list", "GET", tenantsPath, platformAdmin, nil, false},
	{"tenant get", "GET", tenantsPath + "/default", platformAdmin, nil, false},
	{"own tenant", "GET", ownTenantPath, editor, nil, false},
	{"monitor get", "GET", "/api/v1/monitors/%s", editor, nil, false},
	{"monitor list", "GET", "/api/v1/monitors", editor, nil, false},
	{"incident get", "GET", "/api/v1/incidents/%s", editor, nil, false},
	{"incident list", "GET", "/api/v1/incidents", editor, nil, false},
	{"channel get", "GET", channelsPath + "/%s", admin, nil, false},
	{"channel list", "GET", channelsPath, admin, nil, false},
	{"maintenance get", "GET", maintenancePath + "/%s", editor, nil, false},
	{"maintenance list", "GET", maintenancePath, editor, nil, false},
	{"status page get", "GET", statusPagesPath + "/%s", editor, nil, false},
	{"status page list", "GET", statusPagesPath, editor, nil, false},
	{"user list", "GET", "/api/v1/users", admin, nil, false},
	{"api tokens", "GET", apiTokensPath, admin, nil, false},
	{"audit", "GET", auditPath, admin, nil, false},
	{"nodes", "GET", "/api/v1/nodes", admin, nil, false},
	{"system alerts", "GET", systemAlertsPath, platformAdmin, nil, false},
	{"create monitor", "POST", "/api/v1/monitors", editor, httpMonitor("sweep-new", "https://example.com"), true},
	{"update monitor", "PUT", "/api/v1/monitors/%s", editor, httpMonitor("sweep-upd", "https://example.com"), true},
	{"pause monitor", "POST", "/api/v1/monitors/%s/pause", editor, nil, false},
	{"delete monitor", "DELETE", "/api/v1/monitors/%s", editor, nil, false},
	{"create channel", "POST", channelsPath, admin, webhookBody("sweep", "https://example.com/hook", nil), true},
	{"create maintenance", "POST", maintenancePath, editor, windowBody("sweep", nil, nightlySchedule()), false},
	{"update maintenance", "PUT", maintenancePath + "/%s", editor, windowBody("sweep", nil, nightlySchedule()), false},
	{"create status page", "POST", statusPagesPath, editor, pageBody("sweep-page", sweepMonitorID), false},
	{"create user", "POST", "/api/v1/users", admin, map[string]any{"username": "sweep-user", "password": "sweep-password-1", "role": "tenant-viewer"}, false},
	{"update user", "PUT", "/api/v1/users/%s", admin, map[string]any{"displayName": "Sweep"}, false},
	{"delete user", "DELETE", "/api/v1/users/%s", admin, nil, false},
	{"resume monitor", "POST", "/api/v1/monitors/%s/resume", editor, nil, false},
	{"clone monitor", "POST", "/api/v1/monitors/%s/clone", editor, nil, true},
	{"test monitor", "POST", "/api/v1/monitors/%s/test", editor, nil, false},
	{"push token", "POST", "/api/v1/monitors/%s/push-token", editor, nil, false},
	{"update channel", "PUT", channelsPath + "/%s", admin, webhookBody("sweep", "https://example.com/hook", nil), false},
	{"delete channel", "DELETE", channelsPath + "/%s", admin, nil, false},
	{"test channel", "POST", channelsPath + "/%s/test", admin, nil, false},
	{"delete maintenance", "DELETE", maintenancePath + "/%s", editor, nil, false},
	{"update status page", "PUT", statusPagesPath + "/%s", editor, pageBody("sweep-page", sweepMonitorID), false},
	{"delete status page", "DELETE", statusPagesPath + "/%s", editor, nil, false},
	{"create api token", "POST", apiTokensPath, admin, tokenRequest("sweep", "tenant-viewer", 30*day), false},
	{"revoke api token", "DELETE", apiTokensPath + "/%s", admin, nil, false},
	{"list probes", "GET", "/api/v1/probes", admin, nil, false},
	{"remove probe", "DELETE", "/api/v1/probes/%s", admin, nil, false},
	{"system channels", "GET", systemChannelsPath, platformAdmin, nil, false},
	{"system channel get", "GET", systemChannelsPath + "/%s", platformAdmin, nil, false},
	{"delete system channel", "DELETE", systemChannelsPath + "/%s", platformAdmin, nil, false},
	{"create tenant", "POST", tenantsPath, platformAdmin, map[string]any{"name": "Sweep Co"}, false},
	{"patch tenant", "PATCH", tenantsPath + "/default", platformAdmin, map[string]any{"name": "Default"}, false},
	{"delete tenant", "DELETE", tenantsPath + "/default", platformAdmin, map[string]any{"confirmName": "Default"}, false},
	{"admin audit", "GET", adminAuditPath, platformAdmin, nil, false},
	{"delete plan", "DELETE", plansPath + "/starter", platformAdmin, nil, false},
	{"list private probes", "GET", "/api/v1/probes", admin, nil, false},
	{"bulk pause", "POST", "/api/v1/monitors/bulk", editor, map[string]any{"action": "pause", "ids": []string{sweepMonitorID}}, false},
	{"bulk add tags", "POST", "/api/v1/monitors/bulk", editor, map[string]any{"action": "addTags", "ids": []string{sweepMonitorID}, "tags": []string{"x"}}, false},
	{"push token read", "GET", "/api/v1/monitors/%s/push", editor, nil, false},
	{"monitor clone unknown", "POST", "/api/v1/monitors/" + sweepMonitorID + "/clone", editor, nil, false},
	{"incident of other monitor", "GET", "/api/v1/incidents/" + sweepMonitorID, editor, nil, false},
	{"channel test unknown", "POST", channelsPath + "/" + sweepMonitorID + "/test", admin, nil, false},
}

// TestStoreReadFailuresAnswerInternalError is a sweep: for every operation, each
// read that it makes is failed in turn. A failed read must answer 500 with no
// details; a handler that swallowed the error would answer otherwise.
func TestStoreReadFailuresAnswerInternalError(t *testing.T) {
	t.Parallel()
	for _, tt := range readSweepCases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			// Recording run: which reads does the operation make, in order?
			e, fs := faultEnv(t)
			path := sweepPath(t, e, tt.path)
			fs.arm("", 0)
			_ = e.do(tt.method, path, tt.principal, tt.body)
			reads := fs.calls
			if len(reads) == 0 {
				t.Skipf("%s makes no store read before it answers", tt.name)
			}
			for i, name := range reads {
				nth := 1
				for _, r := range reads[:i] {
					if r == name {
						nth++
					}
				}
				e, fs := faultEnv(t)
				path := sweepPath(t, e, tt.path)
				fs.arm(name, nth)
				res := e.do(tt.method, path, tt.principal, tt.body)
				if !fs.tripped {
					t.Fatalf("read %d (%s #%d) was not reached again", i, name, nth)
				}
				if tt.limitCheck && (name == "GetTenant" || name == "GetPlan") {
					// ADR 0029: an unreadable plan skips the pre-check, and the FSM still
					// enforces the limits, so the request is not refused with a server error.
					if res.code >= 500 {
						t.Errorf("%s with %s #%d failing = %d %s, want the FSM to decide", tt.name, name, nth, res.code, res.body)
					}
					continue
				}
				if res.code != http.StatusInternalServerError {
					t.Errorf("%s with %s #%d failing = %d %s, want 500", tt.name, name, nth, res.code, res.body)
				}
			}
		})
	}
}

// sweepPath creates the monitor of the sweep and returns the path with its ID.
func sweepPath(t *testing.T, e *env, path string) string {
	t.Helper()
	if !strings.Contains(path, "%s") {
		return path
	}
	return strings.ReplaceAll(path, "%s", createMonitorAs(t, e, editor, "sweep"))
}

// TestUnreadablePlanLeavesLimitToTheFSM: when the plan cannot be read, the
// pre-check is skipped (ADR 0029) and the FSM still refuses the monitor that
// exceeds the plan limit.
func TestUnreadablePlanLeavesLimitToTheFSM(t *testing.T) {
	t.Parallel()
	e, fs := faultEnv(t)
	enableTenantAdmin(t, e)
	putPlan(t, e, "starter", map[string]any{"name": "Starter", "limits": map[string]any{"maxMonitors": 1}})
	tn := createTenant(t, e, map[string]any{"name": "Unreadable", "plan": "starter"})
	editor := principalFor(tn.Id, "tenant-editor")
	body := func(name string) map[string]any {
		return map[string]any{"name": name, "type": "http", "intervalSeconds": 60, "config": map[string]any{"url": "https://example.com/" + name}}
	}

	fs.arm("GetPlan", 1)
	first := e.do("POST", "/api/v1/monitors", editor, body("first"))
	if !fs.tripped || first.code != http.StatusCreated {
		t.Fatalf("first monitor with the plan unreadable = %d %s (tripped %v)", first.code, first.body, fs.tripped)
	}

	fs.arm("GetPlan", 1)
	second := e.do("POST", "/api/v1/monitors", editor, body("second"))
	if !fs.tripped {
		t.Fatal("the plan read was not made again")
	}
	if second.code != http.StatusForbidden || !strings.Contains(string(second.body), "monitor limit reached") {
		t.Errorf("second monitor = %d %s, want 403 from the FSM", second.code, second.body)
	}
}

// failingApplier is the cluster of a node that cannot commit: once fail is
// set, every proposed command is refused with errInjected.
type failingApplier struct {
	inner   Applier
	fail    bool
	reached int
}

func (f *failingApplier) Apply(ctx context.Context, cmd *pb.Command) (cluster.ApplyResult, error) {
	if !f.fail {
		return f.inner.Apply(ctx, cmd)
	}
	f.reached++
	return cluster.ApplyResult{}, errInjected
}

// TestCommitFailuresAnswerInternalError: a write whose command cannot be
// committed answers 500 with no details. Writes that answer before they propose
// a command are not counted.
func TestCommitFailuresAnswerInternalError(t *testing.T) {
	t.Parallel()
	for _, tt := range readSweepCases {
		if tt.method == http.MethodGet {
			continue
		}
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var ap *failingApplier
			e := newEnvTweaked(t, false, func(d *Deps) {
				ap = &failingApplier{inner: d.Cluster}
				d.Cluster = ap
			})
			path := sweepPath(t, e, tt.path)
			ap.fail = true
			res := e.do(tt.method, path, tt.principal, tt.body)
			if ap.reached == 0 {
				return
			}
			if res.code != http.StatusInternalServerError {
				t.Errorf("%s with the commit failing = %d %s, want 500", tt.name, res.code, res.body)
			}
		})
	}
}
