// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package uptime

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	_ "time/tzdata" // zone rules for the tests, independent of the host

	"github.com/joinsider/pulsequorum/internal/store"
	"github.com/joinsider/pulsequorum/internal/store/sqlite"
)

// localValue returns the up, down and maintenance time of a stored hour.
type localValue func(m store.Monitor, h int64) (up, down, maint int64)

// newLocalService returns a Service over fresh SQLite stores. Every monitor of
// ms has an UP status history since its creation and stored hourly rollups for
// its hours from its creation up to now-2h, so the last two hours are computed
// from the status history. value gives the stored hours (default: all up); keep
// reports whether an hour has a stored rollup (default: yes). Creation times
// must be hour-aligned.
func newLocalService(t testing.TB, now time.Time, ms []store.Monitor, value localValue, keep func(m store.Monitor, h int64) bool) *Service {
	t.Helper()
	ctx := context.Background()
	state, err := sqlite.OpenState(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	metrics, err := sqlite.OpenMetrics(ctx, t.TempDir(), sqlite.MetricsOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = metrics.Close() })

	err = state.Update(ctx, func(tx store.StateTx) error {
		if err := tx.PutTenant(ctx, store.Tenant{ID: "t", Name: "t", Plan: "default"}); err != nil {
			return err
		}
		for _, m := range ms {
			if err := tx.PutMonitor(ctx, m, 0); err != nil {
				return err
			}
			if err := tx.PutMonitorState(ctx, "t", m.ID, store.MonitorState{Status: store.StatusUp, Confirmed: true, SinceMs: m.CreatedMs}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	wm := floorTo(now.UnixMilli(), hourMs) - 2*hourMs
	var rs []store.Rollup
	for _, m := range ms {
		for h := m.CreatedMs; h < wm; h += hourMs {
			if keep != nil && !keep(m, h) {
				continue
			}
			up, down, maint := int64(hourMs), int64(0), int64(0)
			if value != nil {
				up, down, maint = value(m, h)
			}
			rs = append(rs, store.Rollup{TenantID: "t", MonitorID: m.ID, BucketMs: hourMs, StartMs: h,
				UpMs: up, DownMs: down, MaintMs: maint, UnknownMs: hourMs - up - down - maint})
		}
	}
	if err := metrics.PutRollups(ctx, rs, map[string]int64{wmHour: wm}); err != nil {
		t.Fatal(err)
	}
	return &Service{State: state, Metrics: metrics}
}

func localMonitor(id string, created int64) store.Monitor {
	return store.Monitor{TenantID: "t", ID: id, Name: id, Type: "http", Config: []byte(`{}`), IntervalSeconds: 60,
		TimeoutSeconds: 10, RecoveryThreshold: 1, Assignment: store.Assignment{Mode: "all"}, ConsensusPolicy: "majority",
		CreatedMs: created, UpdatedMs: created}
}

func localTime(t testing.TB, loc *time.Location, y int, mo time.Month, d, h, minute int) time.Time {
	t.Helper()
	return time.Date(y, mo, d, h, minute, 0, 0, loc)
}

func duration(r store.Rollup) int64 { return r.UpMs + r.DownMs + r.MaintMs + r.UnknownMs }

// TestConsensusLocalDaysTotals checks that the 24 h and 7 d totals equal
// ConsensusTotals, and that the 30 d total covers the hours back to now-719h,
// also when the first day of the period lies after that.
func TestConsensusLocalDaysTotals(t *testing.T) {
	ctx := context.Background()
	loc := mustLoad(t, "Europe/Berlin")
	now := localTime(t, loc, 2026, time.June, 20, 12, 10)
	created := floorTo(now.UnixMilli(), hourMs) - 100*24*hourMs
	ms := []store.Monitor{localMonitor("a", created), localMonitor("b", floorTo(now.UnixMilli(), hourMs)-3*24*hourMs)}
	svc := newLocalService(t, now, ms, func(_ store.Monitor, h int64) (int64, int64, int64) {
		switch {
		case (h/hourMs)%37 == 0:
			return 40 * 60_000, 20 * 60_000, 0
		case (h/hourMs)%53 == 0:
			return 50 * 60_000, 0, 10 * 60_000
		}
		return hourMs, 0, 0
	}, nil)

	tot24, err := svc.ConsensusTotals(ctx, "t", ms, Range24h, now)
	if err != nil {
		t.Fatal(err)
	}
	tot7, err := svc.ConsensusTotals(ctx, "t", ms, Range7d, now)
	if err != nil {
		t.Fatal(err)
	}
	got, err := svc.ConsensusLocalDays(ctx, "t", ms, loc, 30, now)
	if err != nil {
		t.Fatal(err)
	}
	sawDown := false
	for _, m := range ms {
		ld := got[m.ID]
		if ld.Last24h != tot24[m.ID] {
			t.Errorf("%s: Last24h = %+v, ConsensusTotals = %+v", m.ID, ld.Last24h, tot24[m.ID])
		}
		if ld.Last7d != tot7[m.ID] {
			t.Errorf("%s: Last7d = %+v, ConsensusTotals = %+v", m.ID, ld.Last7d, tot7[m.ID])
		}
		sawDown = sawDown || ld.Last30d.DownMs > 0
	}
	if !sawDown {
		t.Fatal("scenario lacks down time")
	}
	// Hours are cut at now: the 30 d total spans 719 full hours and 10 minutes.
	if d := duration(got["a"].Last30d); d != 719*hourMs+10*60_000 {
		t.Errorf("Last30d of a covers %d ms, want %d", d, 719*hourMs+10*60_000)
	}
	if d := duration(got["a"].Last24h); d != 23*hourMs+10*60_000 {
		t.Errorf("Last24h of a covers %d ms, want %d", d, 23*hourMs+10*60_000)
	}
}

// TestConsensusLocalDaysDST checks the day grouping in Europe/Berlin across the
// DST changes of 2026: 2026-03-29 has 23 h, 2026-10-25 has 25 h.
func TestConsensusLocalDaysDST(t *testing.T) {
	ctx := context.Background()
	loc := mustLoad(t, "Europe/Berlin")
	now := localTime(t, loc, 2026, time.November, 1, 12, 10)
	created := floorTo(now.UnixMilli(), hourMs) - 200*24*hourMs
	ms := []store.Monitor{localMonitor("a", created)}
	svc := newLocalService(t, now, ms, nil, nil)

	const days = 90
	got, err := svc.ConsensusLocalDays(ctx, "t", ms, loc, days, now)
	if err != nil {
		t.Fatal(err)
	}
	ld := got["a"]
	if len(ld.Days) != days {
		t.Fatalf("%d days, want %d", len(ld.Days), days)
	}
	mar29 := localTime(t, loc, 2026, time.March, 29, 0, 0).UnixMilli()
	oct25 := localTime(t, loc, 2026, time.October, 25, 0, 0).UnixMilli()
	for i, d := range ld.Days {
		wantStart := localTime(t, loc, 2026, time.November, 1-(days-1)+i, 0, 0).UnixMilli()
		if d.StartMs != wantStart {
			t.Fatalf("day %d starts at %d, want local midnight %d", i, d.StartMs, wantStart)
		}
		if d.BucketMs != store.BucketDay || d.MonitorID != "a" || d.TenantID != "t" || d.NodeID != "" {
			t.Errorf("day %d = %+v, want a daily consensus rollup of a", i, d)
		}
		want := int64(24 * hourMs)
		switch {
		case i == days-1:
			want = now.UnixMilli() - wantStart // today, partial
		case d.StartMs == mar29:
			want = 23 * hourMs
		case d.StartMs == oct25:
			want = 25 * hourMs
		}
		if duration(d) != want {
			t.Errorf("day %d (%s) covers %d ms, want %d", i, time.UnixMilli(d.StartMs).In(loc).Format("2006-01-02"), duration(d), want)
		}
		if d.UnknownMs != 0 || d.DownMs != 0 {
			t.Errorf("day %d = %+v, want all up", i, d)
		}
	}
}

// TestConsensusLocalDaysOutageOnLocalDate checks that an hour belongs to the
// local day of its start: the first hour of 2026-06-10 in Berlin starts on the
// UTC date 2026-06-09.
func TestConsensusLocalDaysOutageOnLocalDate(t *testing.T) {
	ctx := context.Background()
	loc := mustLoad(t, "Europe/Berlin")
	now := localTime(t, loc, 2026, time.June, 20, 12, 10)
	created := floorTo(now.UnixMilli(), hourMs) - 100*24*hourMs
	ms := []store.Monitor{localMonitor("a", created)}
	outage := localTime(t, loc, 2026, time.June, 10, 0, 0).UnixMilli() // 00:00-01:00 local, 30 min down
	svc := newLocalService(t, now, ms, func(_ store.Monitor, h int64) (int64, int64, int64) {
		if h == outage {
			return 30 * 60_000, 30 * 60_000, 0
		}
		return hourMs, 0, 0
	}, nil)

	got, err := svc.ConsensusLocalDays(ctx, "t", ms, loc, 20, now)
	if err != nil {
		t.Fatal(err)
	}
	ld := got["a"]
	for _, d := range ld.Days {
		local := time.UnixMilli(d.StartMs).In(loc)
		switch local.Format("2006-01-02") {
		case "2026-06-10":
			if d.DownMs != 30*60_000 || d.StartMs != outage {
				t.Errorf("2026-06-10 = %+v, want 30 min down from local midnight", d)
			}
		default:
			if d.DownMs != 0 {
				t.Errorf("%s has %d ms down, want 0", local.Format("2006-01-02"), d.DownMs)
			}
		}
	}
}

// TestConsensusLocalDaysCreatedRecently checks that days before the creation of
// a monitor have only unknown time, and that the creation day is unknown until
// the creation.
func TestConsensusLocalDaysCreatedRecently(t *testing.T) {
	ctx := context.Background()
	loc := mustLoad(t, "Europe/Berlin")
	now := localTime(t, loc, 2026, time.June, 20, 12, 10)
	created := floorTo(now.UnixMilli(), hourMs) - 10*24*hourMs // 2026-06-10 12:00 local
	ms := []store.Monitor{localMonitor("a", created)}
	svc := newLocalService(t, now, ms, nil, nil)

	const days = 30
	got, err := svc.ConsensusLocalDays(ctx, "t", ms, loc, days, now)
	if err != nil {
		t.Fatal(err)
	}
	creationDay := localTime(t, loc, 2026, time.June, 10, 0, 0).UnixMilli()
	for _, d := range got["a"].Days {
		switch {
		case d.StartMs < creationDay:
			if d.UpMs != 0 || d.DownMs != 0 || d.MaintMs != 0 || d.UnknownMs != 24*hourMs {
				t.Errorf("day before creation = %+v, want unknown only", d)
			}
		case d.StartMs == creationDay:
			if d.UpMs != 12*hourMs || d.UnknownMs != 12*hourMs {
				t.Errorf("creation day = %+v, want 12 h up and 12 h unknown", d)
			}
		}
	}
}

// TestConsensusLocalDaysDailyFallback checks that a day without hourly rollups
// and without known time takes the daily rollup of its calendar date, with the
// local midnight as start, and that a day without either stays unknown.
func TestConsensusLocalDaysDailyFallback(t *testing.T) {
	ctx := context.Background()
	loc := mustLoad(t, "Europe/Berlin")
	now := localTime(t, loc, 2026, time.June, 20, 12, 10)
	created := floorTo(now.UnixMilli(), hourMs) - 100*24*hourMs
	ms := []store.Monitor{localMonitor("a", created)}
	// Hourly rollups of 2026-06-12 and 2026-06-13 (Berlin) were deleted.
	gapFrom := localTime(t, loc, 2026, time.June, 12, 0, 0).UnixMilli()
	gapTo := localTime(t, loc, 2026, time.June, 14, 0, 0).UnixMilli()
	svc := newLocalService(t, now, ms, nil, func(_ store.Monitor, h int64) bool {
		return h < gapFrom || h >= gapTo
	})
	daily := store.Rollup{TenantID: "t", MonitorID: "a", BucketMs: store.BucketDay,
		StartMs: time.Date(2026, time.June, 12, 0, 0, 0, 0, time.UTC).UnixMilli(),
		UpMs:    20 * hourMs, DownMs: 4 * hourMs, UnknownMs: 0}
	if err := svc.Metrics.PutRollups(ctx, []store.Rollup{daily}, nil); err != nil {
		t.Fatal(err)
	}

	got, err := svc.ConsensusLocalDays(ctx, "t", ms, loc, 10, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range got["a"].Days {
		switch d.StartMs {
		case gapFrom:
			want := store.Rollup{TenantID: "t", MonitorID: "a", BucketMs: store.BucketDay, StartMs: gapFrom,
				UpMs: 20 * hourMs, DownMs: 4 * hourMs}
			if d != want {
				t.Errorf("2026-06-12 = %+v, want %+v", d, want)
			}
		case gapFrom + 24*hourMs:
			if d.UnknownMs != 24*hourMs || d.UpMs != 0 {
				t.Errorf("2026-06-13 = %+v, want unknown only", d)
			}
		}
	}
}

// TestConsensusLocalDaysAsiaKolkata checks a zone with a half-hour offset: every
// full local day has 24 hourly buckets, and together the days cover each hour
// from the first bucket on exactly once.
func TestConsensusLocalDaysAsiaKolkata(t *testing.T) {
	ctx := context.Background()
	loc := mustLoad(t, "Asia/Kolkata")
	now := localTime(t, loc, 2026, time.May, 15, 12, 10)
	created := floorTo(now.UnixMilli(), hourMs) - 100*24*hourMs
	ms := []store.Monitor{localMonitor("a", created)}
	svc := newLocalService(t, now, ms, func(_ store.Monitor, h int64) (int64, int64, int64) {
		if (h/hourMs)%29 == 0 {
			return 0, hourMs, 0
		}
		return hourMs, 0, 0
	}, nil)

	const days = 5
	got, err := svc.ConsensusLocalDays(ctx, "t", ms, loc, days, now)
	if err != nil {
		t.Fatal(err)
	}
	ld := got["a"]
	// The first bucket of a local day starts at 00:30 local, the bucket before
	// it (23:30 local) belongs to the previous day, so the period starts at the
	// first full hour after the first midnight.
	firstHour := floorTo(localTime(t, loc, 2026, time.May, 11, 0, 0).UnixMilli()+hourMs-1, hourMs)
	var sum int64
	for i, d := range ld.Days {
		sum += duration(d)
		want := int64(24 * hourMs)
		if i == days-1 {
			want = now.UnixMilli() - floorTo(localTime(t, loc, 2026, time.May, 15, 0, 0).UnixMilli()+hourMs-1, hourMs)
		}
		if duration(d) != want {
			t.Errorf("day %d covers %d ms, want %d", i, duration(d), want)
		}
	}
	if want := now.UnixMilli() - firstHour; sum != want {
		t.Errorf("days cover %d ms, want %d from the first hour", sum, want)
	}
}

func TestConsensusLocalDaysErrors(t *testing.T) {
	ctx := context.Background()
	loc := mustLoad(t, "Europe/Berlin")
	now := localTime(t, loc, 2026, time.June, 20, 12, 10)
	ms := []store.Monitor{localMonitor("a", floorTo(now.UnixMilli(), hourMs)-5*24*hourMs)}
	svc := newLocalService(t, now, ms, nil, nil)

	if got, err := svc.ConsensusLocalDays(ctx, "other", ms, loc, 3, now); err == nil {
		t.Errorf("monitors of tenant t accepted for tenant other: %+v", got)
	}
	for _, days := range []int{0, -1} {
		if _, err := svc.ConsensusLocalDays(ctx, "t", ms, loc, days, now); err == nil {
			t.Errorf("%d days accepted", days)
		}
	}
	if got, err := svc.ConsensusLocalDays(ctx, "t", nil, loc, 3, now); err != nil || len(got) != 0 {
		t.Errorf("no monitors = %+v, %v", got, err)
	}
}

func mustLoad(t testing.TB, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func TestConsensusLocalDaysNoZone(t *testing.T) {
	ctx := context.Background()
	loc := mustLoad(t, "Europe/Berlin")
	now := localTime(t, loc, 2026, time.June, 20, 12, 10)
	ms := []store.Monitor{localMonitor("a", floorTo(now.UnixMilli(), hourMs)-5*24*hourMs)}
	svc := newLocalService(t, now, ms, nil, nil)

	if _, err := svc.ConsensusLocalDays(ctx, "t", ms, nil, 3, now); err == nil {
		t.Error("nil time zone accepted")
	}
}

// failingDailyRollups is a store.Metrics whose reads of daily rollups fail.
type failingDailyRollups struct{ store.Metrics }

func (f failingDailyRollups) ListRollupsBatch(ctx context.Context, tenantID string, q store.RollupBatchQuery) ([]store.Rollup, error) {
	if q.BucketMs == store.BucketDay {
		return nil, errors.New("read failed")
	}
	return f.Metrics.ListRollupsBatch(ctx, tenantID, q)
}

func TestConsensusLocalDaysStoreErrors(t *testing.T) {
	ctx := context.Background()
	loc := mustLoad(t, "Europe/Berlin")
	now := localTime(t, loc, 2026, time.June, 20, 12, 10)
	created := floorTo(now.UnixMilli(), hourMs) - 100*24*hourMs
	ms := []store.Monitor{localMonitor("a", created)}

	closed := newLocalService(t, now, ms, nil, nil)
	closer, ok := closed.Metrics.(interface{ Close() error })
	if !ok {
		t.Fatal("metrics store cannot be closed")
	}
	if err := closer.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := closed.ConsensusLocalDays(ctx, "t", ms, loc, 3, now); err == nil {
		t.Error("closed metrics store accepted")
	}

	// Hourly rollups of 2026-06-12 and 2026-06-13 are missing, so the daily
	// fallback is read, and that read fails.
	gapFrom := localTime(t, loc, 2026, time.June, 12, 0, 0).UnixMilli()
	gapTo := localTime(t, loc, 2026, time.June, 14, 0, 0).UnixMilli()
	svc := newLocalService(t, now, ms, nil, func(_ store.Monitor, h int64) bool {
		return h < gapFrom || h >= gapTo
	})
	svc.Metrics = failingDailyRollups{Metrics: svc.Metrics}
	if _, err := svc.ConsensusLocalDays(ctx, "t", ms, loc, 10, now); err == nil {
		t.Error("failing daily rollup read accepted")
	}
}

// BenchmarkConsensusLocalDays measures 100 monitors over 90 local days, the
// size of a large status page.
func BenchmarkConsensusLocalDays(b *testing.B) {
	ctx := context.Background()
	loc := mustLoad(b, "Europe/Berlin")
	now := localTime(b, loc, 2026, time.June, 20, 12, 10)
	created := floorTo(now.UnixMilli(), hourMs) - 100*24*hourMs
	ms := make([]store.Monitor, 100)
	for i := range ms {
		ms[i] = localMonitor(fmt.Sprintf("m%03d", i), created)
	}
	svc := newLocalService(b, now, ms, nil, nil)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if _, err := svc.ConsensusLocalDays(ctx, "t", ms, loc, 90, now); err != nil {
			b.Fatal(err)
		}
	}
}
