// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package sqlite

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// stFailWriter accepts limit bytes and then fails, like a full disk.
type stFailWriter struct {
	limit, n int
}

func (w *stFailWriter) Write(p []byte) (int, error) {
	if w.n+len(p) > w.limit {
		return 0, errors.New("disk full")
	}
	w.n += len(p)
	return len(p), nil
}

// stDropTable drops table on the writer connection of s. Foreign keys are off,
// so the drop does not depend on the rows of the other tables.
func stDropTable(t *testing.T, s *StateStore, table string) {
	t.Helper()
	ctx := t.Context()
	conn, err := s.db.writer.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys = OFF"); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, "DROP TABLE "+table); err != nil {
		t.Fatalf("drop %s: %v", table, err)
	}
}

// stTempFiles lists the files of dir whose names start with prefix.
func stTempFiles(t *testing.T, dir, prefix string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), prefix) {
			out = append(out, e.Name())
		}
	}
	return out
}

func TestCheckRestorableReadFailures(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		drop    string
		wantErr string
	}{
		{name: "tenants unreadable", drop: "tenants", wantErr: "read tenants"},
		{name: "plans unreadable", drop: "plans", wantErr: "read plans"},
		{name: "nodes unreadable", drop: "nodes", wantErr: "count nodes"},
		{name: "monitors unreadable", drop: "monitors", wantErr: "count monitors"},
		{name: "restore marker unreadable", drop: "fsm_meta", wantErr: "restore marker"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := openState(t, t.TempDir())
			stDropTable(t, s, tt.drop)
			err := s.CheckRestorable(t.Context(), restoreSelfNode)
			if err == nil || errors.Is(err, ErrNotFresh) || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("CheckRestorable = %v, want a read error containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestCheckRestorableOnClosedStore(t *testing.T) {
	t.Parallel()
	s := openState(t, t.TempDir())
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := s.CheckRestorable(context.Background(), restoreSelfNode); err == nil {
		t.Fatal("CheckRestorable on a closed store succeeded")
	}
	if _, _, err := s.RestoreMarker(context.Background()); err == nil {
		t.Fatal("RestoreMarker on a closed store succeeded")
	}
}

func TestRestoreMarkerReadFailure(t *testing.T) {
	t.Parallel()
	s := openState(t, t.TempDir())
	stDropTable(t, s, "fsm_meta")
	_, _, err := s.RestoreMarker(t.Context())
	if err == nil || !strings.Contains(err.Error(), "read restore marker") {
		t.Fatalf("RestoreMarker = %v, want a read error", err)
	}
}

func TestBackupCopyFailureLeavesNoFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := openState(t, dir)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.BackupCopy(t.Context()); err == nil {
		t.Fatal("BackupCopy on a closed store succeeded")
	}
	if left := stTempFiles(t, dir, ".backup-"); len(left) != 0 {
		t.Errorf("copies left behind after a failed BackupCopy: %v", left)
	}
}

func TestOpenStateCopyRejectsNonDatabase(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "junk.db")
	if err := os.WriteFile(path, []byte("this is not a sqlite database, only padding text........."), 0o600); err != nil {
		t.Fatal(err)
	}
	// The open may be lazy, so the damage must surface on the first read at the latest.
	cp, err := OpenStateCopy(t.Context(), path)
	if err != nil {
		return
	}
	t.Cleanup(func() { _ = cp.Close() })
	if _, err := cp.Fingerprint(t.Context()); err == nil {
		t.Fatal("reading a file that is not a database succeeded")
	}
}

func TestWriteSnapshotFailures(t *testing.T) {
	t.Parallel()
	t.Run("store closed", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		s := openState(t, dir)
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		var sink stFailWriter
		if err := s.WriteSnapshot(t.Context(), &sink); err == nil {
			t.Fatal("WriteSnapshot on a closed store succeeded")
		}
		if left := stTempFiles(t, dir, ".snapshot-"); len(left) != 0 {
			t.Errorf("temporary snapshot left behind: %v", left)
		}
	})
	t.Run("writer fails", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		s := openState(t, dir)
		err := s.WriteSnapshot(t.Context(), &stFailWriter{limit: 16})
		if err == nil || !strings.Contains(err.Error(), "copy") {
			t.Fatalf("WriteSnapshot to a failing writer: err = %v, want a copy error", err)
		}
		if left := stTempFiles(t, dir, ".snapshot-"); len(left) != 0 {
			t.Errorf("temporary snapshot left behind: %v", left)
		}
	})
}

func TestRemoveStaleBackupCopiesFailures(t *testing.T) {
	t.Parallel()
	t.Run("missing directory", func(t *testing.T) {
		t.Parallel()
		if err := RemoveStaleBackupCopies(filepath.Join(t.TempDir(), "missing")); err == nil {
			t.Fatal("RemoveStaleBackupCopies accepted a missing directory")
		}
	})
	t.Run("sidecar cannot be removed", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		stale := filepath.Join(dir, ".backup-9.db")
		if err := os.WriteFile(stale, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		// A non-empty directory where the -wal sidecar belongs: os.Remove fails
		// with an error other than "does not exist", which must be reported.
		wal := stale + "-wal"
		if err := os.Mkdir(wal, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(wal, "inner"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := RemoveStaleBackupCopies(dir); err == nil {
			t.Fatal("RemoveStaleBackupCopies ignored a sidecar it could not remove")
		}
	})
}

func TestRemoveStaleBackupCopiesSkipsDirectories(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	// A directory that matches the copy pattern is not a copy and stays.
	keep := filepath.Join(dir, ".backup-keep.db")
	if err := os.Mkdir(keep, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := RemoveStaleBackupCopies(dir); err != nil {
		t.Fatalf("RemoveStaleBackupCopies: %v", err)
	}
	if fi, err := os.Stat(keep); err != nil || !fi.IsDir() {
		t.Errorf("directory matching the pattern was removed: %v", err)
	}
}
