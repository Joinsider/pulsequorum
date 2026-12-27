// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package sqlite

import (
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

// TestOpenRefusesBrokenMigrations: a migration that does not run stops the open.
func TestOpenRefusesBrokenMigrations(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	broken := fstest.MapFS{
		"00001_broken.sql": &fstest.MapFile{Data: []byte("-- +goose Up\nTHIS IS NOT SQL;\n\n-- +goose Down\nSELECT 1;\n")},
	}
	db, err := Open(t.Context(), Options{Path: filepath.Join(dir, "broken.db"), Synchronous: SyncFull, ReadConns: 1, Migrations: broken})
	if err == nil {
		_ = db.Close()
		t.Fatal("a broken migration opened the database")
	}
	if !strings.Contains(err.Error(), "migrat") {
		t.Errorf("error = %v, want a migration failure", err)
	}

}
