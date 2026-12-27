// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package sysalert

import (
	"context"
	"time"

	"github.com/joinsider/pulsequorum/internal/cluster"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/store"
)

// CARotationStalledAfter is how long a CA rotation may stay in the trust, issue
// or abort phase before ca_rotation_stalled is raised (ADR 0039, section 8).
const CARotationStalledAfter = 24 * time.Hour

// Values of the gauge pulsequorum_ca_rotation_phase. The abort phase reports
// RotationPhaseIssue: two CAs are trusted and the formerly active one has yet to
// be removed.
const (
	RotationPhaseNone  = 0
	RotationPhaseTrust = 1
	RotationPhaseIssue = 2
)

// RotationPhase derives the phase of a CA rotation from the replicated CA rows,
// the active one first. It mirrors the derivation of the CA rotation in
// membership: a "previous" CA marks the issue phase, a "next" CA that has been
// active before marks the abort phase, any other "next" CA the trust phase.
func RotationPhase(cas []store.ClusterCA) int {
	switch {
	case len(cas) < 2:
		return RotationPhaseNone
	case cas[1].State == store.CAStatePrevious, cas[1].ActivatedMs > 0:
		return RotationPhaseIssue
	default:
		return RotationPhaseTrust
	}
}

// RotationSince is the start of the current phase of a CA rotation, zero
// without one. Every phase change writes either the creation time of the new CA
// or the activation time of the active CA, so the later of the two is the start.
// It lets the collector skip the call to the CA rotation while the phase is young.
func RotationSince(cas []store.ClusterCA) time.Time {
	if len(cas) < 2 {
		return time.Time{}
	}
	return time.UnixMilli(max(cas[1].CreatedMs, cas[0].ActivatedMs))
}

// caRotationVerdict evaluates ca_rotation_stalled (ADR 0039, section 8). The
// rotation is asked only if the replicated state holds two CAs and the current
// phase has lasted for CARotationStalledAfter. A failing query leaves the alert
// as it is, so that a voter that does not answer does not clear it.
func (c *Collector) caRotationVerdict(ctx context.Context, now time.Time, cas []store.ClusterCA, level uint32) []verdict {
	k := key{KindCARotationStalled, SubjectCA}
	none := []verdict{{key: k, confirm: confirmRounds}}
	if c.opts.CARotation == nil || level < cluster.CARotationCommandLevel || len(cas) < 2 {
		return none
	}
	if now.Sub(RotationSince(cas)) < CARotationStalledAfter {
		return none
	}
	rot, err := c.opts.CARotation(ctx)
	if err != nil {
		c.opts.Logger.Warn("system alerts: read CA rotation", "err", err)
		return nil
	}
	phase := rot.GetPhase()
	switch phase {
	case pb.RotateCAResponse_PHASE_TRUST, pb.RotateCAResponse_PHASE_ISSUE, pb.RotateCAResponse_PHASE_ABORT:
	default:
		return none
	}
	since := time.UnixMilli(rot.GetPhaseSinceMs())
	if rot.GetPhaseSinceMs() == 0 {
		since = RotationSince(cas)
	}
	if now.Sub(since) < CARotationStalledAfter {
		return none
	}
	blockers := rot.GetBlockers()
	if blockers == nil {
		blockers = []string{}
	}
	return []verdict{{
		key:     k,
		active:  true,
		level:   int(phase),
		details: map[string]any{"phase": phaseName(phase), "blockers": blockers},
		confirm: confirmRounds,
	}}
}

// phaseName is the short name of a rotation phase in the alert details.
func phaseName(p pb.RotateCAResponse_Phase) string {
	switch p {
	case pb.RotateCAResponse_PHASE_TRUST:
		return "trust"
	case pb.RotateCAResponse_PHASE_ISSUE:
		return "issue"
	case pb.RotateCAResponse_PHASE_ABORT:
		return "abort"
	default:
		return "none"
	}
}
