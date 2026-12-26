// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package statuspage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	_ "time/tzdata" // zone rules for the tests, independent of the host

	"github.com/joinsider/pulsequorum/internal/api/gen"
	"github.com/joinsider/pulsequorum/internal/store"
	"github.com/joinsider/pulsequorum/internal/store/sqlite"
	"github.com/joinsider/pulsequorum/internal/store/sqlite/sqlitetest"
	"github.com/joinsider/pulsequorum/internal/uptime"
)

// rollupWatermark is the name of the watermark of the last rolled-up hour in
// the uptime job (uptime wmHour). The tests write it as the job would.
const rollupWatermark = "rollup_hour"

// errInjected is the failure that countingMetrics returns on request.
var errInjected = errors.New("injected metrics failure")

// fixedNow is the clock of the tests, a summer day in the middle of an hour.
var fixedNow = time.Date(2026, time.June, 20, 12, 10, 0, 0, time.UTC)

// fakeClock is a clock that only moves when a test moves it. It is safe for
// the concurrent requests of a test.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// countingMetrics counts the reads that build a page and fails the next ones
// on request. Every other method is the store's.
type countingMetrics struct {
	store.Metrics
	reads atomic.Int64

	mu       sync.Mutex
	failures int
}

func (m *countingMetrics) ListRollupsBatch(ctx context.Context, tenantID string, q store.RollupBatchQuery) ([]store.Rollup, error) {
	m.reads.Add(1)
	m.mu.Lock()
	fail := m.failures > 0
	if fail {
		m.failures--
	}
	m.mu.Unlock()
	if fail {
		return nil, errInjected
	}
	return m.Metrics.ListRollupsBatch(ctx, tenantID, q)
}

// world is a service over fresh stores with a fixed clock.
type world struct {
	t       *testing.T
	ctx     context.Context
	state   *sqlite.StateStore
	metrics *countingMetrics
	clock   *fakeClock
	svc     *Service
	stale   atomic.Bool
}

func newWorld(t *testing.T) *world {
	t.Helper()
	ctx := context.Background()
	state := sqlitetest.OpenState(t, t.TempDir())
	t.Cleanup(func() { _ = state.Close() })
	metrics, err := sqlite.OpenMetrics(ctx, t.TempDir(), sqlite.MetricsOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = metrics.Close() })

	w := &world{t: t, ctx: ctx, state: state, metrics: &countingMetrics{Metrics: metrics}, clock: &fakeClock{t: fixedNow}}
	w.svc = &Service{State: state, Metrics: w.metrics, Now: w.clock.Now, Stale: w.stale.Load}
	return w
}

func (w *world) update(fn func(tx store.StateTx) error) {
	w.t.Helper()
	if err := w.state.Update(w.ctx, fn); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) tenant(id string, suspended bool) {
	w.t.Helper()
	w.update(func(tx store.StateTx) error {
		return tx.PutTenant(w.ctx, store.Tenant{ID: id, Name: "Name of " + id, Plan: "default", Suspended: suspended})
	})
}

// monitor creates a monitor that is UP since created, and whose history starts then.
func (w *world) monitor(tenantID, id, name string, created time.Time) store.Monitor {
	w.t.Helper()
	ms := created.UnixMilli()
	m := store.Monitor{TenantID: tenantID, ID: id, Name: name, Type: "http", Config: json.RawMessage(`{"url":"https://example.invalid/"}`),
		IntervalSeconds: 60, TimeoutSeconds: 10, RecoveryThreshold: 1, Assignment: store.Assignment{Mode: "all"},
		ConsensusPolicy: "majority", CreatedMs: ms, UpdatedMs: ms}
	w.update(func(tx store.StateTx) error {
		if err := tx.PutMonitor(w.ctx, m, 0); err != nil {
			return err
		}
		return tx.PutMonitorState(w.ctx, tenantID, id, store.MonitorState{Status: store.StatusUp, Confirmed: true, SinceMs: ms})
	})
	return m
}

// setStatus changes the status of a monitor since the given time.
func (w *world) setStatus(tenantID, monitorID string, s store.MonitorStatus, since time.Time) {
	w.t.Helper()
	w.update(func(tx store.StateTx) error {
		return tx.PutMonitorState(w.ctx, tenantID, monitorID, store.MonitorState{Status: s, Confirmed: true, SinceMs: since.UnixMilli()})
	})
}

