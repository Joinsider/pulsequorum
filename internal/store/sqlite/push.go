// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package sqlite

import (
	"context"
	"database/sql"

	"github.com/joinsider/pulsequorum/internal/store"
	"github.com/joinsider/pulsequorum/internal/store/sqlite/statedb"
)

// SetPushToken sets or replaces the push token of a monitor (ADR 0045).
func (t *stateTx) SetPushToken(ctx context.Context, tenantID, monitorID, tokenHash string, tokenMs int64) error {
	return mapErr(t.q.SetPushToken(ctx, statedb.SetPushTokenParams{
		TenantID: tenantID, MonitorID: monitorID, TokenHash: tokenHash, TokenMs: tokenMs,
	}))
}

// RecordPush stores p if it is newer than the stored push.
func (t *stateTx) RecordPush(ctx context.Context, p store.Push) (bool, error) {
	n, err := t.q.RecordPush(ctx, statedb.RecordPushParams{
		LastMs:      sql.NullInt64{Int64: p.ReceivedMs, Valid: true},
		LastDown:    boolToInt(p.Down),
		LastMessage: p.Message,
		TenantID:    p.TenantID,
		MonitorID:   p.MonitorID,
		TokenHash:   p.TokenHash,
	})
	return n > 0, mapErr(err)
}

// GetPushMonitor returns the push state of a monitor of the tenant.
func (s *StateStore) GetPushMonitor(ctx context.Context, tenantID, monitorID string) (store.PushMonitor, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	r, err := s.q.GetPushMonitor(ctx, statedb.GetPushMonitorParams{TenantID: tenantID, MonitorID: monitorID})
	if err != nil {
		return store.PushMonitor{}, mapErr(err)
	}
	return pushMonitorFromRow(r), nil
}

// GetPushMonitorByToken returns the push state of the monitor with the token.
func (s *StateStore) GetPushMonitorByToken(ctx context.Context, tokenHash string) (store.PushMonitor, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	r, err := s.q.GetPushMonitorByToken(ctx, tokenHash)
	if err != nil {
		return store.PushMonitor{}, mapErr(err)
	}
	return pushMonitorFromRow(r), nil
}

func pushMonitorFromRow(r statedb.PushMonitor) store.PushMonitor {
	return store.PushMonitor{
		TenantID: r.TenantID, MonitorID: r.MonitorID, TokenHash: r.TokenHash, TokenMs: r.TokenMs,
		LastMs: r.LastMs.Int64, LastDown: r.LastDown != 0, LastMessage: r.LastMessage,
	}
}
