// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package aggregator

import (
	"slices"
	"time"

	"github.com/joinsider/pulsequorum/internal/store"
)

// deviationWindow is how far back the deviation statistics reach (ADR 0022).
const deviationWindow = 5 * time.Minute

const (
	maxDeviationEvents          = 100_000
	maxDeviationEventsPerTenant = 25_000
)

// DeviationStats counts the check slots in which the leader compared one node
// with its peers (ADR 0022).
type DeviationStats struct {
	// Slots is the number of slots in which the node reported and at least one
	// other node reported UP or DEGRADED for the same monitor.
	Slots int
	// Down is the number of those slots in which the node reported DOWN.
	Down int
	// MultiTenant is true when at least two tenants contributed slots for the
	// node in the window. OtherSlots and OtherDown exclude the single tenant
	// with the worst DOWN share so one tenant cannot exclude a healthy voter
	// for everyone else (audit #28, #87).
	MultiTenant bool
	OtherSlots  int
	OtherDown   int
}

// deviationKey identifies one node's slot of one monitor. A slot is evaluated
// more than once after a superseded status change, so the key keeps it counted once.
type deviationKey struct {
	tenantID, monitorID, nodeID string
	slot                        int64
}

// deviationEvent is one counted slot of one node.
type deviationEvent struct {
	startMs  int64
	tenantID string
	nodeID   string
	down     bool
}

// isMultiTenantLocked reports whether watches currently span at least two
// distinct tenants. It must be called with a.mu held.
func (a *Aggregator) isMultiTenantLocked() bool {
	var first string
	for k := range a.watches {
		if first == "" {
			first = k.tenantID
		} else if k.tenantID != first {
			return true
		}
	}
	return false
}

// recordDeviation counts the slot k of w for every node that reported in it,
// whether or not the node is responsible any more: an excluded node keeps its
// statistics, so that its return can be seen (ADR 0022). It runs under a.mu.
func (a *Aggregator) recordDeviation(w *watch, k int64, reports []store.Heartbeat, startMs int64) {
	if len(reports) < 2 {
		return
	}
	nowMs := a.opts.Now().UnixMilli()
	multiTenant := a.isMultiTenantLocked()
	if a.deviationTenantCounts == nil {
		a.deviationTenantCounts = map[string]int{}
	}
	for _, r := range reports {
		a.recordOneDeviationLocked(w, k, reports, r, startMs, nowMs, multiTenant)
	}
	a.maybePruneDeviationLocked(nowMs)
}

func (a *Aggregator) recordOneDeviationLocked(w *watch, k int64, reports []store.Heartbeat, r store.Heartbeat, startMs, nowMs int64, multiTenant bool) {
	if !hasOtherHealthyReport(reports, r.NodeID) {
		return
	}
	key := deviationKey{w.m.TenantID, w.m.ID, r.NodeID, k}
	if _, ok := a.deviationSeen[key]; ok {
		return
	}
	if a.deviationCapReachedLocked(w.m.TenantID, multiTenant) {
		a.maybePruneDeviationLocked(nowMs)
		if a.deviationCapReachedLocked(w.m.TenantID, multiTenant) {
			return
		}
	}
	a.deviationSeen[key] = startMs
	a.deviations = append(a.deviations, deviationEvent{
		startMs:  startMs,
		tenantID: w.m.TenantID,
		nodeID:   r.NodeID,
		down:     r.Status == store.CheckDown,
	})
	a.deviationTenantCounts[w.m.TenantID]++
}

func hasOtherHealthyReport(reports []store.Heartbeat, nodeID string) bool {
	return slices.ContainsFunc(reports, func(o store.Heartbeat) bool {
		return o.NodeID != nodeID && (o.Status == store.CheckUp || o.Status == store.CheckDegraded)
	})
}

func (a *Aggregator) deviationCapReachedLocked(tenantID string, multiTenant bool) bool {
	return len(a.deviations) >= maxDeviationEvents || (multiTenant && a.deviationTenantCounts[tenantID] >= maxDeviationEventsPerTenant)
}