// rollUp stores the hourly rollups of m from its creation up to the last
// rolled-up hour, as the uptime job does. value gives up, down and maintenance
// time of an hour; nil means that every hour is up.
func (w *world) rollUp(m store.Monitor, value func(hourStart int64) (up, down, maint int64)) {
	w.t.Helper()
	const hour = int64(time.Hour / time.Millisecond)
	now := fixedNow.UnixMilli()
	wm := now/hour*hour - 2*hour
	var rs []store.Rollup
	for h := m.CreatedMs / hour * hour; h < wm; h += hour {
		up, down, maint := hour, int64(0), int64(0)
		if value != nil {
			up, down, maint = value(h)
		}
		rs = append(rs, store.Rollup{TenantID: m.TenantID, MonitorID: m.ID, BucketMs: hour, StartMs: h,
			UpMs: up, DownMs: down, MaintMs: maint, UnknownMs: hour - up - down - maint})
	}
	if err := w.metrics.PutRollups(w.ctx, rs, map[string]int64{rollupWatermark: wm}); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) openIncident(tenantID, monitorID, id string, started time.Time, cause string) {
	w.t.Helper()
	w.update(func(tx store.StateTx) error {
		return tx.OpenIncident(w.ctx, store.Incident{TenantID: tenantID, ID: id, MonitorID: monitorID,
			StartedMs: started.UnixMilli(), Cause: cause, ErrorClass: "timeout", AffectedNodes: []string{"node-1"}, Confirmed: true})
	})
}

func (w *world) resolveIncident(tenantID, monitorID string, at time.Time) {
	w.t.Helper()
	w.update(func(tx store.StateTx) error {
		return tx.ResolveIncident(w.ctx, tenantID, monitorID, at.UnixMilli())
	})
}

// putPage stores the page. It creates it, or replaces it at its stored revision.
func (w *world) putPage(p store.StatusPage) {
	w.t.Helper()
	now := w.clock.Now().UnixMilli()
	p.CreatedMs, p.UpdatedMs = now, now
	var expected uint64
	if prev, err := w.state.GetStatusPage(w.ctx, p.TenantID, p.ID); err == nil {
		expected = prev.Revision
		p.CreatedMs = prev.CreatedMs
	} else if !errors.Is(err, store.ErrNotFound) {
		w.t.Fatal(err)
	}
	// A saved page keeps its published flag, which the store sets separately.
	w.update(func(tx store.StateTx) error {
		if err := tx.PutStatusPage(w.ctx, p, expected); err != nil {
			return err
		}
		cur, err := tx.GetStatusPage(w.ctx, p.TenantID, p.ID)
		if err != nil {
			return err
		}
		if cur.Published == p.Published {
			return nil
		}
		return tx.SetStatusPagePublished(w.ctx, p.TenantID, p.ID, p.Published, now, cur.Revision)
	})
}

// page returns a published Europe/Berlin page with the given groups.
func page(tenantID, id, slug string, groups ...store.StatusPageGroup) store.StatusPage {
	return store.StatusPage{TenantID: tenantID, ID: id, Slug: slug, Title: "Status " + slug, Language: "en",
		Timezone: "Europe/Berlin", Published: true, Groups: groups}
}

func group(name string, entries ...store.StatusPageEntry) store.StatusPageGroup {
	return store.StatusPageGroup{Name: name, Entries: entries}
}

func entry(monitorID, name string) store.StatusPageEntry {
	return store.StatusPageEntry{MonitorID: monitorID, Name: name}
}

func (w *world) get(slug string) (*Rendered, error) {
	return w.svc.Get(w.ctx, slug)
}

// mustGet returns the rendered page or fails the test.
func (w *world) mustGet(slug string) *Rendered {
	w.t.Helper()
	out, err := w.get(slug)
	if err != nil {
		w.t.Fatalf("Get(%q) = %v", slug, err)
	}
	return out
}

// TestGetHidesUnavailablePages: unknown, unpublished and suspended pages are
// all not found, and unpublishing or suspending applies at once although the
// page was built and cached before.
func TestGetHidesUnavailablePages(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		// setup prepares the world and returns the slug to request.
		setup func(w *world) string
	}{
		{"unknown slug", func(*world) string { return "nothing-here" }},
		{"never published", func(w *world) string {
			w.tenant("t1", false)
			p := page("t1", "p1", "draft-page")
			p.Published = false
			w.putPage(p)
			return "draft-page"
		}},
		{"suspended tenant", func(w *world) string {
			w.tenant("t1", false)
			w.monitor("t1", "m1", "API", fixedNow.Add(-100*24*time.Hour).Truncate(time.Hour))
			w.putPage(page("t1", "p1", "suspended-page", group("G", entry("m1", "API"))))
			w.mustGet("suspended-page")
			w.tenant("t1", true)
			return "suspended-page"
		}},
		{"unpublished after caching", func(w *world) string {
			w.tenant("t1", false)
			w.monitor("t1", "m1", "API", fixedNow.Add(-100*24*time.Hour).Truncate(time.Hour))
			w.putPage(page("t1", "p1", "cached-page", group("G", entry("m1", "API"))))
			w.mustGet("cached-page")
			p := page("t1", "p1", "cached-page", group("G", entry("m1", "API")))
			p.Published = false
			w.putPage(p)
			return "cached-page"
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			slug := tt.setup(w)
			_, err := w.get(slug)
			if !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("Get = %v, want store.ErrNotFound", err)
			}
		})
	}
}

