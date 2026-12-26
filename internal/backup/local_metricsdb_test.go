// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package backup

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joinsider/pulsequorum/internal/store/sqlite"
)

func TestRemoveCopyDeletesSidecars(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "copy.db")
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := removeCopy(path); err != nil {
		t.Fatalf("removeCopy: %v", err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("directory after removeCopy: %v (err %v), want empty", entries, err)
	}
	// Missing files are not an error.
	if err := removeCopy(path); err != nil {
		t.Errorf("removeCopy of missing copy: %v", err)
	}
}

func TestRemoveCopyReportsUndeletableFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "copy.db")
	// A non-empty directory where a sidecar file should be cannot be removed
	// with os.Remove; the error must surface instead of being swallowed.
	sidecar := path + "-journal"
	if err := os.Mkdir(sidecar, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sidecar, "inner"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := removeCopy(path); err == nil {
		t.Fatal("removeCopy ignored a directory it could not remove")
	}
}

func TestExportLocalClosedStoreLeavesNoCopy(t *testing.T) {
	t.Parallel()
	kek := expKEK(t)
	st, dir, _ := expNewState(t, kek)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	_, sealer := expIdentity(t)
	var buf bytes.Buffer
	if _, err := ExportLocal(t.Context(), st, nil, &buf, expOptions(sealer, kek, false)); err == nil {
		t.Fatal("ExportLocal on a closed store succeeded")
	}
	if buf.Len() != 0 {
		t.Errorf("wrote %d bytes from a closed store", buf.Len())
	}
	expNoCopies(t, dir)
}

func TestExportLocalMetricsNeedsSourceWhenRequested(t *testing.T) {
	t.Parallel()
	kek := expKEK(t)
	st, dir, _ := expNewState(t, kek)
	_, sealer := expIdentity(t)
	var buf bytes.Buffer
	// Metrics requested, but no metrics database handed over.
	if _, err := ExportLocal(t.Context(), st, nil, &buf, expOptions(sealer, kek, true)); err == nil {
		t.Fatal("ExportLocal exported metrics without a metrics source")
	}
	expNoCopies(t, dir)
}

func TestOpenMetricsReadOnlyMissingFile(t *testing.T) {
	t.Parallel()
	if _, err := OpenMetricsReadOnly(t.Context(), t.TempDir()); err == nil ||
		!strings.Contains(err.Error(), "no metrics") {
		t.Fatalf("err = %v, want a missing-metrics error", err)
	}
}

func TestOpenMetricsReadOnlyRejectsURLMetacharacters(t *testing.T) {
	t.Parallel()
	if _, err := OpenMetricsReadOnly(t.Context(), filepath.Join(t.TempDir(), "a?b")); err == nil {
		t.Fatal("OpenMetricsReadOnly accepted a data directory with '?'")
	}
}

func TestOpenMetricsReadOnlyRefusesWrites(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	m, err := sqlite.OpenMetrics(t.Context(), dir, sqlite.MetricsOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}

	db, err := OpenMetricsReadOnly(t.Context(), dir)
	if err != nil {
		t.Fatalf("OpenMetricsReadOnly: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.ExecContext(t.Context(), `INSERT INTO series (id, tenant_id, monitor_id, node_id)
		VALUES (1, 't-a', 'm-1', 'n1')`); err == nil {
		t.Fatal("the export's metrics handle accepted a write")
	}
	var n int
	if err := db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM series`).Scan(&n); err != nil {
		t.Fatalf("read through the export handle: %v", err)
	}
	if n != 0 {
		t.Errorf("series rows = %d, want 0", n)
	}
}

func TestOpenMetricsReadOnlyRejectsGarbageFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, sqlite.MetricsFile), []byte("not a database at all, just text padding..........."), 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := OpenMetricsReadOnly(t.Context(), dir)
	if err == nil {
		_ = db.Close()
		t.Fatal("OpenMetricsReadOnly opened a file that is not a database")
	}
}
