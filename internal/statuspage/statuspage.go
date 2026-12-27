// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

// Package statuspage builds the public status pages of tenants (ADR 0046). It
// is security code: its output leaves the cluster without sign-in. The only
// thing it returns is gen.PublicStatusPage, so nothing of a monitor or tenant
// becomes public unless that type has a field for it.
package statuspage

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/joinsider/pulsequorum/internal/api/gen"
	"github.com/joinsider/pulsequorum/internal/store"
	"github.com/joinsider/pulsequorum/internal/uptime"
)

const (
	// CacheFor is how long a built page is served, by this node and by HTTP caches.
	CacheFor = 30 * time.Second
	// errorFor keeps a failure, so that waiting requests do not repeat it one by one.
	errorFor = time.Second
	// buildTimeout bounds one build. It does not depend on the request that
	// started it: other visitors wait for the same result.
	buildTimeout = 10 * time.Second
	// days is the number of day bars and the age limit of incidents.
	days = 90
	// maxIncidents bounds the incidents of one entry and of the whole page.
	maxIncidents = 200
	// maxSlots bounds the cache; expired slots are dropped when it is reached.
	maxSlots = 1000
	// downShare is the share of down time from which a day counts as down
	// rather than degraded, as in the uptime bar of the web interface.
	downShare = 0.05
)

// Service builds and caches public pages.
type Service struct {
	State   store.State
	Metrics store.Metrics
	// Stale reports whether this node lags behind the cluster; nil = never.
	Stale func() bool
	// Now is the clock; nil = time.Now.
	Now func() time.Time

	mu    sync.Mutex
	slots map[string]*slot
}

// Rendered is a page in every form it is served in.
type Rendered struct {
	Page gen.PublicStatusPage
	HTML []byte
	// GzipHTML is HTML compressed with gzip.
	GzipHTML []byte
}

// slot holds the newest build of one page. Its mutex is held while building, so
// concurrent requests compute the page once.
type slot struct {
	mu       sync.Mutex
	revision uint64
	expires  time.Time
	out      *Rendered
	err      error
}

// Get returns the published page with the slug. Unknown and unpublished pages
// and pages of suspended or deleted tenants are all store.ErrNotFound, so a
// visitor cannot tell them apart. The check runs on every request, before the
// cache: unpublishing takes effect at once on this node.
func (s *Service) Get(ctx context.Context, slug string) (*Rendered, error) {
	p, err := s.State.GetStatusPageBySlug(ctx, slug)
	if err != nil {
		return nil, err
	}
	if !p.Published {
		return nil, store.ErrNotFound
	}
	t, err := s.State.GetTenant(ctx, p.TenantID)
	if err != nil {
		return nil, err
	}
	if t.Suspended {
		return nil, store.ErrNotFound
	}

	sl := s.slot(p)
	sl.mu.Lock()
	defer sl.mu.Unlock()
	now := s.now()
	if sl.revision == p.Revision && now.Before(sl.expires) {
		return sl.out, sl.err
	}
	buildCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), buildTimeout)
	defer cancel()
	sl.out, sl.err = s.render(buildCtx, p, now)
	sl.revision, sl.expires = p.Revision, now.Add(CacheFor)
	if sl.err != nil {
		sl.expires = now.Add(errorFor)
	}
	return sl.out, sl.err
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Service) slot(p store.StatusPage) *slot {
	key := p.TenantID + "/" + p.ID
	s.mu.Lock()
	defer s.mu.Unlock()
	if sl, ok := s.slots[key]; ok {
		return sl
	}
	if s.slots == nil || len(s.slots) >= maxSlots {
		// Dropping a slot in use costs at most a second build of that page.
		s.slots = map[string]*slot{}
	}
	sl := &slot{}
	s.slots[key] = sl
	return sl
}

func (s *Service) render(ctx context.Context, p store.StatusPage, now time.Time) (*Rendered, error) {
	page, err := s.build(ctx, p, now)
	if err != nil {
		return nil, fmt.Errorf("build status page %s: %w", p.ID, err)
	}
	html, zipped, err := renderHTML(page)
	if err != nil {
		return nil, fmt.Errorf("render status page %s: %w", p.ID, err)
	}
	return &Rendered{Page: page, HTML: html, GzipHTML: zipped}, nil
}

