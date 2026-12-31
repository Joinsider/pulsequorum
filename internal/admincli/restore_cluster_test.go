// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package admincli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/joinsider/pulsequorum/internal/backup"
	"github.com/joinsider/pulsequorum/internal/config"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
)

// TestRunRestoreYesStreamsBackup: with --yes the backup is streamed to the
// local node: the start message carries the identity file, the chunks are the
// backup bytes, and the reply is printed.
func TestRunRestoreYesStreamsBackup(t *testing.T) {
	v := newVoterDataDir(t)
	identity, sealer := restoreTestIdentity(t)
	raw, err := os.ReadFile(identity) //nolint:gosec // G304: the test reads its own temporary file
	if err != nil {
		t.Fatal(err)
	}
	backupBytes := restoreTestBackup(t, sealer)
	in := restoreTestFile(t, backupBytes)
	fake := &fakeCluster{restoreResp: &pb.RestoreBackupResponse{
		BackupId:     restoreTestBackupID,
		Counts:       map[string]int64{"plan": 2},
		AppliedIndex: 7,
		SourceNode:   "n1",
	}}
	addr := startFakeCluster(t, v, fake)
	env, stdout, stderr := backupEnv("")

	err = runRestore(context.Background(), v.config(addr), []string{"--in", in, "--identity-file", identity, "--yes"}, env)
	if err != nil {
		t.Fatalf("restore: %v; stderr %q", err, stderr.String())
	}
	_, start, received := fake.snapshot()
	if !bytes.Equal(start.GetIdentity(), raw) || start.GetPassphrase() != "" {
		t.Errorf("start message does not carry the identity file")
	}
	if !bytes.Equal(received, backupBytes) {
		t.Errorf("streamed %d bytes, want the %d bytes of the backup", len(received), len(backupBytes))
	}
	out := stdout.String()
	for _, want := range []string{
		`restored backup "` + restoreTestBackupID + `" from "` + in + `" (source node "n1", applied index 7)`,
		"  plan                         2",
		"next steps:",
		"all users must sign in again",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "restore-metrics") {
		t.Errorf("stdout suggests restore-metrics for a backup without metrics:\n%s", out)
	}
	if strings.Contains(out, "dry run only") {
		t.Errorf("stdout still reports a dry run:\n%s", out)
	}
}

// TestRunRestoreYesPassphraseWithMetrics: a passphrase restore of a backup
// with metrics streams the passphrase and points to restore-metrics. The plan
// shows the metrics scope.
func TestRunRestoreYesPassphraseWithMetrics(t *testing.T) {
	v := newVoterDataDir(t)
	passFile := backupTestPassFile(t)
	env, _, _ := backupEnv("")
	choice, err := backupSealer(env, nil, "", passFile)
	if err != nil {
		t.Fatal(err)
	}
	in := restoreTestFile(t, rmSourceBackup(t, choice.Sealer, true))
	fake := &fakeCluster{}
	addr := startFakeCluster(t, v, fake)
	env, stdout, stderr := backupEnv("")

	err = runRestore(context.Background(), v.config(addr), []string{"--in", in, "--passphrase-file", passFile, "--yes"}, env)
	if err != nil {
		t.Fatalf("restore: %v; stderr %q", err, stderr.String())
	}
	_, start, _ := fake.snapshot()
	if start.GetPassphrase() != backupTestPassphrase || start.GetIdentity() != nil {
		t.Errorf("start message = %v, want the passphrase", start)
	}
	out := stdout.String()
	for _, want := range []string{"scope:           metrics from all", `on each voter run: pulsequorum admin restore-metrics --in "` + in + `"`} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout lacks %q:\n%s", want, out)
		}
	}
}

// TestRunRestoreYesRefusals: --yes needs an advertise address and a state
// directory, and the cluster's refusals reach the operator unchanged.
func TestRunRestoreYesRefusals(t *testing.T) {
	v := newVoterDataDir(t)
	identity, sealer := restoreTestIdentity(t)
	in := restoreTestFile(t, restoreTestBackup(t, sealer))
	args := []string{"--in", in, "--identity-file", identity, "--yes"}
	tests := []struct {
		name    string
		cfg     func() (dataDir, advertise string, refuse error)
		wantErr string
	}{
		{"no advertise address", func() (string, string, error) { return v.dir, "", nil }, "CLUSTER_ADVERTISE is not set"},
		{"no state", func() (string, string, error) {
			dir := t.TempDir()
			writeNodeID(t, dir, testNodeID)
			return dir, closedAddr(t), nil
		}, "no state in"},
		{"cluster not fresh", func() (string, string, error) {
			return v.dir, "", status.Error(codes.FailedPrecondition, "cluster has data")
		}, "this cluster is not fresh or this node is not its only member: cluster has data"},
		{"only the local node may restore", func() (string, string, error) {
			return v.dir, "", status.Error(codes.PermissionDenied, "only the local node may restore")
		}, "only the local node may restore"},
		{"node does not support restore", func() (string, string, error) {
			return v.dir, "", status.Error(codes.Unimplemented, "")
		}, "this node does not support restore"},
		{"node not reachable", func() (string, string, error) { return v.dir, closedAddr(t), nil }, "restore:"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dataDir, advertise, refuse := tc.cfg()
			if refuse != nil {
				fake := &fakeCluster{restoreErr: refuse}
				advertise = startFakeCluster(t, v, fake)
			}
			env, stdout, _ := backupEnv("")
			cfg := v.config(advertise)
			cfg.DataDir = dataDir
			err := runRestore(context.Background(), cfg, args, env)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want %q", err, tc.wantErr)
			}
			if !strings.Contains(stdout.String(), "backup_id:") {
				t.Errorf("the dry run plan is not printed before the refusal:\n%s", stdout.String())
			}
		})
	}
}

