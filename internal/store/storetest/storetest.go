// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

// Package storetest is the shared test suite for every store implementation
// (ADR 0004, NFA-PORT-03). It includes the tenant isolation tests required by
// FA-TEN-01 and NFA-SEC-02.
package storetest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/joinsider/pulsequorum/internal/store"
)

const (
	tenantA = "tenant-a"
	tenantB = "tenant-b"
	tenantC = "tenant-c"

	errFmtCreate                = "create: %v"
	errFmtDuplicateCreate       = "duplicate create error = %v, want ErrConflict"
	errFmtDelete                = "delete: %v"
	errFmtGetAfterDelete        = "get after delete error = %v, want ErrNotFound"
	errFmtSecondDelete          = "second delete error = %v, want ErrNotFound"
	errFmtUpdateAtRevision1     = "update at revision 1: %v"
	errFmtAfterUpdate           = "after update: %+v"
	errFmtStaleUpdate           = "stale update error = %v, want ErrConflict"
	errFmtUpdateAcrossTenants   = "update across tenants error = %v, want ErrNotFound"
	errFmtDeleteAcrossTenants   = "delete across tenants error = %v, want ErrNotFound"
	errFmtPrune                 = "prune: %v"
	errFmtBatchSizeZeroAccepted = "batch size 0 accepted"
	errFmtNoIDs                 = "no IDs = %+v, %v"

	alertKeyM1_1000Down = "m1:1000:DOWN"
	alertKeyM1_2000Down = "m1:2000:DOWN"
	alertKeyM1_1000Up   = "m1:1000:UP"

	planNameStarter2 = "Starter 2"
	tenantIDAdmin    = "t-admin"
	incarnationN1    = "inc-n1"
	roleTenantAdmin  = "tenant-admin"

	nodeIDA = "node-a"
	nodeIDB = "node-b"
	nodeIDC = "node-c"
	nodeIDX = "node-x"

	errFmtCAs = "CAs = %+v, %v"
	errFmtPut = "put %s: %v"

	nodeIDOne = "node-1"
	nodeIDTwo = "node-2"

	pushIDOne   = "push-1"
	pushIDTwo   = "push-2"
	pushIDThree = "push-3"

	timezoneBerlin  = "Europe/Berlin"
	slugStatusOne   = "status-one"
	slugAlphaStatus = "alpha-status"
)

// RunState runs the suite against a fresh, empty store.State per subtest.
func RunState(t *testing.T, newState func(t *testing.T) store.State) {
	t.Helper()
	tests := []struct {
		name string
		fn   func(t *testing.T, s store.State)
	}{
		{"Tenants", testTenants},
		{"TenantByOrg", testTenantByOrg},
		{"MonitorLifecycle", testMonitorLifecycle},
		{"MonitorRevisions", testMonitorRevisions},
		{"MonitorUnknownTenant", testMonitorUnknownTenant},
		{"MonitorListPagingAndFilters", testMonitorList},
		{"UpdateRollsBackOnError", testUpdateRollback},
		{"TenantIsolation", testStateTenantIsolation},
		{"DedupAndAppliedIndex", testDedupAndAppliedIndex},
		{"SecretKeys", testSecretKeys},
		{"MonitorState", testMonitorState},
		{"Incidents", testIncidents},
		{"IncidentTenantIsolation", testIncidentTenantIsolation},
		{"StatusHistory", testStatusHistory},
		{"Channels", testChannels},
		{"MonitorChannels", testMonitorChannels},
		{"Outbox", testOutbox},
		{"ChannelTenantIsolation", testChannelTenantIsolation},
		{"MaintenanceWindows", testMaintenanceWindows},
		{"MaintenanceTenantIsolation", testMaintenanceTenantIsolation},
		{"StatusPages", testStatusPages},
		{"StatusPageSlugs", testStatusPageSlugs},
		{"StatusPageTenantIsolation", testStatusPageTenantIsolation},
		{"Users", testUsers},
		{"UserTenantIsolation", testUserTenantIsolation},
		{"EnabledUsersWithRole", testEnabledUsersWithRole},
		{"SigningKeys", testSigningKeys},
		{"Sessions", testSessions},
		{"TenantSessionRevocation", testTenantSessionRevocation},
		{"Plans", testPlans},
		{"TenantSource", testTenantSource},
		{"TenantUsage", testTenantUsage},
		{"DeleteTenant", testDeleteTenant},
		{"StatusHistoryBatch", testStatusHistoryBatch},
		{"ClusterCAs", testClusterCAs},
		{"JoinTokens", testJoinTokens},
		{"ClusterCARotation", testClusterCARotation},
		{"IssuedCerts", testIssuedCerts},
		{"PushMonitors", testPushMonitors},
		{"UnusedJoinTokens", testUnusedJoinTokens},
		{"RevokedCerts", testRevokedCerts},
		{"RevokedNodes", testRevokedNodes},
		{"Nodes", testNodes},
		{"NodeConnectivity", testNodeConnectivity},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) { tt.fn(t, newState(t)) })
	}
}

// RunMetrics runs the engine-neutral metrics suite against a fresh, empty store.Metrics per subtest.
// The replication tests are in RunReplicated.
func RunMetrics(t *testing.T, newMetrics func(t *testing.T) store.Metrics) {
	t.Helper()
	tests := []struct {
		name string
		fn   func(t *testing.T, m store.Metrics)
	}{
		{"Incarnation", testIncarnation},
		{"InsertIsIdempotent", testInsertIdempotent},
		{"ListPagingAndFilters", testHeartbeatList},
		{"ListPagingMatchesFullRead", testHeartbeatPagingMatchesFullRead},
		{"DeleteBefore", testDeleteBefore},
		{"TenantIsolation", testMetricsTenantIsolation},
		{"LatestHeartbeats", testLatestHeartbeats},
		{"Rollups", testRollups},
		{"Compaction", testCompaction},
		{"LatestHeartbeatsByMonitor", testLatestHeartbeatsByMonitor},
		{"ListRollupsBatch", testListRollupsBatch},
		{"RollupLatencyPrecision", testRollupLatencyPrecision},
		{"SeriesTenantIsolation", testSeriesTenantIsolation},
		{"RetentionInBatches", testRetentionInBatches},
		{"PurgeTenant", testPurgeTenant},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) { tt.fn(t, newMetrics(t)) })
	}
}

// --- State ------------------------------------------------------------------