// build maps the stored page to its public form. Every lookup names the tenant
// of the page, so a monitor ID of another tenant finds nothing.
func (s *Service) build(ctx context.Context, p store.StatusPage, now time.Time) (gen.PublicStatusPage, error) {
	loc, err := time.LoadLocation(p.Timezone)
	if err != nil {
		return gen.PublicStatusPage{}, fmt.Errorf("time zone: %w", err)
	}
	monitors, err := s.monitors(ctx, p)
	if err != nil {
		return gen.PublicStatusPage{}, err
	}
	list := make([]store.Monitor, 0, len(monitors))
	for _, m := range monitors {
		list = append(list, m)
	}
	svc := uptime.Service{State: s.State, Metrics: s.Metrics}
	stats, err := svc.ConsensusLocalDays(ctx, p.TenantID, list, loc, days, now)
	if err != nil {
		return gen.PublicStatusPage{}, err
	}

	b := pageBuilder{s: s, page: p, loc: loc, now: now, monitors: monitors, stats: stats,
		incidents: map[string][]store.Incident{}}
	b.out = gen.PublicStatusPage{
		Title: p.Title, Language: gen.PublicStatusPageLanguage(p.Language), Timezone: p.Timezone,
		Status: gen.PublicUnknown, Stale: s.Stale != nil && s.Stale(), UpdatedAt: now.UTC(),
		Groups: []gen.PublicStatusGroup{}, Incidents: []gen.PublicStatusIncident{},
	}
	if p.Description != "" {
		b.out.Description = &p.Description
	}
	for _, g := range p.Groups {
		group, ok, err := b.group(ctx, g)
		if err != nil {
			return gen.PublicStatusPage{}, err
		}
		if !ok {
			continue
		}
		b.out.Status = worse(b.out.Status, group.Status)
		b.out.Groups = append(b.out.Groups, group)
	}
	slices.SortStableFunc(b.out.Incidents, func(a, b gen.PublicStatusIncident) int { return b.StartedAt.Compare(a.StartedAt) })
	b.out.Incidents = b.out.Incidents[:min(len(b.out.Incidents), maxIncidents)]
	return b.out, nil
}

// pageBuilder collects the parts of one public page while build maps its groups.
type pageBuilder struct {
	s         *Service
	page      store.StatusPage
	loc       *time.Location
	now       time.Time
	monitors  map[string]store.Monitor
	stats     map[string]uptime.LocalDays
	incidents map[string][]store.Incident // by monitor ID, read once per page
	out       gen.PublicStatusPage
}

// group maps one group of the page. ok is false when none of its entries names
// an existing monitor, and the group is then left out.
func (b *pageBuilder) group(ctx context.Context, g store.StatusPageGroup) (group gen.PublicStatusGroup, ok bool, err error) {
	group = gen.PublicStatusGroup{Name: g.Name, Status: gen.PublicUnknown, Entries: []gen.PublicStatusEntry{}}
	for _, e := range g.Entries {
		m, found := b.monitors[e.MonitorID]
		if !found {
			continue // deleted since the page was saved
		}
		entry := publicEntry(e.Name, m.State, b.stats[m.ID], b.loc)
		group.Status = worse(group.Status, entry.Status)
		group.Entries = append(group.Entries, entry)
		if err := b.addIncidents(ctx, e.Name, m.ID); err != nil {
			return gen.PublicStatusGroup{}, false, err
		}
	}
	return group, len(group.Entries) > 0, nil
}

// addIncidents appends the incidents of a monitor to the page under the name
// of the entry that shows it.
func (b *pageBuilder) addIncidents(ctx context.Context, name, monitorID string) error {
	if _, ok := b.incidents[monitorID]; !ok {
		list, err := b.s.incidents(ctx, b.page.TenantID, monitorID, b.now)
		if err != nil {
			return err
		}
		b.incidents[monitorID] = list
	}
	for _, in := range b.incidents[monitorID] {
		b.out.Incidents = append(b.out.Incidents, publicIncident(name, in))
	}
	return nil
}

