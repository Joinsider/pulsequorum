// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/joinsider/pulsequorum/internal/store/sqlite/statedb"
)

// BackupCopyPattern is the file name pattern of export copies (ADR 0038).
const BackupCopyPattern = ".backup-*.db"

// backupCopySidecars are the suffixes SQLite may add next to a copy when it is
// opened or interrupted.
var backupCopySidecars = []string{"-wal", "-shm", "-journal"}

// BackupCopy writes a consistent VACUUM INTO copy of state.db into the data
// directory and returns its path. The file has mode 0600. The caller removes it.
func (s *StateStore) BackupCopy(ctx context.Context) (string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	dst, err := tempPath(filepath.Dir(s.path), BackupCopyPattern)
	if err != nil {
		return "", err
	}
	if err := s.vacuumInto(ctx, dst); err != nil {
		_ = os.Remove(dst)
		return "", fmt.Errorf("backup copy: %w", err)
	}
	// VACUUM INTO creates the file with the default umask; tighten it before
	// the caller reads it.
	if err := os.Chmod(dst, 0o600); err != nil {
		_ = os.Remove(dst)
		return "", fmt.Errorf("backup copy: chmod: %w", err)
	}
	return dst, nil
}

// OpenStateCopy opens a copy made by BackupCopy (or a snapshot file) read-only:
// no migrations, query_only, one connection. It serves AppliedIndex,
// CommandLevel and Fingerprint of the copy. Writes fail. The caller closes it.
func OpenStateCopy(ctx context.Context, path string) (*StateStore, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, fmt.Errorf("open state copy: %w", err)
	}
	db, err := Open(ctx, Options{Path: path, ReadConns: 1, ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("open state copy: %w", err)
	}
	return &StateStore{path: path, db: db, q: statedb.New(db.reader)}, nil
}

// ReadDB returns the read pool of the store for read-only queries from other
// packages. RestoreSnapshot replaces the pool; callers must not keep the
// returned handle across a restore.
func (s *StateStore) ReadDB() *sql.DB {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.db.reader
}

// RemoveStaleBackupCopies deletes leftover copies of an interrupted export from
// dataDir, together with their SQLite sidecar files. Other files are kept. It
// must only run while no export is in progress, such as at startup.
func RemoveStaleBackupCopies(dataDir string) error {
	entries, err := os.ReadDir(dataDir)
	if err != nil {
		return fmt.Errorf("remove stale backup copies: %w", err)
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		ok, err := filepath.Match(BackupCopyPattern, e.Name())
		if err != nil {
			return fmt.Errorf("remove stale backup copies: %w", err)
		}
		if !ok {
			continue
		}
		name := filepath.Join(dataDir, e.Name())
		for _, suffix := range append([]string{""}, backupCopySidecars...) {
			if err := os.Remove(name + suffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("remove stale backup copy: %w", err)
			}
		}
	}
	return nil
}