// TestTenantBoundary: a page row with the monitor ID of another tenant shows
// neither an entry for it nor any of its incidents.
func TestTenantBoundary(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	created := fixedNow.Add(-100 * 24 * time.Hour).Truncate(time.Hour)
	w.tenant("t1", false)
	w.tenant("t2", false)
	own := w.monitor("t1", "own", "Own service", created)
	foreign := w.monitor("t2", "foreign", "Foreign service", created)
	w.rollUp(own, nil)
	w.rollUp(foreign, nil)
	w.setStatus("t2", foreign.ID, store.StatusDown, fixedNow.Add(-time.Hour))
	w.openIncident("t2", foreign.ID, "inc-foreign", fixedNow.Add(-2*time.Hour), "foreign cause")

	// Written directly to the store, as a page row of an older or buggy writer could be.
	w.putPage(page("t1", "p1", "boundary", group("Mixed", entry(foreign.ID, "Stolen name"), entry(own.ID, "Own"))))
	out := w.mustGet("boundary")
	if got := out.Page.Groups; len(got) != 1 || len(got[0].Entries) != 1 || got[0].Entries[0].Name != "Own" {
		t.Fatalf("groups = %+v, want only the own entry", got)
	}
	if len(out.Page.Incidents) != 0 {
		t.Errorf("incidents = %+v, want none of the foreign monitor", out.Page.Incidents)
	}
	if out.Page.Status != gen.PublicOperational {
		t.Errorf("status = %s, want operational: the foreign entry must not count", out.Page.Status)
	}

	w.putPage(page("t1", "p1", "boundary", group("Only foreign", entry(foreign.ID, "Stolen name"))))
	out = w.mustGet("boundary")
	if len(out.Page.Groups) != 0 || len(out.Page.Incidents) != 0 || out.Page.Status != gen.PublicUnknown {
		t.Errorf("page = %+v, want no groups, no incidents, unknown", out.Page)
	}
	for _, leak := range []string{"Stolen name", "Foreign service", "foreign cause"} {
		if strings.Contains(string(out.HTML), leak) {
			t.Errorf("HTML contains %q of another tenant", leak)
		}
	}
}

// TestDeletedMonitorAndEmptyGroup: the entry of a deleted monitor vanishes, a
// group without remaining entries vanishes too, and a page without entries
// has the status unknown.
func TestDeletedMonitorAndEmptyGroup(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	created := fixedNow.Add(-100 * 24 * time.Hour).Truncate(time.Hour)
	w.tenant("t1", false)
	kept := w.monitor("t1", "kept", "Kept", created)
	gone := w.monitor("t1", "gone", "Gone", created)
	w.rollUp(kept, nil)
	w.rollUp(gone, nil)
	w.putPage(page("t1", "p1", "shrinking",
		group("Alpha", entry(gone.ID, "Gone entry"), entry(kept.ID, "Kept entry")),
		group("Beta", entry(gone.ID, "Only gone"))))
	if out := w.mustGet("shrinking"); len(out.Page.Groups) != 2 {
		t.Fatalf("groups = %d, want 2 before the deletion", len(out.Page.Groups))
	}

	// Deleting a monitor does not change the page revision, so the entry stays
	// in the cached build for up to CacheFor (ADR 0046, point 6).
	w.update(func(tx store.StateTx) error { return tx.DeleteMonitor(w.ctx, "t1", "gone") })
	w.clock.Add(CacheFor)
	out := w.mustGet("shrinking")
	if len(out.Page.Groups) != 1 || out.Page.Groups[0].Name != "Alpha" ||
		len(out.Page.Groups[0].Entries) != 1 || out.Page.Groups[0].Entries[0].Name != "Kept entry" {
		t.Errorf("groups = %+v, want only Alpha with Kept entry", out.Page.Groups)
	}
	if strings.Contains(string(out.HTML), "Gone entry") || strings.Contains(string(out.HTML), "Only gone") {
		t.Error("HTML still shows the entries of the deleted monitor")
	}

	w.update(func(tx store.StateTx) error { return tx.DeleteMonitor(w.ctx, "t1", "kept") })
	w.clock.Add(CacheFor)
	out = w.mustGet("shrinking")
	if len(out.Page.Groups) != 0 || out.Page.Status != gen.PublicUnknown {
		t.Errorf("page without entries = %+v, want no groups and status unknown", out.Page)
	}
}

