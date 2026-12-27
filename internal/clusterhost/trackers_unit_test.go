// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package clusterhost

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/cluster"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/secrets"
	"github.com/joinsider/pulsequorum/internal/selfcheck"
	"github.com/joinsider/pulsequorum/internal/store/sqlite"
	"github.com/joinsider/pulsequorum/internal/sysalert"
)

// The trackers keep the newest answer of each peer and drop answers older than
// clockMaxAge when they are read. These tests use fixed times only.

var trackNow = time.Date(2030, 3, 1, 12, 0, 0, 0, time.UTC)

// stale returns a time older than clockMaxAge before trackNow.
func stale() time.Time { return trackNow.Add(-clockMaxAge - time.Second) }

func TestSignalTrackerDropsStaleAnswers(t *testing.T) {
	t.Parallel()
	var tr signalTracker
	tr.record("fresh", sysalert.Signals{NodeID: "fresh", AnsweredAt: trackNow.Add(-time.Second)})
	tr.record("old", sysalert.Signals{NodeID: "old", AnsweredAt: stale()})

	got := tr.snapshot(trackNow)
	if _, ok := got["fresh"]; !ok || len(got) != 1 {
		t.Fatalf("snapshot = %v, want only the fresh peer", got)
	}
	// The stale answer is gone for good, not just hidden.
	if again := tr.snapshot(trackNow.Add(-clockMaxAge)); len(again) != 1 {
		t.Errorf("second snapshot = %v, want the fresh peer alone", again)
	}
}

func TestSelfCheckTrackerDropsStaleAnswers(t *testing.T) {
	t.Parallel()
	var tr selfCheckTracker
	tr.record("fresh", selfcheck.Remote{ReceivedAt: trackNow})
	tr.record("old", selfcheck.Remote{ReceivedAt: stale()})

	got := tr.snapshot(trackNow)
	if _, ok := got["fresh"]; !ok || len(got) != 1 {
		t.Fatalf("snapshot = %v, want only the fresh peer", got)
	}
	if again := tr.snapshot(trackNow.Add(-clockMaxAge)); len(again) != 1 {
		t.Errorf("second snapshot = %v, want the fresh peer alone", again)
	}
}

func TestSSRFTrackerKeepsOnlyFreshSettings(t *testing.T) {
	t.Parallel()
	var tr ssrfTracker
	tr.record("on", true, trackNow)
	tr.record("off", false, trackNow.Add(-time.Minute))
	tr.record("old", true, stale())

	got := tr.snapshot(trackNow)
	want := map[string]bool{"on": true, "off": false}
	if len(got) != len(want) || got["on"] != true || got["off"] != false {
		t.Errorf("snapshot = %v, want %v", got, want)
	}
	if again := tr.snapshot(trackNow.Add(-clockMaxAge)); len(again) != 2 {
		t.Errorf("second snapshot = %v, want the two fresh settings", again)
	}
}

func TestProbeSessionTrackerDropsStaleVoters(t *testing.T) {
	t.Parallel()
	var tr probeSessionTracker
	sessions := []*pb.ProbeSession{{NodeId: "probe-1", LastMessageMs: 10}}
	tr.record("voter-a", sessions, trackNow)
	tr.record("voter-b", []*pb.ProbeSession{{NodeId: "probe-2", LastMessageMs: 20}}, stale())

	got := tr.snapshot(trackNow)
	if len(got) != 1 || got["probe-1"].ConnectedVoterID != "voter-a" {
		t.Fatalf("snapshot = %+v, want probe-1 on voter-a only", got)
	}
	if again := tr.snapshot(trackNow.Add(-clockMaxAge)); len(again) != 1 {
		t.Errorf("second snapshot = %+v, want probe-1 alone", again)
	}
}

