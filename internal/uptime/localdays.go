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
	w := newLocalWindow(now, loc, days)

	// Load from the first local midnight, rounded up to the hour, or earlier if
	// the 30-day total reaches further back.
	from := min(floorTo(w.starts[0]+hourMs-1, hourMs), w.last30)
	buckets, stored, err := s.consensusHours(ctx, tenantID, ms, ids, from, w.end, nowMs)
	if err != nil {
		return nil, err
	}

	// Pass 1: totals and per-day sums; remember the days that may need the
	// daily fallback.
	split := make([]monitorDays, len(ms))
	var fallback []pendingDay
	for mi, m := range ms {
		var pending []int
		split[mi], pending = w.distribute(buckets[m.ID], stored[m.ID])
		for _, day := range pending {
			fallback = append(fallback, pendingDay{mon: mi, day: day})
		}
	}

	daily, err := s.dailyRollups(ctx, tenantID, ids, fallback, w)
	if err != nil {
		return nil, err
	}

	for mi, m := range ms {
		out[m.ID] = w.localDays(m, split[mi])
	}
	for _, p := range fallback {
		m := ms[p.mon]
		row, ok := daily[m.ID][w.utcStarts[p.day]]
		if !ok {
			continue
		}
		row.TenantID, row.MonitorID, row.NodeID = m.TenantID, m.ID, ""
		row.BucketMs, row.StartMs = store.BucketDay, w.starts[p.day]
		out[m.ID].Days[p.day] = row
	}
	return out, nil
}

// localWindow holds the time bounds of one ConsensusLocalDays call.
type localWindow struct {
	days                  int
	end                   int64   // exclusive end of the hourly buckets, the current one included
	last24, last7, last30 int64   // start of the 24 h, 7 d and 30 d totals
	starts                []int64 // local midnight of day i; starts[days] is the midnight after today
	utcStarts             []int64 // UTC midnight of the calendar date of day i
}

func newLocalWindow(now time.Time, loc *time.Location, days int) localWindow {
	last := floorTo(now.UnixMilli(), hourMs)
	w := localWindow{
		days:      days,
		end:       last + hourMs,
		last24:    last - 23*hourMs,
		last7:     last - (7*24-1)*hourMs,
		last30:    last - (hoursIn30d-1)*hourMs,
		starts:    make([]int64, days+1),
		utcStarts: make([]int64, days),
	}
	y, mo, d := now.In(loc).Date()
	for i := range w.starts {
		w.starts[i] = time.Date(y, mo, d-(days-1)+i, 0, 0, 0, 0, loc).UnixMilli()
		if i < days {
			w.utcStarts[i] = time.Date(y, mo, d-(days-1)+i, 0, 0, 0, 0, time.UTC).UnixMilli()
		}
	}
	return w
}

// monitorDays is the hourly data of one monitor sorted into the totals and days.
type monitorDays struct {
	totals [3][]store.Rollup // [24h, 7d, 30d] hours
	perDay [][]store.Rollup  // [day] hours
}

// pendingDay is a day of a monitor that may need the daily fallback.
type pendingDay struct{ mon, day int }

// distribute sorts the hours of one monitor into the totals and the days. It
// returns the indexes of the days without stored hourly rollup and without
// known time, which may need the daily fallback.
func (w localWindow) distribute(hs []store.Rollup, stored map[int64]store.Rollup) (monitorDays, []int) {
	md := monitorDays{perDay: make([][]store.Rollup, w.days)}
	hourStored := make([]bool, w.days)
	for _, h := range hs {
		w.addTotals(&md, h)
		// Hours before the first midnight (loaded for the 30-day total) get
		// i < 0 and belong to no day.
		i := w.dayOf(h.StartMs)
		if i < 0 {
			continue
		}
		md.perDay[i] = append(md.perDay[i], h)
		if _, ok := stored[h.StartMs]; ok {
			hourStored[i] = true
		}
	}

	var pending []int
	for i := range w.days {
		if !hourStored[i] && !hasKnownTime(md.perDay[i]) {
			pending = append(pending, i)
		}
	}
	return md, pending
}

func (w localWindow) addTotals(md *monitorDays, h store.Rollup) {
	for k, from := range [3]int64{w.last24, w.last7, w.last30} {
		if h.StartMs >= from {
			md.totals[k] = append(md.totals[k], h)
		}
	}
}

// dayOf returns the index of the day that contains the start instant, or -1.
func (w localWindow) dayOf(startMs int64) int {
	i := sort.Search(len(w.starts), func(i int) bool { return w.starts[i] > startMs }) - 1
	if i < 0 || i >= w.days {
		return -1
	}
	return i
}

func hasKnownTime(hs []store.Rollup) bool {
	for _, h := range hs {
		if h.UpMs+h.DownMs+h.MaintMs > 0 {
			return true
		}
	}
	return false
}

// dailyRollups reads the daily rollups of the fallback days, with one query for
// all monitors, and returns them by monitor and UTC day start.
func (s *Service) dailyRollups(ctx context.Context, tenantID string, ids []string, fallback []pendingDay, w localWindow) (map[string]map[int64]store.Rollup, error) {
	daily := map[string]map[int64]store.Rollup{}
	if len(fallback) == 0 {
		return daily, nil
	}
	lo, hi := w.utcStarts[0], w.utcStarts[w.days-1]
	for _, p := range fallback {
		lo = min(lo, w.utcStarts[p.day])
		hi = max(hi, w.utcStarts[p.day])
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
	return daily, nil
}

// localDays sums the sorted hours of one monitor into its LocalDays.
func (w localWindow) localDays(m store.Monitor, md monitorDays) LocalDays {
	base := func(bucket, start int64) store.Rollup {
		return store.Rollup{TenantID: m.TenantID, MonitorID: m.ID, NodeID: "", BucketMs: bucket, StartMs: start}
	}
	ld := LocalDays{
		Last24h: merge(md.totals[0], base(hourMs, w.last24)),
		Last7d:  merge(md.totals[1], base(hourMs, w.last7)),
		Last30d: merge(md.totals[2], base(hourMs, w.last30)),
		Days:    make([]store.Rollup, w.days),
	}
	for i := range w.days {
		ld.Days[i] = merge(md.perDay[i], base(store.BucketDay, w.starts[i]))
	}
	return ld
}
