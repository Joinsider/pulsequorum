// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package cluster

import (
	"context"
	"encoding/json"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/store"
)

// Push monitor rules (ADR 0045). The API uses the constants; the FSM enforces
// them.
const (
	// PushMonitorType is the monitor type that receives pushes.
	PushMonitorType = "push"
	// MaxPushesPerCommand bounds one RecordPushes command.
	MaxPushesPerCommand = 500
	// MaxPushMessageRunes bounds the message of a push.
	MaxPushMessageRunes = 250
)

// ValidPushMessage reports whether s may be stored as the message of a push:
// valid UTF-8, at most MaxPushMessageRunes runes, no control characters.
func ValidPushMessage(s string) bool {
	if !utf8.ValidString(s) || utf8.RuneCountInString(s) > MaxPushMessageRunes {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// applySetPushToken sets the push token of a monitor of the command's tenant.
// A monitor of another tenant is not found.
func applySetPushToken(ctx context.Context, tx store.StateTx, cmd *pb.Command, c *pb.SetPushToken) (json.RawMessage, error) {
	if err := requireCommandLevel(ctx, tx, "push monitors", PushCommandLevel); err != nil {
		return nil, err
	}
	if cmd.GetTenantId() == "" {
		return nil, invalid("push token command without tenant")
	}
	if !validSHA256Hex(c.GetTokenHash()) {
		return nil, invalid("push token hash must be a SHA-256 digest in lower-case hex")
	}
	m, err := tx.GetMonitor(ctx, cmd.GetTenantId(), c.GetMonitorId())
	if err != nil {
		return nil, storeError(err)
	}
	if m.Type != PushMonitorType {
		return nil, invalid("monitor %s is not a push monitor", m.ID)
	}
	if err := tx.SetPushToken(ctx, m.TenantID, m.ID, c.GetTokenHash(), cmd.GetIssuedAtMs()); err != nil {
		return nil, storeError(err)
	}
	return json.RawMessage("{}"), nil
}

// applyRecordPushes stores the pushes of one flush. Only voters send it, as
// the system. Unknown monitors and outdated entries are skipped, so a monitor
// deleted in the meantime does not fail the pushes of the others.
func applyRecordPushes(ctx context.Context, tx store.StateTx, cmd *pb.Command, c *pb.RecordPushes) (json.RawMessage, error) {
	if err := requireCommandLevel(ctx, tx, "push monitors", PushCommandLevel); err != nil {
		return nil, err
	}
	if cmd.GetActor().GetKind() != pb.Actor_KIND_SYSTEM {
		return nil, invalid("recording pushes is only allowed for the system")
	}
	if n := len(c.GetPushes()); n == 0 || n > MaxPushesPerCommand {
		return nil, invalid("a command records 1 to %d pushes, got %d", MaxPushesPerCommand, n)
	}
	for _, p := range c.GetPushes() {
		if p.GetTenantId() == "" || p.GetMonitorId() == "" || p.GetReceivedMs() <= 0 || !ValidPushMessage(p.GetMessage()) {
			return nil, invalid("push without tenant, monitor or time, or with an invalid message")
		}
	}
	for _, p := range c.GetPushes() {
		_, err := tx.RecordPush(ctx, store.Push{
			TenantID: p.GetTenantId(), MonitorID: p.GetMonitorId(), ReceivedMs: p.GetReceivedMs(),
			Down: p.GetDown(), Message: p.GetMessage(), TokenHash: p.GetTokenHash(),
		})
		if err != nil {
			return nil, storeError(err)
		}
	}
	return json.RawMessage("{}"), nil
}

// NewSetPushToken builds the command that sets the push token of a monitor
// (ADR 0045). Only the hash of the token goes to Raft.
func NewSetPushToken(requestID, tenantID, monitorID, tokenHash string) *pb.Command {
	return stamp(&pb.Command{
		RequestId: requestID,
		TenantId:  tenantID,
		Payload:   &pb.Command_SetPushToken{SetPushToken: &pb.SetPushToken{MonitorId: monitorID, TokenHash: tokenHash}},
	})
}

// NewRecordPushes builds the system command that stores received pushes.
func NewRecordPushes(pushes []store.Push) *pb.Command {
	out := make([]*pb.RecordPushes_Push, 0, len(pushes))
	for _, p := range pushes {
		out = append(out, &pb.RecordPushes_Push{
			TenantId: p.TenantID, MonitorId: p.MonitorID, ReceivedMs: p.ReceivedMs, Down: p.Down, Message: p.Message,
			TokenHash: p.TokenHash,
		})
	}
	return stamp(&pb.Command{
		RequestId: uuid.NewString(),
		Actor:     &pb.Actor{Kind: pb.Actor_KIND_SYSTEM},
		Payload:   &pb.Command_RecordPushes{RecordPushes: &pb.RecordPushes{Pushes: out}},
	})
}
