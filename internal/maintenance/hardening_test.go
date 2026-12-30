// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package maintenance

import (
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/store"
)

func TestExpensiveScheduleAndFarFutureNextStartAreFast(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	farFuture := time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)

	sched, err := Compile(store.MaintenanceSchedule{
		Kind:            store.ScheduleRecurring,
		Cron:            "* * * * *",
		DurationMinutes: maxDurationMinutes,
		Timezone:        "UTC",
		StartsMs:        farFuture.UnixMilli(),
	})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	start := time.Now()
	if _, ok := sched.NextStart(now); ok {
		t.Fatal("expected NextStart=false for startsAt in 2099")
	}
	if _, _, ok := sched.Occurrence(now); ok {
		t.Fatal("expected Occurrence=false before startsAt")
	}
	if elapsed := time.Since(start); elapsed > 50*time.Millisecond {
		t.Fatalf("far-future NextStart/Occurrence took %v", elapsed)
	}

	active, err := Compile(store.MaintenanceSchedule{
		Kind:            store.ScheduleRecurring,
		Cron:            "* * * * *",
		DurationMinutes: maxDurationMinutes,
		Timezone:        "UTC",
	})
	if err != nil {
		t.Fatalf("Compile active: %v", err)
	}
	start = time.Now()
	st, en, ok := active.Occurrence(now)
	if !ok || st != now.Truncate(time.Minute) || !en.After(now) {
		t.Fatalf("Occurrence = (%v, %v, %v), want active match at %v", st, en, ok, now.Truncate(time.Minute))
	}
	if elapsed := time.Since(start); elapsed > 50*time.Millisecond {
		t.Fatalf("every-minute Occurrence took %v", elapsed)
	}

	// Expired every-minute window with endsAt in the past 24h must return immediately.
	ended := now.Add(-2 * time.Hour)
	expired, err := Compile(store.MaintenanceSchedule{
		Kind:            store.ScheduleRecurring,
		Cron:            "* * * * *",
		DurationMinutes: 1,
		Timezone:        "UTC",
		EndsMs:          ended.UnixMilli(),
	})
	if err != nil {
		t.Fatalf("Compile expired: %v", err)
	}
	start = time.Now()
	if _, _, ok := expired.Occurrence(now); ok {
		t.Fatal("expected Occurrence=false after endsAt + duration")
	}
	if elapsed := time.Since(start); elapsed > 10*time.Millisecond {
		t.Fatalf("expired every-minute Occurrence took %v", elapsed)
	}
}
