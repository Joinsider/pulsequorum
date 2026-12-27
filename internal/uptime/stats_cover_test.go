// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package uptime

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/store"
)

// TestStatsRejectsUnknownRange: a range that is not offered is refused before
// any store is read, so a typo in a query never returns a wrong window.
func TestStatsRejectsUnknownRange(t *testing.T) {
	w := newWorld(t)
	svc := &Service{State: w.state, Metrics: w.newMetrics()}
	for _, r := range []Range{"", "1h", "24H", "1y"} {
		if _, err := svc.Stats(w.ctx, w.monitor, "", r, t0.Add(time.Hour), false); err == nil {
			t.Errorf("Stats with range %q succeeded", r)
		}
	}
}

// TestStatsReturnsStoreFailure: a metrics store that cannot report its
// watermark fails the whole query; no partial statistics are returned.
func TestStatsReturnsStoreFailure(t *testing.T) {
	w := newWorld(t)
	svc := &Service{State: w.state, Metrics: failingWatermarks{Metrics: w.newMetrics()}}
	if _, err := svc.Stats(w.ctx, w.monitor, "", Range24h, t0.Add(time.Hour), false); !errors.Is(err, errWatermark) {
		t.Fatalf("Stats = %v, want the watermark failure", err)
	}
}

var errWatermark = errors.New("watermark unreadable")

// failingWatermarks is a metrics store whose watermark read fails.
type failingWatermarks struct {
	store.Metrics
}

func (failingWatermarks) Watermark(context.Context, string) (int64, error) {
	return 0, errWatermark
}
