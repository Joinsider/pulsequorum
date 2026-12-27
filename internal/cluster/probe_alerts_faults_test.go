// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package cluster

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/joinsider/pulsequorum/internal/store"
)

func (f faultyTx) GetProbeAlert(ctx context.Context, tenantID, probeID string) (store.ProbeAlert, error) {
	if f.fail == "GetProbeAlert" {
		return store.ProbeAlert{}, errInjected
	}
	return f.StateTx.GetProbeAlert(ctx, tenantID, probeID)
}

func (f faultyTx) PutProbeAlert(ctx context.Context, a store.ProbeAlert) error {
	if f.fail == "PutProbeAlert" {
		return errInjected
	}
	return f.StateTx.PutProbeAlert(ctx, a)
}

func (f faultyTx) ListNodes(ctx context.Context) ([]store.Node, error) {
	if f.fail == "ListNodes" {
		return nil, errInjected
	}
	return f.StateTx.ListNodes(ctx)
}

func (f faultyTx) ListChannels(ctx context.Context, tenantID string) ([]store.NotificationChannel, error) {
	if f.fail == "ListChannels" {
		return nil, errInjected
	}
	return f.StateTx.ListChannels(ctx, tenantID)
}

func (f faultyTx) EnqueueAlert(ctx context.Context, a store.AlertDelivery) error {
	if f.fail == "EnqueueAlert" {
		return errInjected
	}
	return f.StateTx.EnqueueAlert(ctx, a)
}

// setupPrivateProbeAlertFSM returns an FSM in which the private probe p1 of
// tenant t1 exists and t1 has one channel subscribed to probe_offline.
func setupPrivateProbeAlertFSM(t *testing.T) *alertFSM {
	t.Helper()
	h := setupProbeAlertFSM(t, ProbeCommandLevel)
	h.do(NewRegisterNode("v1", store.Node{ID: "v1", Role: store.NodeRoleVoter}), 1100, nil)
	h.do(NewRegisterProbe("rp-t1", store.Node{ID: "p1", Name: "edge-1", OwnerTenantID: "t1"}), 1100, nil)
	h.putChannel(1200, "t1", "ch-sub", channel(store.EventProbeOffline), nil)
	return h
}

// TestSetProbeAlertReportsStoreErrors injects a store failure into each read and
// write of a probe alert change and checks that the failure is passed on.
func TestSetProbeAlertReportsStoreErrors(t *testing.T) {
	t.Parallel()
	for _, fail := range []string{"GetTenant", "GetProbeAlert", "PutProbeAlert", "ListNodes", "ListChannels", "EnqueueAlert"} {
		t.Run(fail, func(t *testing.T) {
			t.Parallel()
			h := setupPrivateProbeAlertFSM(t)
			cmd := NewSetProbeAlert("t1", "p1", true, "v1")
			inTx(t, h, func(tx store.StateTx) {
				_, err := applySetProbeAlert(h.ctx, faultyTx{StateTx: tx, fail: fail}, cmd, cmd.GetSetProbeAlert())
				if !errors.Is(err, errInjected) {
					t.Errorf("err = %v, want the injected store failure", err)
				}
			})
		})
	}
}

// TestEnqueueProbeOfflineAlertsFallsBackToProbeID covers a probe without a name:
// the alert then names the probe by its ID.
func TestEnqueueProbeOfflineAlertsFallsBackToProbeID(t *testing.T) {
	t.Parallel()
	h := setupPrivateProbeAlertFSM(t)
	inTx(t, h, func(tx store.StateTx) {
		err := enqueueProbeOfflineAlerts(h.ctx, tx, probeOfflineChange{
			tenantID: "t1", key: "probe:p-unnamed:1:active", since: 1, now: 1, senderNodeID: "v1",
			probe: store.Node{ID: "p-unnamed", OwnerTenantID: "t1"}, active: true,
		})
		if err != nil {
			t.Fatalf("enqueueProbeOfflineAlerts: %v", err)
		}
		a, err := tx.GetAlert(h.ctx, "probe:p-unnamed:1:active", "ch-sub")
		if err != nil {
			t.Fatalf("GetAlert: %v", err)
		}
		var payload AlertPayload
		if err := json.Unmarshal(a.Payload, &payload); err != nil {
			t.Fatalf("payload: %v", err)
		}
		if payload.Probe == nil || payload.Probe.ID != "p-unnamed" || payload.Probe.Name != "p-unnamed" || !payload.Probe.Active {
			t.Errorf("probe info = %+v, want the ID as name", payload.Probe)
		}
	})
}