// fieldPaths lists the key paths of a decoded JSON value. Array elements are
// written as [], so that the paths do not depend on the number of elements.
func fieldPaths(v any, prefix string, out map[string]bool) {
	switch x := v.(type) {
	case map[string]any:
		for k, vv := range x {
			p := k
			if prefix != "" {
				p = prefix + "." + k
			}
			out[p] = true
			fieldPaths(vv, p, out)
		}
	case []any:
		for _, el := range x {
			fieldPaths(el, prefix+"[]", out)
		}
	}
}

// publicFields is the complete list of JSON keys of a public status page
// (ADR 0046, point 3 and 4). A new key makes tenant data public and needs a
// decision in ADR 0046 before it is added here.
var publicFields = []string{
	"description",
	"groups",
	"groups[].entries",
	"groups[].entries[].days",
	"groups[].entries[].days[].date",
	"groups[].entries[].days[].status",
	"groups[].entries[].days[].uptime",
	"groups[].entries[].name",
	"groups[].entries[].since",
	"groups[].entries[].status",
	"groups[].entries[].uptime24h",
	"groups[].entries[].uptime30d",
	"groups[].entries[].uptime7d",
	"groups[].name",
	"groups[].status",
	"incidents",
	"incidents[].name",
	"incidents[].resolvedAt",
	"incidents[].startedAt",
	"language",
	"stale",
	"status",
	"timezone",
	"title",
	"updatedAt",
}

// TestPublicFieldsAreFixed marshals a page that uses every optional field and
// compares its key paths with publicFields. A new key makes tenant data public
// and needs a decision (ADR 0046) before it is added to the list.
func TestPublicFieldsAreFixed(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	created := fixedNow.Add(-100 * 24 * time.Hour).Truncate(time.Hour)
	w.tenant("t1", false)
	up := w.monitor("t1", "up", "Website", created)
	down := w.monitor("t1", "down", "API", created)
	w.rollUp(up, nil)
	w.rollUp(down, func(h int64) (int64, int64, int64) {
		if h%7 == 0 {
			return 40 * 60_000, 20 * 60_000, 0
		}
		return int64(time.Hour / time.Millisecond), 0, 0
	})
	w.setStatus("t1", down.ID, store.StatusDown, fixedNow.Add(-40*time.Minute))
	w.openIncident("t1", down.ID, "inc-recent", fixedNow.Add(-40*time.Minute), "recent cause")
	w.resolveIncident("t1", down.ID, fixedNow.Add(-30*time.Minute))
	w.openIncident("t1", down.ID, "inc-old", fixedNow.Add(-40*24*time.Hour), "old cause")
	w.resolveIncident("t1", down.ID, fixedNow.Add(-40*24*time.Hour+time.Hour))
	w.openIncident("t1", down.ID, "inc-current", fixedNow.Add(-40*time.Minute), "current cause")
	p := page("t1", "p1", "fields", group("Core", entry(up.ID, "Website"), entry(down.ID, "API")))
	p.Description = "A description"
	w.putPage(p)

	out := w.mustGet("fields")
	raw, err := json.Marshal(out.Page)
	if err != nil {
		t.Fatal(err)
	}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	fieldPaths(decoded, "", got)
	var paths []string
	for k := range got {
		paths = append(paths, k)
	}
	slices.Sort(paths)
	if !slices.Equal(paths, publicFields) {
		t.Errorf("public JSON keys changed (ADR 0046):\n got: %v\nwant: %v", paths, publicFields)
	}
}

// TestNoInternalDataLeaks: the internal name, target, description, tag, cause,
// error class, node, monitor ID, page ID, and tenant ID and name never reach
// the JSON or the HTML.
func TestNoInternalDataLeaks(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	created := fixedNow.Add(-100 * 24 * time.Hour).Truncate(time.Hour)
	w.tenant("tenant-leak-7731", false)
	m := store.Monitor{TenantID: "tenant-leak-7731", ID: "mon-leak-7731", Name: "internal-leak-7731", Description: "desc-leak-7731",
		Type: "http", Config: json.RawMessage(`{"url":"https://leak-7731.internal.example/health"}`), Tags: []string{"tag-leak-7731"},
		IntervalSeconds: 60, TimeoutSeconds: 10, RecoveryThreshold: 1, Assignment: store.Assignment{Mode: "all"},
		ConsensusPolicy: "majority", CreatedMs: created.UnixMilli(), UpdatedMs: created.UnixMilli()}
	w.update(func(tx store.StateTx) error {
		if err := tx.PutMonitor(w.ctx, m, 0); err != nil {
			return err
		}
		return tx.PutMonitorState(w.ctx, m.TenantID, m.ID, store.MonitorState{Status: store.StatusDown, Confirmed: true, SinceMs: fixedNow.Add(-time.Hour).UnixMilli()})
	})
	w.rollUp(m, nil)
	w.update(func(tx store.StateTx) error {
		return tx.OpenIncident(w.ctx, store.Incident{TenantID: m.TenantID, ID: "inc-leak-2", MonitorID: "mon-leak-7731",
			StartedMs: fixedNow.Add(-2 * time.Hour).UnixMilli(), Cause: "cause-leak-7731", ErrorClass: "class-leak-7731",
			AffectedNodes: []string{"node-leak-7731"}, Confirmed: true})
	})
	w.putPage(page(m.TenantID, "page-leak-7731", "leak-public", group("Public group", entry(m.ID, "Public API"))))

	out := w.mustGet("leak-public")
	raw, err := json.Marshal(out.Page)
	if err != nil {
		t.Fatal(err)
	}
	secrets := []string{"internal-leak-7731", "desc-leak-7731", "leak-7731.internal", "tag-leak-7731", "cause-leak-7731",
		"class-leak-7731", "node-leak-7731", "mon-leak-7731", "page-leak-7731", "tenant-leak-7731"}
	for _, s := range secrets {
		if strings.Contains(string(raw), s) {
			t.Errorf("JSON contains %q", s)
		}
		if strings.Contains(string(out.HTML), s) {
			t.Errorf("HTML contains %q", s)
		}
	}
	if !strings.Contains(string(out.HTML), "Public API") {
		t.Error("HTML lacks the public name of the entry")
	}
}