// TestPublicOriginNormalizes: a valid public URL yields its origin, anything
// else yields the empty string, which Start reports.
func TestPublicOriginNormalizes(t *testing.T) {
	t.Parallel()
	if got := publicOrigin(""); got != "" {
		t.Errorf("publicOrigin(\"\") = %q, want empty", got)
	}
	if got := publicOrigin("ftp://status.example.org"); got != "" {
		t.Errorf("publicOrigin(ftp) = %q, want empty", got)
	}
	want, err := cluster.NormalizePublicOrigin("https://status.example.org")
	if err != nil {
		t.Fatal(err)
	}
	if got := publicOrigin("https://status.example.org"); got != want || got == "" {
		t.Errorf("publicOrigin(https) = %q, want %q", got, want)
	}
}

func TestCommandVersionOverride(t *testing.T) {
	t.Parallel()
	if got := commandVersion(0); got != cluster.CommandVersion {
		t.Errorf("commandVersion(0) = %d, want %d", got, cluster.CommandVersion)
	}
	if got := commandVersion(7); got != 7 {
		t.Errorf("commandVersion(7) = %d, want the override 7", got)
	}
}

// TestPrepareRefusesBeforeJoining: a node with a damaged certificate, a damaged
// Raft database or a join without a token stops before it contacts a cluster.
func TestPrepareRefusesBeforeJoining(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	discard := slog.New(slog.DiscardHandler)
	const nodeID = "99999999-9999-4999-8999-999999999999"

	t.Run("damaged node certificate", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "tls"), 0o700); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"node-key.pem", "node-cert.pem"} {
			if err := os.WriteFile(filepath.Join(dir, "tls", name), []byte("damaged"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		_, err := Prepare(ctx, dir, nodeID, "n", "node:9443", JoinOptions{}, discard)
		if err == nil {
			t.Error("Prepare with a damaged certificate returned no error")
		}
	})

	t.Run("damaged Raft database", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "raft"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "raft", "raft.db"), []byte("damaged"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := Prepare(ctx, dir, nodeID, "n", "node:9443", JoinOptions{}, discard)
		if err == nil {
			t.Error("Prepare with a damaged Raft database returned no error")
		}
	})

	t.Run("join without token", func(t *testing.T) {
		dir := t.TempDir()
		_, err := Prepare(ctx, dir, nodeID, "n", "node:9443", JoinOptions{Seeds: []string{"seed:9443"}}, discard)
		if err == nil || !strings.Contains(err.Error(), "no join token") {
			t.Errorf("Prepare err = %v, want the missing token", err)
		}
	})
}

// TestPreparedCheckKEK: a voter whose master key differs from the cluster's
// key fingerprint is refused; without a reported fingerprint nothing is compared.
func TestPreparedCheckKEK(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	kek, err := secrets.LoadKEK(dir, "", "")
	if err != nil {
		t.Fatal(err)
	}
	other, err := secrets.LoadKEK("", "AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE=", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := (Prepared{KEKFingerprint: kek.Fingerprint}).CheckKEK(kek); err != nil {
		t.Errorf("matching key: CheckKEK = %v, want nil", err)
	}
	if err := (Prepared{}).CheckKEK(kek); err != nil {
		t.Errorf("no reported fingerprint: CheckKEK = %v, want nil", err)
	}
	if err := (Prepared{KEKFingerprint: other.Fingerprint}).CheckKEK(kek); err == nil || !strings.Contains(err.Error(), "differs") {
		t.Errorf("different key: CheckKEK = %v, want the mismatch", err)
	}
}

// TestRevokeRecoveredReportsUnreadableList: a revocation list that cannot be
// read is logged, and the node goes on without revoking.
func TestRevokeRecoveredReportsUnreadableList(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, cluster.RecoveryRevokeFile), 0o700); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	h := &Host{dataDir: dir, log: slog.New(slog.NewTextHandler(&logs, nil))}
	h.revokeRecovered(t.Context())
	if !strings.Contains(logs.String(), "reading the recovery revocation list failed") {
		t.Errorf("unreadable list not logged: %s", logs.String())
	}
	if _, err := os.Stat(filepath.Join(dir, cluster.RecoveryRevokeFile)); err != nil {
		t.Errorf("the unreadable list was removed: %v", err)
	}
}

