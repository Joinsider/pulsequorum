// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package cluster

import (
	"context"
	"errors"
	"testing"

	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/store"
)

// setupMonitorStateFSM returns an FSM with tenant t1, the active monitor m1
// (PENDING) and the paused monitor mp (PAUSED).
func setupMonitorStateFSM(t *testing.T, level uint32) *alertFSM {
	t.Helper()
	h := setupProbeAlertFSM(t, level)
	h.putMonitor(1000, "t1", "m1")
	doc := monitorDoc("Paused")
	doc.Paused = true
	cmd, err := NewPutMonitor("monitor-paused", "t1", "mp", doc, 0)
	if err != nil {
		t.Fatal(err)
	}
	h.do(cmd, 1000, nil)
	return h
}

// TestSetMonitorStateRejections covers the deterministic rejections of a status
// change: invalid input, unknown or paused monitors and stale expectations.
func TestSetMonitorStateRejections(t *testing.T) {
	t.Parallel()
	incident := &store.Incident{ID: "i-reject"}
	tests := []struct {
		name     string
		change   StateChange
		wantCode string
	}{
		{"monitor missing", StateChange{TenantID: "t1", From: store.StatusPending, To: store.StatusUp}, CodeInvalid},
		{"status unknown", StateChange{TenantID: "t1", MonitorID: "m1", From: store.StatusPending, To: "BOGUS"}, CodeInvalid},
		{"status paused", StateChange{TenantID: "t1", MonitorID: "m1", From: store.StatusPending, To: store.StatusPaused}, CodeInvalid},
		{"down without incident", StateChange{TenantID: "t1", MonitorID: "m1", From: store.StatusPending, To: store.StatusDown}, CodeInvalid},
		{"monitor unknown", StateChange{TenantID: "t1", MonitorID: "nope", From: store.StatusPending, To: store.StatusUp}, CodeNotFound},
		{"monitor paused", StateChange{TenantID: "t1", MonitorID: "mp", From: store.StatusPaused, To: store.StatusUp}, CodeConflict},
		{"expectation differs", StateChange{TenantID: "t1", MonitorID: "m1", From: store.StatusUp, To: store.StatusDown, Incident: incident}, CodeConflict},
		{"already in state", StateChange{TenantID: "t1", MonitorID: "m1", From: store.StatusPending, To: store.StatusPending}, CodeInvalid},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := setupMonitorStateFSM(t, ProbeCommandLevel)
			res := h.apply(NewSetMonitorState(tt.change), 2000)
			if got := codeOf(res.Err); got != tt.wantCode {
				t.Fatalf("code = %q (err %v), want %q", got, res.Err, tt.wantCode)
			}
		})
	}
}

