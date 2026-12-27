// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package cluster

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/raft"
)

var errRecoveryFault = errors.New("injected state fault")

// faultyStateStore fails the state reads and the snapshot write it is given errors for.
type faultyStateStore struct {
	StateStore
	appliedErr, levelErr, snapshotErr error
}

func (s *faultyStateStore) AppliedIndex(ctx context.Context) (uint64, error) {
	if s.appliedErr != nil {
		return 0, s.appliedErr
	}
	return s.StateStore.AppliedIndex(ctx)
}

func (s *faultyStateStore) CommandLevel(ctx context.Context) (uint32, error) {
	if s.levelErr != nil {
		return 0, s.levelErr
	}
	return s.StateStore.CommandLevel(ctx)
}

func (s *faultyStateStore) WriteSnapshot(ctx context.Context, w io.Writer) error {
	if s.snapshotErr != nil {
		return s.snapshotErr
	}
	return s.StateStore.WriteSnapshot(ctx, w)
}

// stoppedNodeDir starts a single node in a new data directory, waits for it to
// lead and stops it, so that the directory holds Raft state for recovery.
func stoppedNodeDir(t *testing.T) (dir string, st StateStore) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	dir = t.TempDir()
	st = openStore(t, dir)
	n, err := Start(ctx, recoveryTestConfig(dir), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := n.WaitLeader(ctx); err != nil {
		t.Fatal(err)
	}
	if err := n.Shutdown(); err != nil {
		t.Fatal(err)
	}
	return dir, st
}

// entriesIn lists the names in dir.
func entriesIn(t *testing.T, dir string) []string {
	t.Helper()
	des, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, de := range des {
		names = append(names, de.Name())
	}
	return names
}

func TestRecoveryRevokeFileRoundTrip(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if _, ok, err := ReadRecoveryRevoke(dir); ok || err != nil {
		t.Fatalf("missing file: ok=%v err=%v, want no file and no error", ok, err)
	}
	want := RecoveryRevoke{NodeIDs: []string{"node-b", "node-c"}, RecoveredAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	if err := WriteRecoveryRevoke(dir, want); err != nil {
		t.Fatal(err)
	}
	got, ok, err := ReadRecoveryRevoke(dir)
	if err != nil || !ok || !slices.Equal(got.NodeIDs, want.NodeIDs) || !got.RecoveredAt.Equal(want.RecoveredAt) {
		t.Fatalf("read back %+v, %v, %v; want %+v", got, ok, err, want)
	}
	if err := RemoveRecoveryRevoke(dir); err != nil {
		t.Fatal(err)
	}
	if err := RemoveRecoveryRevoke(dir); err != nil {
		t.Errorf("removing a missing file: %v, want no error", err)
	}
	if _, ok, _ := ReadRecoveryRevoke(dir); ok {
		t.Error("file still present after removal")
	}
}

// TestRecoveryRevokeFileFailures: unreadable or corrupt files are errors, and a
// failed write leaves no temporary file behind.
func TestRecoveryRevokeFileFailures(t *testing.T) {
	t.Parallel()
	t.Run("corrupt JSON", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, RecoveryRevokeFile), []byte("{not json"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := ReadRecoveryRevoke(dir); err == nil {
			t.Error("corrupt file read without error")
		}
	})
	t.Run("file name is a directory", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, RecoveryRevokeFile), 0o700); err != nil {
			t.Fatal(err)
		}
		if _, _, err := ReadRecoveryRevoke(dir); err == nil {
			t.Error("reading a directory as the revoke file returned no error")
		}
		if err := WriteRecoveryRevoke(dir, RecoveryRevoke{NodeIDs: []string{"x"}}); err == nil {
			t.Error("writing over a directory returned no error")
		}
		for _, name := range entriesIn(t, dir) {
			if strings.Contains(name, ".tmp-") {
				t.Errorf("temporary file %s left behind", name)
			}
		}
	})
	t.Run("data directory does not exist", func(t *testing.T) {
		if err := WriteRecoveryRevoke(filepath.Join(t.TempDir(), "missing"), RecoveryRevoke{}); err == nil {
			t.Error("write into a missing directory returned no error")
		}
	})
	t.Run("removing a non-empty directory", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, RecoveryRevokeFile)
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(path, "keep"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := RemoveRecoveryRevoke(dir); err == nil {
			t.Error("removing a non-empty directory returned no error")
		}
	})
}