// TestPublicStatusMapping covers every monitor status and an unknown one.
// Only down, degraded and maintenance show the start of the status.
func TestPublicStatusMapping(t *testing.T) {
	t.Parallel()
	since := fixedNow.Add(-90 * time.Minute).UnixMilli()
	tests := []struct {
		status store.MonitorStatus
		want   gen.PublicStatus
		since  bool
	}{
		{store.StatusUp, gen.PublicOperational, false},
		{store.StatusPending, gen.PublicOperational, false},
		{store.StatusDegraded, gen.PublicDegraded, true},
		{store.StatusPartial, gen.PublicDegraded, true},
		{store.StatusDown, gen.PublicDown, true},
		{store.StatusMaintenance, gen.PublicMaintenance, true},
		{store.StatusPaused, gen.PublicUnknown, false},
		{store.StatusUnknown, gen.PublicUnknown, false},
		{store.MonitorStatus("SOMETHING_NEW"), gen.PublicUnknown, false},
		{store.MonitorStatus(""), gen.PublicUnknown, false},
	}
	for _, tt := range tests {
		t.Run(string(tt.status), func(t *testing.T) {
			t.Parallel()
			got := publicEntry("e", store.MonitorState{Status: tt.status, SinceMs: since}, uptime.LocalDays{}, time.UTC)
			if got.Status != tt.want {
				t.Errorf("status = %s, want %s", got.Status, tt.want)
			}
			if (got.Since != nil) != tt.since {
				t.Errorf("since present = %v, want %v", got.Since != nil, tt.since)
			}
			if tt.since && !got.Since.Equal(time.UnixMilli(since)) {
				t.Errorf("since = %v, want %v", got.Since, time.UnixMilli(since))
			}
		})
	}
	// Without a start time there is nothing to show, whatever the status.
	if got := publicEntry("e", store.MonitorState{Status: store.StatusDown}, uptime.LocalDays{}, time.UTC); got.Since != nil {
		t.Errorf("since without SinceMs = %v", got.Since)
	}
}

// TestWorse covers the order of the statuses. Unknown is the lowest, so a
// paused monitor does not hide the others.
func TestWorse(t *testing.T) {
	t.Parallel()
	tests := []struct {
		a, b, want gen.PublicStatus
	}{
		{gen.PublicUnknown, gen.PublicUnknown, gen.PublicUnknown},
		{gen.PublicUnknown, gen.PublicOperational, gen.PublicOperational},
		{gen.PublicOperational, gen.PublicUnknown, gen.PublicOperational},
		{gen.PublicOperational, gen.PublicMaintenance, gen.PublicMaintenance},
		{gen.PublicMaintenance, gen.PublicDegraded, gen.PublicDegraded},
		{gen.PublicDegraded, gen.PublicDown, gen.PublicDown},
		{gen.PublicDown, gen.PublicUnknown, gen.PublicDown},
		{gen.PublicDown, gen.PublicDegraded, gen.PublicDown},
	}
	for _, tt := range tests {
		if got := worse(tt.a, tt.b); got != tt.want {
			t.Errorf("worse(%s, %s) = %s, want %s", tt.a, tt.b, got, tt.want)
		}
	}
}

