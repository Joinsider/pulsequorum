// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package backup

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/cluster"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
)

// rstErrNode wraps fakeRestoreNode and lets a test fail one of its calls.
type rstErrNode struct {
	fakeRestoreNode
	membersErr error
	restoreErr error
	applyErr   error
	// applyResErr is returned inside the ApplyResult, as the FSM reports a rejected command.
	applyResErr error
	// leaderAfter is the number of IsLeader calls that answer true; later
	// calls answer false, as if leadership was lost during the build.
	leaderAfter int
	leaderCalls int
}

func (n *rstErrNode) IsLeader() bool {
	n.leaderCalls++
	if n.leaderAfter > 0 {
		return n.leaderCalls <= n.leaderAfter
	}
	return n.fakeRestoreNode.IsLeader()
}

func (n *rstErrNode) Members() ([]cluster.Member, uint64, error) {
	if n.membersErr != nil {
		return nil, 0, n.membersErr
	}
	return n.fakeRestoreNode.Members()
}

func (n *rstErrNode) RestoreState(ctx context.Context, path string, minIndex uint64, d time.Duration) error {
	if n.restoreErr != nil {
		n.mu.Lock()
		n.restored = append(n.restored, path)
		n.mu.Unlock()
		return n.restoreErr
	}
	return n.fakeRestoreNode.RestoreState(ctx, path, minIndex, d)
}

func (n *rstErrNode) Apply(ctx context.Context, cmd *pb.Command) (cluster.ApplyResult, error) {
	if n.applyErr != nil {
		return cluster.ApplyResult{}, n.applyErr
	}
	if n.applyResErr != nil {
		return cluster.ApplyResult{Err: n.applyResErr}, nil
	}
	return n.fakeRestoreNode.Apply(ctx, cmd)
}

func rstLeader() *rstErrNode {
	return &rstErrNode{fakeRestoreNode: fakeRestoreNode{id: "n1", leader: true, members: rstSelf()}}
}

func TestRestoreFailuresLeaveStateUntouched(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		node    func() *rstErrNode
		data    func(data []byte) []byte
		wantErr string
		restore bool // RestoreState was reached
	}{
		{
			name:    "raft configuration unreadable",
			node:    func() *rstErrNode { n := rstLeader(); n.membersErr = errors.New("boom"); return n },
			data:    func(d []byte) []byte { return d },
			wantErr: "read raft configuration",
		},
		{
			name:    "leadership lost while the file was built",
			node:    func() *rstErrNode { n := rstLeader(); n.leaderAfter = 1; return n },
			data:    func(d []byte) []byte { return d },
			wantErr: ErrRestoreNotLeader.Error(),
		},
		{
			name:    "truncated backup",
			node:    rstLeader,
			data:    func(d []byte) []byte { return d[:len(d)/2] },
			wantErr: "",
		},
		{
			name:    "raft install fails",
			node:    func() *rstErrNode { n := rstLeader(); n.restoreErr = errors.New("snapshot"); return n },
			data:    func(d []byte) []byte { return d },
			wantErr: "install restored state",
			restore: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			st, dir := rstLiveStore(t, cluster.BackupCommandLevel)
			data, o := rstBackup(t)
			node := tt.node()
			r := &Restorer{Node: node, State: st, KEK: expKEK(t), Log: slog.New(slog.DiscardHandler)}

			_, err := r.Restore(t.Context(), bytes.NewReader(tt.data(data)), o)
			if err == nil {
				t.Fatal("Restore succeeded, want an error")
			}
			if tt.wantErr != "" && !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want it to contain %q", err, tt.wantErr)
			}
			restored, applied := node.calls()
			if tt.restore {
				if len(restored) != 1 {
					t.Errorf("RestoreState calls = %d, want 1", len(restored))
				}
			} else if len(restored) != 0 {
				t.Errorf("RestoreState called after a failure before the install")
			}
			if len(applied) != 0 {
				t.Errorf("audit entry written after a failed restore")
			}
			expNoCopies(t, dir)
		})
	}
}

func TestRestoreAuditFailureReturnsSummary(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		node func() *rstErrNode
	}{
		{"apply fails", func() *rstErrNode { n := rstLeader(); n.applyErr = errors.New("raft busy"); return n }},
		{"apply result carries an error", func() *rstErrNode {
			n := rstLeader()
			n.applyResErr = errors.New("invalid")
			return n
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			st, dir := rstLiveStore(t, cluster.BackupCommandLevel)
			data, o := rstBackup(t)
			node := tt.node()
			r := &Restorer{Node: node, State: st, KEK: expKEK(t), Log: slog.New(slog.DiscardHandler)}

			sum, err := r.Restore(t.Context(), bytes.NewReader(data), o)
			if err == nil || !strings.Contains(err.Error(), "audit entry failed") {
				t.Fatalf("err = %v, want an audit failure", err)
			}
			// The state is already installed, so the caller still gets the summary.
			if sum.Header.BackupID != expBackupID {
				t.Errorf("summary = %+v, want the restored backup's header", sum.Header)
			}
			expNoCopies(t, dir)
		})
	}
}

