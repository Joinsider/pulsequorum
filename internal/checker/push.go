// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package checker

import (
	"context"
	"time"
)

// PushState is what this node knows about the pushes of a monitor (ADR 0045).
type PushState struct {
	// Last is the time of the newest push, zero before the first one.
	Last time.Time
	// Down and Message are what the sender reported with it.
	Down    bool
	Message string
	// SyncedFor is how long this node has been in contact with the leader
	// without a break. It is 0 without a leader: pushes may be missing then.
	SyncedFor time.Duration
}

// PushSource reads the replicated push state of a monitor.
type PushSource interface {
	PushState(ctx context.Context, tenantID, monitorID string) (PushState, error)
}

type monitorKey struct{}

type monitorRef struct{ tenantID, monitorID string }

// WithMonitor names the monitor a check runs for. Only checkers that read
// cluster state about their monitor need it; all others see just their
// configuration.
func WithMonitor(ctx context.Context, tenantID, monitorID string) context.Context {
	return context.WithValue(ctx, monitorKey{}, monitorRef{tenantID, monitorID})
}

// MonitorFrom returns the monitor set by WithMonitor.
func MonitorFrom(ctx context.Context) (tenantID, monitorID string, ok bool) {
	ref, ok := ctx.Value(monitorKey{}).(monitorRef)
	return ref.tenantID, ref.monitorID, ok
}
