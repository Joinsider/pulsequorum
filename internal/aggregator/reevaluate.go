// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package aggregator

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/joinsider/pulsequorum/internal/store"
)

// reevaluateNamespace seeds the incident IDs of Reevaluate (see incidentID).
var reevaluateNamespace = uuid.MustParse("0b8f3c52-9d1e-4f6a-8c27-5e4d1a9b3f60")

// Change is one status change found by Reevaluate (FA-UPT-07, ADR 0024).
type Change struct {
	SinceMs int64
	Status  store.MonitorStatus
	// Incident is set for a change to DOWN.
	Incident *store.Incident
	// Reporters are the sorted, unique IDs of the nodes that reported in the
	// deciding slot.
	Reporters []string
}

type reevaluateInput struct {
	w           *watch
	m           store.Monitor
	from        store.MonitorStatus
	fromMs      int64
	toMs        int64
	hbs         []store.Heartbeat
	responsible []string
}

// Reevaluate replays the slots of m whose start lies in [fromMs, toMs) with the
// rules of the live evaluation (consensus policy, retries, recovery threshold,
// slot window k-1 and k, responsible nodes), starting from the status from with
// empty streaks. hbs are the stored heartbeats of m in the window read by
// ReevaluateGap; heartbeats of other monitors or tenants are ignored.
//
// Slots inside a maintenance window (maintenance may be nil) reset the streaks
// and are skipped, as in the live evaluation; the first slot after such a window
// starts from PENDING, as the maintenance controller sets it when the window
// ends. PAUSED and MAINTENANCE are never produced. The result holds the changes
// in slot order. A non-positive interval yields none.
//
// Incident IDs are derived from the monitor and the start of the DOWN episode,
// so the same input gives the same result (see incidentID).
func Reevaluate(m store.Monitor, from store.MonitorStatus, fromMs, toMs int64, hbs []store.Heartbeat, responsible []string, maintenance func(at time.Time) bool) []Change {
	w := &watch{}
	w.configure(m, time.Second, defaultReportDelay)
	return reevaluateWatch(context.Background(), reevaluateInput{
		w: w, m: m, from: from, fromMs: fromMs, toMs: toMs, hbs: hbs, responsible: responsible,
	})(maintenance)
}

func reevaluateWatch(ctx context.Context, in reevaluateInput) func(func(at time.Time) bool) []Change {
	return func(maintenance func(at time.Time) bool) []Change {
		return runReevaluate(ctx, in, maintenance)
	}
}

func runReevaluate(ctx context.Context, in reevaluateInput, maintenance func(at time.Time) bool) []Change {
	if in.w.intervalMs <= 0 || in.toMs <= in.fromMs {
		return nil
	}
	ids := sortedUniqueIDs(in.responsible)
	filtered := filterAndSortHeartbeats(in.m, in.hbs)
	in.w.hbs = make(map[slotKey]store.Heartbeat)
	in.w.ready = false

	t := &tracker{status: in.from}
	lastEmitted := in.from
	hiIdx := 0
	var out []Change
	afterMaintenance := false
	for k := firstSlotAtOrAfter(in.w, in.fromMs); in.w.start(k) < in.toMs && ctx.Err() == nil; k++ {
		hiIdx = advanceWindow(in.w, k, filtered, hiIdx)
		if maintenance != nil && maintenance(time.UnixMilli(in.w.start(k))) {
			t.resetStreaks()
			afterMaintenance = true
			continue
		}
		if afterMaintenance {
			// The controller moved the monitor from MAINTENANCE to PENDING.
			t.status = store.StatusPending
			afterMaintenance = false
		}
		if c, ok := evaluateSlot(in.w, t, in.m, k, in.w.start(k), ids); ok && c.Status != lastEmitted {
			out = append(out, c)
			lastEmitted = c.Status
		}
	}
	return out
}

func advanceWindow(w *watch, k int64, filtered []store.Heartbeat, hiIdx int) int {
	w.next = k
	winLo, winHi := w.start(k-1), w.start(k+1)
	for hiIdx < len(filtered) && filtered[hiIdx].TsMs < winHi {
		hb := filtered[hiIdx]
		hiIdx++
		if hb.TsMs >= winLo {
			w.add(hb)
		}
	}
	w.prune()
	return hiIdx
}

