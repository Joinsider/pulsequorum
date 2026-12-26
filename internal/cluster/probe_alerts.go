// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package cluster

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"

	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/store"
)

// ProbeAlertResult is the result of SetProbeAlert. Changed is false if the
// alert already had the active state of the command (or the tenant is suspended).
type ProbeAlertResult struct {
	Changed bool `json:"changed"`
}

// NewSetProbeAlert builds the command that records a change of an offline
// alert for a private probe (FA-PRB-06, ADR 0035). Only the leader proposes it.
// The request ID is random per command so repeated transitions within the dedup
// window are still applied.
func NewSetProbeAlert(tenantID, probeID string, active bool, senderNodeID string) *pb.Command {
	return stamp(&pb.Command{
		RequestId: uuid.NewString(),
		TenantId:  tenantID,
		Actor:     &pb.Actor{Kind: pb.Actor_KIND_SYSTEM},
		Payload: &pb.Command_SetProbeAlert{SetProbeAlert: &pb.SetProbeAlert{
			ProbeId:      probeID,
			Active:       active,
			SenderNodeId: senderNodeID,
		}},
	})
}

func probeAlertKey(probeID string, since int64, active bool) string {
	suffix := "clear"
	if active {
		suffix = "active"
	}
	return fmt.Sprintf("probe:%s:%d:%s", probeID, since, suffix)
}

// applySetProbeAlert stores a change of a private probe offline alert and
// enqueues notifications for channels of the owning tenant subscribed to
// "probe_offline" (FA-PRB-06, ADR 0035).
func applySetProbeAlert(ctx context.Context, tx store.StateTx, cmd *pb.Command, s *pb.SetProbeAlert) (json.RawMessage, error) {
	n, tenantID, err := validateSetProbeAlert(ctx, tx, cmd, s)
	if err != nil {
		return nil, err
	}
	tn, err := tx.GetTenant(ctx, tenantID)
	if err != nil {
		return nil, storeError(err)
	}
	if tn.Suspended {
		return json.Marshal(ProbeAlertResult{Changed: false})
	}

	probeID := s.GetProbeId()
	prev, err := tx.GetProbeAlert(ctx, tenantID, probeID)
	exists := err == nil
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	active := s.GetActive()
	if (exists && prev.Active) == active {
		return json.Marshal(ProbeAlertResult{Changed: false})
	}

	now := cmd.GetIssuedAtMs()
	since := now
	if !active && exists {
		since = prev.SinceMs
	}
	key := probeAlertKey(probeID, since, active)

	if err := tx.PutProbeAlert(ctx, store.ProbeAlert{
		TenantID:  tenantID,
		ProbeID:   probeID,
		Active:    active,
		SinceMs:   since,
		UpdatedMs: now,
	}); err != nil {
		return nil, storeError(err)
	}
	change := probeOfflineChange{
		tenantID: tenantID, key: key, since: since, now: now,
		senderNodeID: s.GetSenderNodeId(), probe: n, active: active,
	}
	if err := enqueueProbeOfflineAlerts(ctx, tx, change); err != nil {
		return nil, err
	}
	return json.Marshal(ProbeAlertResult{Changed: true})
}

func validateSetProbeAlert(ctx context.Context, tx store.StateTx, cmd *pb.Command, s *pb.SetProbeAlert) (store.Node, string, error) {
	if err := requireCommandLevel(ctx, tx, "probe alerts", ProbeCommandLevel); err != nil {
		return store.Node{}, "", err
	}
	if cmd.GetActor().GetKind() != pb.Actor_KIND_SYSTEM {
		return store.Node{}, "", invalid("probe alerts can only be set by the system")
	}
	tenantID, probeID := cmd.GetTenantId(), s.GetProbeId()
	switch {
	case tenantID == "" || tenantID == store.SystemTenantID:
		return store.Node{}, "", invalid("probe alert requires a non-system tenant")
	case !isNodeID(probeID):
		return store.Node{}, "", invalid("invalid probe ID %q", probeID)
	}
	n, err := tx.GetNode(ctx, probeID)
	if err != nil {
		return store.Node{}, "", storeError(err)
	}
	if n.Role != store.NodeRoleProbe || n.OwnerTenantID != tenantID {
		return store.Node{}, "", invalid("probe %s does not belong to tenant %s", probeID, tenantID)
	}
	return n, tenantID, nil
}

// probeOfflineChange is one change of a private probe's offline alert, as
// enqueueProbeOfflineAlerts notifies it.
type probeOfflineChange struct {
	tenantID string
	// key is the alert key shared by all deliveries of the change.
	key string
	// since is the start of the offline period, now the time of the change.
	since, now   int64
	senderNodeID string
	probe        store.Node
	active       bool
}

// enqueueProbeOfflineAlerts enqueues the change for every channel of the tenant
// that is enabled and subscribed to probe_offline.
func enqueueProbeOfflineAlerts(ctx context.Context, tx store.StateTx, c probeOfflineChange) error {
	sender, err := buildConfirmedSender(ctx, tx, c.senderNodeID)
	if err != nil {
		return err
	}
	probeName := c.probe.Name
	if probeName == "" {
		probeName = c.probe.ID
	}
	payload, err := json.Marshal(AlertPayload{
		AlertID:   c.key,
		TenantID:  c.tenantID,
		Event:     store.EventProbeOffline,
		SinceMs:   c.since,
		Confirmed: true,
		Sender:    sender,
		Probe:     &ProbeAlertInfo{ID: c.probe.ID, Name: probeName, Active: c.active},
	})
	if err != nil {
		return err
	}
	channels, err := tx.ListChannels(ctx, c.tenantID)
	if err != nil {
		return storeError(err)
	}
	for _, ch := range channels {
		if ch.State == store.ChannelDisabled || !ch.Subscribes(store.EventProbeOffline) {
			continue
		}
		// A probe alert has no monitor; the outbox stores NULL for monitor_id.
		if err := enqueueAlertDelivery(ctx, tx, c.now, store.AlertDelivery{
			TenantID: c.tenantID, AlertKey: c.key, ChannelID: ch.ID, Payload: payload,
		}); err != nil {
			return storeError(err)
		}
	}
	return nil
}

func buildConfirmedSender(ctx context.Context, tx store.StateTx, senderNodeID string) (*AlertSender, error) {
	nodes, err := tx.ListNodes(ctx)
	if err != nil {
		return nil, fmt.Errorf("list nodes: %w", err)
	}
	sender := &AlertSender{NodeID: senderNodeID, Confirmed: true}
	for _, node := range nodes {
		if node.Role != store.NodeRoleVoter {
			continue
		}
		sender.TotalVoters++
		if node.Healthy {
			sender.ReachableVoters++
		}
	}
	return sender, nil
}