func seedTenants(t *testing.T, s store.State, ids ...string) {
	t.Helper()
	err := s.Update(context.Background(), func(tx store.StateTx) error {
		for _, id := range ids {
			if err := tx.PutTenant(context.Background(), store.Tenant{ID: id, Name: id, Plan: "default", CreatedMs: 1, UpdatedMs: 1}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed tenants: %v", err)
	}
}

func newMonitor(tenantID, id string) store.Monitor {
	return store.Monitor{
		TenantID:          tenantID,
		ID:                id,
		Name:              "Monitor " + id,
		Type:              "http",
		Config:            json.RawMessage(`{"url":"https://example.com"}`),
		IntervalSeconds:   60,
		TimeoutSeconds:    48,
		Retries:           1,
		RecoveryThreshold: 1,
		Assignment:        store.Assignment{Mode: "all"},
		ConsensusPolicy:   "majority",
		CreatedMs:         1000,
		UpdatedMs:         1000,
	}
}

func put(t *testing.T, s store.State, m store.Monitor, expectedRevision uint64) error {
	t.Helper()
	return s.Update(context.Background(), func(tx store.StateTx) error {
		return tx.PutMonitor(context.Background(), m, expectedRevision)
	})
}

func del(t *testing.T, s store.State, tenantID, id string) error {
	t.Helper()
	return s.Update(context.Background(), func(tx store.StateTx) error {
		return tx.DeleteMonitor(context.Background(), tenantID, id)
	})
}

func testTenants(t *testing.T, s store.State) {
	ctx := context.Background()
	seedTenants(t, s, tenantB, tenantA)

	got, err := s.GetTenant(ctx, tenantA)
	if err != nil || got.Name != tenantA || got.Plan != "default" {
		t.Fatalf("GetTenant = %+v, %v", got, err)
	}
	if _, err := s.GetTenant(ctx, "missing"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("GetTenant(missing) error = %v, want ErrNotFound", err)
	}

	err = s.Update(ctx, func(tx store.StateTx) error {
		return tx.PutTenant(ctx, store.Tenant{ID: tenantA, Name: "Renamed", Plan: "pro", Suspended: true, CreatedMs: 1, UpdatedMs: 2})
	})
	if err != nil {
		t.Fatal(err)
	}
	got, _ = s.GetTenant(ctx, tenantA)
	if got.Name != "Renamed" || got.Plan != "pro" || !got.Suspended || got.UpdatedMs != 2 {
		t.Errorf("tenant not updated: %+v", got)
	}

	list, err := s.ListTenants(ctx)
	if err != nil || len(list) != 2 || list[0].ID != tenantA || list[1].ID != tenantB {
		t.Errorf("ListTenants = %+v, %v; want ordered by ID", list, err)
	}
}

// testTenantByOrg covers GetTenantByOrg (ADR 0027): the lookup by organization,
// the empty and unknown organization, the uniqueness of organizations, and that
// the organization of one tenant never finds another tenant.
func testTenantByOrg(t *testing.T, s store.State) {
	ctx := context.Background()
	err := s.Update(ctx, func(tx store.StateTx) error {
		for _, tn := range []store.Tenant{
			{ID: tenantA, Name: tenantA, Plan: "default", ZitadelOrgID: "org-a", CreatedMs: 1, UpdatedMs: 1},
			{ID: tenantB, Name: tenantB, Plan: "default", ZitadelOrgID: "org-b", CreatedMs: 1, UpdatedMs: 1},
			{ID: tenantC, Name: tenantC, Plan: "default", CreatedMs: 1, UpdatedMs: 1},
		} {
			if err := tx.PutTenant(ctx, tn); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed tenants: %v", err)
	}

	assertTenantByOrgLookups(ctx, t, s)

	// Tenant isolation: the organization of A never resolves to B or C, and the
	// same answer comes from a read transaction.
	err = s.Update(ctx, func(tx store.StateTx) error {
		got, err := tx.GetTenantByOrg(ctx, "org-a")
		if err != nil || got.ID != tenantA {
			t.Errorf("StateTx.GetTenantByOrg(org-a) = %q, %v; want %s", got.ID, err, tenantA)
		}
		if _, err := tx.GetTenantByOrg(ctx, ""); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("StateTx.GetTenantByOrg(empty) error = %v, want ErrNotFound", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// An organization is unique: a second tenant cannot take it.
	err = s.Update(ctx, func(tx store.StateTx) error {
		return tx.PutTenant(ctx, store.Tenant{ID: tenantC, Name: tenantC, Plan: "default", ZitadelOrgID: "org-a", CreatedMs: 1, UpdatedMs: 2})
	})
	if !errors.Is(err, store.ErrConflict) {
		t.Errorf("PutTenant with a taken organization error = %v, want ErrConflict", err)
	}
	if got, err := s.GetTenantByOrg(ctx, "org-a"); err != nil || got.ID != tenantA {
		t.Errorf("organization org-a moved to %q, %v after a rejected put", got.ID, err)
	}
}

func assertTenantByOrgLookups(ctx context.Context, t *testing.T, s store.State) {
	t.Helper()
	tests := []struct {
		name   string
		orgID  string
		wantID string
		err    error
	}{
		{"bound organization A", "org-a", tenantA, nil},
		{"bound organization B", "org-b", tenantB, nil},
		{"empty organization is not found", "", "", store.ErrNotFound},
		{"unknown organization is not found", "org-unknown", "", store.ErrNotFound},
		{"organization is case-sensitive", "ORG-A", "", store.ErrNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := s.GetTenantByOrg(ctx, tt.orgID)
			if !errors.Is(err, tt.err) {
				t.Fatalf("GetTenantByOrg(%q) error = %v, want %v", tt.orgID, err, tt.err)
			}
			if got.ID != tt.wantID {
				t.Errorf("GetTenantByOrg(%q) ID = %q, want %q", tt.orgID, got.ID, tt.wantID)
			}
			if tt.err == nil && got.ZitadelOrgID != tt.orgID {
				t.Errorf("GetTenantByOrg(%q) org = %q", tt.orgID, got.ZitadelOrgID)
			}
		})
	}
}

func testMonitorLifecycle(t *testing.T, s store.State) {
	ctx := context.Background()
	seedTenants(t, s, tenantA)

	m := newMonitor(tenantA, "m1")
	m.Tags = []string{"prod", "", "api", "prod"}
	m.Paused = true
	if err := put(t, s, m, 0); err != nil {
		t.Fatalf(errFmtCreate, err)
	}

	got, err := s.GetMonitor(ctx, tenantA, "m1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Revision != 1 || got.Name != m.Name || got.Type != "http" || !got.Paused ||
		got.Assignment.Mode != "all" || got.IntervalSeconds != 60 || got.TimeoutSeconds != 48 {
		t.Errorf("unexpected monitor: %+v", got)
	}
	if !slices.Equal(got.Tags, []string{"api", "prod"}) {
		t.Errorf("tags = %v, want normalized [api prod]", got.Tags)
	}
	var cfg map[string]string
	if err := json.Unmarshal(got.Config, &cfg); err != nil || cfg["url"] != "https://example.com" {
		t.Errorf("config = %s, %v", got.Config, err)
	}

	if err := put(t, s, m, 0); !errors.Is(err, store.ErrConflict) {
		t.Errorf(errFmtDuplicateCreate, err)
	}

	if err := del(t, s, tenantA, "m1"); err != nil {
		t.Fatalf(errFmtDelete, err)
	}
	if _, err := s.GetMonitor(ctx, tenantA, "m1"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf(errFmtGetAfterDelete, err)
	}
	if err := del(t, s, tenantA, "m1"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf(errFmtSecondDelete, err)
	}
}

func testMonitorRevisions(t *testing.T, s store.State) {
	ctx := context.Background()
	seedTenants(t, s, tenantA)
	m := newMonitor(tenantA, "m1")
	m.Tags = []string{"old"}
	if err := put(t, s, m, 0); err != nil {
		t.Fatal(err)
	}

	m.Name = "Updated"
	m.Tags = []string{"new"}
	m.UpdatedMs = 2000
	if err := put(t, s, m, 1); err != nil {
		t.Fatalf(errFmtUpdateAtRevision1, err)
	}
	got, _ := s.GetMonitor(ctx, tenantA, "m1")
	if got.Revision != 2 || got.Name != "Updated" || got.UpdatedMs != 2000 || got.CreatedMs != 1000 {
		t.Errorf(errFmtAfterUpdate, got)
	}
	if !slices.Equal(got.Tags, []string{"new"}) {
		t.Errorf("tags = %v, want [new]", got.Tags)
	}

	if err := put(t, s, m, 1); !errors.Is(err, store.ErrConflict) {
		t.Errorf(errFmtStaleUpdate, err)
	}
	if err := put(t, s, newMonitor(tenantA, "missing"), 1); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("update of missing monitor error = %v, want ErrNotFound", err)
	}
}

func testMonitorUnknownTenant(t *testing.T, s store.State) {
	if err := put(t, s, newMonitor("no-such-tenant", "m1"), 0); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("create for unknown tenant error = %v, want ErrNotFound", err)
	}
}

func testMonitorList(t *testing.T, s store.State) {
	ctx := context.Background()
	seedTenants(t, s, tenantA)
	for i := 1; i <= 5; i++ {
		m := newMonitor(tenantA, fmt.Sprintf("m%d", i))
		m.Name = fmt.Sprintf("Service %d", i)
		if i%2 == 0 {
			m.Tags = []string{"even"}
			m.Name = fmt.Sprintf("API Gateway %d", i)
		}
		if err := put(t, s, m, 0); err != nil {
			t.Fatal(err)
		}
	}

	ids := collectPagedMonitorIDs(ctx, t, s, tenantA, 2)
	if !slices.Equal(ids, []string{"m1", "m2", "m3", "m4", "m5"}) {
		t.Errorf("paged IDs = %v", ids)
	}

	page, err := s.ListMonitors(ctx, tenantA, store.MonitorQuery{Tag: "even"})
	if err != nil || len(page.Items) != 2 || page.Items[0].ID != "m2" || page.Items[1].ID != "m4" {
		t.Errorf("tag filter = %+v, %v", page.Items, err)
	}
	page, err = s.ListMonitors(ctx, tenantA, store.MonitorQuery{Search: "api gate"})
	if err != nil || len(page.Items) != 2 {
		t.Errorf("case-insensitive search returned %d items, %v; want 2", len(page.Items), err)
	}
	page, err = s.ListMonitors(ctx, tenantA, store.MonitorQuery{Search: "nothing matches"})
	if err != nil || len(page.Items) != 0 || page.NextAfterID != "" {
		t.Errorf("empty search = %+v, %v", page, err)
	}
}

func collectPagedMonitorIDs(ctx context.Context, t *testing.T, s store.State, tenantID string, limit int) []string {
	t.Helper()
	var ids []string
	q := store.MonitorQuery{Limit: limit}
	for pages := 0; ; pages++ {
		page, err := s.ListMonitors(ctx, tenantID, q)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range page.Items {
			ids = append(ids, m.ID)
		}
		if page.NextAfterID == "" {
			break
		}
		if pages > 5 {
			t.Fatal("paging does not terminate")
		}
		q.AfterID = page.NextAfterID
	}
	return ids
}

func testUpdateRollback(t *testing.T, s store.State) {
	ctx := context.Background()
	seedTenants(t, s, tenantA)
	boom := errors.New("boom")
	err := s.Update(ctx, func(tx store.StateTx) error {
		if err := tx.PutMonitor(ctx, newMonitor(tenantA, "m1"), 0); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("Update error = %v, want boom", err)
	}
	if _, err := s.GetMonitor(ctx, tenantA, "m1"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("monitor visible after rollback: %v", err)
	}
}

// testStateTenantIsolation checks every tenant-scoped State method with the ID
// of another tenant (FA-TEN-01/02).
func testStateTenantIsolation(t *testing.T, s store.State) {
	ctx := context.Background()
	seedTenants(t, s, tenantA, tenantB)
	m := newMonitor(tenantA, "m-a")
	m.Tags = []string{"shared"}
	if err := put(t, s, m, 0); err != nil {
		t.Fatal(err)
	}

	if _, err := s.GetMonitor(ctx, tenantB, "m-a"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("GetMonitor across tenants error = %v, want ErrNotFound", err)
	}
	for _, q := range []store.MonitorQuery{{}, {Tag: "shared"}, {Search: "Monitor"}} {
		page, err := s.ListMonitors(ctx, tenantB, q)
		if err != nil || len(page.Items) != 0 {
			t.Errorf("ListMonitors(%+v) for other tenant = %d items, %v", q, len(page.Items), err)
		}
	}

	hijack := newMonitor(tenantB, "m-a")
	hijack.Name = "hijacked"
	if err := put(t, s, hijack, 1); !errors.Is(err, store.ErrNotFound) {
		t.Errorf(errFmtUpdateAcrossTenants, err)
	}
	if err := put(t, s, hijack, 0); err == nil {
		t.Error("creating a monitor with another tenant's monitor ID succeeded")
	}
	if err := del(t, s, tenantB, "m-a"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf(errFmtDeleteAcrossTenants, err)
	}

	got, err := s.GetMonitor(ctx, tenantA, "m-a")
	if err != nil || got.Name != m.Name || got.Revision != 1 {
		t.Errorf("owner's monitor changed by other tenant: %+v, %v", got, err)
	}
}

func testDedupAndAppliedIndex(t *testing.T, s store.State) {
	ctx := context.Background()
	if idx, err := s.AppliedIndex(ctx); err != nil || idx != 0 {
		t.Fatalf("initial AppliedIndex = %d, %v; want 0", idx, err)
	}

	entry := store.DedupEntry{RequestID: "req-1", AppliedIndex: 5, IssuedAtMs: 1_000, Result: json.RawMessage(`{"id":"m1"}`)}
	failed := store.DedupEntry{RequestID: "req-2", AppliedIndex: 6, IssuedAtMs: 90_000_000, ErrorCode: "conflict", ErrorMessage: "revision mismatch"}
	err := s.Update(ctx, func(tx store.StateTx) error {
		if _, err := tx.GetDedup(ctx, "req-1"); !errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("GetDedup before put: %w", err)
		}
		if err := tx.PutDedup(ctx, entry); err != nil {
			return err
		}
		if err := tx.PutDedup(ctx, failed); err != nil {
			return err
		}
		return tx.SetAppliedIndex(ctx, 6)
	})
	if err != nil {
		t.Fatal(err)
	}
	if idx, err := s.AppliedIndex(ctx); err != nil || idx != 6 {
		t.Errorf("AppliedIndex = %d, %v; want 6", idx, err)
	}

	assertStoredDedupEntries(ctx, t, s, entry)

	err = s.Update(ctx, func(tx store.StateTx) error {
		if err := tx.PruneDedup(ctx, 50_000_000); err != nil {
			return err
		}
		if _, err := tx.GetDedup(ctx, "req-1"); !errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("req-1 survived pruning: %w", err)
		}
		if _, err := tx.GetDedup(ctx, "req-2"); err != nil {
			return fmt.Errorf("req-2 pruned too early: %w", err)
		}
		return tx.SetAppliedIndex(ctx, 9)
	})
	if err != nil {
		t.Fatal(err)
	}
	if idx, _ := s.AppliedIndex(ctx); idx != 9 {
		t.Errorf("AppliedIndex after second update = %d, want 9", idx)
	}
}

func assertStoredDedupEntries(ctx context.Context, t *testing.T, s store.State, entry store.DedupEntry) {
	t.Helper()
	err := s.Update(ctx, func(tx store.StateTx) error {
		got, err := tx.GetDedup(ctx, "req-1")
		if err != nil {
			return err
		}
		if got.AppliedIndex != 5 || string(got.Result) != `{"id":"m1"}` || got.ErrorCode != "" {
			return fmt.Errorf("GetDedup = %+v", got)
		}
		got, err = tx.GetDedup(ctx, "req-2")
		if err != nil || got.ErrorCode != "conflict" || got.ErrorMessage != "revision mismatch" {
			return fmt.Errorf("GetDedup(req-2) = %+v, %w", got, err)
		}
		if err := tx.PutDedup(ctx, entry); !errors.Is(err, store.ErrConflict) {
			return fmt.Errorf("duplicate PutDedup error = %w, want ErrConflict", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func testSecretKeys(t *testing.T, s store.State) {
	ctx := context.Background()
	if keys, err := s.ListSecretKeys(ctx); err != nil || len(keys) != 0 {
		t.Fatalf("initial keys = %v, %v", keys, err)
	}
	put := func(k store.SecretKey) error {
		return s.Update(ctx, func(tx store.StateTx) error { return tx.PutSecretKey(ctx, k) })
	}
	if err := put(store.SecretKey{KeyID: "k2", WrappedDEK: []byte{2}, KEKFingerprint: "fp", CreatedMs: 20}); err != nil {
		t.Fatal(err)
	}
	if err := put(store.SecretKey{KeyID: "k1", WrappedDEK: []byte{1}, KEKFingerprint: "fp", CreatedMs: 10}); err != nil {
		t.Fatal(err)
	}
	// Retire and rewrap k1; its creation time must be kept.
	if err := put(store.SecretKey{KeyID: "k1", WrappedDEK: []byte{9}, KEKFingerprint: "fp2", CreatedMs: 99, RetiredMs: 30}); err != nil {
		t.Fatal(err)
	}
	if err := put(store.SecretKey{KeyID: "k3"}); err == nil {
		t.Error("incomplete key accepted")
	}
	keys, err := s.ListSecretKeys(ctx)
	if err != nil || len(keys) != 2 {
		t.Fatalf("keys = %+v, %v", keys, err)
	}
	if keys[0].KeyID != "k1" || keys[0].CreatedMs != 10 || keys[0].RetiredMs != 30 ||
		keys[0].KEKFingerprint != "fp2" || keys[0].WrappedDEK[0] != 9 {
		t.Errorf("k1 = %+v", keys[0])
	}
	if keys[1].KeyID != "k2" || keys[1].RetiredMs != 0 {
		t.Errorf("k2 = %+v", keys[1])
	}
}

func update(t *testing.T, s store.State, fn func(ctx context.Context, tx store.StateTx) error) error {
	t.Helper()
	return s.Update(context.Background(), func(tx store.StateTx) error { return fn(context.Background(), tx) })
}

func setState(t *testing.T, s store.State, tenantID, monitorID string, status store.MonitorStatus, sinceMs int64) {
	t.Helper()
	err := update(t, s, func(ctx context.Context, tx store.StateTx) error {
		return tx.PutMonitorState(ctx, tenantID, monitorID, store.MonitorState{Status: status, Confirmed: true, SinceMs: sinceMs})
	})
	if err != nil {
		t.Fatalf("set state: %v", err)
	}
}

func testMonitorState(t *testing.T, s store.State) {
	ctx := context.Background()
	seedTenants(t, s, tenantA)
	for _, id := range []string{"m1", "m2", "m3"} {
		if err := put(t, s, newMonitor(tenantA, id), 0); err != nil {
			t.Fatal(err)
		}
	}
	// Without a stored state a monitor reads as PENDING since creation.
	if m, _ := s.GetMonitor(ctx, tenantA, "m1"); m.State.Status != store.StatusPending || m.State.SinceMs != 1000 {
		t.Fatalf("default state = %+v", m.State)
	}
	err := update(t, s, func(ctx context.Context, tx store.StateTx) error {
		_, err := tx.GetMonitorState(ctx, tenantA, "m1")
		return err
	})
	if !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("missing state: err = %v, want ErrNotFound", err)
	}

	setState(t, s, tenantA, "m1", store.StatusDown, 2000)
	setState(t, s, tenantA, "m2", store.StatusUp, 3000)
	setState(t, s, tenantA, "m2", store.StatusDown, 4000)
	m, err := s.GetMonitor(ctx, tenantA, "m2")
	if err != nil || m.State != (store.MonitorState{Status: store.StatusDown, Confirmed: true, SinceMs: 4000}) {
		t.Fatalf("state = %+v, %v", m.State, err)
	}
	var got store.MonitorState
	if err := update(t, s, func(ctx context.Context, tx store.StateTx) (err error) {
		got, err = tx.GetMonitorState(ctx, tenantA, "m2")
		return err
	}); err != nil || got.Status != store.StatusDown {
		t.Fatalf("tx state = %+v, %v", got, err)
	}

	page, err := s.ListMonitors(ctx, tenantA, store.MonitorQuery{Status: store.StatusDown})
	if err != nil || len(page.Items) != 2 || page.Items[0].ID != "m1" || page.Items[1].ID != "m2" {
		t.Fatalf("DOWN monitors = %+v, %v", page.Items, err)
	}
	if page, _ := s.ListMonitors(ctx, tenantA, store.MonitorQuery{Status: store.StatusPending}); len(page.Items) != 1 || page.Items[0].ID != "m3" {
		t.Fatalf("PENDING monitors = %+v", page.Items)
	}

	if err := update(t, s, func(ctx context.Context, tx store.StateTx) error {
		return tx.PutMonitorState(ctx, tenantA, "m1", store.MonitorState{Status: "BOGUS"})
	}); err == nil {
		t.Error("invalid status accepted")
	}
	if err := update(t, s, func(ctx context.Context, tx store.StateTx) error {
		return tx.PutMonitorState(ctx, tenantA, "missing", store.MonitorState{Status: store.StatusUp})
	}); err == nil {
		t.Error("state for a missing monitor accepted")
	}
}

func openIncident(t *testing.T, s store.State, tenantID, monitorID, id string, startedMs int64) error {
	t.Helper()
	return update(t, s, func(ctx context.Context, tx store.StateTx) error {
		return tx.OpenIncident(ctx, store.Incident{TenantID: tenantID, ID: id, MonitorID: monitorID, StartedMs: startedMs,
			Cause: "refused", ErrorClass: "connect", AffectedNodes: []string{"n1", "n2"}, Confirmed: true})
	})
}

func resolveIncident(t *testing.T, s store.State, tenantID, monitorID string, resolvedMs int64) {
	t.Helper()
	if err := update(t, s, func(ctx context.Context, tx store.StateTx) error {
		return tx.ResolveIncident(ctx, tenantID, monitorID, resolvedMs)
	}); err != nil {
		t.Fatalf("resolve: %v", err)
	}
}

func incidentIDs(p store.IncidentPage) []string {
	ids := make([]string, 0, len(p.Items))
	for _, i := range p.Items {
		ids = append(ids, i.ID)
	}
	return ids
}

func testIncidents(t *testing.T, s store.State) {
	ctx := context.Background()
	seedTenants(t, s, tenantA)
	for _, id := range []string{"m1", "m2"} {
		if err := put(t, s, newMonitor(tenantA, id), 0); err != nil {
			t.Fatal(err)
		}
	}
	seedTestIncidents(t, s)
	if err := openIncident(t, s, tenantA, "m1", "i5", 6000); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("second open incident: err = %v, want ErrConflict", err)
	}
	if err := openIncident(t, s, tenantA, "missing", "i6", 6000); err == nil {
		t.Fatal("incident of a missing monitor accepted")
	}

	inc, err := s.GetIncident(ctx, tenantA, "i1")
	if err != nil || inc.MonitorName != "Monitor m1" || inc.ResolvedMs != 2000 || inc.Cause != "refused" ||
		inc.ErrorClass != "connect" || !slices.Equal(inc.AffectedNodes, []string{"n1", "n2"}) || !inc.Confirmed {
		t.Fatalf("incident = %+v, %v", inc, err)
	}

	cases := []struct {
		name string
		q    store.IncidentQuery
		want []string
	}{
		{"all newest first", store.IncidentQuery{}, []string{"i3", "i2", "i4", "i1"}},
		{"by monitor", store.IncidentQuery{MonitorID: "m2"}, []string{"i4"}},
		{"open only", store.IncidentQuery{OpenOnly: true}, []string{"i3", "i4"}},
		{"overlapping period", store.IncidentQuery{FromMs: 2100, ToMs: 2900}, []string{"i4"}},
		{"period touches ends", store.IncidentQuery{FromMs: 2000, ToMs: 3000}, []string{"i2", "i4", "i1"}},
		{"open end from", store.IncidentQuery{FromMs: 4500}, []string{"i3", "i4"}},
	}
	for _, c := range cases {
		page, err := s.ListIncidents(ctx, tenantA, c.q)
		if err != nil || !slices.Equal(incidentIDs(page), c.want) {
			t.Errorf("%s: %v, %v; want %v", c.name, incidentIDs(page), err, c.want)
		}
	}

	all := collectPagedIncidentIDs(ctx, t, s, tenantA, 3)
	if !slices.Equal(all, []string{"i3", "i2", "i4", "i1"}) {
		t.Fatalf("paged incidents = %v", all)
	}

	if err := del(t, s, tenantA, "m1"); err != nil {
		t.Fatal(err)
	}
	if page, _ := s.ListIncidents(ctx, tenantA, store.IncidentQuery{}); !slices.Equal(incidentIDs(page), []string{"i4"}) {
		t.Fatalf("incidents after deleting m1 = %v", incidentIDs(page))
	}
}

func seedTestIncidents(t *testing.T, s store.State) {
	t.Helper()
	// m1: [1000, 2000], [3000, 4000], [5000, open); m2: [2500, open)
	for _, step := range []struct {
		monitor, id string
		started     int64
		resolved    int64
	}{{"m1", "i1", 1000, 2000}, {"m1", "i2", 3000, 4000}, {"m1", "i3", 5000, 0}, {"m2", "i4", 2500, 0}} {
		if err := openIncident(t, s, tenantA, step.monitor, step.id, step.started); err != nil {
			t.Fatal(err)
		}
		if step.resolved != 0 {
			resolveIncident(t, s, tenantA, step.monitor, step.resolved)
		}
	}
}

func collectPagedIncidentIDs(ctx context.Context, t *testing.T, s store.State, tenantID string, limit int) []string {
	t.Helper()
	var all []string
	q := store.IncidentQuery{Limit: limit}
	for {
		page, err := s.ListIncidents(ctx, tenantID, q)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, incidentIDs(page)...)
		if page.Next == nil {
			break
		}
		q.After = page.Next
	}
	return all
}

func testIncidentTenantIsolation(t *testing.T, s store.State) {
	ctx := context.Background()
	seedTenants(t, s, tenantA, tenantB)
	if err := put(t, s, newMonitor(tenantA, "ma"), 0); err != nil {
		t.Fatal(err)
	}
	if err := openIncident(t, s, tenantA, "ma", "ia", 1000); err != nil {
		t.Fatal(err)
	}
	// A monitor of another tenant cannot get an incident in tenant B.
	if err := openIncident(t, s, tenantB, "ma", "ib", 1000); err == nil {
		t.Error("incident for another tenant's monitor accepted")
	}
	if _, err := s.GetIncident(ctx, tenantB, "ia"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("foreign incident: err = %v, want ErrNotFound", err)
	}
	if page, _ := s.ListIncidents(ctx, tenantB, store.IncidentQuery{}); len(page.Items) != 0 {
		t.Errorf("tenant B sees %v", incidentIDs(page))
	}
	// Resolving in tenant B must not touch tenant A's incident.
	resolveIncident(t, s, tenantB, "ma", 5000)
	if inc, _ := s.GetIncident(ctx, tenantA, "ia"); inc.ResolvedMs != 0 {
		t.Errorf("tenant B resolved tenant A's incident: %+v", inc)
	}
	if err := update(t, s, func(ctx context.Context, tx store.StateTx) error {
		return tx.PutMonitorState(ctx, tenantB, "ma", store.MonitorState{Status: store.StatusDown})
	}); err == nil {
		t.Error("state for another tenant's monitor accepted")
	}
}

func history(t *testing.T, s store.State, tenantID string, from, to int64) []int64 {
	t.Helper()
	hs, err := s.StatusHistory(context.Background(), tenantID, "m1", from, to)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]int64, 0, len(hs))
	for _, h := range hs {
		out = append(out, h.SinceMs)
	}
	return out
}

func testStatusHistory(t *testing.T, s store.State) {
	seedTenants(t, s, tenantA, tenantB)
	if err := put(t, s, newMonitor(tenantA, "m1"), 0); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		since  int64
		status store.MonitorStatus
	}{{1000, store.StatusPending}, {2000, store.StatusUp}, {3000, store.StatusPending}, {3000, store.StatusDown}, {5000, store.StatusUp}} {
		setState(t, s, tenantA, "m1", c.status, c.since)
	}
	hs, err := s.StatusHistory(context.Background(), tenantA, "m1", 0, 10_000)
	if err != nil {
		t.Fatal(err)
	}
	// The second change at 3000 replaced the first.
	if len(hs) != 4 || hs[2] != (store.StatusChange{SinceMs: 3000, Status: store.StatusDown}) {
		t.Fatalf("history = %+v", hs)
	}
	if got := history(t, s, tenantA, 2500, 4000); !slices.Equal(got, []int64{2000, 3000}) {
		t.Errorf("window with predecessor = %v", got)
	}
	if got := history(t, s, tenantA, 3000, 4000); !slices.Equal(got, []int64{3000}) {
		t.Errorf("window starting at a change = %v", got)
	}
	if got := history(t, s, tenantA, 500, 900); len(got) != 0 {
		t.Errorf("window before the first change = %v", got)
	}
	if got := history(t, s, tenantB, 0, 10_000); len(got) != 0 {
		t.Errorf("tenant B sees %v", got)
	}

	// Pruning keeps the last change before the cut-off.
	if err := update(t, s, func(ctx context.Context, tx store.StateTx) error {
		return tx.PruneStatusHistory(ctx, tenantA, "m1", 4000)
	}); err != nil {
		t.Fatal(err)
	}
	if got := history(t, s, tenantA, 0, 10_000); !slices.Equal(got, []int64{3000, 5000}) {
		t.Errorf("after prune = %v", got)
	}
	if err := update(t, s, func(ctx context.Context, tx store.StateTx) error {
		return tx.PruneStatusHistory(ctx, tenantB, "m1", 99_999)
	}); err != nil {
		t.Fatal(err)
	}
	if got := history(t, s, tenantA, 0, 10_000); len(got) != 2 {
		t.Errorf("prune in tenant B changed tenant A: %v", got)
	}
}

// --- Notification channels and outbox -----------------------------------------

func newChannel(tenantID, id string) store.NotificationChannel {
	return store.NotificationChannel{
		TenantID:        tenantID,
		ID:              id,
		Name:            "Channel " + id,
		Kind:            store.ChannelWebhook,
		URLEnc:          "enc-url-" + id,
		WebhookMethod:   "POST",
		WebhookHeaders:  map[string]string{"Authorization": "enc-header-" + id},
		WebhookTemplate: `{"text":"{{.Name}}"}`,
		Events:          []string{store.EventUp, store.EventDown},
		CreatedMs:       1000,
		UpdatedMs:       1000,
	}
}

func putChannel(t *testing.T, s store.State, c store.NotificationChannel, expectedRevision uint64) error {
	t.Helper()
	return update(t, s, func(ctx context.Context, tx store.StateTx) error {
		return tx.PutChannel(ctx, c, expectedRevision)
	})
}

func delChannel(t *testing.T, s store.State, tenantID, id string) error {
	t.Helper()
	return update(t, s, func(ctx context.Context, tx store.StateTx) error {
		return tx.DeleteChannel(ctx, tenantID, id)
	})
}

func alertEntry(monitorID, key, channelID string, nextAttemptMs int64) store.AlertDelivery {
	return store.AlertDelivery{
		TenantID: tenantA, AlertKey: key, ChannelID: channelID, MonitorID: monitorID,
		Payload: json.RawMessage(`{"event":"down"}`), NextAttemptMs: nextAttemptMs,
		State: store.AlertPending, CreatedMs: nextAttemptMs, UpdatedMs: nextAttemptMs,
	}
}

func enqueueAlert(t *testing.T, s store.State, a store.AlertDelivery) error {
	t.Helper()
	return update(t, s, func(ctx context.Context, tx store.StateTx) error {
		return tx.EnqueueAlert(ctx, a)
	})
}

// editAlert reads an outbox entry in the transaction, applies edit and stores it.
func editAlert(t *testing.T, s store.State, key, channelID string, edit func(a *store.AlertDelivery)) {
	t.Helper()
	err := update(t, s, func(ctx context.Context, tx store.StateTx) error {
		a, err := tx.GetAlert(ctx, key, channelID)
		if err != nil {
			return err
		}
		edit(&a)
		return tx.UpdateAlert(ctx, a)
	})
	if err != nil {
		t.Fatalf("edit alert %s/%s: %v", key, channelID, err)
	}
}

// dueKeys returns "alertKey/channelID" of the due deliveries in order.
func dueKeys(t *testing.T, s store.State, nowMs int64, limit int) []string {
	t.Helper()
	due, err := s.DueAlerts(context.Background(), nowMs, limit)
	if err != nil {
		t.Fatalf("DueAlerts: %v", err)
	}
	out := make([]string, 0, len(due))
	for _, a := range due {
		out = append(out, a.AlertKey+"/"+a.ChannelID)
	}
	return out
}

func testChannels(t *testing.T, s store.State) {
	ctx := context.Background()
	seedTenants(t, s, tenantA)

	c := newChannel(tenantA, "ch-b")
	c.Events = []string{"up", "down", "up"}
	c.IsDefault = true
	if err := putChannel(t, s, c, 0); err != nil {
		t.Fatalf(errFmtCreate, err)
	}
	got, err := s.GetChannel(ctx, tenantA, "ch-b")
	if err != nil {
		t.Fatal(err)
	}
	if got.TenantID != tenantA || got.ID != "ch-b" || got.Name != c.Name || got.Kind != store.ChannelWebhook ||
		got.URLEnc != c.URLEnc || got.WebhookMethod != "POST" || got.WebhookTemplate != c.WebhookTemplate ||
		!got.IsDefault || got.State != store.ChannelOK || got.LastError != "" || got.Revision != 1 ||
		got.CreatedMs != 1000 || got.UpdatedMs != 1000 {
		t.Errorf("unexpected channel: %+v", got)
	}
	if !maps.Equal(got.WebhookHeaders, c.WebhookHeaders) {
		t.Errorf("headers = %v, want %v", got.WebhookHeaders, c.WebhookHeaders)
	}
	if !slices.Equal(got.Events, []string{"down", "up"}) {
		t.Errorf("events = %v, want sorted unique [down up]", got.Events)
	}

	if err := putChannel(t, s, c, 0); !errors.Is(err, store.ErrConflict) {
		t.Errorf(errFmtDuplicateCreate, err)
	}

	// An update repairs a failing channel: the delivery state is reset.
	if err := update(t, s, func(ctx context.Context, tx store.StateTx) error {
		return tx.SetChannelState(ctx, tenantA, "ch-b", store.ChannelFailing, "connection refused")
	}); err != nil {
		t.Fatal(err)
	}
	c.Name = "Beta"
	c.UpdatedMs = 2000
	if err := putChannel(t, s, c, 1); err != nil {
		t.Fatalf(errFmtUpdateAtRevision1, err)
	}
	got, err = s.GetChannel(ctx, tenantA, "ch-b")
	if err != nil {
		t.Fatal(err)
	}
	if got.Revision != 2 || got.Name != "Beta" || got.UpdatedMs != 2000 || got.CreatedMs != 1000 ||
		got.State != store.ChannelOK || got.LastError != "" {
		t.Errorf(errFmtAfterUpdate, got)
	}
	if err := putChannel(t, s, c, 1); !errors.Is(err, store.ErrConflict) {
		t.Errorf(errFmtStaleUpdate, err)
	}
	if err := putChannel(t, s, newChannel(tenantA, "missing"), 1); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("update of missing channel error = %v, want ErrNotFound", err)
	}

	// The list is ordered by name, not by creation time.
	gamma := newChannel(tenantA, "ch-c")
	gamma.Name = "Gamma"
	alpha := newChannel(tenantA, "ch-a")
	alpha.Name = "Alpha"
	for _, ch := range []store.NotificationChannel{gamma, alpha} {
		if err := putChannel(t, s, ch, 0); err != nil {
			t.Fatal(err)
		}
	}
	list, err := s.ListChannels(ctx, tenantA)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, ch := range list {
		names = append(names, ch.Name)
	}
	if !slices.Equal(names, []string{"Alpha", "Beta", "Gamma"}) {
		t.Errorf("channel names = %v, want ordered by name", names)
	}

	if err := delChannel(t, s, tenantA, "ch-b"); err != nil {
		t.Fatalf(errFmtDelete, err)
	}
	if _, err := s.GetChannel(ctx, tenantA, "ch-b"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf(errFmtGetAfterDelete, err)
	}
	if err := delChannel(t, s, tenantA, "ch-b"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf(errFmtSecondDelete, err)
	}
}

func testMonitorChannels(t *testing.T, s store.State) {
	ctx := context.Background()
	seedTenants(t, s, tenantA, tenantB)
	for _, id := range []string{"c1", "c2", "c3"} {
		if err := putChannel(t, s, newChannel(tenantA, id), 0); err != nil {
			t.Fatal(err)
		}
	}
	if err := putChannel(t, s, newChannel(tenantB, "cb1"), 0); err != nil {
		t.Fatal(err)
	}

	m := newMonitor(tenantA, "m1")
	m.ChannelIDs = []string{"c3", "c1", "c3", "c2", "c1"}
	if err := put(t, s, m, 0); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetMonitor(ctx, tenantA, "m1")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.ChannelIDs, []string{"c1", "c2", "c3"}) {
		t.Errorf("channel IDs = %v, want sorted unique [c1 c2 c3]", got.ChannelIDs)
	}

	// An update replaces the whole set.
	m.ChannelIDs = []string{"c2"}
	if err := put(t, s, m, 1); err != nil {
		t.Fatal(err)
	}
	if got, err = s.GetMonitor(ctx, tenantA, "m1"); err != nil || !slices.Equal(got.ChannelIDs, []string{"c2"}) {
		t.Errorf("after replacing the set: %v, %v", got.ChannelIDs, err)
	}

	// A channel of another tenant is rejected and the update is rolled back.
	m.ChannelIDs = []string{"c1", "cb1"}
	if err := put(t, s, m, 2); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("foreign channel error = %v, want ErrNotFound", err)
	}
	if got, err = s.GetMonitor(ctx, tenantA, "m1"); err != nil || got.Revision != 2 || !slices.Equal(got.ChannelIDs, []string{"c2"}) {
		t.Errorf("rejected update changed the monitor: %+v, %v", got, err)
	}

	// Deleting a channel removes it from the monitor's set.
	m.ChannelIDs = []string{"c1", "c2"}
	if err := put(t, s, m, 2); err != nil {
		t.Fatal(err)
	}
	if err := delChannel(t, s, tenantA, "c1"); err != nil {
		t.Fatal(err)
	}
	if got, err = s.GetMonitor(ctx, tenantA, "m1"); err != nil || got.Revision != 3 || !slices.Equal(got.ChannelIDs, []string{"c2"}) {
		t.Errorf("after deleting c1: %+v, %v", got, err)
	}
}

func testOutbox(t *testing.T, s store.State) {
	ctx := context.Background()
	seedOutboxFixtures(t, s)

	first := alertEntry("m1", alertKeyM1_1000Down, "c1", 1000)
	if err := enqueueAlert(t, s, first); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetAlert(ctx, alertKeyM1_1000Down, "c1")
	if err != nil {
		t.Fatal(err)
	}
	if got.TenantID != tenantA || got.MonitorID != "m1" || string(got.Payload) != `{"event":"down"}` ||
		got.Attempts != 0 || got.NextAttemptMs != 1000 || got.State != store.AlertPending ||
		got.LastError != "" || got.CreatedMs != 1000 {
		t.Errorf("unexpected entry: %+v", got)
	}

	// The same alert for the same channel is enqueued once: the first payload wins.
	again := alertEntry("m1", alertKeyM1_1000Down, "c1", 5000)
	again.Payload = json.RawMessage(`{"event":"other"}`)
	if err := enqueueAlert(t, s, again); err != nil {
		t.Fatalf("repeated enqueue: %v", err)
	}
	if got, err = s.GetAlert(ctx, alertKeyM1_1000Down, "c1"); err != nil || string(got.Payload) != `{"event":"down"}` || got.NextAttemptMs != 1000 {
		t.Errorf("repeated enqueue changed the entry: %+v, %v", got, err)
	}

	for _, a := range []store.AlertDelivery{
		alertEntry("m1", alertKeyM1_1000Down, "c2", 3000),
		alertEntry("m1", alertKeyM1_2000Down, "c1", 1000), // same time as first, sorted after it by key
		alertEntry("m1", alertKeyM1_1000Up, "c1", 500),
		alertEntry("m2", "m2:5:DOWN", "c3", 2000),
	} {
		if err := enqueueAlert(t, s, a); err != nil {
			t.Fatal(err)
		}
	}

	wantDue := []string{alertKeyM1_1000Up + "/c1", alertKeyM1_1000Down + "/c1", alertKeyM1_2000Down + "/c1"}
	if got := dueKeys(t, s, 1000, 10); !slices.Equal(got, wantDue) {
		t.Errorf("DueAlerts(1000) = %v, want %v", got, wantDue)
	}
	if got := dueKeys(t, s, 1000, 2); !slices.Equal(got, wantDue[:2]) {
		t.Errorf("DueAlerts(1000, limit 2) = %v, want %v", got, wantDue[:2])
	}

	assertOutboxUpdatesAndPruning(ctx, t, s)
	assertOutboxCascadeDeletes(ctx, t, s)
}

func seedOutboxFixtures(t *testing.T, s store.State) {
	t.Helper()
	seedTenants(t, s, tenantA)
	for _, id := range []string{"m1", "m2"} {
		if err := put(t, s, newMonitor(tenantA, id), 0); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"c1", "c2", "c3"} {
		if err := putChannel(t, s, newChannel(tenantA, id), 0); err != nil {
			t.Fatal(err)
		}
	}
}

func assertOutboxUpdatesAndPruning(ctx context.Context, t *testing.T, s store.State) {
	t.Helper()
	editAlert(t, s, alertKeyM1_1000Down, "c1", func(a *store.AlertDelivery) {
		a.Attempts, a.NextAttemptMs, a.LastError, a.UpdatedMs = 1, 9000, "timeout", 1500
	})
	editAlert(t, s, alertKeyM1_1000Up, "c1", func(a *store.AlertDelivery) {
		a.State, a.Attempts, a.UpdatedMs = store.AlertDelivered, 1, 1700
	})
	editAlert(t, s, alertKeyM1_2000Down, "c1", func(a *store.AlertDelivery) {
		a.State, a.Attempts, a.LastError, a.UpdatedMs = store.AlertFailed, 3, "gave up", 1600
	})
	got, err := s.GetAlert(ctx, alertKeyM1_1000Down, "c1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Attempts != 1 || got.NextAttemptMs != 9000 || got.LastError != "timeout" || got.UpdatedMs != 1500 || got.State != store.AlertPending {
		t.Errorf("after UpdateAlert: %+v", got)
	}
	// Only pending entries are due.
	if got := dueKeys(t, s, 10_000, 10); !slices.Equal(got, []string{"m2:5:DOWN/c3", alertKeyM1_1000Down + "/c2", alertKeyM1_1000Down + "/c1"}) {
		t.Errorf("DueAlerts(10000) = %v, want pending entries ordered by time", got)
	}

	// Pruning removes finished entries updated before the cut-off, never pending ones.
	if err := update(t, s, func(ctx context.Context, tx store.StateTx) error {
		return tx.PruneAlerts(ctx, 1650)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetAlert(ctx, alertKeyM1_2000Down, "c1"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("failed entry before cut-off survived pruning: %v", err)
	}
	if _, err := s.GetAlert(ctx, alertKeyM1_1000Up, "c1"); err != nil {
		t.Errorf("delivered entry after cut-off pruned: %v", err)
	}
	if _, err := s.GetAlert(ctx, alertKeyM1_1000Down, "c1"); err != nil {
		t.Errorf("old pending entry pruned: %v", err)
	}
	if err := update(t, s, func(ctx context.Context, tx store.StateTx) error {
		return tx.PruneAlerts(ctx, 1700) // updated exactly at the cut-off: kept
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetAlert(ctx, alertKeyM1_1000Up, "c1"); err != nil {
		t.Errorf("entry updated at the cut-off pruned: %v", err)
	}
	if err := update(t, s, func(ctx context.Context, tx store.StateTx) error {
		return tx.PruneAlerts(ctx, 1701)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetAlert(ctx, alertKeyM1_1000Up, "c1"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("delivered entry before cut-off survived pruning: %v", err)
	}
}

func assertOutboxCascadeDeletes(ctx context.Context, t *testing.T, s store.State) {
	t.Helper()
	// Deleting a channel or a monitor removes its outbox entries.
	if err := delChannel(t, s, tenantA, "c2"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetAlert(ctx, alertKeyM1_1000Down, "c2"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("entry of deleted channel: %v, want ErrNotFound", err)
	}
	if err := delChannel(t, s, tenantA, "c1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetAlert(ctx, alertKeyM1_1000Down, "c1"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("pending entry of deleted channel: %v, want ErrNotFound", err)
	}
	if err := del(t, s, tenantA, "m2"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetAlert(ctx, "m2:5:DOWN", "c3"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("entry of deleted monitor: %v, want ErrNotFound", err)
	}
	if got := dueKeys(t, s, 10_000, 10); len(got) != 0 {
		t.Errorf("DueAlerts after cascades = %v, want none", got)
	}
}

func testChannelTenantIsolation(t *testing.T, s store.State) {
	ctx := context.Background()
	seedTenants(t, s, tenantA, tenantB)
	if err := putChannel(t, s, newChannel(tenantA, "ch-a"), 0); err != nil {
		t.Fatal(err)
	}

	if _, err := s.GetChannel(ctx, tenantB, "ch-a"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("GetChannel across tenants error = %v, want ErrNotFound", err)
	}
	if list, err := s.ListChannels(ctx, tenantB); err != nil || len(list) != 0 {
		t.Errorf("ListChannels for other tenant = %d channels, %v", len(list), err)
	}
	if err := delChannel(t, s, tenantB, "ch-a"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf(errFmtDeleteAcrossTenants, err)
	}
	if _, err := s.GetChannel(ctx, tenantA, "ch-a"); err != nil {
		t.Errorf("owner's channel gone after foreign delete: %v", err)
	}

	if err := putChannel(t, s, newChannel(tenantB, "ch-a"), 0); err == nil {
		t.Error("channel ID of another tenant reused")
	}
	hijack := newChannel(tenantB, "ch-a")
	hijack.Name = "hijacked"
	if err := putChannel(t, s, hijack, 1); !errors.Is(err, store.ErrNotFound) {
		t.Errorf(errFmtUpdateAcrossTenants, err)
	}
	got, err := s.GetChannel(ctx, tenantA, "ch-a")
	if err != nil || got.Name != "Channel ch-a" || got.Revision != 1 {
		t.Errorf("owner's channel changed by other tenant: %+v, %v", got, err)
	}
}

// --- Maintenance windows (FA-MNT-01) ------------------------------------------

func newWindow(tenantID, id string) store.MaintenanceWindow {
	return store.MaintenanceWindow{
		TenantID:    tenantID,
		ID:          id,
		Name:        "Window " + id,
		Description: "weekly patch",
		MonitorIDs:  []string{"m2", "m1"},
		Schedule: store.MaintenanceSchedule{
			Kind:            store.ScheduleRecurring,
			Cron:            "0 2 * * 1",
			DurationMinutes: 60,
			Timezone:        timezoneBerlin,
		},
		Active:    true,
		CreatedMs: 1000,
		UpdatedMs: 1000,
	}
}

func putWindow(t *testing.T, s store.State, w store.MaintenanceWindow, expectedRevision uint64) error {
	t.Helper()
	return update(t, s, func(ctx context.Context, tx store.StateTx) error {
		return tx.PutMaintenanceWindow(ctx, w, expectedRevision)
	})
}

func delWindow(t *testing.T, s store.State, tenantID, id string) error {
	t.Helper()
	return update(t, s, func(ctx context.Context, tx store.StateTx) error {
		return tx.DeleteMaintenanceWindow(ctx, tenantID, id)
	})
}

func testMaintenanceWindows(t *testing.T, s store.State) {
	ctx := context.Background()
	seedTenants(t, s, tenantA)

	w := newWindow(tenantA, "mw-b")
	if err := putWindow(t, s, w, 0); err != nil {
		t.Fatalf(errFmtCreate, err)
	}
	got, err := s.GetMaintenanceWindow(ctx, tenantA, "mw-b")
	if err != nil {
		t.Fatal(err)
	}
	if got.TenantID != tenantA || got.ID != "mw-b" || got.Name != w.Name || got.Description != "weekly patch" ||
		!got.Active || got.Revision != 1 || got.CreatedMs != 1000 || got.UpdatedMs != 1000 {
		t.Errorf("unexpected window: %+v", got)
	}
	if !slices.Equal(got.MonitorIDs, []string{"m1", "m2"}) {
		t.Errorf("monitor IDs = %v, want normalized [m1 m2]", got.MonitorIDs)
	}
	if got.Schedule != w.Schedule {
		t.Errorf("schedule = %+v, want %+v", got.Schedule, w.Schedule)
	}

	once := newWindow(tenantA, "mw-once")
	once.Schedule = store.MaintenanceSchedule{Kind: store.ScheduleOnce, StartsMs: 5000, EndsMs: 9000}
	once.MonitorIDs = []string{"", "m3", "m3", "m1"}
	once.Active = false
	if err := putWindow(t, s, once, 0); err != nil {
		t.Fatalf("create once: %v", err)
	}
	got, err = s.GetMaintenanceWindow(ctx, tenantA, "mw-once")
	if err != nil {
		t.Fatal(err)
	}
	if got.Schedule != once.Schedule || got.Active || !slices.Equal(got.MonitorIDs, []string{"m1", "m3"}) {
		t.Errorf("once window = %+v", got)
	}

	if err := putWindow(t, s, w, 0); !errors.Is(err, store.ErrConflict) {
		t.Errorf(errFmtDuplicateCreate, err)
	}

	w.Name = "Beta"
	w.Active = false
	w.MonitorIDs = nil
	w.UpdatedMs = 2000
	w.CreatedMs = 9999 // must be ignored on update
	if err := putWindow(t, s, w, 1); err != nil {
		t.Fatalf(errFmtUpdateAtRevision1, err)
	}
	got, err = s.GetMaintenanceWindow(ctx, tenantA, "mw-b")
	if err != nil {
		t.Fatal(err)
	}
	if got.Revision != 2 || got.Name != "Beta" || got.Active || len(got.MonitorIDs) != 0 ||
		got.UpdatedMs != 2000 || got.CreatedMs != 1000 {
		t.Errorf(errFmtAfterUpdate, got)
	}
	if err := putWindow(t, s, w, 1); !errors.Is(err, store.ErrConflict) {
		t.Errorf(errFmtStaleUpdate, err)
	}
	if err := putWindow(t, s, newWindow(tenantA, "missing"), 1); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("update of missing window error = %v, want ErrNotFound", err)
	}

	assertMaintenanceWindowLists(ctx, t, s)

	if err := delWindow(t, s, tenantA, "mw-b"); err != nil {
		t.Fatalf(errFmtDelete, err)
	}
	if _, err := s.GetMaintenanceWindow(ctx, tenantA, "mw-b"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf(errFmtGetAfterDelete, err)
	}
	if err := delWindow(t, s, tenantA, "mw-b"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf(errFmtSecondDelete, err)
	}
}

func assertMaintenanceWindowLists(ctx context.Context, t *testing.T, s store.State) {
	t.Helper()
	// The list is ordered by name, not by creation time.
	gamma := newWindow(tenantA, "mw-c")
	gamma.Name = "Gamma"
	alpha := newWindow(tenantA, "mw-a")
	alpha.Name = "Alpha"
	for _, mw := range []store.MaintenanceWindow{gamma, alpha} {
		if err := putWindow(t, s, mw, 0); err != nil {
			t.Fatal(err)
		}
	}
	list, err := s.ListMaintenanceWindows(ctx, tenantA)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, mw := range list {
		names = append(names, mw.Name)
	}
	if !slices.Equal(names, []string{"Alpha", "Beta", "Gamma", "Window mw-once"}) {
		t.Errorf("window names = %v, want ordered by name", names)
	}

	// ListAll returns windows of every tenant ordered by tenant ID and ID.
	seedTenants(t, s, tenantB)
	if err := putWindow(t, s, newWindow(tenantB, "mw-x"), 0); err != nil {
		t.Fatal(err)
	}
	all, err := s.ListAllMaintenanceWindows(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, mw := range all {
		keys = append(keys, mw.TenantID+"/"+mw.ID)
	}
	want := []string{tenantA + "/mw-a", tenantA + "/mw-b", tenantA + "/mw-c", tenantA + "/mw-once", tenantB + "/mw-x"}
	if !slices.Equal(keys, want) {
		t.Errorf("ListAll = %v, want %v", keys, want)
	}
}

func testMaintenanceTenantIsolation(t *testing.T, s store.State) {
	ctx := context.Background()
	seedTenants(t, s, tenantA, tenantB)
	if err := putWindow(t, s, newWindow(tenantA, "mw-a"), 0); err != nil {
		t.Fatal(err)
	}

	if _, err := s.GetMaintenanceWindow(ctx, tenantB, "mw-a"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("GetMaintenanceWindow across tenants error = %v, want ErrNotFound", err)
	}
	if list, err := s.ListMaintenanceWindows(ctx, tenantB); err != nil || len(list) != 0 {
		t.Errorf("ListMaintenanceWindows for other tenant = %d windows, %v", len(list), err)
	}
	if err := delWindow(t, s, tenantB, "mw-a"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf(errFmtDeleteAcrossTenants, err)
	}
	if _, err := s.GetMaintenanceWindow(ctx, tenantA, "mw-a"); err != nil {
		t.Errorf("owner's window gone after foreign delete: %v", err)
	}

	if err := putWindow(t, s, newWindow(tenantB, "mw-a"), 0); err == nil {
		t.Error("window ID of another tenant reused")
	}
	hijack := newWindow(tenantB, "mw-a")
	hijack.Name = "hijacked"
	if err := putWindow(t, s, hijack, 1); !errors.Is(err, store.ErrNotFound) {
		t.Errorf(errFmtUpdateAcrossTenants, err)
	}
	got, err := s.GetMaintenanceWindow(ctx, tenantA, "mw-a")
	if err != nil || got.Name != "Window mw-a" || got.Revision != 1 {
		t.Errorf("owner's window changed by other tenant: %+v, %v", got, err)
	}
}

// --- Status pages (ADR 0046) -------------------------------------------------

func newStatusPage(tenantID, id, slug string) store.StatusPage {
	return store.StatusPage{
		TenantID:    tenantID,
		ID:          id,
		Slug:        slug,
		Title:       "Status " + id,
		Description: "line one\nline two",
		Language:    "en",
		Timezone:    timezoneBerlin,
		Groups: []store.StatusPageGroup{
			{Name: "Web", Entries: []store.StatusPageEntry{{MonitorID: "m2", Name: "Shop"}, {MonitorID: "m1", Name: "Blog"}}},
			{Name: "Mail", Entries: []store.StatusPageEntry{{MonitorID: "m3", Name: "SMTP"}}},
		},
		CreatedMs: 1000,
		UpdatedMs: 1000,
	}
}

func putStatusPage(t *testing.T, s store.State, p store.StatusPage, expectedRevision uint64) error {
	t.Helper()
	return update(t, s, func(ctx context.Context, tx store.StateTx) error {
		return tx.PutStatusPage(ctx, p, expectedRevision)
	})
}

func publishStatusPage(t *testing.T, s store.State, tenantID, id string, published bool, expectedRevision uint64) error {
	t.Helper()
	return update(t, s, func(ctx context.Context, tx store.StateTx) error {
		return tx.SetStatusPagePublished(ctx, tenantID, id, published, 2000, expectedRevision)
	})
}

func deleteStatusPage(t *testing.T, s store.State, tenantID, id string) error {
	t.Helper()
	return update(t, s, func(ctx context.Context, tx store.StateTx) error {
		return tx.DeleteStatusPage(ctx, tenantID, id)
	})
}

func testStatusPages(t *testing.T, s store.State) {
	ctx := context.Background()
	seedTenants(t, s, tenantA)

	if err := putStatusPage(t, s, newStatusPage(tenantA, "sp-1", slugStatusOne), 0); err != nil {
		t.Fatalf(errFmtCreate, err)
	}
	got, err := s.GetStatusPage(ctx, tenantA, "sp-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Slug != slugStatusOne || got.Title != "Status sp-1" || got.Language != "en" || got.Timezone != timezoneBerlin ||
		got.Description != "line one\nline two" || got.Published || got.Revision != 1 || got.CreatedMs != 1000 {
		t.Fatalf("created page = %+v", got)
	}
	// Group and entry order is part of the document and must survive the round trip.
	if len(got.Groups) != 2 || got.Groups[0].Name != "Web" || got.Groups[1].Name != "Mail" ||
		len(got.Groups[0].Entries) != 2 || got.Groups[0].Entries[0].MonitorID != "m2" ||
		got.Groups[0].Entries[1].Name != "Blog" || got.Groups[1].Entries[0].Name != "SMTP" {
		t.Fatalf("groups = %+v, want the stored order", got.Groups)
	}

	// A replacement needs the current revision and never changes Published.
	if err := publishStatusPage(t, s, tenantA, "sp-1", true, 1); err != nil {
		t.Fatalf("publish: %v", err)
	}
	edit := newStatusPage(tenantA, "sp-1", slugStatusOne)
	edit.Title = "Renamed"
	edit.Groups = nil
	edit.UpdatedMs = 3000
	if err := putStatusPage(t, s, edit, 2); err != nil {
		t.Fatalf("replace: %v", err)
	}
	got, err = s.GetStatusPage(ctx, tenantA, "sp-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != "Renamed" || got.Groups == nil || len(got.Groups) != 0 || !got.Published || got.Revision != 3 ||
		got.CreatedMs != 1000 || got.UpdatedMs != 3000 {
		t.Errorf("replaced page = %+v, want the new document, published kept, revision 3", got)
	}
	if err := putStatusPage(t, s, edit, 1); !errors.Is(err, store.ErrConflict) {
		t.Errorf("replace at stale revision error = %v, want ErrConflict", err)
	}
	if err := putStatusPage(t, s, newStatusPage(tenantA, "sp-missing", "status-missing"), 5); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("replace of a missing page error = %v, want ErrNotFound", err)
	}
	if err := putStatusPage(t, s, newStatusPage(tenantA, "sp-1", slugStatusOne), 0); err == nil {
		t.Error("create over an existing page ID succeeded")
	}

	// Publishing keeps the document and advances the revision.
	if err := publishStatusPage(t, s, tenantA, "sp-1", false, 1); !errors.Is(err, store.ErrConflict) {
		t.Errorf("unpublish at stale revision error = %v, want ErrConflict", err)
	}
	if err := publishStatusPage(t, s, tenantA, "sp-1", false, 3); err != nil {
		t.Fatalf("unpublish: %v", err)
	}
	got, err = s.GetStatusPage(ctx, tenantA, "sp-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Published || got.Revision != 4 || got.Title != "Renamed" || got.UpdatedMs != 2000 {
		t.Errorf("unpublished page = %+v, want unpublished, revision 4, document kept", got)
	}
	if err := publishStatusPage(t, s, tenantA, "sp-missing", true, 0); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("publish of a missing page error = %v, want ErrNotFound", err)
	}

	if err := deleteStatusPage(t, s, tenantA, "sp-1"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := s.GetStatusPage(ctx, tenantA, "sp-1"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("GetStatusPage after delete error = %v, want ErrNotFound", err)
	}
	if err := deleteStatusPage(t, s, tenantA, "sp-1"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("second delete error = %v, want ErrNotFound", err)
	}
}

func testStatusPageSlugs(t *testing.T, s store.State) {
	ctx := context.Background()
	seedTenants(t, s, tenantA, tenantB)
	if err := putStatusPage(t, s, newStatusPage(tenantA, "sp-z", "zeta-status"), 0); err != nil {
		t.Fatal(err)
	}
	alpha := newStatusPage(tenantA, "sp-a", slugAlphaStatus)
	alpha.Title = "Alpha"
	if err := putStatusPage(t, s, alpha, 0); err != nil {
		t.Fatal(err)
	}
	// The title orders the list, not the ID.
	list, err := s.ListStatusPages(ctx, tenantA)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].ID != "sp-a" || list[1].ID != "sp-z" {
		t.Errorf("ListStatusPages = %+v, want sp-a (title Alpha) before sp-z", list)
	}

	// The slug lookup finds the page of any tenant, so a public request needs no tenant.
	got, err := s.GetStatusPageBySlug(ctx, slugAlphaStatus)
	if err != nil || got.TenantID != tenantA || got.ID != "sp-a" {
		t.Errorf("GetStatusPageBySlug = %+v, %v", got, err)
	}
	if _, err := s.GetStatusPageBySlug(ctx, "unknown-status"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("GetStatusPageBySlug of an unknown slug error = %v, want ErrNotFound", err)
	}

	// Slugs are unique across tenants, and a conflict is reported as such.
	if err := putStatusPage(t, s, newStatusPage(tenantB, "sp-b", slugAlphaStatus), 0); !errors.Is(err, store.ErrConflict) {
		t.Errorf("slug of another tenant error = %v, want ErrConflict", err)
	}
	// A page keeps its own slug on replacement, but may not take another one.
	taken := newStatusPage(tenantA, "sp-z", slugAlphaStatus)
	if err := putStatusPage(t, s, taken, 1); !errors.Is(err, store.ErrConflict) {
		t.Errorf("replacement with a taken slug error = %v, want ErrConflict", err)
	}
	if err := putStatusPage(t, s, newStatusPage(tenantA, "sp-z", "zeta-status"), 1); err != nil {
		t.Errorf("replacement with its own slug: %v", err)
	}
}

func testStatusPageTenantIsolation(t *testing.T, s store.State) {
	ctx := context.Background()
	seedTenants(t, s, tenantA, tenantB)
	if err := putStatusPage(t, s, newStatusPage(tenantA, "sp-a", "tenant-a-status"), 0); err != nil {
		t.Fatal(err)
	}

	if _, err := s.GetStatusPage(ctx, tenantB, "sp-a"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("GetStatusPage across tenants error = %v, want ErrNotFound", err)
	}
	if list, err := s.ListStatusPages(ctx, tenantB); err != nil || len(list) != 0 {
		t.Errorf("ListStatusPages for other tenant = %d pages, %v", len(list), err)
	}
	if err := publishStatusPage(t, s, tenantB, "sp-a", true, 1); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("publish across tenants error = %v, want ErrNotFound", err)
	}
	if err := deleteStatusPage(t, s, tenantB, "sp-a"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf(errFmtDeleteAcrossTenants, err)
	}
	hijack := newStatusPage(tenantB, "sp-a", "tenant-b-status")
	hijack.Title = "hijacked"
	if err := putStatusPage(t, s, hijack, 1); !errors.Is(err, store.ErrNotFound) {
		t.Errorf(errFmtUpdateAcrossTenants, err)
	}
	got, err := s.GetStatusPage(ctx, tenantA, "sp-a")
	if err != nil || got.Title != "Status sp-a" || got.Revision != 1 || got.Published {
		t.Errorf("owner's page changed by other tenant: %+v, %v", got, err)
	}
}

// --- Authentication ---------------------------------------------------------

func newUser(tenantID, id, username string) store.User {
	return store.User{ //nolint:gosec // G101: fixture PHC string, not a secret
		TenantID:     tenantID,
		ID:           id,
		Username:     username,
		DisplayName:  "Display " + username,
		PasswordHash: "$argon2id$v=19$m=19456,t=2,p=1$c2FsdA$aGFzaA",
		Role:         "viewer",
		CreatedMs:    1000,
		UpdatedMs:    1000,
	}
}

func putUser(t *testing.T, s store.State, u store.User, expectedRevision uint64) error {
	t.Helper()
	return update(t, s, func(ctx context.Context, tx store.StateTx) error {
		return tx.PutUser(ctx, u, expectedRevision)
	})
}

func delUser(t *testing.T, s store.State, tenantID, id string) error {
	t.Helper()
	return update(t, s, func(ctx context.Context, tx store.StateTx) error {
		return tx.DeleteUser(ctx, tenantID, id)
	})
}

func testUsers(t *testing.T, s store.State) {
	ctx := context.Background()
	seedTenants(t, s, tenantA)

	u := newUser(tenantA, "u1", "alice")
	u.Role = "platform-admin"
	if err := putUser(t, s, u, 0); err != nil {
		t.Fatalf(errFmtCreate, err)
	}
	got, err := s.GetUser(ctx, tenantA, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if got.TenantID != tenantA || got.ID != "u1" || got.Username != "alice" || got.DisplayName != "Display alice" ||
		got.PasswordHash != u.PasswordHash || got.Role != "platform-admin" || got.Disabled ||
		got.Revision != 1 || got.CreatedMs != 1000 || got.UpdatedMs != 1000 || got.LastLoginMs != 0 {
		t.Errorf("unexpected user: %+v", got)
	}

	if err := putUser(t, s, newUser(tenantA, "u2", "ALICE"), 0); !errors.Is(err, store.ErrConflict) {
		t.Errorf("duplicate username (other case) error = %v, want ErrConflict", err)
	}
	if err := putUser(t, s, newUser(tenantA, "u1", "bob"), 0); !errors.Is(err, store.ErrConflict) {
		t.Errorf("duplicate ID error = %v, want ErrConflict", err)
	}

	byName, err := s.GetUserByUsername(ctx, "AlIcE")
	if err != nil || byName.ID != "u1" || byName.TenantID != tenantA {
		t.Errorf("GetUserByUsername(AlIcE) = %+v, %v", byName, err)
	}
	if _, err := s.GetUserByUsername(ctx, "nobody"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("GetUserByUsername(missing) error = %v, want ErrNotFound", err)
	}

	assertUserUpdates(ctx, t, s, u)
	assertUserListAndDeletion(ctx, t, s)
}

func assertUserUpdates(ctx context.Context, t *testing.T, s store.State, u store.User) {
	t.Helper()
	if err := s.Update(ctx, func(tx store.StateTx) error { return tx.SetLastLogin(ctx, tenantA, "u1", 5000) }); err != nil {
		t.Fatalf("set last login: %v", err)
	}
	u.Role = "viewer"
	u.Disabled = true
	u.UpdatedMs = 2000
	u.CreatedMs = 9999 // must be ignored on update
	u.LastLoginMs = 0  // must be ignored on update
	if err := putUser(t, s, u, 1); err != nil {
		t.Fatalf(errFmtUpdateAtRevision1, err)
	}
	got, err := s.GetUser(ctx, tenantA, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Revision != 2 || got.Role != "viewer" || !got.Disabled || got.UpdatedMs != 2000 ||
		got.CreatedMs != 1000 || got.LastLoginMs != 5000 {
		t.Errorf(errFmtAfterUpdate, got)
	}
	if err := putUser(t, s, u, 1); !errors.Is(err, store.ErrConflict) {
		t.Errorf(errFmtStaleUpdate, err)
	}
	if err := putUser(t, s, newUser(tenantA, "missing", "nobody"), 3); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("update of missing user error = %v, want ErrNotFound", err)
	}
	if err := s.Update(ctx, func(tx store.StateTx) error { return tx.SetLastLogin(ctx, tenantA, "missing", 1) }); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("last login of missing user error = %v, want ErrNotFound", err)
	}
}

func assertUserListAndDeletion(ctx context.Context, t *testing.T, s store.State) {
	t.Helper()
	// The list is ordered by username, not by creation time.
	if err := putUser(t, s, newUser(tenantA, "u3", "carol"), 0); err != nil {
		t.Fatal(err)
	}
	if err := putUser(t, s, newUser(tenantA, "u4", "Bob"), 0); err != nil {
		t.Fatal(err)
	}
	list, err := s.ListUsers(ctx, tenantA)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, lu := range list {
		names = append(names, lu.Username)
	}
	if !slices.Equal(names, []string{"alice", "Bob", "carol"}) {
		t.Errorf("usernames = %v, want ordered by username", names)
	}
	if n, err := countUsers(t, s); err != nil || n != 3 {
		t.Errorf("CountUsers = %d, %v; want 3", n, err)
	}

	if err := delUser(t, s, tenantA, "u4"); err != nil {
		t.Fatalf(errFmtDelete, err)
	}
	if _, err := s.GetUser(ctx, tenantA, "u4"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf(errFmtGetAfterDelete, err)
	}
	if err := delUser(t, s, tenantA, "u4"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf(errFmtSecondDelete, err)
	}
	if n, err := countUsers(t, s); err != nil || n != 2 {
		t.Errorf("CountUsers after delete = %d, %v; want 2", n, err)
	}
	// The deleted username is free again.
	if err := putUser(t, s, newUser(tenantA, "u5", "Bob"), 0); err != nil {
		t.Errorf("reuse of deleted username: %v", err)
	}
}

func countUsers(t *testing.T, s store.State) (int, error) {
	t.Helper()
	return s.CountUsers(context.Background())
}

func testUserTenantIsolation(t *testing.T, s store.State) {
	ctx := context.Background()
	seedTenants(t, s, tenantA, tenantB)
	if err := putUser(t, s, newUser(tenantA, "u1", "alice"), 0); err != nil {
		t.Fatal(err)
	}

	if _, err := s.GetUser(ctx, tenantB, "u1"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("GetUser across tenants error = %v, want ErrNotFound", err)
	}
	if list, err := s.ListUsers(ctx, tenantB); err != nil || len(list) != 0 {
		t.Errorf("ListUsers for other tenant = %d users, %v", len(list), err)
	}
	if err := delUser(t, s, tenantB, "u1"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf(errFmtDeleteAcrossTenants, err)
	}
	if err := s.Update(ctx, func(tx store.StateTx) error { return tx.SetLastLogin(ctx, tenantB, "u1", 1) }); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("last login across tenants error = %v, want ErrNotFound", err)
	}
	if _, err := s.GetUser(ctx, tenantA, "u1"); err != nil {
		t.Errorf("owner's user gone after foreign operations: %v", err)
	}

	if err := putUser(t, s, newUser(tenantB, "u1", "bob"), 0); !errors.Is(err, store.ErrConflict) {
		t.Errorf("user ID of another tenant reused: error = %v, want ErrConflict", err)
	}
	hijack := newUser(tenantB, "u1", "hijacked")
	if err := putUser(t, s, hijack, 1); !errors.Is(err, store.ErrNotFound) {
		t.Errorf(errFmtUpdateAcrossTenants, err)
	}
	got, err := s.GetUser(ctx, tenantA, "u1")
	if err != nil || got.Username != "alice" || got.Revision != 1 {
		t.Errorf("owner's user changed by other tenant: %+v, %v", got, err)
	}
}

func newSigningKey(kid string, createdMs int64) store.SigningKey {
	return store.SigningKey{
		KID:           kid,
		Alg:           "EdDSA",
		PublicKey:     []byte("public-" + kid),
		PrivateKeyEnc: "enc1-" + kid,
		CreatedMs:     createdMs,
	}
}

func putSigningKey(t *testing.T, s store.State, k store.SigningKey) error {
	t.Helper()
	return update(t, s, func(ctx context.Context, tx store.StateTx) error {
		return tx.PutSigningKey(ctx, k)
	})
}

func testSigningKeys(t *testing.T, s store.State) {
	ctx := context.Background()
	if keys, err := s.ListSigningKeys(ctx); err != nil || len(keys) != 0 {
		t.Fatalf("initial keys = %v, %v", keys, err)
	}
	if err := putSigningKey(t, s, newSigningKey("k2", 200)); err != nil {
		t.Fatal(err)
	}
	if err := putSigningKey(t, s, newSigningKey("k1", 100)); err != nil {
		t.Fatal(err)
	}
	// Retire k1 and replace its ciphertext; its creation time and public key are kept.
	retired := newSigningKey("k1", 999)
	retired.Alg = "other"
	retired.PublicKey = []byte("changed")
	retired.PrivateKeyEnc = "enc2-k1"
	retired.RetiredMs = 300
	if err := putSigningKey(t, s, retired); err != nil {
		t.Fatalf("retire: %v", err)
	}
	if err := putSigningKey(t, s, store.SigningKey{KID: "k3"}); err == nil {
		t.Error("incomplete signing key accepted")
	}

	keys, err := s.ListSigningKeys(ctx)
	if err != nil || len(keys) != 2 {
		t.Fatalf("keys = %+v, %v", keys, err)
	}
	k1 := keys[0]
	if k1.KID != "k1" || k1.CreatedMs != 100 || k1.RetiredMs != 300 || k1.PrivateKeyEnc != "enc2-k1" ||
		k1.Alg != "EdDSA" || string(k1.PublicKey) != "public-k1" {
		t.Errorf("k1 = %+v", k1)
	}
	if keys[1].KID != "k2" || keys[1].RetiredMs != 0 || keys[1].CreatedMs != 200 {
		t.Errorf("k2 = %+v", keys[1])
	}
}

func putSession(t *testing.T, s store.State, sess store.Session) error {
	t.Helper()
	return update(t, s, func(ctx context.Context, tx store.StateTx) error {
		return tx.InsertSession(ctx, sess)
	})
}

func newSession(hash, family, userID string, expiresMs int64) store.Session {
	return store.Session{
		TokenHash: hash,
		FamilyID:  family,
		TenantID:  tenantA,
		UserID:    userID,
		CreatedMs: 1000,
		ExpiresMs: expiresMs,
	}
}

func sessionRevoked(t *testing.T, s store.State, hash string) int64 {
	t.Helper()
	got, err := s.GetSession(context.Background(), hash)
	if err != nil {
		t.Fatalf("get session %s: %v", hash, err)
	}
	return got.RevokedMs
}

func testSessions(t *testing.T, s store.State) {
	ctx := context.Background()
	seedTenants(t, s, tenantA)
	if err := putUser(t, s, newUser(tenantA, "u1", "alice"), 0); err != nil {
		t.Fatal(err)
	}
	if err := putUser(t, s, newUser(tenantA, "u2", "bob"), 0); err != nil {
		t.Fatal(err)
	}

	s1 := newSession("h1", "f1", "u1", 5000)
	if err := putSession(t, s, s1); err != nil {
		t.Fatalf("insert: %v", err)
	}
	got, err := s.GetSession(ctx, "h1")
	if err != nil {
		t.Fatal(err)
	}
	if got != s1 {
		t.Errorf("session = %+v, want %+v", got, s1)
	}
	if err := putSession(t, s, s1); !errors.Is(err, store.ErrConflict) {
		t.Errorf("duplicate hash error = %v, want ErrConflict", err)
	}
	if err := putSession(t, s, newSession("h9", "f9", "ghost", 5000)); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown user error = %v, want ErrNotFound", err)
	}
	if _, err := s.GetSession(ctx, "missing"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("GetSession(missing) error = %v, want ErrNotFound", err)
	}

	for _, sess := range []store.Session{
		newSession("h2", "f1", "u1", 6000),
		newSession("h3", "f2", "u2", 4000),
		newSession("h4", "f1", "u1", 7000),
	} {
		if err := putSession(t, s, sess); err != nil {
			t.Fatal(err)
		}
	}

	assertSessionMarkUsedAndRevocations(ctx, t, s)
	assertSessionPruneAndCascadeDelete(ctx, t, s)
}

func assertSessionMarkUsedAndRevocations(ctx context.Context, t *testing.T, s store.State) {
	t.Helper()
	// The first use is kept; a missing token is ErrNotFound.
	if err := update(t, s, func(ctx context.Context, tx store.StateTx) error { return tx.MarkSessionUsed(ctx, "h1", 1500) }); err != nil {
		t.Fatalf("mark used: %v", err)
	}
	if err := update(t, s, func(ctx context.Context, tx store.StateTx) error { return tx.MarkSessionUsed(ctx, "h1", 1600) }); err != nil {
		t.Fatalf("mark used again: %v", err)
	}
	if got, _ := s.GetSession(ctx, "h1"); got.UsedMs != 1500 {
		t.Errorf("UsedMs = %d, want first use 1500", got.UsedMs)
	}
	if err := update(t, s, func(ctx context.Context, tx store.StateTx) error { return tx.MarkSessionUsed(ctx, "missing", 1) }); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("mark used of missing token error = %v, want ErrNotFound", err)
	}

	// Revoking a family leaves other families alone and keeps earlier revocations.
	if err := update(t, s, func(ctx context.Context, tx store.StateTx) error { return tx.RevokeSessionFamily(ctx, "f1", 2000) }); err != nil {
		t.Fatalf("revoke family: %v", err)
	}
	if err := update(t, s, func(ctx context.Context, tx store.StateTx) error { return tx.RevokeSessionFamily(ctx, "f1", 3000) }); err != nil {
		t.Fatalf("revoke family again: %v", err)
	}
	for hash, want := range map[string]int64{"h1": 2000, "h2": 2000, "h4": 2000, "h3": 0} {
		if got := sessionRevoked(t, s, hash); got != want {
			t.Errorf("%s revoked = %d, want %d", hash, got, want)
		}
	}

	// Revoking a user's sessions affects only that user.
	if err := putSession(t, s, newSession("h5", "f3", "u1", 8000)); err != nil {
		t.Fatal(err)
	}
	if err := update(t, s, func(ctx context.Context, tx store.StateTx) error {
		return tx.RevokeUserSessions(ctx, tenantA, "u2", 2500)
	}); err != nil {
		t.Fatalf("revoke user sessions: %v", err)
	}
	if got := sessionRevoked(t, s, "h3"); got != 2500 {
		t.Errorf("h3 revoked = %d, want 2500", got)
	}
	if got := sessionRevoked(t, s, "h5"); got != 0 {
		t.Errorf("h5 of other user revoked = %d, want 0", got)
	}
	if err := update(t, s, func(ctx context.Context, tx store.StateTx) error {
		return tx.RevokeUserSessions(ctx, tenantA, "u1", 2600)
	}); err != nil {
		t.Fatal(err)
	}
	if got := sessionRevoked(t, s, "h5"); got != 2600 {
		t.Errorf("h5 revoked = %d, want 2600", got)
	}
	if got := sessionRevoked(t, s, "h2"); got != 2000 {
		t.Errorf("h2 revoked = %d, want earlier 2000 kept", got)
	}
}

func assertSessionPruneAndCascadeDelete(ctx context.Context, t *testing.T, s store.State) {
	t.Helper()
	// Pruning removes expired tokens only.
	if err := update(t, s, func(ctx context.Context, tx store.StateTx) error { return tx.PruneSessions(ctx, 4500) }); err != nil {
		t.Fatalf(errFmtPrune, err)
	}
	if _, err := s.GetSession(ctx, "h3"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("expired session after prune error = %v, want ErrNotFound", err)
	}
	if _, err := s.GetSession(ctx, "h1"); err != nil {
		t.Errorf("unexpired session pruned: %v", err)
	}

	// Deleting a user deletes its sessions.
	if err := delUser(t, s, tenantA, "u1"); err != nil {
		t.Fatalf("delete user: %v", err)
	}
	for _, hash := range []string{"h1", "h2", "h4", "h5"} {
		if _, err := s.GetSession(ctx, hash); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("session %s of deleted user error = %v, want ErrNotFound", hash, err)
		}
	}
}

// testTenantSessionRevocation checks that revoking a tenant's sessions touches
// only that tenant: sessions of all its users are revoked, earlier revocations
// are kept, and the sessions of another tenant stay valid.
func testTenantSessionRevocation(t *testing.T, s store.State) {
	seedTenants(t, s, tenantA, tenantB)
	for _, u := range []store.User{newUser(tenantA, "u1", "alice"), newUser(tenantA, "u2", "bob"), newUser(tenantB, "u3", "carol")} {
		if err := putUser(t, s, u, 0); err != nil {
			t.Fatal(err)
		}
	}
	sessA1 := newSession("ta1", "fa1", "u1", 5000)
	sessA2 := newSession("ta2", "fa2", "u2", 5000)
	sessB := store.Session{TokenHash: "tb1", FamilyID: "fb1", TenantID: tenantB, UserID: "u3", CreatedMs: 1000, ExpiresMs: 5000}
	for _, sess := range []store.Session{sessA1, sessA2, sessB} {
		if err := putSession(t, s, sess); err != nil {
			t.Fatalf("insert %s: %v", sess.TokenHash, err)
		}
	}
	// An earlier revocation of one of A's sessions must be kept.
	if err := update(t, s, func(ctx context.Context, tx store.StateTx) error {
		return tx.RevokeSessionFamily(ctx, "fa2", 1500)
	}); err != nil {
		t.Fatal(err)
	}

	if err := update(t, s, func(ctx context.Context, tx store.StateTx) error {
		return tx.RevokeTenantSessions(ctx, tenantA, 2000)
	}); err != nil {
		t.Fatalf("revoke tenant sessions: %v", err)
	}
	if got := sessionRevoked(t, s, "ta1"); got != 2000 {
		t.Errorf("ta1 revoked = %d, want 2000", got)
	}
	if got := sessionRevoked(t, s, "ta2"); got != 1500 {
		t.Errorf("ta2 revoked = %d, want earlier 1500 kept", got)
	}
	if got := sessionRevoked(t, s, "tb1"); got != 0 {
		t.Errorf("tenant B session revoked = %d, want 0", got)
	}
}

func putPlan(t *testing.T, s store.State, p store.Plan) error {
	t.Helper()
	return update(t, s, func(ctx context.Context, tx store.StateTx) error { return tx.PutPlan(ctx, p) })
}

// testPlans covers the seeded plans and plan CRUD (ADR 0029).
func testPlans(t *testing.T, s store.State) {
	ctx := context.Background()
	assertSeededPlans(ctx, t, s)

	if err := putPlan(t, s, store.Plan{ID: "starter", Name: "Starter", Limits: json.RawMessage(`{"maxMonitors":10}`), CreatedMs: 100, UpdatedMs: 100}); err != nil {
		t.Fatalf("put plan: %v", err)
	}
	got, err := s.GetPlan(ctx, "starter")
	if err != nil || got.Name != "Starter" || string(got.Limits) != `{"maxMonitors":10}` || got.CreatedMs != 100 {
		t.Fatalf("GetPlan = %+v, %v", got, err)
	}

	// Replacing keeps created_ms; empty limits are stored as {}.
	if err := update(t, s, func(ctx context.Context, tx store.StateTx) error {
		if err := tx.PutPlan(ctx, store.Plan{ID: "starter", Name: planNameStarter2, CreatedMs: 999, UpdatedMs: 200}); err != nil {
			return err
		}
		p, err := tx.GetPlan(ctx, "starter")
		if err != nil || p.Name != planNameStarter2 {
			return fmt.Errorf("GetPlan in transaction = %+v, %w", p, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	got, _ = s.GetPlan(ctx, "starter")
	if got.Name != planNameStarter2 || string(got.Limits) != "{}" || got.CreatedMs != 100 || got.UpdatedMs != 200 {
		t.Errorf("replaced plan = %+v, want name Starter 2, limits {}, created 100, updated 200", got)
	}

	plans, _ := s.ListPlans(ctx)
	if len(plans) != 3 || plans[1].ID != "starter" {
		t.Errorf("ListPlans = %+v, want default, starter, system", plans)
	}

	if err := update(t, s, func(ctx context.Context, tx store.StateTx) error { return tx.DeletePlan(ctx, "starter") }); err != nil {
		t.Fatalf("delete plan: %v", err)
	}
	if _, err := s.GetPlan(ctx, "starter"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("GetPlan after delete error = %v, want ErrNotFound", err)
	}
	if err := update(t, s, func(ctx context.Context, tx store.StateTx) error { return tx.DeletePlan(ctx, "starter") }); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("delete unknown plan error = %v, want ErrNotFound", err)
	}
}

func assertSeededPlans(ctx context.Context, t *testing.T, s store.State) {
	t.Helper()
	for _, id := range []string{"default", "system"} {
		p, err := s.GetPlan(ctx, id)
		if err != nil {
			t.Fatalf("seeded plan %s: %v", id, err)
		}
		if string(p.Limits) != "{}" {
			t.Errorf("seeded plan %s limits = %s, want {}", id, p.Limits)
		}
	}
	if plans, err := s.ListPlans(ctx); err != nil || len(plans) != 2 || plans[0].ID != "default" || plans[1].ID != "system" {
		t.Fatalf("seeded plans = %+v, %v", plans, err)
	}
}

// testTenantSource covers the source column: default, round trip, and that
// an upsert keeps created_ms and source.
func testTenantSource(t *testing.T, s store.State) {
	ctx := context.Background()
	seedTenants(t, s, tenantA)
	if got, _ := s.GetTenant(ctx, tenantA); got.Source != "bootstrap" {
		t.Errorf("default source = %q, want bootstrap", got.Source)
	}

	put := func(tn store.Tenant) error {
		return update(t, s, func(ctx context.Context, tx store.StateTx) error { return tx.PutTenant(ctx, tn) })
	}
	if err := put(store.Tenant{ID: tenantIDAdmin, Name: "admin", Plan: "default", Source: "admin", CreatedMs: 5, UpdatedMs: 5}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetTenant(ctx, tenantIDAdmin); got.Source != "admin" {
		t.Errorf("source = %q, want admin", got.Source)
	}
	if err := put(store.Tenant{ID: tenantIDAdmin, Name: "renamed", Plan: "default", Source: "auto", CreatedMs: 999, UpdatedMs: 6}); err != nil {
		t.Fatal(err)
	}
	got, _ := s.GetTenant(ctx, tenantIDAdmin)
	if got.Name != "renamed" || got.CreatedMs != 5 || got.Source != "admin" || got.UpdatedMs != 6 {
		t.Errorf("upserted tenant = %+v, want created 5 and source admin kept", got)
	}
	if err := put(store.Tenant{ID: "t-bad", Name: "bad", Plan: "default", Source: "robot", CreatedMs: 1, UpdatedMs: 1}); err == nil {
		t.Error("unknown source accepted")
	}
	if _, err := s.GetTenant(ctx, "t-bad"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("rejected tenant error = %v, want ErrNotFound", err)
	}
	if err := update(t, s, func(ctx context.Context, tx store.StateTx) error {
		admin, err := tx.CountTenants(ctx, "admin")
		if err != nil || admin != 1 {
			return fmt.Errorf("CountTenants(admin) = %d, %w; want 1", admin, err)
		}
		boot, err := tx.CountTenants(ctx, "bootstrap")
		if err != nil || boot != 1 {
			return fmt.Errorf("CountTenants(bootstrap) = %d, %w; want 1", boot, err)
		}
		n, err := tx.CountTenantsWithPlan(ctx, "default")
		if err != nil || n != 2 {
			return fmt.Errorf("CountTenantsWithPlan(default) = %d, %w; want 2", n, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// testTenantUsage counts monitors and channels per tenant and the shortest interval.
func testTenantUsage(t *testing.T, s store.State) {
	ctx := context.Background()
	seedTenants(t, s, tenantA, tenantB)
	if u, err := s.TenantUsage(ctx, tenantA); err != nil || u != (store.TenantUsage{}) {
		t.Fatalf("empty usage = %+v, %v", u, err)
	}
	m1 := newMonitor(tenantA, "m1")
	m2 := newMonitor(tenantA, "m2")
	m2.IntervalSeconds = 30
	m3 := newMonitor(tenantB, "m3")
	m3.IntervalSeconds = 10
	for _, m := range []store.Monitor{m1, m2, m3} {
		if err := put(t, s, m, 0); err != nil {
			t.Fatalf("put monitor %s: %v", m.ID, err)
		}
	}
	for _, c := range []store.NotificationChannel{newChannel(tenantA, "c1"), newChannel(tenantA, "c2"), newChannel(tenantB, "c3")} {
		if err := putChannel(t, s, c, 0); err != nil {
			t.Fatalf("put channel %s: %v", c.ID, err)
		}
	}
	if u, _ := s.TenantUsage(ctx, tenantA); u != (store.TenantUsage{Monitors: 2, Channels: 2, MinIntervalSeconds: 30}) {
		t.Errorf("usage A = %+v, want 2 monitors, 2 channels, min 30", u)
	}
	if u, _ := s.TenantUsage(ctx, tenantB); u != (store.TenantUsage{Monitors: 1, Channels: 1, MinIntervalSeconds: 10}) {
		t.Errorf("usage B = %+v, want 1 monitor, 1 channel, min 10", u)
	}
	if err := del(t, s, tenantA, "m1"); err != nil {
		t.Fatal(err)
	}
	if err := del(t, s, tenantA, "m2"); err != nil {
		t.Fatal(err)
	}
	if u, _ := s.TenantUsage(ctx, tenantA); u != (store.TenantUsage{Channels: 2}) {
		t.Errorf("usage without monitors = %+v, want min interval 0", u)
	}
	if err := update(t, s, func(ctx context.Context, tx store.StateTx) error {
		u, err := tx.TenantUsage(ctx, tenantB)
		if err != nil || u != (store.TenantUsage{Monitors: 1, Channels: 1, MinIntervalSeconds: 10}) {
			return fmt.Errorf("tx usage B = %+v, %w", u, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// testDeleteTenant deletes tenant A with data in every state table and checks
// that B is untouched. The sqlite package checks that no row is left anywhere.
func testDeleteTenant(t *testing.T, s store.State) {
	ctx := context.Background()
	seedTenants(t, s, tenantA, tenantB)
	for _, tid := range []string{tenantA, tenantB} {
		seedTenantAllTables(t, s, tid)
	}

	if err := update(t, s, func(ctx context.Context, tx store.StateTx) error {
		if err := tx.DeleteTenant(ctx, "ghost", 1); !errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("delete unknown tenant error = %w", err)
		}
		return tx.DeleteTenant(ctx, tenantA, 9999)
	}); err != nil {
		t.Fatalf("delete tenant A: %v", err)
	}

	assertDeletedTenantDataGone(ctx, t, s)
	assertOtherTenantDataIntact(ctx, t, s)
	assertTenantDeletionTombstones(ctx, t, s)
}

func seedTenantAllTables(t *testing.T, s store.State, tid string) {
	t.Helper()
	suffix := tid[len(tid)-1:] // "a" or "b"
	if err := putChannel(t, s, newChannel(tid, "c"+suffix), 0); err != nil {
		t.Fatal(err)
	}
	m := newMonitor(tid, "m"+suffix)
	m.Tags = []string{"web"}
	m.ChannelIDs = []string{"c" + suffix}
	if err := put(t, s, m, 0); err != nil {
		t.Fatal(err)
	}
	setState(t, s, tid, "m"+suffix, store.StatusDown, 2000)
	if err := update(t, s, func(ctx context.Context, tx store.StateTx) error {
		return tx.OpenIncident(ctx, store.Incident{TenantID: tid, ID: "inc-" + suffix, MonitorID: "m" + suffix, StartedMs: 2000,
			Cause: "refused", AffectedNodes: []string{"n1"}, Confirmed: true})
	}); err != nil {
		t.Fatal(err)
	}
	if err := update(t, s, func(ctx context.Context, tx store.StateTx) error {
		return tx.EnqueueAlert(ctx, store.AlertDelivery{TenantID: tid, AlertKey: "key-" + suffix, ChannelID: "c" + suffix,
			MonitorID: "m" + suffix, Payload: json.RawMessage(`{"event":"down"}`), NextAttemptMs: 3000,
			State: store.AlertPending, CreatedMs: 3000, UpdatedMs: 3000})
	}); err != nil {
		t.Fatal(err)
	}
	if err := putWindow(t, s, newWindow(tid, "w"+suffix), 0); err != nil {
		t.Fatal(err)
	}
	if err := putUser(t, s, newUser(tid, "u"+suffix, "user-"+suffix), 0); err != nil {
		t.Fatal(err)
	}
	if err := putSession(t, s, store.Session{TokenHash: "s" + suffix, FamilyID: "f" + suffix, TenantID: tid,
		UserID: "u" + suffix, CreatedMs: 1000, ExpiresMs: 9000}); err != nil {
		t.Fatal(err)
	}
	if err := putJoinToken(t, s, newJoinToken("j"+suffix, "probe", tid, 1000, 9000)); err != nil {
		t.Fatal(err)
	}
	if err := update(t, s, func(ctx context.Context, tx store.StateTx) error {
		return tx.InsertUnconfirmedAlerts(ctx, []store.UnconfirmedAlert{{NodeID: "n" + suffix, LocalID: 1, TenantID: tid,
			MonitorID: "m" + suffix, ChannelID: "c" + suffix, Status: "DOWN", SinceMs: 2000, SentMs: 2100,
			Outcome: "sent", Reachable: 1, Total: 3, Reporters: []string{"n" + suffix}, ReportedMs: 2200}})
	}); err != nil {
		t.Fatal(err)
	}
}

func assertDeletedTenantDataGone(ctx context.Context, t *testing.T, s store.State) {
	t.Helper()
	if _, err := s.GetTenant(ctx, tenantA); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("tenant A error = %v, want ErrNotFound", err)
	}
	if _, err := s.GetMonitor(ctx, tenantA, "ma"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("monitor of A error = %v, want ErrNotFound", err)
	}
	if _, err := s.GetChannel(ctx, tenantA, "ca"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("channel of A error = %v, want ErrNotFound", err)
	}
	if _, err := s.GetUser(ctx, tenantA, "ua"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("user of A error = %v, want ErrNotFound", err)
	}
	if _, err := s.GetSession(ctx, "sa"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("session of A error = %v, want ErrNotFound", err)
	}
	if _, err := s.GetAlert(ctx, "key-a", "ca"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("alert of A error = %v, want ErrNotFound", err)
	}
	if _, err := s.GetIncident(ctx, tenantA, "inc-a"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("incident of A error = %v, want ErrNotFound", err)
	}
	if _, err := s.GetJoinToken(ctx, "ja"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("join token of A error = %v, want ErrNotFound", err)
	}
	if u, _ := s.TenantUsage(ctx, tenantA); u != (store.TenantUsage{}) {
		t.Errorf("usage of deleted A = %+v, want zero", u)
	}
}

func assertOtherTenantDataIntact(ctx context.Context, t *testing.T, s store.State) {
	t.Helper()
	if _, err := s.GetMonitor(ctx, tenantB, "mb"); err != nil {
		t.Errorf("monitor of B: %v", err)
	}
	if _, err := s.GetChannel(ctx, tenantB, "cb"); err != nil {
		t.Errorf("channel of B: %v", err)
	}
	if _, err := s.GetUser(ctx, tenantB, "ub"); err != nil {
		t.Errorf("user of B: %v", err)
	}
	if got, err := s.GetSession(ctx, "sb"); err != nil || got.RevokedMs != 0 {
		t.Errorf("session of B = %+v, %v", got, err)
	}
	if _, err := s.GetAlert(ctx, "key-b", "cb"); err != nil {
		t.Errorf("alert of B: %v", err)
	}
	if _, err := s.GetIncident(ctx, tenantB, "inc-b"); err != nil {
		t.Errorf("incident of B: %v", err)
	}
	if _, err := s.GetJoinToken(ctx, "jb"); err != nil {
		t.Errorf("join token of B: %v", err)
	}
	if u, _ := s.TenantUsage(ctx, tenantB); u != (store.TenantUsage{Monitors: 1, Channels: 1, MinIntervalSeconds: 60}) {
		t.Errorf("usage of B = %+v", u)
	}
	if tn, err := s.GetTenant(ctx, tenantB); err != nil || tn.Name != tenantB {
		t.Errorf("tenant B = %+v, %v", tn, err)
	}
}

func assertTenantDeletionTombstones(ctx context.Context, t *testing.T, s store.State) {
	t.Helper()
	if err := update(t, s, func(ctx context.Context, tx store.StateTx) error {
		deleted, err := tx.IsTenantDeleted(ctx, tenantA)
		if err != nil || !deleted {
			return fmt.Errorf("IsTenantDeleted(A) = %v, %w; want true", deleted, err)
		}
		deleted, err = tx.IsTenantDeleted(ctx, tenantB)
		if err != nil || deleted {
			return fmt.Errorf("IsTenantDeleted(B) = %v, %w; want false", deleted, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	tombs, err := s.ListDeletedTenants(ctx)
	if err != nil || len(tombs) != 1 || tombs[0] != (store.DeletedTenant{ID: tenantA, DeletedMs: 9999}) {
		t.Errorf("ListDeletedTenants = %+v, %v", tombs, err)
	}
	if err := update(t, s, func(ctx context.Context, tx store.StateTx) error { return tx.DeleteTenant(ctx, tenantA, 10000) }); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("delete again error = %v, want ErrNotFound", err)
	}
	if err := update(t, s, func(ctx context.Context, tx store.StateTx) error {
		n, err := tx.CountTenants(ctx, "bootstrap")
		if err != nil || n != 1 {
			return fmt.Errorf("CountTenants = %d, %w; want 1", n, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// --- Metrics ----------------------------------------------------------------

func heartbeats(tenantID, monitorID, node string, fromSeq, count int, startMs int64) []store.Heartbeat {
	out := make([]store.Heartbeat, 0, count)
	for i := range count {
		seq := uint64(fromSeq + i) //nolint:gosec // small test values
		out = append(out, store.Heartbeat{
			NodeID: node, Incarnation: "inc-" + node, Seq: seq,
			TenantID: tenantID, MonitorID: monitorID,
			TsMs: startMs + int64(i)*1000, Status: store.CheckUp, LatencyMs: 10 + i,
		})
	}
	return out
}

func insert(t *testing.T, m store.Metrics, hbs []store.Heartbeat) int {
	t.Helper()
	n, err := m.InsertHeartbeats(context.Background(), hbs)
	if err != nil {
		t.Fatalf("insert: %v", err)
	}
	return n
}

func testIncarnation(t *testing.T, m store.Metrics) {
	if m.Incarnation() == "" {
		t.Error("empty incarnation")
	}
}

func testInsertIdempotent(t *testing.T, m store.Metrics) {
	ctx := context.Background()
	hbs := heartbeats(tenantA, "mon", "n1", 1, 3, 10_000)
	hbs[0].Details = json.RawMessage(`{"statusCode":200}`)
	if n := insert(t, m, hbs); n != 3 {
		t.Errorf("first insert = %d, want 3", n)
	}
	if n := insert(t, m, hbs); n != 0 {
		t.Errorf("repeated insert = %d, want 0 (idempotent)", n)
	}
	if n := insert(t, m, heartbeats(tenantA, "mon", "n1", 3, 2, 13_000)); n != 1 {
		t.Errorf("overlapping insert = %d, want 1", n)
	}
	if n, err := m.InsertHeartbeats(ctx, nil); n != 0 || err != nil {
		t.Errorf("empty insert = %d, %v", n, err)
	}

	if seq, err := m.LastSeq(ctx, "n1", incarnationN1); err != nil || seq != 4 {
		t.Errorf("LastSeq = %d, %v; want 4", seq, err)
	}
	if seq, err := m.LastSeq(ctx, "n9", "unknown"); err != nil || seq != 0 {
		t.Errorf("LastSeq of unknown stream = %d, %v; want 0", seq, err)
	}

	page, err := m.ListHeartbeats(ctx, tenantA, store.HeartbeatQuery{MonitorID: "mon"})
	if err != nil || len(page.Items) != 4 {
		t.Fatalf("list = %d items, %v", len(page.Items), err)
	}
	if string(page.Items[0].Details) != `{"statusCode":200}` || page.Items[0].Status != store.CheckUp {
		t.Errorf("first heartbeat = %+v", page.Items[0])
	}
}

func testHeartbeatList(t *testing.T, m store.Metrics) {
	ctx := context.Background()
	// Two nodes report at the same timestamps; ordering must still be total.
	insert(t, m, heartbeats(tenantA, "mon", "n1", 1, 10, 0))
	insert(t, m, heartbeats(tenantA, "mon", "n2", 1, 10, 0))
	insert(t, m, heartbeats(tenantA, "other", "n1", 11, 5, 0))

	got := collectPagedHeartbeats(ctx, t, m, tenantA, store.HeartbeatQuery{MonitorID: "mon", FromMs: 2000, ToMs: 7000, Limit: 3}, 10)
	if len(got) != 12 { // ts 2000..7000 inclusive = 6 timestamps × 2 nodes
		t.Fatalf("got %d heartbeats, want 12", len(got))
	}
	for i := 1; i < len(got); i++ {
		a, b := got[i-1], got[i]
		if a.TsMs > b.TsMs || (a.TsMs == b.TsMs && a.NodeID >= b.NodeID) {
			t.Fatalf("not strictly ordered at %d: %+v then %+v", i, a, b)
		}
	}
	if got[0].TsMs != 2000 || got[len(got)-1].TsMs != 7000 {
		t.Errorf("range = %d..%d, want 2000..7000", got[0].TsMs, got[len(got)-1].TsMs)
	}

	page, err := m.ListHeartbeats(ctx, tenantA, store.HeartbeatQuery{MonitorID: "mon", NodeID: "n2"})
	if err != nil || len(page.Items) != 10 {
		t.Fatalf("node filter = %d items, %v", len(page.Items), err)
	}
	for _, hb := range page.Items {
		if hb.NodeID != "n2" || hb.MonitorID != "mon" {
			t.Fatalf("node filter returned %+v", hb)
		}
	}
}

func collectPagedHeartbeats(ctx context.Context, t *testing.T, m store.Metrics, tenantID string, q store.HeartbeatQuery, maxPages int) []store.Heartbeat {
	t.Helper()
	var got []store.Heartbeat
	for pages := 0; ; pages++ {
		page, err := m.ListHeartbeats(ctx, tenantID, q)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, page.Items...)
		if page.Next == nil {
			break
		}
		if pages > maxPages {
			t.Fatalf("limit %d: paging does not terminate", q.Limit)
		}
		q.After = page.Next
	}
	return got
}

// testHeartbeatPagingMatchesFullRead pages through a tie-heavy range with several
// page sizes and checks that the concatenated pages equal one unpaged read, so
// the keyset cursor neither skips nor repeats rows when ts_ms values collide.
func testHeartbeatPagingMatchesFullRead(t *testing.T, m store.Metrics) {
	ctx := context.Background()
	hbs := heartbeats(tenantA, "mon", "n1", 1, 8, 0)
	hbs = append(hbs, heartbeats(tenantA, "mon", "n2", 1, 8, 0)...)
	for i := range 4 { // second incarnation of n1 reusing the same timestamps
		hbs = append(hbs, store.Heartbeat{
			NodeID: "n1", Incarnation: "inc-n1-new", Seq: uint64(i + 1),
			TenantID: tenantA, MonitorID: "mon", TsMs: int64(i) * 1000, Status: store.CheckUp,
		})
	}
	insert(t, m, hbs)

	base := store.HeartbeatQuery{MonitorID: "mon", FromMs: 1000, ToMs: 6000}
	full, err := m.ListHeartbeats(ctx, tenantA, withLimit(base, 5000))
	if err != nil || len(full.Items) == 0 || full.Next != nil {
		t.Fatalf("full read = %d items, next=%v, %v", len(full.Items), full.Next, err)
	}
	for _, limit := range []int{1, 2, 3, 5, 7} {
		got := collectPagedHeartbeats(ctx, t, m, tenantA, withLimit(base, limit), len(full.Items))
		assertHeartbeatsEqual(t, limit, got, full.Items)
	}
}

func assertHeartbeatsEqual(t *testing.T, limit int, got, want []store.Heartbeat) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("limit %d: %d items, full read has %d", limit, len(got), len(want))
	}
	for i := range got {
		a, b := got[i], want[i]
		if a.NodeID != b.NodeID || a.Incarnation != b.Incarnation || a.Seq != b.Seq || a.TsMs != b.TsMs {
			t.Fatalf("limit %d: item %d = %+v, full read has %+v", limit, i, a, b)
		}
	}
}

func withLimit(q store.HeartbeatQuery, limit int) store.HeartbeatQuery {
	q.Limit = limit
	return q
}

func testDeleteBefore(t *testing.T, m store.Metrics) {
	ctx := context.Background()
	insert(t, m, heartbeats(tenantA, "mon", "n1", 1, 25, 0)) // ts 0..24000

	var total int64
	for range 10 {
		n, err := m.DeleteHeartbeatsBefore(ctx, 20_000, 7)
		if err != nil {
			t.Fatal(err)
		}
		if n > 7 {
			t.Fatalf("batch deleted %d rows, want <= 7", n)
		}
		if n == 0 {
			break
		}
		total += n
	}
	if total != 20 {
		t.Errorf("deleted %d, want 20", total)
	}
	page, err := m.ListHeartbeats(ctx, tenantA, store.HeartbeatQuery{MonitorID: "mon"})
	if err != nil || len(page.Items) != 5 || page.Items[0].TsMs != 20_000 {
		t.Errorf("remaining = %d items (first ts %v), %v", len(page.Items), firstTs(page.Items), err)
	}
	if _, err := m.DeleteHeartbeatsBefore(ctx, 1, 0); err == nil {
		t.Error(errFmtBatchSizeZeroAccepted)
	}
}

func firstTs(hbs []store.Heartbeat) any {
	if len(hbs) == 0 {
		return nil
	}
	return hbs[0].TsMs
}

func testMetricsTenantIsolation(t *testing.T, m store.Metrics) {
	ctx := context.Background()
	insert(t, m, heartbeats(tenantA, "mon-a", "n1", 1, 5, 0))

	for _, q := range []store.HeartbeatQuery{
		{MonitorID: "mon-a"},
		{MonitorID: "mon-a", NodeID: "n1"},
		{MonitorID: "mon-a", FromMs: 0, ToMs: 10_000},
	} {
		page, err := m.ListHeartbeats(ctx, tenantB, q)
		if err != nil || len(page.Items) != 0 {
			t.Errorf("ListHeartbeats(%+v) for other tenant = %d items, %v", q, len(page.Items), err)
		}
	}
}

func testLatestHeartbeats(t *testing.T, m store.Metrics) {
	ctx := context.Background()
	insert(t, m, heartbeats(tenantA, "m1", "n1", 1, 5, 10_000))
	insert(t, m, heartbeats(tenantA, "m1", "n2", 1, 2, 12_500))
	insert(t, m, heartbeats(tenantA, "m2", "n1", 10, 3, 20_000))
	insert(t, m, heartbeats(tenantB, "m1", "n1", 20, 3, 30_000))

	got, err := m.LatestHeartbeats(ctx, tenantA, "m1", "", 3)
	if err != nil {
		t.Fatal(err)
	}
	var ts []int64
	for _, hb := range got {
		ts = append(ts, hb.TsMs)
	}
	if !slices.Equal(ts, []int64{14_000, 13_500, 13_000}) {
		t.Fatalf("latest of all nodes = %v", ts)
	}
	got, err = m.LatestHeartbeats(ctx, tenantA, "m1", "n2", 10)
	if err != nil || len(got) != 2 || got[0].Seq != 2 || got[0].NodeID != "n2" {
		t.Fatalf("latest of n2 = %+v, %v", got, err)
	}
	if got, _ := m.LatestHeartbeats(ctx, tenantB, "m2", "", 10); len(got) != 0 {
		t.Fatalf("tenant B sees tenant A's heartbeats: %+v", got)
	}
}

func testRollups(t *testing.T, m store.Metrics) {
	ctx := context.Background()
	if wm, err := m.Watermark(ctx, "x"); err != nil || wm != 0 {
		t.Fatalf("unset watermark = %d, %v", wm, err)
	}
	r := func(tenant, node string, bucket, start, up int64) store.Rollup {
		return store.Rollup{TenantID: tenant, MonitorID: "m1", NodeID: node, BucketMs: bucket, StartMs: start, UpMs: up,
			UnknownMs: bucket - up, LatencyCount: 2, LatencyAvg: 1.5, LatencyP95: 2}
	}
	err := m.PutRollups(ctx, []store.Rollup{
		r(tenantA, "", store.BucketHour, 0, 10), r(tenantA, "", store.BucketHour, 3_600_000, 20),
		r(tenantA, "n1", store.BucketHour, 0, 30), r(tenantA, "", store.BucketDay, 0, 40),
	}, map[string]int64{"x": 7})
	if err != nil {
		t.Fatal(err)
	}
	if wm, _ := m.Watermark(ctx, "x"); wm != 7 {
		t.Fatalf("watermark = %d", wm)
	}
	// Replacing a rollup updates it.
	if err := m.PutRollups(ctx, []store.Rollup{r(tenantA, "", store.BucketHour, 0, 11)}, nil); err != nil {
		t.Fatal(err)
	}
	got, err := m.ListRollups(ctx, tenantA, store.RollupQuery{MonitorID: "m1", BucketMs: store.BucketHour, ToMs: 1 << 62})
	if err != nil || len(got) != 2 || got[0].UpMs != 11 || got[1].UpMs != 20 || got[0].LatencyAvg != 1.5 {
		t.Fatalf("consensus hours = %+v, %v", got, err)
	}
	if got, _ := m.ListRollups(ctx, tenantA, store.RollupQuery{MonitorID: "m1", AllNodes: true, BucketMs: store.BucketHour, ToMs: 3_600_000}); len(got) != 2 || got[1].NodeID != "n1" {
		t.Fatalf("all nodes = %+v", got)
	}
	if got, _ := m.ListRollups(ctx, tenantB, store.RollupQuery{MonitorID: "m1", AllNodes: true, BucketMs: store.BucketHour, ToMs: 1 << 62}); len(got) != 0 {
		t.Fatalf("tenant B sees %+v", got)
	}
	if err := m.SetWatermark(ctx, "x", 9); err != nil {
		t.Fatal(err)
	}
	if wm, _ := m.Watermark(ctx, "x"); wm != 9 {
		t.Fatalf("watermark after set = %d", wm)
	}

	n, err := m.DeleteRollupsBefore(ctx, store.BucketHour, 3_600_000, 1)
	if err != nil || n != 1 {
		t.Fatalf("first batch = %d, %v", n, err)
	}
	if n, _ := m.DeleteRollupsBefore(ctx, store.BucketHour, 3_600_000, 10); n != 1 {
		t.Fatalf("second batch = %d", n)
	}
	if got, _ := m.ListRollups(ctx, tenantA, store.RollupQuery{MonitorID: "m1", BucketMs: store.BucketDay, ToMs: 1}); len(got) != 1 {
		t.Fatal("deleting hourly rollups touched daily ones")
	}
}

func testCompaction(t *testing.T, m store.Metrics) {
	ctx := context.Background()
	insert(t, m, heartbeats(tenantA, "m1", "n1", 1, 4, 0))
	minute := store.LatencyMinute{TenantID: tenantA, MonitorID: "m1", NodeID: "n1", MinuteMs: 0, Min: 10, Max: 13, Avg: 11.5, P95: 13, OKCount: 4}
	keys := []store.HeartbeatKey{{NodeID: "n1", Incarnation: incarnationN1, Seq: 2}, {NodeID: "n1", Incarnation: incarnationN1, Seq: 3}}
	if err := m.CompactHeartbeats(ctx, []store.LatencyMinute{minute}, keys); err != nil {
		t.Fatal(err)
	}
	page, _ := m.ListHeartbeats(ctx, tenantA, store.HeartbeatQuery{MonitorID: "m1"})
	if len(page.Items) != 2 || page.Items[0].Seq != 1 || page.Items[1].Seq != 4 {
		t.Fatalf("remaining = %+v", page.Items)
	}
	// Repeating an interrupted compaction must not fail on existing minutes.
	minute.OKCount = 1
	if err := m.CompactHeartbeats(ctx, []store.LatencyMinute{minute}, keys); err != nil {
		t.Fatal(err)
	}
	if n, err := m.DeleteLatencyMinutesBefore(ctx, 1, 10); err != nil || n != 1 {
		t.Fatalf("deleted minutes = %d, %v", n, err)
	}
}

func testEnabledUsersWithRole(t *testing.T, s store.State) {
	ctx := context.Background()
	seedTenants(t, s, tenantA, tenantB)
	admin1 := newUser(tenantA, "a1", "admin1")
	admin1.Role = roleTenantAdmin
	admin2 := newUser(tenantA, "a2", "admin2")
	admin2.Role = roleTenantAdmin
	admin2.Disabled = true
	editor := newUser(tenantA, "e1", "editor")
	editor.Role = "tenant-editor"
	other := newUser(tenantB, "b1", "other")
	other.Role = roleTenantAdmin
	for _, u := range []store.User{admin1, admin2, editor, other} {
		if err := putUser(t, s, u, 0); err != nil {
			t.Fatalf("create %s: %v", u.ID, err)
		}
	}

	count := func(tenantID, role, exclude string) int {
		t.Helper()
		var n int
		err := s.Update(ctx, func(tx store.StateTx) error {
			var err error
			n, err = tx.CountEnabledUsersWithRole(ctx, tenantID, role, exclude)
			return err
		})
		if err != nil {
			t.Fatalf("count(%s, %s, %q): %v", tenantID, role, exclude, err)
		}
		return n
	}
	tests := []struct {
		name                    string
		tenantID, role, exclude string
		want                    int
	}{
		{"enabled admin counted, disabled one not", tenantA, roleTenantAdmin, "", 1},
		{"excluded user not counted", tenantA, roleTenantAdmin, "a1", 0},
		{"excluding a disabled user changes nothing", tenantA, roleTenantAdmin, "a2", 1},
		{"other tenant not counted", tenantB, roleTenantAdmin, "", 1},
		{"other role not counted", tenantA, "tenant-editor", "", 1},
		{"role without users", tenantA, "tenant-viewer", "", 0},
		{"unknown role", tenantA, "root", "", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := count(tt.tenantID, tt.role, tt.exclude); got != tt.want {
				t.Errorf("count = %d, want %d", got, tt.want)
			}
		})
	}
}

// --- Batch reads ------------------------------------------------------------

func testStatusHistoryBatch(t *testing.T, s store.State) {
	ctx := context.Background()
	seedTenants(t, s, tenantA, tenantB)
	for _, id := range []string{"m1", "m2", "m3"} {
		if err := put(t, s, newMonitor(tenantA, id), 0); err != nil {
			t.Fatal(err)
		}
	}
	if err := put(t, s, newMonitor(tenantB, "mb1"), 0); err != nil {
		t.Fatal(err)
	}
	setState(t, s, tenantA, "m1", store.StatusUp, 1000)
	setState(t, s, tenantA, "m1", store.StatusDown, 5000)
	setState(t, s, tenantA, "m1", store.StatusUp, 9000)
	setState(t, s, tenantA, "m2", store.StatusMaintenance, 2000)
	setState(t, s, tenantB, "mb1", store.StatusDown, 3000)

	ids := []string{"m1", "m2", "m3"}
	for _, r := range [][2]int64{{0, 100_000}, {0, 3_000}, {4_000, 6_000}, {5_000, 5_000}, {6_000, 10_000}, {9_500, 20_000}, {10_000, 20_000}} {
		got, err := s.StatusHistoryBatch(ctx, tenantA, ids, r[0], r[1])
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range ids {
			want, err := s.StatusHistory(ctx, tenantA, id, r[0], r[1])
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got[id], want) {
				t.Errorf("[%d, %d) %s: batch = %+v, single = %+v", r[0], r[1], id, got[id], want)
			}
		}
	}
	if got, err := s.StatusHistoryBatch(ctx, tenantB, []string{"m2", "m3"}, 0, 100_000); err != nil || len(got) != 0 {
		t.Errorf("tenant B sees tenant A's changes: %+v, %v", got, err)
	}
	if got, err := s.StatusHistoryBatch(ctx, tenantB, []string{"mb1"}, 0, 100_000); err != nil || len(got["mb1"]) != 1 || got["mb1"][0].Status != store.StatusDown {
		t.Errorf("tenant B's own changes = %+v, %v", got, err)
	}
	if got, err := s.StatusHistoryBatch(ctx, tenantA, nil, 0, 100_000); err != nil || len(got) != 0 {
		t.Errorf(errFmtNoIDs, got, err)
	}
}

func testLatestHeartbeatsByMonitor(t *testing.T, m store.Metrics) {
	ctx := context.Background()
	insert(t, m, heartbeats(tenantA, "m1", "n1", 1, 5, 10_000))   // 10000 .. 14000
	insert(t, m, heartbeats(tenantA, "m1", "n2", 1, 2, 12_500))   // 12500, 13500
	insert(t, m, heartbeats(tenantA, "m2", "n1", 10, 3, 20_000))  // 20000 .. 22000
	insert(t, m, heartbeats(tenantB, "m1", "n1", 20, 3, 30_000))  // same ID, other tenant
	insert(t, m, heartbeats(tenantB, "m9", "n1", 100, 1, 90_000)) // only tenant B; seq must not clash with A
	// A tie at the newest instant: the higher seq is the latest.
	insert(t, m, []store.Heartbeat{
		{NodeID: "n1", Incarnation: incarnationN1, Seq: 40, TenantID: tenantA, MonitorID: "m4", TsMs: 50_000, Status: store.CheckUp},
		{NodeID: "n2", Incarnation: "inc-n2", Seq: 7, TenantID: tenantA, MonitorID: "m4", TsMs: 50_000, Status: store.CheckUp},
	})

	got, err := m.LatestHeartbeatsByMonitor(ctx, tenantA, []string{"m1", "m2", "m3", "m4", "m9"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got["m1"].TsMs != 14_000 || got["m2"].TsMs != 22_000 || got["m4"].Seq != 40 || got["m4"].NodeID != "n1" {
		t.Fatalf("latest by monitor = %+v", got)
	}
	for _, id := range []string{"m3", "m9"} {
		if _, ok := got[id]; ok {
			t.Errorf("%s listed without tenant A heartbeats", id)
		}
	}
	for id, hb := range got {
		one, err := m.LatestHeartbeats(ctx, tenantA, id, "", 1)
		if err != nil || len(one) != 1 || one[0].NodeID != hb.NodeID || one[0].Seq != hb.Seq || one[0].TsMs != hb.TsMs {
			t.Errorf("%s: batch %+v, single %+v, %v", id, hb, one, err)
		}
	}
	if got, err := m.LatestHeartbeatsByMonitor(ctx, tenantB, []string{"m1", "m2", "m9"}); err != nil || len(got) != 2 ||
		got["m1"].TsMs != 32_000 || got["m9"].TsMs != 90_000 {
		t.Errorf("tenant B = %+v, %v", got, err)
	}
	if got, err := m.LatestHeartbeatsByMonitor(ctx, tenantA, nil); err != nil || len(got) != 0 {
		t.Errorf(errFmtNoIDs, got, err)
	}
}

func testListRollupsBatch(t *testing.T, m store.Metrics) {
	ctx := context.Background()
	r := func(tenant, monitor, node string, start, up int64) store.Rollup {
		return store.Rollup{TenantID: tenant, MonitorID: monitor, NodeID: node, BucketMs: store.BucketHour, StartMs: start,
			UpMs: up, UnknownMs: store.BucketHour - up}
	}
	err := m.PutRollups(ctx, []store.Rollup{
		r(tenantA, "m1", "", 0, 10), r(tenantA, "m1", "", store.BucketHour, 20), r(tenantA, "m1", "n1", 0, 30),
		r(tenantA, "m2", "", 0, 40), r(tenantB, "mb1", "", 0, 50),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	q := store.RollupBatchQuery{MonitorIDs: []string{"m1", "m2", "m3"}, BucketMs: store.BucketHour, ToMs: 1 << 62}
	got, err := m.ListRollupsBatch(ctx, tenantA, q)
	if err != nil || len(got) != 3 || got[0].MonitorID != "m1" || got[0].StartMs != 0 || got[0].UpMs != 10 ||
		got[1].StartMs != store.BucketHour || got[2].MonitorID != "m2" || got[2].UpMs != 40 {
		t.Fatalf("consensus rollups = %+v, %v", got, err)
	}
	q.NodeID = "n1"
	if got, err := m.ListRollupsBatch(ctx, tenantA, q); err != nil || len(got) != 1 || got[0].UpMs != 30 {
		t.Fatalf("node n1 rollups = %+v, %v", got, err)
	}
	q.NodeID, q.ToMs = "", store.BucketHour
	if got, err := m.ListRollupsBatch(ctx, tenantA, q); err != nil || len(got) != 2 {
		t.Fatalf("range [0, 1h) = %+v, %v", got, err)
	}
	if got, err := m.ListRollupsBatch(ctx, tenantB, store.RollupBatchQuery{MonitorIDs: []string{"m1", "mb1"}, BucketMs: store.BucketHour, ToMs: 1 << 62}); err != nil || len(got) != 1 || got[0].MonitorID != "mb1" || got[0].UpMs != 50 {
		t.Fatalf("tenant B rollups = %+v, %v", got, err)
	}
	if got, err := m.ListRollupsBatch(ctx, tenantA, store.RollupBatchQuery{BucketMs: store.BucketHour, ToMs: 1 << 62}); err != nil || len(got) != 0 {
		t.Fatalf(errFmtNoIDs, got, err)
	}
}

// hourRollup returns a consensus or per-node hourly rollup with 1 h of data.
func hourRollup(tenant, monitor, node string, start, up int64) store.Rollup {
	return store.Rollup{TenantID: tenant, MonitorID: monitor, NodeID: node, BucketMs: store.BucketHour, StartMs: start,
		UpMs: up, UnknownMs: store.BucketHour - up}
}

// testRollupLatencyPrecision checks that latencies survive the store's
// microsecond integers within 0.001 ms (ADR 0016).
func testRollupLatencyPrecision(t *testing.T, m store.Metrics) {
	ctx := context.Background()
	in := store.Rollup{TenantID: tenantA, MonitorID: "m1", BucketMs: store.BucketHour, UpMs: 1,
		LatencyCount: 3, LatencyAvg: 11.333333333, LatencyP95: 0.0004}
	if err := m.PutRollups(ctx, []store.Rollup{in}, nil); err != nil {
		t.Fatal(err)
	}
	got, err := m.ListRollups(ctx, tenantA, store.RollupQuery{MonitorID: "m1", BucketMs: store.BucketHour, ToMs: 1 << 62})
	if err != nil || len(got) != 1 {
		t.Fatalf("rollups = %+v, %v", got, err)
	}
	if d := got[0].LatencyAvg - in.LatencyAvg; d > 0.001 || d < -0.001 {
		t.Errorf("avg = %v, want %v", got[0].LatencyAvg, in.LatencyAvg)
	}
	if d := got[0].LatencyP95 - in.LatencyP95; d > 0.001 || d < -0.001 {
		t.Errorf("p95 = %v, want %v", got[0].LatencyP95, in.LatencyP95)
	}
	if got[0].LatencyCount != 3 {
		t.Errorf("latency count = %d", got[0].LatencyCount)
	}
}

// testSeriesTenantIsolation stores the same monitor ID and node in two tenants.
// Each tenant must read only its own values, in every read path (FA-TEN-01).
func testSeriesTenantIsolation(t *testing.T, m store.Metrics) {
	ctx := context.Background()
	a := hourRollup(tenantA, "m1", "n1", 0, 10)
	a.LatencyCount, a.LatencyAvg, a.LatencyP95 = 1, 1.5, 2
	b := hourRollup(tenantB, "m1", "n1", 0, 20)
	b.LatencyCount, b.LatencyAvg, b.LatencyP95 = 1, 7.25, 9
	if err := m.PutRollups(ctx, []store.Rollup{a, b}, nil); err != nil {
		t.Fatal(err)
	}
	minutes := func(tenant string, ok int) []store.LatencyMinute {
		return []store.LatencyMinute{{TenantID: tenant, MonitorID: "m1", NodeID: "n1", MinuteMs: 0, Min: 1, Max: 2, Avg: 1.5, P95: 2, OKCount: ok}}
	}
	if err := m.CompactHeartbeats(ctx, minutes(tenantA, 1), nil); err != nil {
		t.Fatal(err)
	}
	if err := m.CompactHeartbeats(ctx, minutes(tenantB, 2), nil); err != nil {
		t.Fatal(err)
	}

	q := store.RollupQuery{MonitorID: "m1", NodeID: "n1", BucketMs: store.BucketHour, ToMs: 1 << 62}
	for _, tc := range []struct {
		tenant string
		up     int64
		avg    float64
	}{{tenantA, 10, 1.5}, {tenantB, 20, 7.25}} {
		got, err := m.ListRollups(ctx, tc.tenant, q)
		if err != nil || len(got) != 1 || got[0].TenantID != tc.tenant || got[0].UpMs != tc.up || got[0].LatencyAvg != tc.avg {
			t.Errorf("ListRollups(%s) = %+v, %v", tc.tenant, got, err)
		}
		batch, err := m.ListRollupsBatch(ctx, tc.tenant, store.RollupBatchQuery{MonitorIDs: []string{"m1"}, NodeID: "n1", BucketMs: store.BucketHour, ToMs: 1 << 62})
		if err != nil || len(batch) != 1 || batch[0].TenantID != tc.tenant || batch[0].UpMs != tc.up {
			t.Errorf("ListRollupsBatch(%s) = %+v, %v", tc.tenant, batch, err)
		}
	}
	if got, err := m.ListRollups(ctx, tenantC, q); err != nil || len(got) != 0 {
		t.Errorf("unknown tenant sees %+v, %v", got, err)
	}
	if got, err := m.ListRollupsBatch(ctx, tenantC, store.RollupBatchQuery{MonitorIDs: []string{"m1"}, NodeID: "n1", BucketMs: store.BucketHour, ToMs: 1 << 62}); err != nil || len(got) != 0 {
		t.Errorf("unknown tenant batch sees %+v, %v", got, err)
	}
	// Both tenants' minutes exist: retention visits both series.
	if n, err := m.DeleteLatencyMinutesBefore(ctx, 1, 10); err != nil || n != 2 {
		t.Errorf("minutes of both tenants deleted = %d, %v", n, err)
	}
}

// testRetentionInBatches deletes old rows of several series in batches smaller
// than the rows of one series. Every batch stays within the limit, the batches
// add up to all old rows, and rows at or after the cutoff and other bucket
// sizes survive (FA-UPT-05/06).
func testRetentionInBatches(t *testing.T, m store.Metrics) {
	ctx := context.Background()
	const oldPerSeries, batch = 5, 3
	seedRetentionSeries(ctx, t, m)
	cutoff := int64(oldPerSeries * store.BucketHour)

	// Hourly: 4 monitors x 2 nodes x 5 old hours. Minutes: 4 monitors x 5 old minutes.
	runRetentionBatchDelete(t, "hourly", 4*2*oldPerSeries, batch, func() (int64, error) {
		return m.DeleteRollupsBefore(ctx, store.BucketHour, cutoff, batch)
	})
	runRetentionBatchDelete(t, "minutes", 4*oldPerSeries, batch, func() (int64, error) {
		return m.DeleteLatencyMinutesBefore(ctx, oldPerSeries*60_000, batch)
	})

	assertRetentionSurvivors(ctx, t, m, cutoff)
	if n, err := m.DeleteRollupsBefore(ctx, store.BucketHour, cutoff, batch); err != nil || n != 0 {
		t.Errorf("finished retention deleted %d, %v", n, err)
	}
	if _, err := m.DeleteRollupsBefore(ctx, store.BucketHour, cutoff, 0); err == nil {
		t.Error(errFmtBatchSizeZeroAccepted)
	}
}

func seedRetentionSeries(ctx context.Context, t *testing.T, m store.Metrics) {
	t.Helper()
	var rollups []store.Rollup
	for _, mon := range []string{"m1", "m2", "m3", "m4"} {
		for _, node := range []string{"", "n1"} {
			for h := int64(0); h < 7; h++ {
				rollups = append(rollups, hourRollup(tenantA, mon, node, h*store.BucketHour, 10))
			}
		}
	}
	rollups = append(rollups, store.Rollup{TenantID: tenantA, MonitorID: "m1", BucketMs: store.BucketDay, StartMs: 0, UpMs: 1})
	if err := m.PutRollups(ctx, rollups, nil); err != nil {
		t.Fatal(err)
	}
	var minutes []store.LatencyMinute
	for _, mon := range []string{"m1", "m2", "m3", "m4"} {
		for i := int64(0); i < 7; i++ {
			minutes = append(minutes, store.LatencyMinute{TenantID: tenantA, MonitorID: mon, NodeID: "n1", MinuteMs: i * 60_000, Min: 1, Max: 2, Avg: 1.5, P95: 2, OKCount: 1})
		}
	}
	if err := m.CompactHeartbeats(ctx, minutes, nil); err != nil {
		t.Fatal(err)
	}
}

func runRetentionBatchDelete(t *testing.T, name string, total, batch int, del func() (int64, error)) {
	t.Helper()
	sum, calls := 0, 0
	for {
		n, err := del()
		if err != nil {
			t.Fatalf("%s batch: %v", name, err)
		}
		if int(n) > batch {
			t.Fatalf("%s batch deleted %d rows, limit %d", name, n, batch)
		}
		sum += int(n)
		calls++
		if int(n) < batch || calls > 100 {
			break
		}
	}
	if sum != total {
		t.Errorf("%s: deleted %d rows in %d batches, want %d", name, sum, calls, total)
	}
}

func assertRetentionSurvivors(ctx context.Context, t *testing.T, m store.Metrics, cutoff int64) {
	t.Helper()
	for _, mon := range []string{"m1", "m2", "m3", "m4"} {
		got, err := m.ListRollups(ctx, tenantA, store.RollupQuery{MonitorID: mon, AllNodes: true, BucketMs: store.BucketHour, ToMs: 1 << 62})
		if err != nil || len(got) != 2*2 {
			t.Fatalf("%s: remaining hourly rollups = %d, %v", mon, len(got), err)
		}
		for _, r := range got {
			if r.StartMs < cutoff {
				t.Errorf("%s: old rollup %+v survived", mon, r)
			}
		}
	}
	if got, err := m.ListRollups(ctx, tenantA, store.RollupQuery{MonitorID: "m1", BucketMs: store.BucketDay, ToMs: 1 << 62}); err != nil || len(got) != 1 {
		t.Errorf("daily rollups touched by hourly retention: %+v, %v", got, err)
	}
}

// streamHeartbeats returns heartbeats of one stream with the given seqs.
func streamHeartbeats(node, incarnation string, seqs ...uint64) []store.Heartbeat {
	out := make([]store.Heartbeat, 0, len(seqs))
	for _, seq := range seqs {
		out = append(out, store.Heartbeat{
			NodeID: node, Incarnation: incarnation, Seq: seq,
			TenantID: tenantA, MonitorID: "mon", TsMs: int64(seq) * 1000, Status: store.CheckUp, //nolint:gosec // G115: small test seqs
		})
	}
	return out
}

// --- Cluster PKI ------------------------------------------------------------

func newClusterCA(fingerprint string, createdMs int64) store.ClusterCA {
	return store.ClusterCA{
		Fingerprint: fingerprint,
		ClusterID:   "cluster-1",
		CertDER:     []byte("der-" + fingerprint),
		KeyEnc:      "enc:v1:key-1:" + fingerprint,
		CreatedMs:   createdMs,
	}
}

func putClusterCA(t *testing.T, s store.State, ca store.ClusterCA) error {
	t.Helper()
	return update(t, s, func(ctx context.Context, tx store.StateTx) error {
		return tx.PutClusterCA(ctx, ca)
	})
}

func testClusterCAs(t *testing.T, s store.State) {
	ctx := context.Background()
	if cas, err := s.ListClusterCAs(ctx); err != nil || len(cas) != 0 {
		t.Fatalf("initial CAs = %v, %v", cas, err)
	}
	if err := putClusterCA(t, s, newClusterCA("fp-2", 200)); err != nil {
		t.Fatal(err)
	}
	if err := putClusterCA(t, s, newClusterCA("fp-1", 100)); err != nil {
		t.Fatal(err)
	}
	if err := putClusterCA(t, s, newClusterCA("fp-1", 300)); !errors.Is(err, store.ErrConflict) {
		t.Errorf("duplicate CA error = %v, want ErrConflict", err)
	}
	if err := putClusterCA(t, s, store.ClusterCA{Fingerprint: "fp-3"}); err == nil {
		t.Error("incomplete CA accepted")
	}

	cas, err := s.ListClusterCAs(ctx)
	if err != nil || len(cas) != 2 {
		t.Fatalf(errFmtCAs, cas, err)
	}
	want := newClusterCA("fp-1", 100)
	if cas[0].Fingerprint != "fp-1" || cas[0].CreatedMs != 100 || cas[0].ClusterID != want.ClusterID ||
		string(cas[0].CertDER) != string(want.CertDER) || cas[0].KeyEnc != want.KeyEnc {
		t.Errorf("CA fp-1 = %+v", cas[0])
	}
	if cas[1].Fingerprint != "fp-2" {
		t.Errorf("second CA = %+v, want fp-2 (ordered by creation)", cas[1])
	}
}

// setCAState stores the state and activation time of the CA with the fingerprint.
func setCAState(t *testing.T, s store.State, fingerprint string, state store.CAState, activatedMs int64) error {
	t.Helper()
	return update(t, s, func(ctx context.Context, tx store.StateTx) error {
		return tx.SetClusterCAState(ctx, fingerprint, state, activatedMs)
	})
}

// testClusterCARotation covers the states of a rotation: the active CA is
// listed first, the state and activation time can be changed, and a CA is
// deleted with its issued certificates (ADR 0039).
func testClusterCARotation(t *testing.T, s store.State) {
	seedClusterCAs(t, s)
	swapClusterCAs(t, s)
	clusterCAModeFlags(t, s)
	deleteClusterCAWithCerts(t, s)
}

// listClusterCAs lists the CAs and checks that there are want of them.
func listClusterCAs(t *testing.T, s store.State, want int) []store.ClusterCA {
	t.Helper()
	cas, err := s.ListClusterCAs(context.Background())
	if err != nil || len(cas) != want {
		t.Fatalf(errFmtCAs, cas, err)
	}
	return cas
}

// seedClusterCAs stores an active, a previous and a next CA and checks the order.
func seedClusterCAs(t *testing.T, s store.State) {
	t.Helper()
	active := newClusterCA("fp-a", 100)
	active.State = store.CAStateActive
	previous := newClusterCA("fp-c", 10)
	previous.State = store.CAStatePrevious
	next := newClusterCA("fp-b", 50)
	next.State = store.CAStateNext
	for _, ca := range []store.ClusterCA{active, previous, next} {
		if err := putClusterCA(t, s, ca); err != nil {
			t.Fatalf(errFmtPut, ca.Fingerprint, err)
		}
	}
	cas := listClusterCAs(t, s, 3)
	var order []string
	for _, ca := range cas {
		order = append(order, ca.Fingerprint)
	}
	if strings.Join(order, ",") != "fp-a,fp-c,fp-b" {
		t.Errorf("order = %v, want the active CA first, then by creation", order)
	}
	if cas[1].State != store.CAStatePrevious || cas[2].State != store.CAStateNext {
		t.Errorf("states = %q, %q; want previous, next", cas[1].State, cas[2].State)
	}
}

// swapClusterCAs activates the next CA, which demotes the active one, and checks
// that the demoted CA loses its activation time.
func swapClusterCAs(t *testing.T, s store.State) {
	t.Helper()
	if err := setCAState(t, s, "unknown", store.CAStateActive, 1); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("state of unknown CA error = %v, want ErrNotFound", err)
	}
	// Swap: fp-b becomes active, fp-a becomes previous and loses its time.
	if err := setCAState(t, s, "fp-b", store.CAStateActive, 500); err != nil {
		t.Fatalf("activate: %v", err)
	}
	if err := setCAState(t, s, "fp-a", store.CAStatePrevious, 0); err != nil {
		t.Fatalf("demote: %v", err)
	}
	cas := listClusterCAs(t, s, 3)
	if cas[0].Fingerprint != "fp-b" || cas[0].State != store.CAStateActive || cas[0].ActivatedMs != 500 {
		t.Errorf("first CA = %+v, want fp-b active since 500", cas[0])
	}
	for _, ca := range cas {
		if ca.Fingerprint == "fp-a" && (ca.State != store.CAStatePrevious || ca.ActivatedMs != 0) {
			t.Errorf("fp-a = %+v, want previous without activation time", ca)
		}
	}
}

// clusterCAModeFlags checks that the emergency and manual flags are stored with the CA.
func clusterCAModeFlags(t *testing.T, s store.State) {
	t.Helper()
	emergency := newClusterCA("fp-d", 300)
	emergency.State = store.CAStateNext
	emergency.Emergency = true
	emergency.Manual = true
	if err := putClusterCA(t, s, emergency); err != nil {
		t.Fatal(err)
	}
	cas := listClusterCAs(t, s, 4)
	if got := cas[3]; got.Fingerprint != "fp-d" || !got.Emergency || !got.Manual {
		t.Errorf("emergency CA = %+v, want emergency and manual", got)
	}
}

// deleteClusterCAWithCerts deletes a CA and checks that only its certificates go.
func deleteClusterCAWithCerts(t *testing.T, s store.State) {
	t.Helper()
	ctx := context.Background()
	if err := putIssuedCert(t, s, store.IssuedCert{Serial: "c1", NodeID: nodeIDOne, CAFingerprint: "fp-c", NotAfterMs: 9000, IssuedMs: 20}); err != nil {
		t.Fatal(err)
	}
	if err := putIssuedCert(t, s, store.IssuedCert{Serial: "a1", NodeID: nodeIDTwo, CAFingerprint: "fp-b", NotAfterMs: 9000, IssuedMs: 30}); err != nil {
		t.Fatal(err)
	}
	if err := update(t, s, func(ctx context.Context, tx store.StateTx) error { return tx.DeleteClusterCA(ctx, "fp-c") }); err != nil {
		t.Fatalf("delete CA: %v", err)
	}
	if err := update(t, s, func(ctx context.Context, tx store.StateTx) error { return tx.DeleteClusterCA(ctx, "fp-c") }); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("delete unknown CA error = %v, want ErrNotFound", err)
	}
	cas := listClusterCAs(t, s, 3)
	for _, ca := range cas {
		if ca.Fingerprint == "fp-c" {
			t.Error("deleted CA is still listed")
		}
	}
	if _, err := s.GetIssuedCert(ctx, "c1"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("certificate of deleted CA error = %v, want ErrNotFound", err)
	}
	if _, err := s.GetIssuedCert(ctx, "a1"); err != nil {
		t.Errorf("certificate of another CA: %v", err)
	}
}

// putIssuedCert records a certificate in its own transaction.
func putIssuedCert(t *testing.T, s store.State, c store.IssuedCert) error {
	t.Helper()
	return update(t, s, func(ctx context.Context, tx store.StateTx) error {
		return tx.PutIssuedCert(ctx, c)
	})
}

// testIssuedCerts covers the record of issued certificates: unique serials,
// lookup, ordering by issue time, and pruning of expired entries.
func testIssuedCerts(t *testing.T, s store.State) {
	ctx := context.Background()
	x := store.IssuedCert{Serial: "x", NodeID: nodeIDOne, CAFingerprint: "fp-1", NotAfterMs: 100, IssuedMs: 10}
	y := store.IssuedCert{Serial: "y", NodeID: nodeIDTwo, CAFingerprint: "fp-1", NotAfterMs: 200, IssuedMs: 20}
	z := store.IssuedCert{Serial: "z", NodeID: "node-3", CAFingerprint: "fp-1", NotAfterMs: 300, IssuedMs: 5}
	for _, c := range []store.IssuedCert{x, y, z} {
		if err := putIssuedCert(t, s, c); err != nil {
			t.Fatalf(errFmtPut, c.Serial, err)
		}
	}
	if err := putIssuedCert(t, s, store.IssuedCert{Serial: "x", NodeID: "node-9", CAFingerprint: "fp-1", NotAfterMs: 400, IssuedMs: 40}); !errors.Is(err, store.ErrConflict) {
		t.Errorf("duplicate serial error = %v, want ErrConflict", err)
	}
	if err := putIssuedCert(t, s, store.IssuedCert{Serial: "w", CAFingerprint: "fp-1", NotAfterMs: 400, IssuedMs: 40}); err == nil {
		t.Error("certificate without node ID accepted")
	}

	got, err := s.GetIssuedCert(ctx, "y")
	if err != nil || got != y {
		t.Errorf("GetIssuedCert(y) = %+v, %v; want %+v", got, err, y)
	}
	if _, err := s.GetIssuedCert(ctx, "unknown"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown serial error = %v, want ErrNotFound", err)
	}

	list, err := s.ListIssuedCerts(ctx)
	if err != nil || len(list) != 3 {
		t.Fatalf("ListIssuedCerts = %+v, %v", list, err)
	}
	if list[0] != z || list[1] != x || list[2] != y {
		t.Errorf("order = %v, want z, x, y by issue time", []string{list[0].Serial, list[1].Serial, list[2].Serial})
	}

	// Pruning removes the certificates that expired before the cutoff only.
	if err := update(t, s, func(ctx context.Context, tx store.StateTx) error { return tx.PruneIssuedCerts(ctx, 200) }); err != nil {
		t.Fatalf("prune: %v", err)
	}
	if _, err := s.GetIssuedCert(ctx, "x"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("expired certificate error = %v, want ErrNotFound", err)
	}
	for _, serial := range []string{"y", "z"} {
		if _, err := s.GetIssuedCert(ctx, serial); err != nil {
			t.Errorf("certificate %s after prune: %v", serial, err)
		}
	}
}

// testPushMonitors covers the push state of push monitors (ADR 0045): the
// lookup by monitor and by token hash, the rule that only a newer push is
// stored, the token replacement that keeps the last push, and the removal
// with the monitor.
func testPushMonitors(t *testing.T, s store.State) {
	seedTenants(t, s, tenantA, tenantB)
	for _, id := range []string{pushIDOne, pushIDThree} {
		m := newMonitor(tenantA, id)
		m.Type = "push"
		if err := put(t, s, m, 0); err != nil {
			t.Fatalf(errFmtPut, id, err)
		}
	}
	m := newMonitor(tenantB, pushIDTwo)
	m.Type = "push"
	if err := put(t, s, m, 0); err != nil {
		t.Fatalf(errFmtPut, pushIDTwo, err)
	}

	checkPushTokenLookups(t, s)
	checkNewerPushesOnly(t, s)
	checkPushTokenReplacement(t, s)
	checkPushWithoutToken(t, s)
	checkPushMonitorDeletion(t, s)
}

// pushTokenHash returns a token hash that is 64 characters long.
func pushTokenHash(c byte) string { return strings.Repeat(string(c), 64) }

// setPushToken stores a token hash of a push monitor in its own transaction.
func setPushToken(t *testing.T, s store.State, tenantID, monitorID, hash string, tokenMs int64) error {
	t.Helper()
	return update(t, s, func(ctx context.Context, tx store.StateTx) error {
		return tx.SetPushToken(ctx, tenantID, monitorID, hash, tokenMs)
	})
}

// recordPushInTx records a push in its own transaction and reports whether it was stored.
func recordPushInTx(t *testing.T, s store.State, p store.Push) bool {
	t.Helper()
	var stored bool
	if err := update(t, s, func(ctx context.Context, tx store.StateTx) error {
		var err error
		stored, err = tx.RecordPush(ctx, p)
		return err
	}); err != nil {
		t.Fatalf("RecordPush(%s, %d): %v", p.MonitorID, p.ReceivedMs, err)
	}
	return stored
}

// checkPushTokenLookups checks the lookup of push state by monitor and by token
// hash, and that a token is bound to its own tenant's monitor.
func checkPushTokenLookups(t *testing.T, s store.State) {
	t.Helper()
	ctx := context.Background()
	hashA, hashB := pushTokenHash('a'), pushTokenHash('b')
	if err := setPushToken(t, s, tenantA, pushIDOne, hashA, 100); err != nil {
		t.Fatalf("SetPushToken: %v", err)
	}
	got, err := s.GetPushMonitor(ctx, tenantA, pushIDOne)
	if err != nil || got.TokenHash != hashA || got.TokenMs != 100 || got.LastMs != 0 {
		t.Fatalf("GetPushMonitor after token = %+v, %v", got, err)
	}
	byToken, err := s.GetPushMonitorByToken(ctx, hashA)
	if err != nil || byToken.TenantID != tenantA || byToken.MonitorID != pushIDOne {
		t.Errorf("GetPushMonitorByToken(hashA) = %+v, %v", byToken, err)
	}
	if _, err := s.GetPushMonitorByToken(ctx, hashB); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown hash error = %v, want ErrNotFound", err)
	}
	if _, err := s.GetPushMonitor(ctx, tenantA, "unknown"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown monitor error = %v, want ErrNotFound", err)
	}
	if _, err := s.GetPushMonitor(ctx, tenantB, pushIDOne); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("another tenant's monitor error = %v, want ErrNotFound", err)
	}
	if err := setPushToken(t, s, tenantB, pushIDOne, hashB, 100); err == nil {
		t.Error("token for another tenant's monitor accepted")
	}
	if err := setPushToken(t, s, tenantA, "unknown", hashB, 100); err == nil {
		t.Error("token for an unknown monitor accepted")
	}
}

// checkNewerPushesOnly checks that only a push newer than the stored one is stored.
func checkNewerPushesOnly(t *testing.T, s store.State) {
	t.Helper()
	ctx := context.Background()
	if !recordPushInTx(t, s, store.Push{TenantID: tenantA, MonitorID: pushIDOne, ReceivedMs: 200, Message: "ok"}) {
		t.Fatal("newer push not stored")
	}
	if recordPushInTx(t, s, store.Push{TenantID: tenantA, MonitorID: pushIDOne, ReceivedMs: 150, Down: true, Message: "old"}) {
		t.Error("older push stored")
	}
	if recordPushInTx(t, s, store.Push{TenantID: tenantA, MonitorID: pushIDOne, ReceivedMs: 200, Down: true, Message: "same"}) {
		t.Error("push with equal time stored")
	}
	if !recordPushInTx(t, s, store.Push{TenantID: tenantA, MonitorID: pushIDOne, ReceivedMs: 300, Down: true, Message: "fail"}) {
		t.Fatal("push newer than the stored one not stored")
	}
	got, err := s.GetPushMonitor(ctx, tenantA, pushIDOne)
	if err != nil || got.LastMs != 300 || !got.LastDown || got.LastMessage != "fail" {
		t.Errorf("GetPushMonitor after pushes = %+v, %v; want last 300, down, fail", got, err)
	}
}

// checkPushTokenReplacement checks that a new token keeps the last push and
// invalidates the old hash.
func checkPushTokenReplacement(t *testing.T, s store.State) {
	t.Helper()
	ctx := context.Background()
	hashA, hashC := pushTokenHash('a'), pushTokenHash('c')
	if err := setPushToken(t, s, tenantA, pushIDOne, hashC, 400); err != nil {
		t.Fatalf("replace token: %v", err)
	}
	got, err := s.GetPushMonitor(ctx, tenantA, pushIDOne)
	if err != nil || got.TokenHash != hashC || got.TokenMs != 400 || got.LastMs != 300 || !got.LastDown || got.LastMessage != "fail" {
		t.Errorf("GetPushMonitor after replacing the token = %+v, %v", got, err)
	}
	if _, err := s.GetPushMonitorByToken(ctx, hashA); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("old hash error = %v, want ErrNotFound", err)
	}
	if pm, err := s.GetPushMonitorByToken(ctx, hashC); err != nil || pm.MonitorID != pushIDOne {
		t.Errorf("GetPushMonitorByToken(hashC) = %+v, %v", pm, err)
	}
}

// checkPushWithoutToken checks that a monitor without token has no push state,
// so its pushes are skipped, and that a token hash is unique.
func checkPushWithoutToken(t *testing.T, s store.State) {
	t.Helper()
	ctx := context.Background()
	if recordPushInTx(t, s, store.Push{TenantID: tenantA, MonitorID: pushIDThree, ReceivedMs: 500}) {
		t.Error("push for a monitor without token stored")
	}
	if _, err := s.GetPushMonitor(ctx, tenantA, pushIDThree); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("push-3 without token error = %v, want ErrNotFound", err)
	}
	if err := setPushToken(t, s, tenantA, pushIDThree, pushTokenHash('c'), 1); !errors.Is(err, store.ErrConflict) {
		t.Errorf("duplicate token hash error = %v, want ErrConflict", err)
	}
}

// checkPushMonitorDeletion checks that deleting a monitor removes its push state and token.
func checkPushMonitorDeletion(t *testing.T, s store.State) {
	t.Helper()
	ctx := context.Background()
	if err := update(t, s, func(ctx context.Context, tx store.StateTx) error {
		return tx.DeleteMonitor(ctx, tenantA, pushIDOne)
	}); err != nil {
		t.Fatalf("delete monitor: %v", err)
	}
	if _, err := s.GetPushMonitor(ctx, tenantA, pushIDOne); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("push state after delete error = %v, want ErrNotFound", err)
	}
	if _, err := s.GetPushMonitorByToken(ctx, pushTokenHash('c')); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("token after delete error = %v, want ErrNotFound", err)
	}
}

// testUnusedJoinTokens covers the rule that a CA rotation deletes the join
// tokens that were not redeemed, and keeps the redeemed ones.
func testUnusedJoinTokens(t *testing.T, s store.State) {
	ctx := context.Background()
	for _, jt := range []store.JoinToken{
		newJoinToken("unused-1", "voter", "", 100, 5000),
		newJoinToken("used", "probe", tenantA, 100, 5000),
		newJoinToken("unused-2", "probe", tenantA, 100, 5000),
	} {
		if err := putJoinToken(t, s, jt); err != nil {
			t.Fatalf(errFmtPut, jt.ID, err)
		}
	}
	if err := markJoinTokenUsed(t, s, "used", 200, nodeIDOne); err != nil {
		t.Fatalf("redeem: %v", err)
	}
	if err := update(t, s, func(ctx context.Context, tx store.StateTx) error { return tx.DeleteUnusedJoinTokens(ctx) }); err != nil {
		t.Fatalf("delete unused: %v", err)
	}
	for _, id := range []string{"unused-1", "unused-2"} {
		if _, err := s.GetJoinToken(ctx, id); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("unused token %s error = %v, want ErrNotFound", id, err)
		}
	}
	got, err := s.GetJoinToken(ctx, "used")
	if err != nil || got.UsedMs != 200 || got.UsedBy != nodeIDOne {
		t.Errorf("used token = %+v, %v; want it kept, used at 200 by node-1", got, err)
	}
}

func newJoinToken(id, role, tenantID string, createdMs, expiresMs int64) store.JoinToken {
	return store.JoinToken{
		ID: id, SecretHash: "hash-" + id, Role: role, TenantID: tenantID,
		CreatedMs: createdMs, ExpiresMs: expiresMs,
	}
}

func putJoinToken(t *testing.T, s store.State, jt store.JoinToken) error {
	t.Helper()
	return update(t, s, func(ctx context.Context, tx store.StateTx) error {
		return tx.InsertJoinToken(ctx, jt)
	})
}

func markJoinTokenUsed(t *testing.T, s store.State, id string, usedMs int64, usedBy string) error {
	t.Helper()
	return update(t, s, func(ctx context.Context, tx store.StateTx) error {
		return tx.MarkJoinTokenUsed(ctx, id, usedMs, usedBy)
	})
}

func testJoinTokens(t *testing.T, s store.State) {
	ctx := context.Background()
	if err := putJoinToken(t, s, newJoinToken("t1", "voter", "", 100, 5000)); err != nil {
		t.Fatal(err)
	}
	if err := putJoinToken(t, s, newJoinToken("t2", "probe", tenantA, 200, 6000)); err != nil {
		t.Fatal(err)
	}
	if err := putJoinToken(t, s, newJoinToken("t1", "probe", "", 300, 7000)); !errors.Is(err, store.ErrConflict) {
		t.Errorf("duplicate token error = %v, want ErrConflict", err)
	}
	if _, err := s.GetJoinToken(ctx, "unknown"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown token error = %v, want ErrNotFound", err)
	}

	// The first redemption is kept; a second one is a conflict.
	if err := markJoinTokenUsed(t, s, "t1", 400, nodeIDOne); err != nil {
		t.Fatalf("redeem: %v", err)
	}
	if err := markJoinTokenUsed(t, s, "t1", 450, nodeIDTwo); !errors.Is(err, store.ErrConflict) {
		t.Errorf("second redemption error = %v, want ErrConflict", err)
	}
	if err := markJoinTokenUsed(t, s, "unknown", 450, nodeIDTwo); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("redeem unknown error = %v, want ErrNotFound", err)
	}
	got, err := s.GetJoinToken(ctx, "t1")
	if err != nil {
		t.Fatal(err)
	}
	if got.UsedMs != 400 || got.UsedBy != nodeIDOne || got.Role != "voter" || got.TenantID != "" ||
		got.SecretHash != "hash-t1" || got.ExpiresMs != 5000 || got.CreatedMs != 100 {
		t.Errorf("t1 = %+v", got)
	}
	if got, err := s.GetJoinToken(ctx, "t2"); err != nil || got.UsedMs != 0 || got.TenantID != tenantA {
		t.Errorf("unused t2 = %+v, %v", got, err)
	}

	// Pruning removes expired tokens only.
	if err := putJoinToken(t, s, newJoinToken("t3", "probe", "", 50, 1000)); err != nil {
		t.Fatal(err)
	}
	if err := update(t, s, func(ctx context.Context, tx store.StateTx) error { return tx.PruneJoinTokens(ctx, 2000) }); err != nil {
		t.Fatalf(errFmtPrune, err)
	}
	if _, err := s.GetJoinToken(ctx, "t3"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("expired token after prune error = %v, want ErrNotFound", err)
	}

	if err := update(t, s, func(ctx context.Context, tx store.StateTx) error { return tx.DeleteJoinToken(ctx, "t2") }); err != nil {
		t.Fatalf(errFmtDelete, err)
	}
	if err := update(t, s, func(ctx context.Context, tx store.StateTx) error { return tx.DeleteJoinToken(ctx, "t2") }); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("delete unknown error = %v, want ErrNotFound", err)
	}

	list, err := s.ListJoinTokens(ctx)
	if err != nil || len(list) != 1 || list[0].ID != "t1" {
		t.Fatalf("tokens = %+v, %v", list, err)
	}
}

func testRevokedNodes(t *testing.T, s store.State) {
	ctx := context.Background()
	put := func(n store.RevokedNode) error {
		return update(t, s, func(ctx context.Context, tx store.StateTx) error { return tx.PutRevokedNode(ctx, n) })
	}
	if err := put(store.RevokedNode{NodeID: nodeIDB, RevokedMs: 200}); err != nil {
		t.Fatal(err)
	}
	if err := put(store.RevokedNode{NodeID: nodeIDA, RevokedMs: 100}); err != nil {
		t.Fatal(err)
	}
	// A repeated revocation keeps the later time, whatever the order.
	if err := put(store.RevokedNode{NodeID: nodeIDA, RevokedMs: 300}); err != nil {
		t.Fatalf("second revocation: %v", err)
	}
	if err := put(store.RevokedNode{NodeID: nodeIDB, RevokedMs: 150}); err != nil {
		t.Fatalf("earlier revocation: %v", err)
	}
	if err := put(store.RevokedNode{RevokedMs: 400}); err == nil {
		t.Error("revocation without node ID accepted")
	}

	list, err := s.ListRevokedNodes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []store.RevokedNode{{NodeID: nodeIDA, RevokedMs: 300}, {NodeID: nodeIDB, RevokedMs: 200}}
	if len(list) != len(want) {
		t.Fatalf("revoked nodes = %+v, want %+v", list, want)
	}
	for i := range want {
		if list[i] != want[i] {
			t.Errorf("revoked node %d = %+v, want %+v", i, list[i], want[i])
		}
	}
}

// nodeFields compares the fields of two registry entries; capabilities and
// labels are compared by content, so nil and empty values are equal.
func nodeFields(a, b store.Node) bool {
	return a.ID == b.ID && a.Name == b.Name && a.Role == b.Role &&
		slices.Equal(a.Capabilities, b.Capabilities) && maps.Equal(a.Labels, b.Labels) &&
		a.Region == b.Region && a.Version == b.Version &&
		a.MaxCommandVersion == b.MaxCommandVersion && a.Healthy == b.Healthy &&
		a.HealthChangedMs == b.HealthChangedMs && a.RegisteredMs == b.RegisteredMs &&
		a.UpdatedMs == b.UpdatedMs && a.ConnectivityImpaired == b.ConnectivityImpaired &&
		a.ConnectivityReason == b.ConnectivityReason && a.ConnectivityChangedMs == b.ConnectivityChangedMs
}

// testNodeConnectivity covers the connectivity columns of the node registry
// (ADR 0022): they round-trip through PutNode and change through SetNodeConnectivity.
func testNodeConnectivity(t *testing.T, s store.State) {
	ctx := context.Background()
	node := store.Node{
		ID:                    nodeIDC,
		Role:                  store.NodeRoleVoter,
		Healthy:               true,
		HealthChangedMs:       100,
		RegisteredMs:          100,
		UpdatedMs:             100,
		ConnectivityImpaired:  true,
		ConnectivityReason:    "reference",
		ConnectivityChangedMs: 150,
	}
	if err := update(t, s, func(ctx context.Context, tx store.StateTx) error { return tx.PutNode(ctx, node) }); err != nil {
		t.Fatal(err)
	}
	get := func(id string) store.Node {
		t.Helper()
		var got store.Node
		if err := update(t, s, func(ctx context.Context, tx store.StateTx) error {
			var err error
			got, err = tx.GetNode(ctx, id)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := get(nodeIDC); !nodeFields(got, node) {
		t.Errorf("connectivity did not round-trip: got %+v, want %+v", got, node)
	}
	list, err := s.ListNodes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || !nodeFields(list[0], node) {
		t.Errorf("ListNodes = %+v, want the connectivity of %+v", list, node)
	}

	set := func(impaired bool, reason string, atMs int64) error {
		return update(t, s, func(ctx context.Context, tx store.StateTx) error {
			return tx.SetNodeConnectivity(ctx, nodeIDC, impaired, reason, atMs)
		})
	}
	if err := set(true, "deviation", 400); err != nil {
		t.Fatal(err)
	}
	got := get(nodeIDC)
	if !got.ConnectivityImpaired || got.ConnectivityReason != "deviation" || got.ConnectivityChangedMs != 400 || got.UpdatedMs != 400 {
		t.Errorf("after SetNodeConnectivity: %+v", got)
	}
	if !got.Healthy || got.HealthChangedMs != 100 {
		t.Errorf("SetNodeConnectivity changed the health: %+v", got)
	}
	if err := set(false, "", 500); err != nil {
		t.Fatal(err)
	}
	got = get(nodeIDC)
	if got.ConnectivityImpaired || got.ConnectivityReason != "" || got.ConnectivityChangedMs != 500 {
		t.Errorf("after recovery: %+v", got)
	}
	if err := set(true, "reference", 600); err != nil {
		t.Fatal(err)
	}
	if err := update(t, s, func(ctx context.Context, tx store.StateTx) error {
		return tx.SetNodeConnectivity(ctx, nodeIDX, true, "reference", 700)
	}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("SetNodeConnectivity unknown node: err = %v, want ErrNotFound", err)
	}
}

func testNodes(t *testing.T, s store.State) {
	ctx := context.Background()
	put := func(n store.Node) error {
		return update(t, s, func(ctx context.Context, tx store.StateTx) error { return tx.PutNode(ctx, n) })
	}
	nodeB := store.Node{
		ID:                nodeIDB,
		Name:              "Berlin",
		Role:              store.NodeRoleVoter,
		Capabilities:      []string{"icmp", "http"},
		Labels:            map[string]string{"env": "prod", "az": "1"},
		Region:            "eu",
		Version:           "1.2.0",
		MaxCommandVersion: 2,
		Healthy:           true,
		HealthChangedMs:   100,
		RegisteredMs:      100,
		UpdatedMs:         100,
	}
	nodeA := store.Node{
		ID:              nodeIDA,
		Name:            "Amsterdam",
		Role:            store.NodeRoleProbe,
		HealthChangedMs: 200,
		RegisteredMs:    200,
		UpdatedMs:       200,
	}
	if err := put(nodeB); err != nil {
		t.Fatal(err)
	}
	if err := put(nodeA); err != nil {
		t.Fatal(err)
	}
	if err := put(store.Node{Name: "no id", Role: store.NodeRoleVoter}); err == nil {
		t.Error("node without ID accepted")
	}

	// Capabilities come back sorted; missing capabilities and labels come
	// back as empty values, never nil.
	wantB := nodeB
	wantB.Capabilities = []string{"http", "icmp"}
	wantA := nodeA
	wantA.Capabilities = []string{}
	wantA.Labels = map[string]string{}

	list, err := s.ListNodes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []store.Node{wantA, wantB}
	if len(list) != len(want) {
		t.Fatalf("nodes = %+v, want %d entries", list, len(want))
	}
	for i := range want {
		if !nodeFields(list[i], want[i]) {
			t.Errorf("node %d = %+v, want %+v", i, list[i], want[i])
		}
		if list[i].Capabilities == nil || list[i].Labels == nil {
			t.Errorf("node %d has nil capabilities or labels: %+v", i, list[i])
		}
	}

	var got store.Node
	if err := update(t, s, func(ctx context.Context, tx store.StateTx) error {
		var err error
		got, err = tx.GetNode(ctx, nodeIDB)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !nodeFields(got, wantB) {
		t.Errorf("GetNode = %+v, want %+v", got, wantB)
	}

	// A put replaces the entry as a whole.
	replaced := nodeB
	replaced.Version = "1.3.0"
	replaced.Capabilities = nil
	replaced.Labels = nil
	replaced.Healthy = false
	replaced.HealthChangedMs = 300
	replaced.UpdatedMs = 300
	if err := put(replaced); err != nil {
		t.Fatal(err)
	}
	err = update(t, s, func(ctx context.Context, tx store.StateTx) error {
		var err error
		got, err = tx.GetNode(ctx, nodeIDB)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	wantReplaced := replaced
	wantReplaced.Capabilities = []string{}
	wantReplaced.Labels = map[string]string{}
	if !nodeFields(got, wantReplaced) {
		t.Errorf("replaced node = %+v, want %+v", got, wantReplaced)
	}

	// Unknown IDs are not found on read, but not an error on delete.
	err = update(t, s, func(ctx context.Context, tx store.StateTx) error {
		_, err := tx.GetNode(ctx, nodeIDX)
		return err
	})
	if !errors.Is(err, store.ErrNotFound) {
		t.Errorf("GetNode unknown: err = %v, want ErrNotFound", err)
	}
	if err := update(t, s, func(ctx context.Context, tx store.StateTx) error {
		return tx.DeleteNode(ctx, nodeIDA)
	}); err != nil {
		t.Fatal(err)
	}
	if err := update(t, s, func(ctx context.Context, tx store.StateTx) error {
		return tx.DeleteNode(ctx, nodeIDX)
	}); err != nil {
		t.Errorf("delete unknown node: %v", err)
	}
	list, err = s.ListNodes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].ID != nodeIDB || list[0].Version != "1.3.0" {
		t.Errorf("nodes after delete = %+v, want only node-b at 1.3.0", list)
	}
}

func testRevokedCerts(t *testing.T, s store.State) {
	ctx := context.Background()
	put := func(c store.RevokedCert) error {
		return update(t, s, func(ctx context.Context, tx store.StateTx) error { return tx.PutRevokedCert(ctx, c) })
	}
	if err := put(store.RevokedCert{Serial: "b2", NodeID: "n2", RevokedMs: 200, NotAfterMs: 3000}); err != nil {
		t.Fatal(err)
	}
	if err := put(store.RevokedCert{Serial: "a1", NodeID: "n1", RevokedMs: 100, NotAfterMs: 1000}); err != nil {
		t.Fatal(err)
	}
	// A repeated revocation changes nothing.
	if err := put(store.RevokedCert{Serial: "a1", NodeID: "other", RevokedMs: 150, NotAfterMs: 9000}); err != nil {
		t.Fatalf("repeated revocation: %v", err)
	}
	if err := put(store.RevokedCert{Serial: "c3"}); err == nil {
		t.Error("incomplete revocation accepted")
	}

	list, err := s.ListRevokedCerts(ctx)
	if err != nil || len(list) != 2 {
		t.Fatalf("revoked = %+v, %v", list, err)
	}
	if list[0] != (store.RevokedCert{Serial: "a1", NodeID: "n1", RevokedMs: 100, NotAfterMs: 1000}) {
		t.Errorf("a1 = %+v", list[0])
	}
	if list[1].Serial != "b2" {
		t.Errorf("second = %+v, want b2", list[1])
	}

	// Pruning removes entries of certificates that expired before the cut-off.
	if err := update(t, s, func(ctx context.Context, tx store.StateTx) error { return tx.PruneRevokedCerts(ctx, 2000) }); err != nil {
		t.Fatalf(errFmtPrune, err)
	}
	list, err = s.ListRevokedCerts(ctx)
	if err != nil || len(list) != 1 || list[0].Serial != "b2" {
		t.Errorf("after prune = %+v, %v", list, err)
	}
}

// testPurgeTenant purges tenant A in small batches until nothing is left, and
// checks that B keeps its data and that the purge markers are kept (ADR 0029).
func testPurgeTenant(t *testing.T, m store.Metrics) {
	ctx := context.Background()
	seedPurgeTenantData(ctx, t, m)

	if _, err := m.PurgeTenant(ctx, tenantA, 0); err == nil {
		t.Error(errFmtBatchSizeZeroAccepted)
	}
	batches := runPurgeTenantLoop(ctx, t, m, tenantA, 4)
	if batches < 2 {
		t.Errorf("purge finished in %d batches, want several", batches)
	}

	if page, _ := m.ListHeartbeats(ctx, tenantA, store.HeartbeatQuery{MonitorID: "m1", ToMs: 1 << 62}); len(page.Items) != 0 {
		t.Errorf("heartbeats of A left = %d", len(page.Items))
	}
	if got, _ := m.ListRollups(ctx, tenantA, store.RollupQuery{MonitorID: "m1", AllNodes: true, BucketMs: store.BucketHour, ToMs: 1 << 62}); len(got) != 0 {
		t.Errorf("rollups of A left = %+v", got)
	}
	if page, _ := m.ListHeartbeats(ctx, tenantB, store.HeartbeatQuery{MonitorID: "m1", ToMs: 1 << 62}); len(page.Items) != 10 {
		t.Errorf("heartbeats of B = %d, want 10", len(page.Items))
	}
	if got, _ := m.ListRollups(ctx, tenantB, store.RollupQuery{MonitorID: "m1", AllNodes: true, BucketMs: store.BucketHour, ToMs: 1 << 62}); len(got) != 1 {
		t.Errorf("rollups of B = %+v, want 1", got)
	}
	if alerts, _ := m.ListUnreportedDegradedAlerts(ctx, 10); len(alerts) != 1 || alerts[0].TenantID != tenantB {
		t.Errorf("degraded alerts = %+v, want only B's", alerts)
	}

	assertPurgeTenantMarkers(ctx, t, m)
}

func seedPurgeTenantData(ctx context.Context, t *testing.T, m store.Metrics) {
	t.Helper()
	insert(t, m, heartbeats(tenantA, "m1", "n1", 1, 25, 0))
	insert(t, m, heartbeats(tenantB, "m1", "n2", 1, 10, 0)) // own node: heartbeats are unique by node, incarnation and seq
	if err := m.PutRollups(ctx, []store.Rollup{
		hourRollup(tenantA, "m1", "n1", 0, 10), hourRollup(tenantA, "m1", "n1", 3_600_000, 20), hourRollup(tenantA, "m1", "", 0, 30),
		hourRollup(tenantB, "m1", "n1", 0, 40),
	}, nil); err != nil {
		t.Fatal(err)
	}
	if err := m.CompactHeartbeats(ctx, []store.LatencyMinute{
		{TenantID: tenantA, MonitorID: "m1", NodeID: "n1", MinuteMs: 0, Min: 1, Max: 2, Avg: 1.5, P95: 2, OKCount: 2},
		{TenantID: tenantA, MonitorID: "m1", NodeID: "n1", MinuteMs: 60_000, Min: 1, Max: 2, Avg: 1.5, P95: 2, OKCount: 2},
		{TenantID: tenantB, MonitorID: "m1", NodeID: "n1", MinuteMs: 0, Min: 1, Max: 2, Avg: 1.5, P95: 2, OKCount: 2},
	}, nil); err != nil {
		t.Fatal(err)
	}
	for i, at := range []int64{1, 2} {
		if _, err := m.InsertDegradedAlert(ctx, store.DegradedAlert{TenantID: tenantA, MonitorID: "m1", ChannelID: "c", Status: "DOWN",
			SinceMs: at, SentMs: at, Outcome: "sent", Reachable: 1, Total: 3}); err != nil {
			t.Fatalf("degraded alert %d: %v", i, err)
		}
	}
	if _, err := m.InsertDegradedAlert(ctx, store.DegradedAlert{TenantID: tenantB, MonitorID: "m1", ChannelID: "c", Status: "DOWN",
		SinceMs: 1, SentMs: 1, Outcome: "sent", Reachable: 1, Total: 3}); err != nil {
		t.Fatal(err)
	}
}

func runPurgeTenantLoop(ctx context.Context, t *testing.T, m store.Metrics, tenantID string, batchSize int) int {
	t.Helper()
	batches := 0
	for {
		n, err := m.PurgeTenant(ctx, tenantID, batchSize)
		if err != nil {
			t.Fatalf("purge: %v", err)
		}
		if n == 0 {
			break
		}
		if batches++; batches > 1000 {
			t.Fatal("purge does not finish")
		}
	}
	return batches
}

func assertPurgeTenantMarkers(ctx context.Context, t *testing.T, m store.Metrics) {
	t.Helper()
	if purged, err := m.PurgedTenants(ctx); err != nil || len(purged) != 0 {
		t.Fatalf("purged before marking = %v, %v", purged, err)
	}
	if err := m.MarkTenantPurged(ctx, tenantB, 5); err != nil {
		t.Fatal(err)
	}
	if err := m.MarkTenantPurged(ctx, tenantA, 6); err != nil {
		t.Fatal(err)
	}
	if err := m.MarkTenantPurged(ctx, tenantA, 7); err != nil {
		t.Fatalf("repeated mark: %v", err)
	}
	if purged, err := m.PurgedTenants(ctx); err != nil || len(purged) != 2 || purged[0] != tenantA || purged[1] != tenantB {
		t.Errorf("PurgedTenants = %v, %v; want [tenant-a tenant-b]", purged, err)
	}
	if err := m.MarkTenantPurged(ctx, "", 1); err == nil {
		t.Error("empty tenant ID accepted")
	}
}