func TestRestoreMetricsImportedWithState(t *testing.T) {
	t.Parallel()
	backup, opener, _ := mtBackup(t, true, func(db *sql.DB) { mtSeedSource(t, db) })
	st, _ := rstLiveStore(t, cluster.BackupCommandLevel)
	dirB := mtMetricsB(t, false)
	node := rstLeader()
	r := &Restorer{Node: node, State: st, KEK: expKEK(t), Log: slog.New(slog.DiscardHandler), DataDir: dirB}

	sum, err := r.Restore(t.Context(), bytes.NewReader(backup), opener)
	if err != nil {
		t.Fatalf("Restore with metrics: %v", err)
	}
	if !sum.Header.Scope.Metrics {
		t.Fatal("summary lacks the metrics scope")
	}
	dst := mtOpen(t, dirB)
	if got := mtMarker(t, dst); got != expBackupID {
		t.Errorf("metrics marker = %q, want %q", got, expBackupID)
	}
	if n := mtCount(t, dst, "minutes"); n != 2 {
		t.Errorf("minutes = %d, want the 2 imported minutes", n)
	}
	if _, applied := node.calls(); len(applied) != 1 {
		t.Errorf("audit entries = %d, want 1", len(applied))
	}
}

func TestRestoreMetricsFailureKeepsRestoredState(t *testing.T) {
	t.Parallel()
	backup, opener, _ := mtBackup(t, true, func(db *sql.DB) { mtSeedSource(t, db) })
	tests := []struct {
		name    string
		dataDir func(t *testing.T) string
		wantErr string
	}{
		{
			name:    "no data directory",
			dataDir: func(*testing.T) string { return "" },
			wantErr: "no data directory for metrics",
		},
		{
			name:    "metrics.db missing",
			dataDir: func(t *testing.T) string { return t.TempDir() },
			wantErr: "retry with",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			st, _ := rstLiveStore(t, cluster.BackupCommandLevel)
			node := rstLeader()
			r := &Restorer{Node: node, State: st, KEK: expKEK(t), Log: slog.New(slog.DiscardHandler),
				DataDir: tt.dataDir(t)}

			sum, err := r.Restore(t.Context(), bytes.NewReader(backup), opener)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want it to contain %q", err, tt.wantErr)
			}
			// The state was installed before the metrics failed: the summary
			// is returned so the operator sees what was restored.
			if sum.Header.BackupID != expBackupID {
				t.Errorf("summary = %+v, want the restored header", sum.Header)
			}
			if restored, _ := node.calls(); len(restored) != 1 {
				t.Errorf("RestoreState calls = %d, want 1", len(restored))
			}
		})
	}
}

func TestRestoreDefaultsLogger(t *testing.T) {
	t.Parallel()
	st, _ := rstLiveStore(t, cluster.BackupCommandLevel)
	node := rstLeader()
	data, o := rstBackup(t)
	r := &Restorer{Node: node, State: st, KEK: expKEK(t)} // no Log: the default logger is used
	if _, err := r.Restore(t.Context(), bytes.NewReader(data), o); err != nil {
		t.Fatalf("Restore without a logger: %v", err)
	}
}

func TestRestoreFileLifecycleOnBadSource(t *testing.T) {
	t.Parallel()
	st, dir := rstLiveStore(t, cluster.BackupCommandLevel)
	node := rstLeader()
	data, o := rstBackup(t)
	// Flip a byte in the middle of the ciphertext: the build must fail and
	// leave no restore copy behind.
	bad := append([]byte(nil), data...)
	bad[len(bad)/2] ^= 0xff
	r := &Restorer{Node: node, State: st, KEK: expKEK(t), Log: slog.New(slog.DiscardHandler)}
	if _, err := r.Restore(t.Context(), bytes.NewReader(bad), o); err == nil {
		t.Fatal("Restore accepted a tampered backup")
	}
	if restored, _ := node.calls(); len(restored) != 0 {
		t.Error("RestoreState called for a tampered backup")
	}
	expNoCopies(t, dir)
}

func TestRemoveStaleSpoolsKeepsOtherFiles(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	stale := filepath.Join(dir, ".restore-123.ucbak")
	keep := filepath.Join(dir, "state.db")
	subdir := filepath.Join(dir, ".restore-dir.ucbak")
	for _, p := range []string{stale, keep} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(subdir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := RemoveStaleSpools(dir); err != nil {
		t.Fatalf("RemoveStaleSpools: %v", err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("stale spool still present (err=%v)", err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Errorf("unrelated file removed: %v", err)
	}
	if fi, err := os.Stat(subdir); err != nil || !fi.IsDir() {
		t.Errorf("directory removed or changed: %v", err)
	}
}

func TestRemoveStaleSpoolsMissingDir(t *testing.T) {
	t.Parallel()
	if err := RemoveStaleSpools(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("RemoveStaleSpools accepted a missing directory")
	}
}

func TestSpoolRejectsDirectoryWithoutFile(t *testing.T) {
	t.Parallel()
	if _, err := Spool(filepath.Join(t.TempDir(), "missing"), func() ([]byte, error) {
		return nil, errors.New("unused")
	}); err == nil {
		t.Fatal("Spool created a file in a missing directory")
	}
}

func TestRemoveStaleSpoolsReportsRemoveFailure(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory write permissions")
	}
	dir := t.TempDir()
	stale := filepath.Join(dir, ".restore-789.ucbak")
	if err := os.WriteFile(stale, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Without write permission on the directory the stale file cannot be removed.
	if err := os.Chmod(dir, 0o500); err != nil { //nolint:gosec // G302: a read-only directory is the point of this test
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) }) //nolint:gosec // G302: restores owner permissions
	if err := RemoveStaleSpools(dir); err == nil {
		t.Fatal("RemoveStaleSpools ignored a file it could not remove")
	}
}