// monitors returns the existing monitors of the page by ID.
func (s *Service) monitors(ctx context.Context, p store.StatusPage) (map[string]store.Monitor, error) {
	out := map[string]store.Monitor{}
	for _, g := range p.Groups {
		for _, e := range g.Entries {
			if _, ok := out[e.MonitorID]; ok {
				continue
			}
			m, err := s.State.GetMonitor(ctx, p.TenantID, e.MonitorID)
			if errors.Is(err, store.ErrNotFound) {
				continue
			}
			if err != nil {
				return nil, err
			}
			out[m.ID] = m
		}
	}
	return out, nil
}

func (s *Service) incidents(ctx context.Context, tenantID, monitorID string, now time.Time) ([]store.Incident, error) {
	page, err := s.State.ListIncidents(ctx, tenantID, store.IncidentQuery{
		MonitorID: monitorID, FromMs: now.AddDate(0, 0, -days).UnixMilli(), Limit: maxIncidents,
	})
	return page.Items, err
}

func publicIncident(name string, in store.Incident) gen.PublicStatusIncident {
	out := gen.PublicStatusIncident{Name: name, StartedAt: time.UnixMilli(in.StartedMs).UTC()}
	if in.ResolvedMs > 0 {
		resolved := time.UnixMilli(in.ResolvedMs).UTC()
		out.ResolvedAt = &resolved
	}
	return out
}

func publicEntry(name string, st store.MonitorState, u uptime.LocalDays, loc *time.Location) gen.PublicStatusEntry {
	out := gen.PublicStatusEntry{
		Name: name, Status: publicStatus(st.Status),
		Uptime24h: percent(u.Last24h), Uptime7d: percent(u.Last7d), Uptime30d: percent(u.Last30d),
		Days: make([]gen.PublicStatusDay, 0, len(u.Days)),
	}
	// While operational or unknown the start is not public: it would show a
	// failure that is not confirmed yet, or when a monitor was paused.
	if (out.Status == gen.PublicDown || out.Status == gen.PublicDegraded || out.Status == gen.PublicMaintenance) && st.SinceMs > 0 {
		since := time.UnixMilli(st.SinceMs).UTC()
		out.Since = &since
	}
	for _, d := range u.Days {
		y, mo, day := time.UnixMilli(d.StartMs).In(loc).Date()
		out.Days = append(out.Days, gen.PublicStatusDay{
			Date:   openapi_types.Date{Time: time.Date(y, mo, day, 0, 0, 0, 0, time.UTC)},
			Status: dayStatus(d), Uptime: percent(d),
		})
	}
	return out
}

// publicStatus maps a monitor status to the public one (ADR 0046, point 3).
// PENDING is operational because the failure is not confirmed yet. Statuses
// this binary does not know are unknown, never operational.
func publicStatus(s store.MonitorStatus) gen.PublicStatus {
	switch s {
	case store.StatusUp, store.StatusPending:
		return gen.PublicOperational
	case store.StatusDegraded, store.StatusPartial:
		return gen.PublicDegraded
	case store.StatusDown:
		return gen.PublicDown
	case store.StatusMaintenance:
		return gen.PublicMaintenance
	}
	return gen.PublicUnknown
}

// severity orders the statuses for the summary of a group and of the page.
// Unknown is lowest: a paused monitor must not hide what the others report.
var severity = map[gen.PublicStatus]int{
	gen.PublicUnknown: 0, gen.PublicOperational: 1, gen.PublicMaintenance: 2, gen.PublicDegraded: 3, gen.PublicDown: 4,
}

func worse(a, b gen.PublicStatus) gen.PublicStatus {
	if severity[b] > severity[a] {
		return b
	}
	return a
}

func dayStatus(r store.Rollup) gen.PublicStatus {
	known := r.UpMs + r.DownMs + r.MaintMs
	switch {
	case known <= 0:
		return gen.PublicUnknown
	case r.DownMs > 0 && float64(r.DownMs) >= downShare*float64(known+r.UnknownMs):
		return gen.PublicDown
	case r.DownMs > 0:
		return gen.PublicDegraded
	case r.MaintMs > 0 && r.UpMs == 0:
		return gen.PublicMaintenance
	}
	return gen.PublicOperational
}

func percent(r store.Rollup) *float64 {
	if v, ok := uptime.Percent(r); ok {
		return &v
	}
	return nil
}
