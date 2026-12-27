// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package cluster

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/store"
)

// FA-CLU-05: a follower forwards only while its leader was heard recently.
func TestLeaderContactStale(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC)
	const heartbeat = time.Second

	tests := []struct {
		name string
		last time.Time
		want bool
	}{
		{"never contacted", time.Time{}, true},
		{"just now", now, false},
		{"within twice the heartbeat", now.Add(-2*heartbeat + time.Millisecond), false},
		{"exactly twice the heartbeat", now.Add(-2 * heartbeat), false},
		{"older than twice the heartbeat", now.Add(-2*heartbeat - time.Millisecond), true},
		{"long ago", now.Add(-time.Hour), true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := leaderContactStale(tc.last, now, heartbeat); got != tc.want {
				t.Errorf("leaderContactStale() = %v, want %v", got, tc.want)
			}
		})
	}
}

// ADR 0020: the leader stamps commands with the clock of its node, so a node
// whose clock is skewed records its own time in the replicated state.
func TestNodeStampsCommandsWithItsClock(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	dir := t.TempDir()
	st := openStore(t, dir)
	skewed := time.Date(2031, 5, 6, 7, 8, 9, 0, time.UTC)
	n, err := Start(ctx, Config{NodeID: "33333333-3333-3333-3333-333333333333", Advertise: "node1:9443", DataDir: dir,
		Timeout: 200 * time.Millisecond, Logger: slog.New(slog.DiscardHandler), RaftLogLevel: "error",
		Clock: func() time.Time { return skewed }}, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = n.Shutdown() }()
	if err := n.WaitLeader(ctx); err != nil {
		t.Fatal(err)
	}

	const id = "44444444-4444-4444-4444-444444444444"
	if _, err := n.Apply(ctx, NewRegisterNode("register:test", store.Node{ID: id, Name: "skewed", Role: store.NodeRoleVoter, Version: "test"})); err != nil {
		t.Fatal(err)
	}
	nodes, err := st.ListNodes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var got store.Node
	for _, r := range nodes {
		if r.ID == id {
			got = r
		}
	}
	if want := skewed.UnixMilli(); got.RegisteredMs != want {
		t.Errorf("RegisteredMs = %d, want the node clock %d", got.RegisteredMs, want)
	}
}

