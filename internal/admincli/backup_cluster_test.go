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

	"github.com/google/uuid"

	"github.com/joinsider/pulsequorum/internal/backup"
	"github.com/joinsider/pulsequorum/internal/cluster"
	"github.com/joinsider/pulsequorum/internal/config"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/store/sqlite"
)

const backupTestPassphrase = "a passphrase of sixteen+"

// backupTestPassFile writes backupTestPassphrase to a new file.
func backupTestPassFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "pass")
	if err := os.WriteFile(path, []byte(backupTestPassphrase+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// openSealedBackup opens a passphrase backup and returns its summary.
func openSealedBackup(t *testing.T, sealed []byte) backup.Summary {
	t.Helper()
	opener, err := backup.WithPassphrase(backupTestPassphrase)
	if err != nil {
		t.Fatal(err)
	}
	sum, err := backup.Verify(context.Background(), bytes.NewReader(sealed), opener)
	if err != nil {
		t.Fatalf("verify written backup: %v", err)
	}
	return sum
}

// TestRunBackupWritesSealedFile: a backup of a voter goes to a new file with
// mode 0600, opens with its passphrase, and is recorded in the cluster audit
// log with the same backup ID.
func TestRunBackupWritesSealedFile(t *testing.T) {
	v := newVoterDataDir(t)
	v.setCommandLevel(t, cluster.BackupCommandLevel)
	fake := &fakeCluster{}
	addr := startFakeCluster(t, v, fake)
	out := filepath.Join(t.TempDir(), "backup.sealed")
	env, stdout, stderr := backupEnv("")

	err := runBackup(context.Background(), v.config(addr), []string{"--out", out, "--passphrase-file", backupTestPassFile(t)}, env)
	if err != nil {
		t.Fatalf("runBackup: %v; stderr %q", err, stderr.String())
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want nothing", stdout.String())
	}
	info, err := os.Stat(out)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("mode = %o, want 600", perm)
	}
	if _, err := os.Stat(out + partialSuffix); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("partial file left behind: %v", err)
	}
	sealed, err := readTestFile(out)
	if err != nil {
		t.Fatal(err)
	}
	sum := openSealedBackup(t, sealed)
	if sum.Header.SourceNode != v.nodeID {
		t.Errorf("source node = %q, want %q", sum.Header.SourceNode, v.nodeID)
	}
	if !strings.Contains(stderr.String(), "backup "+sum.Header.BackupID+" written to "+out) {
		t.Errorf("stderr lacks the summary line:\n%s", stderr.String())
	}

	applied, _, _ := fake.snapshot()
	if len(applied) != 1 {
		t.Fatalf("applied %d commands, want one RecordBackup", len(applied))
	}
	rb := applied[0].GetRecordBackup()
	if rb == nil {
		t.Fatalf("command = %v, want RecordBackup", applied[0])
	}
	if rb.GetBackupId() != sum.Header.BackupID || !rb.GetPassphrase() || rb.GetMetrics() {
		t.Errorf("audit record = %v, want backup %s encrypted with a passphrase without metrics", rb, sum.Header.BackupID)
	}
}

// TestRunBackupStdout: "--out -" writes the sealed backup to stdout and only
// the summary goes to stderr. The passphrase comes from stdin.
func TestRunBackupStdout(t *testing.T) {
	v := newVoterDataDir(t)
	fake := &fakeCluster{}
	addr := startFakeCluster(t, v, fake)
	env, stdout, stderr := backupEnv(backupTestPassphrase + "\n")

	err := runBackup(context.Background(), v.config(addr), []string{"--out", "-"}, env)
	if err != nil {
		t.Fatalf("runBackup: %v; stderr %q", err, stderr.String())
	}
	sum := openSealedBackup(t, stdout.Bytes())
	if !strings.Contains(stderr.String(), "written to stdout") {
		t.Errorf("stderr lacks the stdout destination:\n%s", stderr.String())
	}
	if !strings.Contains(stderr.String(), "applied index") {
		t.Errorf("stderr lacks the applied index:\n%s", stderr.String())
	}
	if sum.Header.SourceNode != v.nodeID {
		t.Errorf("source node = %q, want %q", sum.Header.SourceNode, v.nodeID)
	}
}

