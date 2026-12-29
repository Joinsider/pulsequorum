// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package degraded

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/aggregator"
	"github.com/joinsider/pulsequorum/internal/cluster"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/store"
)

func TestGapJobSkipsPermanentCommandErrors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		err  error
	}{
		{"encode command", fmt.Errorf("%w: %w: invalid UTF-8", cluster.ErrNotApplied, cluster.ErrEncodeCommand)},
		{"invalid command", cluster.ErrInvalidCommand},
		{"not found", store.ErrNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := rjMonitor("m1", store.StatusUp, rjBase.Add(-2*time.Hour))
			rig := newRjGapRig(t, m)
			rig.reeval.changes["m1"] = []aggregator.Change{
				{SinceMs: rjMs(rjBase.Add(-time.Minute)), Status: store.StatusDown, Incident: &store.Incident{ID: "i1", Cause: "down"}},
			}
			rig.prop.fail = func(*pb.Command) error { return tc.err }
			*rig.leader = true
			if !rig.job.reevaluateMonitor(context.Background(), m) {
				t.Fatalf("reevaluateMonitor returned false for %v, want true (skip)", tc.err)
			}
		})
	}
}