// TestGroupAndPageSeverity runs the summary of groups and of the page through
// Get. The status of the page is the worst group, the status of a group the
// worst entry.
func TestGroupAndPageSeverity(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		groups [][]store.MonitorStatus // statuses of the entries, per group
		group  []gen.PublicStatus      // expected status per group
		page   gen.PublicStatus
	}{
		{"paused does not hide up", [][]store.MonitorStatus{{store.StatusUp}, {store.StatusPaused}},
			[]gen.PublicStatus{gen.PublicOperational, gen.PublicUnknown}, gen.PublicOperational},
		{"down wins", [][]store.MonitorStatus{{store.StatusDown}, {store.StatusUp}},
			[]gen.PublicStatus{gen.PublicDown, gen.PublicOperational}, gen.PublicDown},
		{"only paused is unknown", [][]store.MonitorStatus{{store.StatusPaused}},
			[]gen.PublicStatus{gen.PublicUnknown}, gen.PublicUnknown},
		{"degraded beats maintenance", [][]store.MonitorStatus{{store.StatusDegraded, store.StatusUp}, {store.StatusMaintenance}},
			[]gen.PublicStatus{gen.PublicDegraded, gen.PublicMaintenance}, gen.PublicDegraded},
		{"maintenance beats up", [][]store.MonitorStatus{{store.StatusMaintenance}, {store.StatusUp}},
			[]gen.PublicStatus{gen.PublicMaintenance, gen.PublicOperational}, gen.PublicMaintenance},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			w.tenant("t1", false)
			created := fixedNow.Add(-100 * 24 * time.Hour).Truncate(time.Hour)
			var groups []store.StatusPageGroup
			for gi, statuses := range tt.groups {
				var entries []store.StatusPageEntry
				for ei, s := range statuses {
					id := fmt.Sprintf("m-%d-%d", gi, ei)
					m := w.monitor("t1", id, id, created)
					w.rollUp(m, nil)
					w.setStatus("t1", id, s, fixedNow.Add(-time.Hour))
					entries = append(entries, entry(id, id))
				}
				groups = append(groups, group(fmt.Sprintf("G%d", gi), entries...))
			}
			w.putPage(page("t1", "p1", "severity", groups...))
			out := w.mustGet("severity")
			if len(out.Page.Groups) != len(tt.group) {
				t.Fatalf("groups = %d, want %d", len(out.Page.Groups), len(tt.group))
			}
			for i, want := range tt.group {
				if got := out.Page.Groups[i].Status; got != want {
					t.Errorf("group %d status = %s, want %s", i, got, want)
				}
			}
			if out.Page.Status != tt.page {
				t.Errorf("page status = %s, want %s", out.Page.Status, tt.page)
			}
		})
	}
}

// TestDayStatus covers the bar of one day. A day is down from 5 percent of
// its time, and unknown time counts in the share as well.
func TestDayStatus(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		r    store.Rollup
		want gen.PublicStatus
	}{
		{"no time at all", store.Rollup{}, gen.PublicUnknown},
		{"only unknown time", store.Rollup{UnknownMs: 100}, gen.PublicUnknown},
		{"up", store.Rollup{UpMs: 100}, gen.PublicOperational},
		{"maintenance only", store.Rollup{MaintMs: 100}, gen.PublicMaintenance},
		{"maintenance and up", store.Rollup{UpMs: 90, MaintMs: 10}, gen.PublicOperational},
		{"4 percent", store.Rollup{UpMs: 9600, DownMs: 400}, gen.PublicDegraded},
		{"exactly 5 percent", store.Rollup{UpMs: 95, DownMs: 5}, gen.PublicDown},
		{"just above 5 percent", store.Rollup{UpMs: 94, DownMs: 6}, gen.PublicDown},
		{"unknown counts in the share", store.Rollup{UpMs: 95, DownMs: 5, UnknownMs: 100}, gen.PublicDegraded},
		{"all down", store.Rollup{DownMs: 5}, gen.PublicDown},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := dayStatus(tt.r); got != tt.want {
				t.Errorf("dayStatus = %s, want %s", got, tt.want)
			}
		})
	}
}

// TestCacheBuildsOncePerInterval: a second Get within 30 s reads no metrics,
// and the first Get after 30 s does.
func TestCacheBuildsOncePerInterval(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.tenant("t1", false)
	m := w.monitor("t1", "m1", "API", fixedNow.Add(-100*24*time.Hour).Truncate(time.Hour))
	w.rollUp(m, nil)
	w.putPage(page("t1", "p1", "cache", group("G", entry(m.ID, "API"))))

	w.mustGet("cache")
	if n := w.metrics.reads.Load(); n != 1 {
		t.Fatalf("reads after first Get = %d, want 1", n)
	}
	w.mustGet("cache")
	w.clock.Add(CacheFor - time.Second)
	w.mustGet("cache")
	if n := w.metrics.reads.Load(); n != 1 {
		t.Errorf("reads within %s = %d, want 1", CacheFor, n)
	}
	w.clock.Add(time.Second)
	w.mustGet("cache")
	if n := w.metrics.reads.Load(); n != 2 {
		t.Errorf("reads after %s = %d, want 2", CacheFor, n)
	}
}