// TestRunBackupMetrics: --metrics with --metrics-since exports the metrics
// database and records the scope of the export.
func TestRunBackupMetrics(t *testing.T) {
	v := newVoterDataDir(t)
	v.setCommandLevel(t, cluster.BackupCommandLevel)
	m, err := sqlite.OpenMetrics(context.Background(), v.dir, sqlite.MetricsOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	fake := &fakeCluster{}
	addr := startFakeCluster(t, v, fake)
	out := filepath.Join(t.TempDir(), "backup.sealed")
	env, _, stderr := backupEnv("")

	args := []string{"--out", out, "--passphrase-file", backupTestPassFile(t), "--metrics", "--metrics-since", "1h"}
	if err := runBackup(context.Background(), v.config(addr), args, env); err != nil {
		t.Fatalf("runBackup: %v; stderr %q", err, stderr.String())
	}
	sealed, err := readTestFile(out)
	if err != nil {
		t.Fatal(err)
	}
	sum := openSealedBackup(t, sealed)
	if !sum.Header.Scope.Metrics || sum.Header.Scope.MetricsFromMs <= 0 {
		t.Errorf("scope = %+v, want metrics from a point in time", sum.Header.Scope)
	}
	applied, _, _ := fake.snapshot()
	if len(applied) != 1 || !applied[0].GetRecordBackup().GetMetrics() {
		t.Errorf("audit record does not mark the metrics: %v", applied)
	}
}

// TestRunBackupMetricsWithoutDatabase: --metrics fails before the file is
// created when the node has no metrics database.
func TestRunBackupMetricsWithoutDatabase(t *testing.T) {
	v := newVoterDataDir(t)
	fake := &fakeCluster{}
	addr := startFakeCluster(t, v, fake)
	out := filepath.Join(t.TempDir(), "backup.sealed")
	env, _, _ := backupEnv("")

	err := runBackup(context.Background(), v.config(addr), []string{"--out", out, "--passphrase-file", backupTestPassFile(t), "--metrics"}, env)
	if err == nil || !strings.Contains(err.Error(), "no metrics") {
		t.Fatalf("err = %v, want the missing metrics database", err)
	}
	if _, err := os.Stat(out); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("backup file exists after a failed start: %v", err)
	}
}

// TestRunBackupAuditBelowCommandLevel: a cluster too old for the audit record
// keeps the record local. The backup succeeds and nothing is applied.
func TestRunBackupAuditBelowCommandLevel(t *testing.T) {
	v := newVoterDataDir(t)
	v.setCommandLevel(t, cluster.BackupCommandLevel-1)
	fake := &fakeCluster{}
	addr := startFakeCluster(t, v, fake)
	out := filepath.Join(t.TempDir(), "backup.sealed")
	env, _, stderr := backupEnv("")

	if err := runBackup(context.Background(), v.config(addr), []string{"--out", out, "--passphrase-file", backupTestPassFile(t)}, env); err != nil {
		t.Fatalf("runBackup: %v; stderr %q", err, stderr.String())
	}
	if !strings.Contains(stderr.String(), "backup recorded locally only") {
		t.Errorf("stderr lacks the local-only warning:\n%s", stderr.String())
	}
	if applied, _, _ := fake.snapshot(); len(applied) != 0 {
		t.Errorf("applied %d commands below the command level, want none", len(applied))
	}
}

// TestRunBackupAuditRejected: when the leader rejects the audit record the
// backup file stays, the operator is warned, and the command fails.
func TestRunBackupAuditRejected(t *testing.T) {
	v := newVoterDataDir(t)
	v.setCommandLevel(t, cluster.BackupCommandLevel)
	fake := &fakeCluster{applyCode: cluster.CodeConflict}
	addr := startFakeCluster(t, v, fake)
	out := filepath.Join(t.TempDir(), "backup.sealed")
	env, _, stderr := backupEnv("")

	err := runBackup(context.Background(), v.config(addr), []string{"--out", out, "--passphrase-file", backupTestPassFile(t)}, env)
	if err == nil || !strings.Contains(err.Error(), "backup file is complete but unaudited") {
		t.Fatalf("err = %v, want the unaudited error", err)
	}
	if !strings.Contains(stderr.String(), "warning: backup") || !strings.Contains(stderr.String(), "is not in the cluster audit log") {
		t.Errorf("stderr lacks the audit warning:\n%s", stderr.String())
	}
	if _, err := os.Stat(out); err != nil {
		t.Errorf("complete backup file missing: %v", err)
	}
}

// TestRunBackupFailsBeforeFileWithoutCluster: a node that cannot reach its
// cluster or has no leader fails before any file is created.
func TestRunBackupFailsBeforeFileWithoutCluster(t *testing.T) {
	v := newVoterDataDir(t)
	noLeader := &fakeCluster{status: &pb.GetStatusResponse{NodeId: "fake"}}
	noLeaderAddr := startFakeCluster(t, v, noLeader)
	tests := []struct {
		name    string
		advert  string
		wantErr string
	}{
		{"node not running", closedAddr(t), "get status of"},
		{"no leader", noLeaderAddr, "no leader"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "backup.sealed")
			env, _, _ := backupEnv("")
			args := []string{"--out", out, "--passphrase-file", backupTestPassFile(t)}
			err := runBackup(context.Background(), v.config(tc.advert), args, env)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want %q", err, tc.wantErr)
			}
			if _, err := os.Stat(out); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("backup file exists: %v", err)
			}
		})
	}
}

