// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package sysalert

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/cluster"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/store"
)

// newRotationWorld is a world on the command level that has CA rotations.
func newRotationWorld(t *testing.T) *world {
	t.Helper()
	w := newWorld(t)
	w.level = cluster.CARotationCommandLevel
	return w
}

// rotationRows returns the CA rows of a rotation in the given phase that
// started ago before the world's clock. The old CA is activated long before.
func rotationRows(w *world, phase pb.RotateCAResponse_Phase, ago time.Duration) []store.ClusterCA {
	start := w.now.Add(-ago).UnixMilli()
	const old = int64(1)
	switch phase {
	case pb.RotateCAResponse_PHASE_TRUST:
		// The new CA is next since start; the active one is the old CA.
		return []store.ClusterCA{
			{Fingerprint: "a", State: store.CAStateActive, ActivatedMs: old, CreatedMs: old},
			{Fingerprint: "b", State: store.CAStateNext, CreatedMs: start},
		}
	case pb.RotateCAResponse_PHASE_ISSUE:
		// The new CA became active at start; the old CA is previous.
		return []store.ClusterCA{
			{Fingerprint: "b", State: store.CAStateActive, ActivatedMs: start, CreatedMs: old},
			{Fingerprint: "a", State: store.CAStatePrevious, ActivatedMs: old, CreatedMs: old},
		}
	default:
		// Rolled back at start: the old CA is active again, the new one is next
		// and was active before.
		return []store.ClusterCA{
			{Fingerprint: "a", State: store.CAStateActive, ActivatedMs: start, CreatedMs: old},
			{Fingerprint: "b", State: store.CAStateNext, ActivatedMs: old, CreatedMs: old},
		}
	}
}

// rotationAnswer is the answer of CARotator.View for a phase that started ago.
func rotationAnswer(w *world, phase pb.RotateCAResponse_Phase, ago time.Duration) *pb.RotateCAResponse {
	return &pb.RotateCAResponse{
		Phase:        phase,
		PhaseSinceMs: w.now.Add(-ago).UnixMilli(),
		Blockers:     []string{"voter n2 does not trust the new CA yet"},
	}
}

// TestCARotationStalled is the table of ca_rotation_stalled: the 24 hour
// threshold, each phase including abort, the cases without a rotation, and the
// command level below which no rotation exists.
func TestCARotationStalled(t *testing.T) {
	tests := []struct {
		name      string
		cas       func(w *world) []store.ClusterCA
		phase     pb.RotateCAResponse_Phase
		ago       time.Duration
		level     uint32
		wantCalls bool
		wantLevel int
		wantAlert bool
	}{
		{name: "no rotation", cas: func(_ *world) []store.ClusterCA {
			return []store.ClusterCA{{State: store.CAStateActive, CreatedMs: 1}}
		}},
		{name: "trust below 24 h", cas: func(w *world) []store.ClusterCA {
			return rotationRows(w, pb.RotateCAResponse_PHASE_TRUST, 23*time.Hour)
		}, phase: pb.RotateCAResponse_PHASE_TRUST, ago: 23 * time.Hour},
		{name: "trust above 24 h", cas: func(w *world) []store.ClusterCA {
			return rotationRows(w, pb.RotateCAResponse_PHASE_TRUST, 25*time.Hour)
		}, phase: pb.RotateCAResponse_PHASE_TRUST, ago: 25 * time.Hour, wantCalls: true, wantLevel: 2, wantAlert: true},
		{name: "issue above 24 h", cas: func(w *world) []store.ClusterCA {
			return rotationRows(w, pb.RotateCAResponse_PHASE_ISSUE, 25*time.Hour)
		}, phase: pb.RotateCAResponse_PHASE_ISSUE, ago: 25 * time.Hour, wantCalls: true, wantLevel: 3, wantAlert: true},
		{name: "abort above 24 h", cas: func(w *world) []store.ClusterCA {
			return rotationRows(w, pb.RotateCAResponse_PHASE_ABORT, 25*time.Hour)
		}, phase: pb.RotateCAResponse_PHASE_ABORT, ago: 25 * time.Hour, wantCalls: true, wantLevel: 4, wantAlert: true},
		{name: "abort below 24 h", cas: func(w *world) []store.ClusterCA {
			return rotationRows(w, pb.RotateCAResponse_PHASE_ABORT, 2*time.Hour)
		}, phase: pb.RotateCAResponse_PHASE_ABORT, ago: 2 * time.Hour},
		{name: "view says the phase is young", cas: func(w *world) []store.ClusterCA {
			return rotationRows(w, pb.RotateCAResponse_PHASE_TRUST, 25*time.Hour)
		}, phase: pb.RotateCAResponse_PHASE_TRUST, ago: time.Hour, wantCalls: true},
		{name: "view says no rotation", cas: func(w *world) []store.ClusterCA {
			return rotationRows(w, pb.RotateCAResponse_PHASE_TRUST, 25*time.Hour)
		}, phase: pb.RotateCAResponse_PHASE_NONE, ago: 25 * time.Hour, wantCalls: true},
		{name: "below the command level of rotations", cas: func(w *world) []store.ClusterCA {
			return rotationRows(w, pb.RotateCAResponse_PHASE_TRUST, 25*time.Hour)
		}, phase: pb.RotateCAResponse_PHASE_TRUST, ago: 25 * time.Hour, level: cluster.CARotationCommandLevel - 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newRotationWorld(t)
			if tt.level != 0 {
				w.level = tt.level
			}
			w.state.cas = tt.cas(w)
			w.rotation = func() (*pb.RotateCAResponse, error) { return rotationAnswer(w, tt.phase, tt.ago), nil }
			w.lead()
			w.steps(2)
			w.expectAlert(KindCARotationStalled, SubjectCA, tt.wantAlert, tt.wantLevel)
			if got := w.rotationCalls > 0; got != tt.wantCalls {
				t.Errorf("View called = %v, want %v", got, tt.wantCalls)
			}
		})
	}
}

