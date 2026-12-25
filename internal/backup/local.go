// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package backup

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"io/fs"
	"os"

	"github.com/joinsider/pulsequorum/internal/store/sqlite"
)

// localCopySidecars are the suffixes SQLite may add next to a copy of
// state.db (the same set as the sqlite package uses for stale copies).
var localCopySidecars = []string{"", "-wal", "-shm", "-journal"}

// ExportLocal exports from a voter's local stores (ADR 0038, "3. Export"):
// it makes a VACUUM INTO copy of state.db, reads meta and fingerprint from
// the copy, and always removes the copy afterwards, also on error or
// cancellation. metricsDB is the read pool of metrics.db; it may be nil when
// opts.Metrics is false. The caller is responsible for the read-index wait
// before calling (ADR 0038, 3B steps 1-2).
func ExportLocal(ctx context.Context, st *sqlite.StateStore, metricsDB *sql.DB, w io.Writer, opts Options) (res Result, err error) {
	path, err := st.BackupCopy(ctx)
	if err != nil {
		return Result{}, err
	}
	// Defers run last-in first-out: the copy is closed before its files are
	// removed. A failed removal is reported unless the export already failed.
	defer func() {
		if rmErr := removeCopy(path); rmErr != nil && err == nil {
			res, err = Result{}, rmErr
		}
	}()

	cp, err := sqlite.OpenStateCopy(ctx, path)
	if err != nil {
		return Result{}, err
	}
	defer func() { _ = cp.Close() }()

	fp, err := cp.Fingerprint(ctx)
	if err != nil {
		return Result{}, err
	}
	src := NewSQLiteSource(cp.ReadDB(), fp)

	var ms MetricsSource
	if metricsDB != nil {
		ms = NewSQLiteMetricsSource(metricsDB, 0)
	}
	return Export(ctx, src, ms, w, opts)
}

// removeCopy deletes the copy at path and its SQLite sidecar files. Files that
// do not exist are not an error.
func removeCopy(path string) error {
	for _, suffix := range localCopySidecars {
		if err := os.Remove(path + suffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}