// TestCacheRebuildsOnNewRevision: a saved page is served at once, without
// waiting for the cache to expire.
func TestCacheRebuildsOnNewRevision(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.tenant("t1", false)
	m := w.monitor("t1", "m1", "API", fixedNow.Add(-100*24*time.Hour).Truncate(time.Hour))
	w.rollUp(m, nil)
	w.putPage(page("t1", "p1", "rev", group("G", entry(m.ID, "API"))))
	if out := w.mustGet("rev"); out.Page.Groups[0].Entries[0].Name != "API" {
		t.Fatalf("first name = %q", out.Page.Groups[0].Entries[0].Name)
	}

	w.putPage(page("t1", "p1", "rev", group("G", entry(m.ID, "Renamed"))))
	out := w.mustGet("rev")
	if n := w.metrics.reads.Load(); n != 2 {
		t.Errorf("reads = %d, want 2 (one build per revision)", n)
	}
	if got := out.Page.Groups[0].Entries[0].Name; got != "Renamed" {
		t.Errorf("name after save = %q, want Renamed", got)
	}
}

// TestCacheBuildsConcurrentRequestsOnce: 20 requests at the same time build the page once.
func TestCacheBuildsConcurrentRequestsOnce(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.tenant("t1", false)
	m := w.monitor("t1", "m1", "API", fixedNow.Add(-100*24*time.Hour).Truncate(time.Hour))
	w.rollUp(m, nil)
	w.putPage(page("t1", "p1", "burst", group("G", entry(m.ID, "API"))))

	const n = 20
	var wg sync.WaitGroup
	start := make(chan struct{})
	errs := make(chan error, n)
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := w.get("burst")
			errs <- err
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("concurrent Get: %v", err)
		}
	}
	if got := w.metrics.reads.Load(); got != 1 {
		t.Errorf("reads = %d, want 1 for %d concurrent requests", got, n)
	}
}

// TestCacheKeepsErrorForOneSecond: a failed build is served as the failure
// for one second, then tried again.
func TestCacheKeepsErrorForOneSecond(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.tenant("t1", false)
	m := w.monitor("t1", "m1", "API", fixedNow.Add(-100*24*time.Hour).Truncate(time.Hour))
	w.rollUp(m, nil)
	w.putPage(page("t1", "p1", "flaky", group("G", entry(m.ID, "API"))))

	w.metrics.mu.Lock()
	w.metrics.failures = 1
	w.metrics.mu.Unlock()
	if _, err := w.get("flaky"); !errors.Is(err, errInjected) {
		t.Fatalf("first Get = %v, want the injected failure", err)
	}
	w.clock.Add(time.Second - time.Millisecond)
	if _, err := w.get("flaky"); !errors.Is(err, errInjected) {
		t.Fatalf("Get within 1 s = %v, want the kept failure", err)
	}
	if n := w.metrics.reads.Load(); n != 1 {
		t.Fatalf("reads within 1 s = %d, want 1", n)
	}
	w.clock.Add(time.Millisecond)
	out, err := w.get("flaky")
	if err != nil {
		t.Fatalf("Get after 1 s = %v, want a retried build", err)
	}
	if n := w.metrics.reads.Load(); n != 2 || len(out.Page.Groups) != 1 {
		t.Errorf("reads = %d, groups = %d; want 2 reads and the page", n, len(out.Page.Groups))
	}
}

// TestStalePageHasNoVerdict: a node that lost contact with the cluster shows
// the unknown verdict and the stale note, and no list of current problems.
func TestStalePageHasNoVerdict(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.tenant("t1", false)
	m := w.monitor("t1", "m1", "API", fixedNow.Add(-100*24*time.Hour).Truncate(time.Hour))
	w.rollUp(m, nil)
	w.setStatus("t1", m.ID, store.StatusDown, fixedNow.Add(-time.Hour))
	w.putPage(page("t1", "p1", "stale", group("G", entry(m.ID, "Broken API"))))

	w.stale.Store(true)
	out := w.mustGet("stale")
	if !out.Page.Stale || out.Page.Status != gen.PublicDown {
		t.Fatalf("stale = %v, status = %s; want stale and the stored status", out.Page.Stale, out.Page.Status)
	}
	html := string(out.HTML)
	if !strings.Contains(html, "The current status is unknown") {
		t.Error("HTML lacks the unknown verdict")
	}
	if !strings.Contains(html, "No new measurements are arriving") {
		t.Error("HTML lacks the stale note")
	}
	if strings.Contains(html, `class="now"`) {
		t.Error("HTML lists current problems of a stale page")
	}
}