// TestSetMonitorStateReportsStoreErrors injects a store failure into each write
// of a status change and checks that the failure is passed on.
func TestSetMonitorStateReportsStoreErrors(t *testing.T) {
	t.Parallel()
	incident := &store.Incident{ID: "i-store"}
	tests := []struct {
		name  string
		level uint32
		// prepare runs before the failing change, to reach the branch.
		prepare func(h *alertFSM)
		change  StateChange
		fail    string
	}{
		{"monitor state read fails", ProbeCommandLevel, nil,
			StateChange{TenantID: "t1", MonitorID: "m1", From: store.StatusPending, To: store.StatusUp}, "GetMonitorState"},
		{"open incident resolution fails", ProbeCommandLevel,
			func(h *alertFSM) {
				h.changeState(1500, "t1", "m1", store.StatusPending, store.StatusDown, 1400, "i-prep")
			},
			StateChange{TenantID: "t1", MonitorID: "m1", From: store.StatusDown, To: store.StatusUp, SinceMs: 1600}, "ResolveIncident"},
		{"incident opening fails", ProbeCommandLevel, nil,
			StateChange{TenantID: "t1", MonitorID: "m1", From: store.StatusPending, To: store.StatusDown, SinceMs: 1600, Incident: incident}, "OpenIncident"},
		{"state write fails", ProbeCommandLevel, nil,
			StateChange{TenantID: "t1", MonitorID: "m1", From: store.StatusPending, To: store.StatusUp, SinceMs: 1600}, "PutMonitorState"},
		{"history pruning fails", ProbeCommandLevel, nil,
			StateChange{TenantID: "t1", MonitorID: "m1", From: store.StatusPending, To: store.StatusUp, SinceMs: 1600}, "PruneStatusHistory"},
		{"flapping check fails", FlappingCommandLevel, nil,
			StateChange{TenantID: "t1", MonitorID: "m1", From: store.StatusPending, To: store.StatusUp, SinceMs: 1600}, "StatusChangesSince"},
		{"recovery notification lookup fails", ProbeCommandLevel,
			func(h *alertFSM) {
				h.changeState(1500, "t1", "m1", store.StatusPending, store.StatusDown, 1400, "i-notify")
			},
			StateChange{TenantID: "t1", MonitorID: "m1", From: store.StatusDown, To: store.StatusUp, SinceMs: 1600}, "GetMonitor"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := setupMonitorStateFSM(t, tt.level)
			if tt.prepare != nil {
				tt.prepare(h)
			}
			cmd := NewSetMonitorState(tt.change)
			inTx(t, h, func(tx store.StateTx) {
				_, err := applySetMonitorState(h.ctx, faultyTx{StateTx: tx, fail: tt.fail}, cmd, cmd.GetSetMonitorState())
				if !errors.Is(err, errInjected) {
					t.Errorf("err = %v, want the injected store failure", err)
				}
			})
		})
	}
}

// TestUnhandledPayload covers the fallback of the dispatch for a command that
// no group handles.
func TestUnhandledPayload(t *testing.T) {
	t.Parallel()
	if got := codeOf(unhandledPayload(&pb.Command{})); got != CodeInvalid {
		t.Errorf("command without payload: code = %q, want %q", got, CodeInvalid)
	}
	cmd := &pb.Command{Payload: &pb.Command_Checkpoint{Checkpoint: &pb.Checkpoint{}}}
	err := unhandledPayload(cmd)
	if got := codeOf(err); got != CodeUnsupported {
		t.Errorf("unknown payload: code = %q, want %q", got, CodeUnsupported)
	}
}

func (f faultyTx) GetMonitor(ctx context.Context, tenantID, id string) (store.Monitor, error) {
	if f.fail == "GetMonitor" {
		return store.Monitor{}, errInjected
	}
	return f.StateTx.GetMonitor(ctx, tenantID, id)
}

func (f faultyTx) GetMonitorState(ctx context.Context, tenantID, monitorID string) (store.MonitorState, error) {
	if f.fail == "GetMonitorState" {
		return store.MonitorState{}, errInjected
	}
	return f.StateTx.GetMonitorState(ctx, tenantID, monitorID)
}

func (f faultyTx) StatusChangesSince(ctx context.Context, tenantID, monitorID string, fromMs int64) ([]store.StatusChange, error) {
	if f.fail == "StatusChangesSince" {
		return nil, errInjected
	}
	return f.StateTx.StatusChangesSince(ctx, tenantID, monitorID, fromMs)
}

func (f faultyTx) PruneStatusHistory(ctx context.Context, tenantID, monitorID string, beforeMs int64) error {
	if f.fail == "PruneStatusHistory" {
		return errInjected
	}
	return f.StateTx.PruneStatusHistory(ctx, tenantID, monitorID, beforeMs)
}

func (f faultyTx) OpenIncident(ctx context.Context, inc store.Incident) error {
	if f.fail == "OpenIncident" {
		return errInjected
	}
	return f.StateTx.OpenIncident(ctx, inc)
}

func (f faultyTx) ResolveIncident(ctx context.Context, tenantID, monitorID string, resolvedMs int64) error {
	if f.fail == "ResolveIncident" {
		return errInjected
	}
	return f.StateTx.ResolveIncident(ctx, tenantID, monitorID, resolvedMs)
}
