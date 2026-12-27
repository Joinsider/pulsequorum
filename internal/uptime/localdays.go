// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package uptime

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/joinsider/pulsequorum/internal/store"
)

// hoursIn30d is the number of hourly buckets of the 30-day total.
const hoursIn30d = 720

// LocalDays is the consensus uptime of a monitor for the public status page (ADR 0046).
type LocalDays struct {
	Last24h, Last7d, Last30d store.Rollup   // totals over the last 24, 168 and 720 hourly buckets, the current partial one included
	Days                     []store.Rollup // one per calendar day in the zone, oldest first, the last one is today (partial)
}

// ConsensusLocalDays returns the consensus uptime of each monitor of the tenant
// as LocalDays: the totals of the last 24 h, 7 d and 30 d, and one rollup per
// calendar day of loc, for the last days days including today.
//
// An hourly bucket belongs to the local day that contains its start instant.
// Zones with half-hour offsets (e.g. Asia/Kolkata) and days that begin at a
// half hour are therefore approximate: the bucket that straddles a local
// midnight is attributed to the day in which it starts. Every hour is still
// counted exactly once.
//
// Like ConsensusTotals, the rollups and the status history of all monitors are
// loaded with one query each. A day without any stored hourly rollup and
// without known time falls back to the stored daily rollup of the same calendar
// date (UTC day), because hourly rollups are deleted after RETENTION_HOURLY_DAYS.
func (s *Service) ConsensusLocalDays(ctx context.Context, tenantID string, ms []store.Monitor, loc *time.Location, days int, now time.Time) (map[string]LocalDays, error) {
	if days < 1 {
		return nil, fmt.Errorf("local days: %d days, want at least 1", days)
	}
	if loc == nil {
		return nil, fmt.Errorf("local days: no time zone")
	}
	out := make(map[string]LocalDays, len(ms))
	if len(ms) == 0 {
		return out, nil
	}
	ids, err := monitorIDsForTenant(tenantID, ms)
	if err != nil {
		return nil, err
	}

	nowMs := now.UnixMilli()
	last := floorTo(nowMs, hourMs)
	end := last + hourMs
	last24 := last - 23*hourMs
	last7 := last - (7*24-1)*hourMs
	last30 := last - (hoursIn30d-1)*hourMs

	// starts[i] is the local midnight of day i; starts[days] is the midnight
	// after today. utcStarts[i] is the UTC midnight of the same calendar date.
	y, mo, d := now.In(loc).Date()
	starts := make([]int64, days+1)
	utcStarts := make([]int64, days)
	for i := range starts {
		starts[i] = time.Date(y, mo, d-(days-1)+i, 0, 0, 0, 0, loc).UnixMilli()
		if i < days {
			utcStarts[i] = time.Date(y, mo, d-(days-1)+i, 0, 0, 0, 0, time.UTC).UnixMilli()
		}
	}

	// Load from the first local midnight, rounded up to the hour, or earlier if
	// the 30-day total reaches further back.
	from := min(floorTo(starts[0]+hourMs-1, hourMs), last30)
	buckets, stored, err := s.consensusHours(ctx, tenantID, ms, ids, from, end, nowMs)
	if err != nil {
		return nil, err
	}

	// Pass 1: totals and per-day sums; remember the days that may need the
	// daily fallback.
	type pending struct{ mon, day int }
	var fallback []pending
	perMonitor := make([][][]store.Rollup, len(ms)) // [monitor][day] hours
	totals := make([][3][]store.Rollup, len(ms))    // [monitor][24h, 7d, 30d]
	for mi, m := range ms {
		hs := buckets[m.ID]
		perDay := make([][]store.Rollup, days)
		hourStored := make([]bool, days)
		for _, h := range hs {
			if h.StartMs >= last24 {
				totals[mi][0] = append(totals[mi][0], h)
			}
			if h.StartMs >= last7 {
				totals[mi][1] = append(totals[mi][1], h)
			}
			if h.StartMs >= last30 {
				totals[mi][2] = append(totals[mi][2], h)
			}
			// Hours before the first midnight (loaded for the 30-day total) get
			// i < 0 and belong to no day.
			i := sort.Search(len(starts), func(i int) bool { return starts[i] > h.StartMs }) - 1
			if i < 0 || i >= days {
				continue
			}
			perDay[i] = append(perDay[i], h)
			if _, ok := stored[m.ID][h.StartMs]; ok {
				hourStored[i] = true
			}
		}
		perMonitor[mi] = perDay
		for i := range days {
			hasKnown := false
			for _, h := range perDay[i] {
				if h.UpMs+h.DownMs+h.MaintMs > 0 {
					hasKnown = true
					break
				}
			}
			if !hourStored[i] && !hasKnown {
				fallback = append(fallback, pending{mi, i})
			}
		}
	}

	// The daily rollups are read only if a day needs them, with one query for
	// all monitors.
	daily := map[string]map[int64]store.Rollup{}
	if len(fallback) > 0 {
		lo, hi := utcStarts[0], utcStarts[days-1]
		for _, p := range fallback {
			lo = min(lo, utcStarts[p.day])
			hi = max(hi, utcStarts[p.day])
		}
		rows, err := s.Metrics.ListRollupsBatch(ctx, tenantID, store.RollupBatchQuery{
			MonitorIDs: ids, NodeID: "", BucketMs: store.BucketDay, FromMs: lo, ToMs: hi + store.BucketDay,
		})
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			if daily[row.MonitorID] == nil {
				daily[row.MonitorID] = map[int64]store.Rollup{}
			}
			daily[row.MonitorID][row.StartMs] = row
		}
	}

	for mi, m := range ms {
		base := func(bucket, start int64) store.Rollup {
			return store.Rollup{TenantID: m.TenantID, MonitorID: m.ID, NodeID: "", BucketMs: bucket, StartMs: start}
		}
		ld := LocalDays{
			Last24h: merge(totals[mi][0], base(hourMs, last24)),
			Last7d:  merge(totals[mi][1], base(hourMs, last7)),
			Last30d: merge(totals[mi][2], base(hourMs, last30)),
			Days:    make([]store.Rollup, days),
		}
		for i := range days {
			ld.Days[i] = merge(perMonitor[mi][i], base(store.BucketDay, starts[i]))
		}
		out[m.ID] = ld
	}
	for _, p := range fallback {
		m := ms[p.mon]
		row, ok := daily[m.ID][utcStarts[p.day]]
		if !ok {
			continue
		}
		row.TenantID, row.MonitorID, row.NodeID = m.TenantID, m.ID, ""
		row.BucketMs, row.StartMs = store.BucketDay, starts[p.day]
		ld := out[m.ID]
		ld.Days[p.day] = row
		out[m.ID] = ld
	}
	return out, nil
}