// TestEntryShowsStatusAndDays is a smoke check of the end-to-end path: an
// entry with a stored week of hours has 90 day bars and uptime values.
func TestEntryShowsStatusAndDays(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.tenant("t1", false)
	m := w.monitor("t1", "m1", "API", fixedNow.Add(-100*24*time.Hour).Truncate(time.Hour))
	w.rollUp(m, nil)
	w.putPage(page("t1", "p1", "days", group("G", entry(m.ID, "API"))))
	e := w.mustGet("days").Page.Groups[0].Entries[0]
	if len(e.Days) != days {
		t.Errorf("days = %d, want %d", len(e.Days), days)
	}
	if e.Uptime24h == nil || *e.Uptime24h != 100 || e.Uptime30d == nil {
		t.Errorf("uptime24h = %v, uptime30d = %v; want 100", e.Uptime24h, e.Uptime30d)
	}
}

// TestDayDatesAreCalendarDays: the day bars carry the calendar date in the
// zone of the page, without a time.
func TestDayDatesAreCalendarDays(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.tenant("t1", false)
	m := w.monitor("t1", "m1", "API", fixedNow.Add(-100*24*time.Hour).Truncate(time.Hour))
	w.rollUp(m, nil)
	w.putPage(page("t1", "p1", "dates", group("G", entry(m.ID, "API"))))
	raw, err := json.Marshal(w.mustGet("dates").Page)
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Groups []struct {
			Entries []struct {
				Days []struct {
					Date string `json:"date"`
				} `json:"days"`
			} `json:"entries"`
		} `json:"groups"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	days := v.Groups[0].Entries[0].Days
	if last := days[len(days)-1].Date; last != "2026-06-20" {
		t.Errorf("last date = %q, want 2026-06-20 (Berlin day of the fixed clock)", last)
	}
}

// failingState is a store.State whose tenant, monitor and incident reads can
// fail on request. Every other method is the store's.
type failingState struct {
	store.State
	tenant, monitor, incidents bool
}

func (f failingState) GetTenant(ctx context.Context, id string) (store.Tenant, error) {
	if f.tenant {
		return store.Tenant{}, errInjected
	}
	return f.State.GetTenant(ctx, id)
}

func (f failingState) GetMonitor(ctx context.Context, tenantID, id string) (store.Monitor, error) {
	if f.monitor {
		return store.Monitor{}, errInjected
	}
	return f.State.GetMonitor(ctx, tenantID, id)
}

func (f failingState) ListIncidents(ctx context.Context, tenantID string, q store.IncidentQuery) (store.IncidentPage, error) {
	if f.incidents {
		return store.IncidentPage{}, errInjected
	}
	return f.State.ListIncidents(ctx, tenantID, q)
}

// TestBuildReadFailuresAreReturned: a failing read or an invalid time zone
// stops the build with its error, and Get returns the tenant read error.
func TestBuildReadFailuresAreReturned(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.tenant("t1", false)
	m := w.monitor("t1", "m1", "API", fixedNow.Add(-100*24*time.Hour).Truncate(time.Hour))
	w.rollUp(m, nil)
	w.putPage(page("t1", "p1", "reads", group("G", entry(m.ID, "API"))))
	stored, err := w.state.GetStatusPage(w.ctx, "t1", "p1")
	if err != nil {
		t.Fatal(err)
	}

	for name, state := range map[string]failingState{
		"monitor":   {State: w.state, monitor: true},
		"incidents": {State: w.state, incidents: true},
	} {
		svc := &Service{State: state, Metrics: w.metrics, Now: w.clock.Now}
		if _, err := svc.build(w.ctx, stored, fixedNow); !errors.Is(err, errInjected) {
			t.Errorf("%s: build = %v, want the injected failure", name, err)
		}
	}
	svc := &Service{State: failingState{State: w.state, tenant: true}, Metrics: w.metrics, Now: w.clock.Now}
	if _, err := svc.Get(w.ctx, "reads"); !errors.Is(err, errInjected) {
		t.Errorf("Get with failing tenant read = %v, want the injected failure", err)
	}

	svc = &Service{State: w.state, Metrics: w.metrics, Now: w.clock.Now}
	bad := stored
	bad.Timezone = "Mars/Base"
	if _, err := svc.build(w.ctx, bad, fixedNow); err == nil {
		t.Error("build with unknown time zone succeeded")
	}
}

// TestServiceWithoutClockUsesWallClock: a nil Now makes the service read the
// wall clock; the page is still served.
func TestServiceWithoutClockUsesWallClock(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.tenant("t1", false)
	m := w.monitor("t1", "m1", "API", fixedNow.Add(-100*24*time.Hour).Truncate(time.Hour))
	w.rollUp(m, nil)
	w.putPage(page("t1", "p1", "clock", group("G", entry(m.ID, "API"))))

	svc := &Service{State: w.state, Metrics: w.metrics}
	out, err := svc.Get(w.ctx, "clock")
	if err != nil {
		t.Fatalf("Get = %v", err)
	}
	if len(out.Page.Groups) != 1 {
		t.Errorf("groups = %d, want 1", len(out.Page.Groups))
	}
}