// TestCARotationStalledDetails: the alert names the phase and the blockers.
func TestCARotationStalledDetails(t *testing.T) {
	w := newRotationWorld(t)
	w.state.cas = rotationRows(w, pb.RotateCAResponse_PHASE_TRUST, 25*time.Hour)
	w.rotation = func() (*pb.RotateCAResponse, error) {
		return rotationAnswer(w, pb.RotateCAResponse_PHASE_TRUST, 25*time.Hour), nil
	}
	w.lead()
	w.steps(2)
	var details struct {
		Phase    string   `json:"phase"`
		Blockers []string `json:"blockers"`
	}
	found := false
	for _, cmd := range w.applier.cmds {
		if s := cmd.GetSetSystemAlert(); s != nil && s.GetKind() == KindCARotationStalled && s.GetActive() {
			found = true
			if err := json.Unmarshal(s.GetDetailsJson(), &details); err != nil {
				t.Fatal(err)
			}
		}
	}
	if !found {
		t.Fatal("no active ca_rotation_stalled command")
	}
	if details.Phase != "trust" {
		t.Errorf("phase = %q, want trust", details.Phase)
	}
	if len(details.Blockers) != 1 || details.Blockers[0] != "voter n2 does not trust the new CA yet" {
		t.Errorf("blockers = %v", details.Blockers)
	}
}

// TestCARotationStalledViewError: a failing View keeps the alert as it is, so
// an unanswered voter neither clears nor raises it.
func TestCARotationStalledViewError(t *testing.T) {
	w := newRotationWorld(t)
	w.state.cas = rotationRows(w, pb.RotateCAResponse_PHASE_ISSUE, 25*time.Hour)
	w.rotation = func() (*pb.RotateCAResponse, error) {
		return rotationAnswer(w, pb.RotateCAResponse_PHASE_ISSUE, 25*time.Hour), nil
	}
	w.lead()
	w.steps(2)
	w.expectAlert(KindCARotationStalled, SubjectCA, true, 3)

	w.rotation = func() (*pb.RotateCAResponse, error) { return nil, errors.New("voter unreachable") }
	w.steps(5)
	w.expectAlert(KindCARotationStalled, SubjectCA, true, 3)
	if !strings.Contains(w.logs.String(), "read CA rotation") {
		t.Errorf("View error not logged: %s", w.logs.String())
	}

	// Without an alert yet, a failing View raises nothing.
	w2 := newRotationWorld(t)
	w2.state.cas = rotationRows(w2, pb.RotateCAResponse_PHASE_TRUST, 25*time.Hour)
	w2.rotation = func() (*pb.RotateCAResponse, error) { return nil, errors.New("voter unreachable") }
	w2.lead()
	w2.steps(3)
	w2.expectAlert(KindCARotationStalled, SubjectCA, false, 0)
}

// TestCARotationStalledResolves: the alert clears when the rotation ends, that
// is when the old CA is removed and one CA remains, and then View is not asked.
func TestCARotationStalledResolves(t *testing.T) {
	w := newRotationWorld(t)
	w.state.cas = rotationRows(w, pb.RotateCAResponse_PHASE_ISSUE, 25*time.Hour)
	w.rotation = func() (*pb.RotateCAResponse, error) {
		return rotationAnswer(w, pb.RotateCAResponse_PHASE_ISSUE, 25*time.Hour), nil
	}
	w.lead()
	w.steps(2)
	w.expectAlert(KindCARotationStalled, SubjectCA, true, 3)

	w.state.cas = w.state.cas[:1]
	calls := w.rotationCalls
	w.steps(2)
	w.expectAlert(KindCARotationStalled, SubjectCA, false, 0)
	if w.rotationCalls != calls {
		t.Errorf("View asked %d times after the rotation ended, want none", w.rotationCalls-calls)
	}
}

// TestCertExpiryUsesActiveCA: with two CAs the expiry of the active one counts,
// not that of the next or previous one.
func TestCertExpiryUsesActiveCA(t *testing.T) {
	far := 365 * 24 * time.Hour
	soon := 12 * time.Hour
	tests := []struct {
		name      string
		active    time.Duration
		other     time.Duration
		otherSt   store.CAState
		wantAlert bool
	}{
		{name: "previous expires, active is fine", active: far, other: soon, otherSt: store.CAStatePrevious},
		{name: "next expires, active is fine", active: far, other: soon, otherSt: store.CAStateNext},
		{name: "active expires, previous is fine", active: soon, other: far, otherSt: store.CAStatePrevious, wantAlert: true},
		{name: "active expires, next is fine", active: soon, other: far, otherSt: store.CAStateNext, wantAlert: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newRotationWorld(t)
			// ListClusterCAs returns the active CA first.
			w.state.cas = []store.ClusterCA{
				{CertDER: caCert(t, w.now.Add(tt.active)), State: store.CAStateActive, CreatedMs: 1},
				{CertDER: caCert(t, w.now.Add(tt.other)), State: tt.otherSt, CreatedMs: 2},
			}
			w.lead()
			w.steps(2)
			w.expectAlert(KindCertExpiry, SubjectCA, tt.wantAlert, 1)
		})
	}
}
