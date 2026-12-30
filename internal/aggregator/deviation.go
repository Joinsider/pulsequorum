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
		if !slices.ContainsFunc(reports, func(o store.Heartbeat) bool {
			return o.NodeID != r.NodeID && (o.Status == store.CheckUp || o.Status == store.CheckDegraded)
		}) {
			continue
		}
		key := deviationKey{w.m.TenantID, w.m.ID, r.NodeID, k}
		if _, ok := a.deviationSeen[key]; ok {
			continue
		}
		if len(a.deviations) >= maxDeviationEvents || (multiTenant && a.deviationTenantCounts[w.m.TenantID] >= maxDeviationEventsPerTenant) {
			if a.lastDeviationPruneMs == 0 || nowMs-a.lastDeviationPruneMs >= time.Second.Milliseconds() {
				a.pruneDeviation(nowMs - deviationWindow.Milliseconds())
				a.lastDeviationPruneMs = nowMs
			}
			if len(a.deviations) >= maxDeviationEvents || (multiTenant && a.deviationTenantCounts[w.m.TenantID] >= maxDeviationEventsPerTenant) {
				continue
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

// Deviation returns the deviation statistics of every node for the slots that
// start at or after sinceMs (ADR 0022). Only the leader counts; a node that
// has no counted slot is absent from the map. sinceMs may reach back at most
// deviationWindow.
func (a *Aggregator) Deviation(sinceMs int64) map[string]DeviationStats {
	a.mu.Lock()
	defer a.mu.Unlock()
	type tenantCount struct {
		slots int
		down  int
	}
	out := map[string]DeviationStats{}
	byNodeTenant := map[string]map[string]tenantCount{}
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
			tenants = map[string]tenantCount{}
			byNodeTenant[ev.nodeID] = tenants
		}
		tc := tenants[ev.tenantID]
		tc.slots++
		if ev.down {
			tc.down++
		}
		tenants[ev.tenantID] = tc
	}
	clusterMultiTenant := a.isMultiTenantLocked()
	for nodeID, tenants := range byNodeTenant {
		if len(tenants) < 2 {
			if clusterMultiTenant {
				s := out[nodeID]
				s.MultiTenant = true
				s.OtherSlots = 0
				s.OtherDown = 0
				out[nodeID] = s
			}
			continue
		}
		var worstID string
		var worst tenantCount
		var worstRatio float64
		first := true
		for tid, tc := range tenants {
			ratio := float64(tc.down) / float64(tc.slots)
			if first ||
				ratio > worstRatio ||
				(ratio == worstRatio && tc.down > worst.down) ||
				(ratio == worstRatio && tc.down == worst.down && tc.slots > worst.slots) ||
				(ratio == worstRatio && tc.down == worst.down && tc.slots == worst.slots && tid < worstID) {
				worstID, worst, worstRatio, first = tid, tc, ratio, false
			}
		}
		s := out[nodeID]
		s.MultiTenant = true
		s.OtherSlots = s.Slots - worst.slots
		s.OtherDown = s.Down - worst.down
		out[nodeID] = s
	}
	return out
}