// ADR 0038, 4 step 5: RestoreState installs a state.db file as the new state.
// The file is taken before a second tenant is written, so the restore must
// remove that tenant again and bring back the earlier fingerprint.
func TestRestoreStateInstallsSnapshot(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	dir := t.TempDir()
	st := openStore(t, dir)
	n, err := Start(ctx, Config{NodeID: "55555555-5555-5555-5555-555555555555", Advertise: "node1:9443", DataDir: dir,
		Timeout: 200 * time.Millisecond, Logger: slog.New(slog.DiscardHandler), RaftLogLevel: "error"}, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = n.Shutdown() }()
	if err := n.WaitLeader(ctx); err != nil {
		t.Fatal(err)
	}
	putTenant := func(requestID, tenantID string) {
		t.Helper()
		cmd, err := NewPutTenant(requestID, tenantID, TenantDocument{Name: tenantID, Plan: "default"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := n.Apply(ctx, cmd); err != nil {
			t.Fatal(err)
		}
	}

	putTenant("restore:a", "tenant-a")
	snap := filepath.Join(t.TempDir(), "state.db")
	f, err := os.Create(snap) //nolint:gosec // G304: test file in a temporary directory
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteSnapshot(ctx, f); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	want, err := st.Fingerprint(ctx)
	if err != nil {
		t.Fatal(err)
	}

	putTenant("restore:b", "tenant-b")
	if _, err := st.GetTenant(ctx, "tenant-b"); err != nil {
		t.Fatalf("tenant-b before restore: %v", err)
	}

	if err := n.RestoreState(ctx, snap, 0, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetTenant(ctx, "tenant-b"); err == nil {
		t.Error("tenant-b survived the restore")
	}
	if _, err := st.GetTenant(ctx, "tenant-a"); err != nil {
		t.Errorf("tenant-a after restore: %v", err)
	}
	if got, _ := st.Fingerprint(ctx); got != want {
		t.Errorf("fingerprint after restore = %s, want %s", got, want)
	}

	idx, err := st.AppliedIndex(ctx)
	if err != nil {
		t.Fatal(err)
	}
	putTenant("restore:c", "tenant-c")
	if after, _ := st.AppliedIndex(ctx); after <= idx {
		t.Errorf("applied index after Apply = %d, want above %d", after, idx)
	}
	if _, err := st.GetTenant(ctx, "tenant-c"); err != nil {
		t.Errorf("tenant-c after restore: %v", err)
	}
}

// ADR 0038, 3B: on the leader the read index is taken after a Barrier and is at
// least the index of every command applied before the call.
func TestWaitReadIndexLeader(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	dir := t.TempDir()
	st := openStore(t, dir)
	n, err := Start(ctx, Config{NodeID: "66666666-6666-6666-6666-666666666666", Advertise: "node1:9443", DataDir: dir,
		Timeout: 200 * time.Millisecond, Logger: slog.New(slog.DiscardHandler), RaftLogLevel: "error"}, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = n.Shutdown() }()
	if err := n.WaitLeader(ctx); err != nil {
		t.Fatal(err)
	}

	cmd, err := NewPutTenant("readindex:a", "tenant-r", TenantDocument{Name: "r", Plan: "default"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := n.Apply(ctx, cmd)
	if err != nil {
		t.Fatal(err)
	}
	idx, err := n.WaitReadIndex(ctx, 5*time.Second)
	if err != nil {
		t.Fatalf("WaitReadIndex: %v", err)
	}
	if idx < res.Index {
		t.Errorf("read index = %d, want >= %d (the applied command)", idx, res.Index)
	}
	if applied := n.Status().AppliedIndex; applied < idx {
		t.Errorf("applied index = %d after WaitReadIndex returned %d", applied, idx)
	}
}

// A node without a leader cannot take a read index; the error is retryable.
func TestWaitReadIndexWithoutLeader(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	dir := t.TempDir()
	st := openStore(t, dir)
	n, err := Start(ctx, Config{NodeID: "77777777-7777-7777-7777-777777777777", Advertise: "node2:9443", DataDir: dir,
		Timeout: 200 * time.Millisecond, Join: true, Logger: slog.New(slog.DiscardHandler), RaftLogLevel: "error"}, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = n.Shutdown() }()

	_, err = n.WaitReadIndex(ctx, time.Second)
	if !errors.Is(err, ErrNotApplied) {
		t.Fatalf("WaitReadIndex without leader = %v, want ErrNotApplied", err)
	}
}

// TestNodeAccessorsSingleNode checks the observer, Changes and AppliedIndex
// accessors of a running node. The observer runs on the Raft apply goroutine,
// so the test hands its events over a channel instead of reading shared state.
func TestNodeAccessorsSingleNode(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	dir := t.TempDir()
	st := openStore(t, dir)
	n, err := Start(ctx, recoveryTestConfig(dir), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = n.Shutdown() }()
	if err := n.WaitLeader(ctx); err != nil {
		t.Fatal(err)
	}

	events := make(chan StateEvent, 10)
	n.OnStateChange(func(ev StateEvent) { events <- ev })

	tenant, err := NewPutTenant("na-tenant", "default", TenantDocument{Name: "Default", Plan: "default"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := n.Apply(ctx, tenant); err != nil {
		t.Fatal(err)
	}
	monitor, err := NewPutMonitor("na-monitor", "default", "m1", monitorDoc("one"), 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := n.Apply(ctx, monitor); err != nil {
		t.Fatal(err)
	}
	// The monitor creation signalled Changes; drop that signal so that the
	// wait below sees the status change only.
	select {
	case <-n.Changes():
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	res, err := n.Apply(ctx, stateChange(store.StatusPending, store.StatusDown, 2000, "i1"))
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-n.Changes():
	case <-ctx.Done():
		t.Fatal("Changes was not signalled after the status change")
	}
	// Events are sent in apply order: the monitor creation, then the status change.
	for _, want := range []store.MonitorStatus{store.StatusPending, store.StatusDown} {
		select {
		case ev := <-events:
			if ev.Status != want {
				t.Errorf("observed status = %q, want %q", ev.Status, want)
			}
		case <-ctx.Done():
			t.Fatalf("observer did not run for status %q", want)
		}
	}
	if got := n.AppliedIndex(); got < res.Index {
		t.Errorf("AppliedIndex() = %d, want >= %d", got, res.Index)
	}
}