// TestRunRestoreNoNodeID: a data directory without node ID is refused before
// the cluster is dialed.
func TestRunRestoreNoNodeID(t *testing.T) {
	identity, sealer := restoreTestIdentity(t)
	in := restoreTestFile(t, restoreTestBackup(t, sealer))
	env, _, _ := backupEnv("")
	cfg := config.Config{DataDir: t.TempDir(), AuthMode: config.AuthLocal, ClusterAdvertise: closedAddr(t)}
	err := runRestore(context.Background(), cfg, []string{"--in", in, "--identity-file", identity, "--yes"}, env)
	if err == nil || !strings.Contains(err.Error(), "read node ID") {
		t.Fatalf("err = %v, want the node ID error", err)
	}
}

// restoreTestSummary is the verified content of a small backup without metrics.
func restoreTestSummary() backup.Summary {
	return backup.Summary{
		Header: backup.Header{
			BackupID:     restoreTestBackupID,
			CreatedMs:    1700000000000,
			SourceNode:   "n1",
			AppliedIndex: 7,
			CommandLevel: 12,
			AuthMode:     "local",
			Scope:        backup.Scope{CutoffMs: 1700000000000},
		},
		Counts: map[string]int64{"plan": 2},
	}
}

// TestRestoreKeyErrors: a missing or oversized identity file is refused before
// the backup is read.
func TestRestoreKeyErrors(t *testing.T) {
	env, _, _ := backupEnv("")
	if _, _, err := restoreKey(env, filepath.Join(t.TempDir(), "missing"), ""); err == nil || !strings.Contains(err.Error(), "read identity file") {
		t.Errorf("missing identity: err = %v", err)
	}
	big := restoreTestFile(t, bytes.Repeat([]byte("x"), maxIdentityFileBytes+1))
	if _, _, err := restoreKey(env, big, ""); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("oversized identity: err = %v", err)
	}
	garbage := restoreTestFile(t, []byte("not an identity\n"))
	if _, _, err := restoreKey(env, garbage, ""); err == nil {
		t.Error("garbage identity accepted")
	}
}

// TestReadLimitedFile: a file exactly at the limit is read, one byte more is
// refused, and a missing file is an error.
func TestReadLimitedFile(t *testing.T) {
	const limit = 16
	exact := restoreTestFile(t, bytes.Repeat([]byte("a"), limit))
	raw, err := readLimitedFile(exact, limit)
	if err != nil || len(raw) != limit {
		t.Fatalf("exact size: %d bytes, %v", len(raw), err)
	}
	over := restoreTestFile(t, bytes.Repeat([]byte("a"), limit+1))
	if _, err := readLimitedFile(over, limit); err == nil || !strings.Contains(err.Error(), "larger than 16 bytes") {
		t.Errorf("over the limit: err = %v", err)
	}
	if _, err := readLimitedFile(filepath.Join(t.TempDir(), "missing"), limit); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing file: err = %v", err)
	}
}

// TestMapRestoreErrorOther: an error without gRPC status and an unexpected
// status code are both reported as restore failures that keep the cause.
func TestMapRestoreErrorOther(t *testing.T) {
	boom := errors.New("connection reset")
	if err := mapRestoreError(boom); !errors.Is(err, boom) || !strings.HasPrefix(err.Error(), "restore:") {
		t.Errorf("plain error: %v", err)
	}
	err := mapRestoreError(status.Error(codes.Internal, "disk full"))
	if err == nil || !strings.HasPrefix(err.Error(), "restore:") || !strings.Contains(err.Error(), "disk full") {
		t.Errorf("internal status: %v", err)
	}
}

// TestPrintRestorePlanScope: the plan shows the metrics scope and the state
// only scope with their cutoffs.
func TestPrintRestorePlanScope(t *testing.T) {
	base := restoreTestSummary()
	tests := []struct {
		name    string
		metrics bool
		fromMs  int64
		want    string
	}{
		{"state only", false, 0, "scope:           state only"},
		{"metrics from all", true, 0, "scope:           metrics from all"},
		{"metrics from a time", true, 1700000000000, "scope:           metrics from 2023-11-14T22:13:20Z"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := base
			s.Header.Scope.Metrics = tc.metrics
			s.Header.Scope.MetricsFromMs = tc.fromMs
			var out bytes.Buffer
			printRestorePlan(&out, s)
			if !strings.Contains(out.String(), tc.want) {
				t.Errorf("plan lacks %q:\n%s", tc.want, out.String())
			}
			if !strings.Contains(out.String(), "cutoff:          2023-11-14T22:13:20Z") {
				t.Errorf("plan lacks the cutoff:\n%s", out.String())
			}
		})
	}
}
