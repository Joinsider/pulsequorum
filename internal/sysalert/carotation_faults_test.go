// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package sysalert

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/store"
)

// TestRotationPhaseFromRows: the phase follows the second CA row, and a single
// CA is no rotation at all.
func TestRotationPhaseFromRows(t *testing.T) {
	cases := []struct {
		name string
		cas  []store.ClusterCA
		want int
	}{
		{name: "no CA", want: RotationPhaseNone},
		{name: "one CA", cas: []store.ClusterCA{{State: store.CAStateActive}}, want: RotationPhaseNone},
		{name: "previous CA is the issue phase", cas: []store.ClusterCA{
			{State: store.CAStateActive}, {State: store.CAStatePrevious},
		}, want: RotationPhaseIssue},
		{name: "a next CA that was active is the abort phase, shown as issue", cas: []store.ClusterCA{
			{State: store.CAStateActive}, {State: store.CAStateNext, ActivatedMs: 5},
		}, want: RotationPhaseIssue},
		{name: "a fresh next CA is the trust phase", cas: []store.ClusterCA{
			{State: store.CAStateActive}, {State: store.CAStateNext, CreatedMs: 5},
		}, want: RotationPhaseTrust},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := RotationPhase(tc.cas); got != tc.want {
				t.Errorf("RotationPhase = %d, want %d", got, tc.want)
			}
		})
	}
}

// TestRotationSinceIsTheLaterTime: the start of a phase is the creation of the
// next CA or the activation of the active one, whichever is later.
func TestRotationSinceIsTheLaterTime(t *testing.T) {
	if got := RotationSince(nil); !got.IsZero() {
		t.Errorf("RotationSince(nil) = %v, want zero", got)
	}
	cases := []struct {
		name   string
		cas    []store.ClusterCA
		wantMs int64
	}{
		{name: "creation of the next CA is later", cas: []store.ClusterCA{
			{ActivatedMs: 100}, {CreatedMs: 300},
		}, wantMs: 300},
		{name: "activation of the active CA is later", cas: []store.ClusterCA{
			{ActivatedMs: 500}, {CreatedMs: 300},
		}, wantMs: 500},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := RotationSince(tc.cas).UnixMilli(); got != tc.wantMs {
				t.Errorf("RotationSince = %d, want %d", got, tc.wantMs)
			}
		})
	}
}

// TestPhaseNameOfNoRotation: the phase name of a phase the rotation never has
// is "none".
func TestPhaseNameOfNoRotation(t *testing.T) {
	if got := phaseName(pb.RotateCAResponse_PHASE_NONE); got != "none" {
		t.Errorf("phaseName(PHASE_NONE) = %q, want none", got)
	}
}

// TestCARotationEndedByAnswerClearsAlert: a view that reports no rotation
// clears a stalled alert, as the rotation is over.
func TestCARotationEndedByAnswerClearsAlert(t *testing.T) {
	w := newRotationWorld(t)
	w.state.cas = rotationRows(w, pb.RotateCAResponse_PHASE_TRUST, 25*time.Hour)
	w.rotation = func() (*pb.RotateCAResponse, error) {
		return rotationAnswer(w, pb.RotateCAResponse_PHASE_TRUST, 25*time.Hour), nil
	}
	w.lead()
	w.steps(2)
	w.expectAlert(KindCARotationStalled, SubjectCA, true, 2) // the level is the phase value: trust = 2

	w.rotation = func() (*pb.RotateCAResponse, error) {
		return &pb.RotateCAResponse{Phase: pb.RotateCAResponse_PHASE_NONE}, nil
	}
	w.steps(2)
	w.expectAlert(KindCARotationStalled, SubjectCA, false, 0)
}

// TestCARotationUsesRowsWithoutPhaseTime: an answer without the start of the
// phase is judged by the start stored in the CA rows.
func TestCARotationUsesRowsWithoutPhaseTime(t *testing.T) {
	w := newRotationWorld(t)
	w.state.cas = rotationRows(w, pb.RotateCAResponse_PHASE_ISSUE, 25*time.Hour)
	w.rotation = func() (*pb.RotateCAResponse, error) {
		return &pb.RotateCAResponse{Phase: pb.RotateCAResponse_PHASE_ISSUE}, nil
	}
	w.lead()
	w.steps(2)
	w.expectAlert(KindCARotationStalled, SubjectCA, true, 3) // issue = 3
}

// TestCARotationWithoutBlockersEncodesEmptyList: a stalled rotation without
// blockers gives an empty list, not null, in its details.
func TestCARotationWithoutBlockersEncodesEmptyList(t *testing.T) {
	w := newRotationWorld(t)
	w.state.cas = rotationRows(w, pb.RotateCAResponse_PHASE_TRUST, 25*time.Hour)
	w.rotation = func() (*pb.RotateCAResponse, error) {
		return &pb.RotateCAResponse{Phase: pb.RotateCAResponse_PHASE_TRUST, PhaseSinceMs: w.now.Add(-25 * time.Hour).UnixMilli()}, nil
	}
	w.lead()
	w.steps(2)
	var details map[string]json.RawMessage
	for _, cmd := range w.applier.cmds {
		if s := cmd.GetSetSystemAlert(); s != nil && s.GetKind() == KindCARotationStalled && s.GetActive() {
			if err := json.Unmarshal(s.GetDetailsJson(), &details); err != nil {
				t.Fatal(err)
			}
		}
	}
	if got := strings.TrimSpace(string(details["blockers"])); got != "[]" {
		t.Errorf("blockers encoded as %s, want []", got)
	}
}