// TestRunBackupNoStateOrNodeID: a data directory without state or node ID is
// refused, and the command creates nothing in it.
func TestRunBackupNoStateOrNodeID(t *testing.T) {
	tests := []struct {
		name    string
		withID  bool
		wantErr string
	}{
		{"no node ID", false, "read node ID"},
		{"no state", true, "no state in"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.withID {
				writeNodeID(t, dir, testNodeID)
			}
			before := dirEntries(t, dir)
			out := filepath.Join(t.TempDir(), "backup.sealed")
			env, _, _ := backupEnv("")
			err := runBackup(context.Background(), config.Config{DataDir: dir, ClusterAdvertise: closedAddr(t)},
				[]string{"--out", out, "--passphrase-file", backupTestPassFile(t)}, env)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want %q", err, tc.wantErr)
			}
			if after := dirEntries(t, dir); len(after) != len(before) {
				t.Errorf("data directory changed: %v -> %v", before, after)
			}
		})
	}
}

// TestRunBackupCanceledContext: a cancelled command writes no backup file.
func TestRunBackupCanceledContext(t *testing.T) {
	v := newVoterDataDir(t)
	fake := &fakeCluster{}
	addr := startFakeCluster(t, v, fake)
	out := filepath.Join(t.TempDir(), "backup.sealed")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	env, _, _ := backupEnv("")

	err := runBackup(ctx, v.config(addr), []string{"--out", out, "--passphrase-file", backupTestPassFile(t)}, env)
	if err == nil {
		t.Fatal("no error with a cancelled context")
	}
	if _, err := os.Stat(out); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("backup file exists after cancellation: %v", err)
	}
}

// TestRunBackupRefusesWithoutNodeCertificate: a node that has state but no
// cluster certificate yet cannot read from the cluster, so nothing is written.
func TestRunBackupRefusesWithoutNodeCertificate(t *testing.T) {
	dir := t.TempDir()
	writeNodeID(t, dir, uuid.NewString())
	state, err := sqlite.OpenState(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := state.Close(); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "backup.sealed")
	env, _, _ := backupEnv("")
	cfg := config.Config{DataDir: dir, AuthMode: config.AuthLocal}
	err = runBackup(context.Background(), cfg, []string{"--out", out, "--passphrase-file", backupTestPassFile(t)}, env)
	if err == nil {
		t.Fatal("runBackup without node certificate succeeded")
	}
	if _, err := os.Stat(out); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("backup file exists: %v", err)
	}
}

// TestRunBackupInvalidMasterKey: a master key that does not load stops the
// backup after the read index, before anything is exported or audited.
func TestRunBackupInvalidMasterKey(t *testing.T) {
	v := newVoterDataDir(t)
	v.setCommandLevel(t, cluster.BackupCommandLevel)
	fake := &fakeCluster{}
	addr := startFakeCluster(t, v, fake)
	cfg := v.config(addr)
	cfg.MasterKey = "not a key"
	out := filepath.Join(t.TempDir(), "backup.sealed")
	env, _, _ := backupEnv("")
	err := runBackup(context.Background(), cfg, []string{"--out", out, "--passphrase-file", backupTestPassFile(t)}, env)
	if err == nil || !strings.Contains(err.Error(), "master key:") {
		t.Fatalf("err = %v, want a master key error", err)
	}
	if applied, _, _ := fake.snapshot(); len(applied) != 0 {
		t.Errorf("applied %d commands, want none", len(applied))
	}
}

// TestRunBackupUnwritableOutput: a file that cannot be created stops the backup
// before the audit record is proposed.
func TestRunBackupUnwritableOutput(t *testing.T) {
	v := newVoterDataDir(t)
	v.setCommandLevel(t, cluster.BackupCommandLevel)
	fake := &fakeCluster{}
	addr := startFakeCluster(t, v, fake)
	out := filepath.Join(t.TempDir(), "missing", "backup.sealed")
	env, _, _ := backupEnv("")
	if err := runBackup(context.Background(), v.config(addr), []string{"--out", out, "--passphrase-file", backupTestPassFile(t)}, env); err == nil {
		t.Fatal("runBackup into a missing directory succeeded")
	}
	if applied, _, _ := fake.snapshot(); len(applied) != 0 {
		t.Errorf("applied %d commands, want none", len(applied))
	}
}
