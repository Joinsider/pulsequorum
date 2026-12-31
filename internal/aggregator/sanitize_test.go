// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package aggregator

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/joinsider/pulsequorum/internal/checker"
	"github.com/joinsider/pulsequorum/internal/cluster"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/store"
)

type encodeFailApplier struct{}

func (encodeFailApplier) Apply(context.Context, *pb.Command) (cluster.ApplyResult, error) {
	return cluster.ApplyResult{}, fmt.Errorf("%w: %w: bad utf8", cluster.ErrNotApplied, cluster.ErrEncodeCommand)
}

func TestIncidentOfSanitizesAndEvaluateSkipsEncodeError(t *testing.T) {
	t.Parallel()
	inc := incidentOf("i1", []store.Heartbeat{
		{NodeID: "n1", Status: store.CheckDown, Message: "bad\xff" + strings.Repeat("é", 600), ErrorClass: "connect"},
	})
	if !utf8.ValidString(inc.Cause) || len(inc.Cause) > checker.MaxMessageBytes {
		t.Fatalf("incident cause invalid: valid=%v len=%d", utf8.ValidString(inc.Cause), len(inc.Cause))
	}

	r := newRig(t, doc(0, 1, false))
	r.registry = r.nodes("n1")
	r.rec.inner = encodeFailApplier{}
	r.deliver(r.slot(0)+100, r.hb("n1", 0, 100, store.CheckDown))
	// Round must be skipped (not retried endlessly on the same slot) with no panic.
	if len(r.rec.cmds) != 1 {
		t.Fatalf("commands = %d, want 1", len(r.rec.cmds))
	}
}
