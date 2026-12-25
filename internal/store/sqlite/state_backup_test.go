// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package sqlite

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/joinsider/pulsequorum/internal/store"
)

func TestBackupCopy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	src := openState(t, dir)
	if err := src.Update(ctx, func(tx store.StateTx) error {
		if err := tx.SetAppliedIndex(ctx, 42); err != nil {
			return err
		}
		return tx.SetCommandLevel(ctx, 3)
	}); err != nil {
		t.Fatalf("Update: %v", err)
	}

	path, err := src.BackupCopy(ctx)
	if err != nil {
		t.Fatalf("BackupCopy: %v", err)
	}
	if filepath.Dir(path) != dir {
		t.Errorf("copy dir = %s; want %s", filepath.Dir(path), dir)
	}
	if ok, _ := filepath.Match(BackupCopyPattern, filepath.Base(path)); !ok {
		t.Errorf("copy name %s does not match %s", filepath.Base(path), BackupCopyPattern)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat copy: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("copy mode = %o; want 600", perm)
	}

	cp, err := OpenStateCopy(ctx, path)
	if err != nil {
		t.Fatalf("OpenStateCopy: %v", err)
	}
	t.Cleanup(func() { _ = cp.Close() })

	srcFP, err := src.Fingerprint(ctx)
	if err != nil {
		t.Fatalf("source Fingerprint: %v", err)
	}
	cpFP, err := cp.Fingerprint(ctx)
	if err != nil {
		t.Fatalf("copy Fingerprint: %v", err)
	}
	if cpFP != srcFP {
		t.Errorf("copy Fingerprint = %s; want %s", cpFP, srcFP)
	}
	if idx, err := cp.AppliedIndex(ctx); err != nil || idx != 42 {
		t.Errorf("copy AppliedIndex = %d, %v; want 42", idx, err)
	}
	if level, err := cp.CommandLevel(ctx); err != nil || level != 3 {
		t.Errorf("copy CommandLevel = %d, %v; want 3", level, err)
	}

	// Writes into the copy must fail, through the store and the read pool.
	if err := cp.Update(ctx, func(tx store.StateTx) error {
		return tx.SetCommandLevel(ctx, 9)
	}); err == nil {
		t.Error("Update on copy succeeded; want error")
	}
	if _, err := cp.ReadDB().ExecContext(ctx, "DELETE FROM fsm_meta"); err == nil {
		t.Error("DELETE on copy succeeded; want error")
	}

	// The copy is independent of later writes to the live store.
	if err := src.Update(ctx, func(tx store.StateTx) error {
		return tx.SetCommandLevel(ctx, 4)
	}); err != nil {
		t.Fatalf("Update source: %v", err)
	}
	if level, err := cp.CommandLevel(ctx); err != nil || level != 3 {
		t.Errorf("copy CommandLevel after source write = %d, %v; want 3", level, err)
	}
}

func TestOpenStateCopyMissingFile(t *testing.T) {
	t.Parallel()
	if _, err := OpenStateCopy(context.Background(), filepath.Join(t.TempDir(), "missing.db")); err == nil {
		t.Fatal("OpenStateCopy on missing file succeeded; want error")
	}
}

func TestRemoveStaleBackupCopies(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	stale := []string{".backup-1.db", ".backup-1.db-wal", ".backup-1.db-shm"}
	kept := []string{"state.db", ".snapshot-2.db", "backup-3.db", ".restore-4.db"}
	for _, name := range append(append([]string{}, stale...), kept...) {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if err := RemoveStaleBackupCopies(dir); err != nil {
		t.Fatalf("RemoveStaleBackupCopies: %v", err)
	}
	for _, name := range stale {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Errorf("%s still exists; want removed", name)
		}
	}
	for _, name := range kept {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("%s: %v; want kept", name, err)
		}
	}
	// Running again on a clean directory is not an error.
	if err := RemoveStaleBackupCopies(dir); err != nil {
		t.Errorf("second RemoveStaleBackupCopies: %v", err)
	}
}
