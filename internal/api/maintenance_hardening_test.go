// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package api

import (
	"fmt"
	"net/http"
	"testing"
	"time"
)

func TestMaintenanceWindowLimitsAndBounds(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.now = time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	start := e.now.Add(time.Hour)
	end := start.Add(time.Hour)

	// Reject "Local" timezone.
	res := e.do("POST", "/api/v1/maintenance", editor, windowBody("local-tz", nil, map[string]any{
		"kind": "once", "startsAt": start, "endsAt": end, "timezone": "Local",
	}))
	if res.code != http.StatusUnprocessableEntity {
		t.Fatalf("Local tz = %d %s, want 422", res.code, res.body)
	}

	// Reject startsAt before 2000 or > 10 years from now.
	res = e.do("POST", "/api/v1/maintenance", editor, windowBody("epoch", nil, onceSchedule(
		time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC), end,
	)))
	if res.code != http.StatusUnprocessableEntity {
		t.Fatalf("1970 startsAt = %d %s, want 422", res.code, res.body)
	}
	res = e.do("POST", "/api/v1/maintenance", editor, windowBody("far", nil, map[string]any{
		"kind": "recurring", "cron": "0 3 * * *", "durationMinutes": 60, "startsAt": e.now.AddDate(11, 0, 0),
	}))
	if res.code != http.StatusUnprocessableEntity {
		t.Fatalf("11y future startsAt = %d %s, want 422", res.code, res.body)
	}

	// Enforce maxMaintenanceWindowsPerTenant (100).
	for i := range maxMaintenanceWindowsPerTenant {
		res = e.do("POST", "/api/v1/maintenance", editor, windowBody(fmt.Sprintf("w-%03d", i), nil, onceSchedule(start, end)))
		if res.code != http.StatusCreated {
			t.Fatalf("window %d = %d %s, want 201", i+1, res.code, res.body)
		}
	}
	res = e.do("POST", "/api/v1/maintenance", editor, windowBody("overflow", nil, onceSchedule(start, end)))
	if res.code != http.StatusUnprocessableEntity {
		t.Fatalf("101st window = %d %s, want 422", res.code, res.body)
	}

	// Reject more than maxMaintenanceMonitorIDs before DB lookups.
	tooMany := make([]string, maxMaintenanceMonitorIDs+1)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("00000000-0000-4000-8000-%012d", i+1)
	}
	res = e.do("POST", "/api/v1/maintenance", editor, windowBody("too-many-monitors", tooMany, onceSchedule(start, end)))
	if res.code != http.StatusUnprocessableEntity {
		t.Fatalf("501 monitorIds = %d %s, want 422", res.code, res.body)
	}
}