// TestRevokeRecoveredWaitsForLeaderAndKeepsList: without a leader the list is
// kept and the revocation is retried until the context ends.
func TestRevokeRecoveredWaitsForLeaderAndKeepsList(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	list := cluster.RecoveryRevoke{NodeIDs: []string{"11111111-aaaa-4111-8111-111111111111"}, RecoveredAt: trackNow}
	if err := cluster.WriteRecoveryRevoke(dir, list); err != nil {
		t.Fatal(err)
	}
	// A joining node that never finds a leader in this test keeps the revocation waiting.
	nodeDir := t.TempDir()
	// The state store migrates on open; it gets the test lifetime, not the short wait.
	state, err := sqlite.OpenState(t.Context(), nodeDir)
	if err != nil {
		t.Fatal(err)
	}
	// Start reads the applied index with its context; only the revocation gets the short wait.
	node, err := cluster.Start(t.Context(), cluster.Config{
		NodeID: "22222222-bbbb-4222-8222-222222222222", Advertise: "node2:9443", DataDir: nodeDir,
		Timeout: 200 * time.Millisecond, Join: true, Logger: slog.New(slog.DiscardHandler), RaftLogLevel: "error",
	}, state, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = node.Shutdown() }()

	// The wait starts after the node is up, so that the first attempt is made.
	ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
	defer cancel()
	var logs bytes.Buffer
	h := &Host{Node: node, dataDir: dir, log: slog.New(slog.NewTextHandler(&logs, nil))}
	h.revokeRecovered(ctx)

	if !strings.Contains(logs.String(), "retrying") {
		t.Errorf("no retry logged while there is no leader: %s", logs.String())
	}
	if _, ok, err := cluster.ReadRecoveryRevoke(dir); err != nil || !ok {
		t.Errorf("list after the wait = %v, %v; want the list kept", ok, err)
	}
}

// TestHostViewsReadTheTrackers: the views a host serves are the fresh answers of
// its trackers, and a probe session without a local gateway reports no buffer.
func TestHostViewsReadTheTrackers(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	nodeDir := t.TempDir()
	state, err := sqlite.OpenState(ctx, nodeDir)
	if err != nil {
		t.Fatal(err)
	}
	node, err := cluster.Start(ctx, cluster.Config{
		NodeID: "33333333-cccc-4333-8333-333333333333", Advertise: "node3:9443", DataDir: nodeDir,
		Timeout: 200 * time.Millisecond, Join: true, Logger: slog.New(slog.DiscardHandler), RaftLogLevel: "error",
	}, state, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = node.Shutdown() }()

	h := &Host{Node: node, clock: func() time.Time { return trackNow }}
	h.probeSessions.record("voter-a", []*pb.ProbeSession{{NodeId: "probe-1", ConnectedSinceMs: 5, LastMessageMs: 9}}, trackNow)
	h.selfChecks.record("voter-b", selfcheck.Remote{ReceivedAt: trackNow})
	h.ssrf.record("voter-b", true, trackNow)
	h.ssrfProtection = false

	views := h.ProbeSessionViews()
	want := ProbeSessionView{ConnectedVoterID: "voter-a", ConnectedSinceMs: 5, LastMessageMs: 9}
	if got, ok := views["probe-1"]; !ok || got.ConnectedVoterID != want.ConnectedVoterID || got.ConnectedSinceMs != want.ConnectedSinceMs ||
		got.LastMessageMs != want.LastMessageMs || got.Buffer != nil {
		t.Errorf("probe view = %+v, want %+v without buffer", got, want)
	}
	if _, ok := h.PeerSelfChecks()["voter-b"]; !ok {
		t.Errorf("PeerSelfChecks = %v, want voter-b", h.PeerSelfChecks())
	}
	ssrf := h.SSRFProtectionByNode()
	if !ssrf["voter-b"] || ssrf[node.ID()] {
		t.Errorf("SSRFProtectionByNode = %v, want voter-b on and this node off", ssrf)
	}
}