func (a *Aggregator) maybePruneDeviationLocked(nowMs int64) {
	if a.lastDeviationPruneMs == 0 || nowMs-a.lastDeviationPruneMs >= time.Second.Milliseconds() {
		a.pruneDeviation(nowMs - deviationWindow.Milliseconds())
		a.lastDeviationPruneMs = nowMs
	}
}

// pruneDeviation forgets the slots that start before limitMs.
func (a *Aggregator) pruneDeviation(limitMs int64) {
	kept := a.deviations[:0]
	clear(a.deviationTenantCounts)
	if a.deviationTenantCounts == nil {
		a.deviationTenantCounts = map[string]int{}
	}
	for _, ev := range a.deviations {
		if ev.startMs >= limitMs {
			kept = append(kept, ev)
			a.deviationTenantCounts[ev.tenantID]++
		}
	}
	a.deviations = kept
	for key, startMs := range a.deviationSeen {
		if startMs < limitMs {
			delete(a.deviationSeen, key)
		}
	}
}

type deviationTenantCount struct {
	slots int
	down  int
}

// Deviation returns the deviation statistics of every node for the slots that
// start at or after sinceMs (ADR 0022). Only the leader counts; a node that
// has no counted slot is absent from the map. sinceMs may reach back at most
// deviationWindow.
func (a *Aggregator) Deviation(sinceMs int64) map[string]DeviationStats {
	a.mu.Lock()
	defer a.mu.Unlock()
	out, byNodeTenant := a.tallyDeviationsLocked(sinceMs)
	clusterMultiTenant := a.isMultiTenantLocked()
	for nodeID, tenants := range byNodeTenant {
		out[nodeID] = summarizeNodeDeviation(out[nodeID], tenants, clusterMultiTenant)
	}
	return out
}

func (a *Aggregator) tallyDeviationsLocked(sinceMs int64) (map[string]DeviationStats, map[string]map[string]deviationTenantCount) {
	out := map[string]DeviationStats{}
	byNodeTenant := map[string]map[string]deviationTenantCount{}
	for _, ev := range a.deviations {
		if ev.startMs < sinceMs {
			continue
		}
		s := out[ev.nodeID]
		s.Slots++
		if ev.down {
			s.Down++
		}
		out[ev.nodeID] = s

		tenants := byNodeTenant[ev.nodeID]
		if tenants == nil {
			tenants = map[string]deviationTenantCount{}
			byNodeTenant[ev.nodeID] = tenants
		}
		tc := tenants[ev.tenantID]
		tc.slots++
		if ev.down {
			tc.down++
		}
		tenants[ev.tenantID] = tc
	}
	return out, byNodeTenant
}

func summarizeNodeDeviation(s DeviationStats, tenants map[string]deviationTenantCount, clusterMultiTenant bool) DeviationStats {
	if len(tenants) < 2 {
		if clusterMultiTenant {
			s.MultiTenant = true
			s.OtherSlots = 0
			s.OtherDown = 0
		}
		return s
	}
	worst := worstDeviationTenant(tenants)
	s.MultiTenant = true
	s.OtherSlots = s.Slots - worst.slots
	s.OtherDown = s.Down - worst.down
	return s
}

func worstDeviationTenant(tenants map[string]deviationTenantCount) deviationTenantCount {
	var worstID string
	var worst deviationTenantCount
	var worstRatio float64
	first := true
	for tid, tc := range tenants {
		if first || worseTenant(tid, tc, worstID, worst, worstRatio) {
			worstID, worst, worstRatio, first = tid, tc, float64(tc.down)/float64(tc.slots), false
		}
	}
	return worst
}

func worseTenant(tid string, tc deviationTenantCount, worstID string, worst deviationTenantCount, worstRatio float64) bool {
	ratio := float64(tc.down) / float64(tc.slots)
	if ratio != worstRatio {
		return ratio > worstRatio
	}
	if tc.down != worst.down {
		return tc.down > worst.down
	}
	if tc.slots != worst.slots {
		return tc.slots > worst.slots
	}
	return tid < worstID
}