// TestInspectRaftFailures: inspection stops at each failing step, without
// changing the node's state.
func TestInspectRaftFailures(t *testing.T) {
	t.Parallel()
	t.Run("cancelled context", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := InspectRaft(ctx, t.TempDir(), recoveryTestNodeID, nil)
		if !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v, want context.Canceled", err)
		}
	})
	t.Run("raft path is a file", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "raft"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := InspectRaft(context.Background(), dir, recoveryTestNodeID, nil)
		if err == nil || !strings.Contains(err.Error(), "inspect raft state") {
			t.Errorf("err = %v, want an inspection error", err)
		}
	})
	t.Run("corrupt log database", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "raft"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "raft", "raft.db"), []byte("garbage"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := InspectRaft(context.Background(), dir, recoveryTestNodeID, nil)
		if err == nil || !strings.Contains(err.Error(), "open raft log store") {
			t.Errorf("err = %v, want a log store error", err)
		}
	})
	t.Run("state reads fail", func(t *testing.T) {
		dir, st := stoppedNodeDir(t)
		tests := []struct {
			name string
			st   *faultyStateStore
			want string
		}{
			{name: "applied index", st: &faultyStateStore{StateStore: st, appliedErr: errRecoveryFault}, want: "read applied index"},
			{name: "command level", st: &faultyStateStore{StateStore: st, levelErr: errRecoveryFault}, want: "read command level"},
		}
		for _, tc := range tests {
			_, err := InspectRaft(context.Background(), dir, recoveryTestNodeID, tc.st)
			if !errors.Is(err, errRecoveryFault) || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("%s: err = %v, want %q wrapping the fault", tc.name, err, tc.want)
			}
		}
	})
}

// TestRecoverRefusesBeforeChanging: a node that is not in its last
// configuration, a taken backup name and a failing backup leave the data
// directory without a backup.
func TestRecoverRefusesBeforeChanging(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	backupName := recoveryBackupPrefix + now.UTC().Format(recoveryBackupLayout)

	t.Run("not a member of the last configuration", func(t *testing.T) {
		dir, st := stoppedNodeDir(t)
		other := "66666666-6666-4666-8666-666666666666"
		_, _, err := Recover(context.Background(), dir, other, st, slog.New(slog.DiscardHandler), now)
		if err == nil || !strings.Contains(err.Error(), "not a member") {
			t.Fatalf("Recover err = %v, want the membership refusal", err)
		}
		if names := entriesIn(t, dir); slices.Contains(names, backupName) {
			t.Error("a backup was written for a refused recovery")
		}
	})

	t.Run("backup name taken", func(t *testing.T) {
		dir, st := stoppedNodeDir(t)
		if err := os.Mkdir(filepath.Join(dir, backupName), 0o700); err != nil {
			t.Fatal(err)
		}
		_, _, err := Recover(context.Background(), dir, recoveryTestNodeID, st, slog.New(slog.DiscardHandler), now)
		if err == nil || !strings.Contains(err.Error(), "create backup directory") {
			t.Fatalf("Recover err = %v, want the backup directory error", err)
		}
	})

	t.Run("raft state holds a symbolic link", func(t *testing.T) {
		dir, st := stoppedNodeDir(t)
		if err := os.Symlink(filepath.Join(dir, "raft"), filepath.Join(dir, "raft", "loop")); err != nil {
			t.Fatal(err)
		}
		_, backup, err := Recover(context.Background(), dir, recoveryTestNodeID, st, slog.New(slog.DiscardHandler), now)
		if err == nil || !strings.Contains(err.Error(), "back up raft state") {
			t.Fatalf("Recover err = %v, want the raft backup error", err)
		}
		if backup != "" {
			t.Errorf("backup %q returned for a failed backup", backup)
		}
		if names := entriesIn(t, dir); slices.Contains(names, backupName) {
			t.Error("the partial backup was not removed")
		}
	})

	t.Run("state snapshot fails", func(t *testing.T) {
		dir, st := stoppedNodeDir(t)
		failing := &faultyStateStore{StateStore: st, snapshotErr: errRecoveryFault}
		_, _, err := Recover(context.Background(), dir, recoveryTestNodeID, failing, slog.New(slog.DiscardHandler), now)
		if !errors.Is(err, errRecoveryFault) || !strings.Contains(err.Error(), "back up state.db") {
			t.Fatalf("Recover err = %v, want the state backup fault", err)
		}
		if names := entriesIn(t, dir); slices.Contains(names, backupName) {
			t.Error("the partial backup was not removed")
		}
	})
}

// TestRecoverReportsRevokeFileFailure: the cluster is recovered, but a revoke
// file that cannot be written is reported, with the backup that was made.
func TestRecoverReportsRevokeFileFailure(t *testing.T) {
	t.Parallel()
	dir, st := stoppedNodeDir(t)
	plantConfigurationEntry(t, dir,
		raft.Server{Suffrage: raft.Voter, ID: "node-c", Address: "node-c:9443"},
		raft.Server{Suffrage: raft.Voter, ID: recoveryTestNodeID, Address: "node1:9443"},
	)
	// A directory where the revoke file goes makes the final rename fail.
	if err := os.Mkdir(filepath.Join(dir, RecoveryRevokeFile), 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	plan, backup, err := Recover(context.Background(), dir, recoveryTestNodeID, st, slog.New(slog.DiscardHandler), now)
	if err == nil || !strings.Contains(err.Error(), "record revoked nodes") {
		t.Fatalf("Recover err = %v, want the revoke file error", err)
	}
	if !slices.Equal(plan.Removed, []string{"node-c"}) {
		t.Errorf("Removed = %v, want [node-c]", plan.Removed)
	}
	if backup == "" {
		t.Error("no backup directory returned although the backup was made")
	}
}