func sortedUniqueIDs(responsible []string) []string {
	ids := slices.Clone(responsible)
	slices.Sort(ids)
	return slices.Compact(ids)
}

func filterAndSortHeartbeats(m store.Monitor, hbs []store.Heartbeat) []store.Heartbeat {
	out := make([]store.Heartbeat, 0, len(hbs))
	for _, hb := range hbs {
		if hb.TenantID == m.TenantID && hb.MonitorID == m.ID {
			out = append(out, hb)
		}
	}
	slices.SortFunc(out, func(a, b store.Heartbeat) int {
		switch {
		case a.TsMs != b.TsMs:
			if a.TsMs < b.TsMs {
				return -1
			}
			return 1
		case a.Seq < b.Seq:
			return -1
		case a.Seq > b.Seq:
			return 1
		default:
			return 0
		}
	})
	return out
}

func firstSlotAtOrAfter(w *watch, fromMs int64) int64 {
	k := w.slotOf(fromMs)
	if w.start(k) < fromMs {
		k++
	}
	return k
}

func evaluateSlot(w *watch, t *tracker, m store.Monitor, k, startMs int64, ids []string) (Change, bool) {
	reports := w.reporters(k, ids)
	to, since, change := decide(t, m, startMs, reports)
	if !change {
		return Change{}, false
	}
	t.status = to
	c := Change{SinceMs: since, Status: to, Reporters: nodeIDs(reports)}
	if to == store.StatusDown {
		c.Incident = incidentOf(incidentID(m, since), reports)
	}
	return c, true
}

// incidentID returns the ID of the incident that starts at sinceMs for m. It
// is a version 5 UUID over tenant, monitor and start, so a replay that finds
// the same episode again proposes the same ID.
func incidentID(m store.Monitor, sinceMs int64) string {
	return uuid.NewSHA1(reevaluateNamespace, fmt.Appendf(nil, "%s\x00%s\x00%d", m.TenantID, m.ID, sinceMs)).String()
}

// ReevaluateGap loads the heartbeats that the slots of m in [fromMs, toMs) need
// and replays them with Reevaluate. It is for the leader job that corrects the
// history after a quorum returned (FA-UPT-07). It reads the registry and the
// heartbeats but changes no aggregator state, so it may run next to Run.
func (a *Aggregator) ReevaluateGap(ctx context.Context, m store.Monitor, from store.MonitorStatus, fromMs, toMs int64) ([]Change, error) {
	var registry []store.Node
	if a.opts.Registry != nil {
		nodes, err := a.opts.Registry(ctx)
		if err != nil {
			return nil, fmt.Errorf("read node registry: %w", err)
		}
		registry = nodes
	}
	w := &watch{}
	w.configure(m, a.opts.Unit, a.opts.ReportDelay)
	if w.intervalMs <= 0 || toMs <= fromMs {
		return nil, nil
	}
	// The slots need one interval before fromMs and one after the last slot
	// start, and the rules look back lookback slots.
	lo := fromMs - w.lookback()*w.intervalMs
	collapsed := make(map[slotKey]store.Heartbeat)
	if err := a.streamHeartbeats(ctx, m.TenantID, m.ID, lo, toMs+w.intervalMs, func(hb store.Heartbeat) {
		if hb.TenantID != m.TenantID || hb.MonitorID != m.ID || !countable(hb.Status) {
			return
		}
		hb.Details = nil
		key := slotKey{nodeID: hb.NodeID, slot: w.slotOf(hb.TsMs)}
		if cur, ok := collapsed[key]; !ok || newerThan(hb, cur) {
			collapsed[key] = hb
		}
	}); err != nil {
		return nil, fmt.Errorf("load heartbeats: %w", err)
	}
	hbs := make([]store.Heartbeat, 0, len(collapsed))
	for _, hb := range collapsed {
		hbs = append(hbs, hb)
	}
	var maintenance func(at time.Time) bool
	if a.opts.Maintenance != nil {
		maintenance = func(at time.Time) bool { return a.opts.Maintenance(m, at) }
	}
	return reevaluateWatch(ctx, reevaluateInput{
		w: w, m: m, from: from, fromMs: fromMs, toMs: toMs, hbs: hbs, responsible: a.responsible(m, registry),
	})(maintenance), nil
}
