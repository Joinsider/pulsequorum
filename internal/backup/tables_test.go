// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package backup

import (
	"context"
	"database/sql"
	"path/filepath"
	"sort"
	"testing"

	"github.com/joinsider/pulsequorum/internal/store/sqlite"
	"github.com/joinsider/pulsequorum/internal/store/sqlite/sqlitetest"
)

// tablesGooseVersion is the bookkeeping table of goose. It is not data and is
// never part of a backup, so it needs no entry in the maps.
const tablesGooseVersion = "goose_db_version"

// tablesNames returns the user tables of the SQLite file at path, sorted. It
// skips SQLite's internal tables and goose's version table.
func tablesNames(t *testing.T, path string) []string {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer func() { _ = db.Close() }()
	rows, err := db.QueryContext(context.Background(),
		`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' AND name <> ? ORDER BY name`,
		tablesGooseVersion)
	if err != nil {
		t.Fatalf("list tables of %s: %v", path, err)
	}
	defer func() { _ = rows.Close() }()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan table name: %v", err)
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate tables of %s: %v", path, err)
	}
	return names
}

// tablesCheck verifies that the actual tables and the map keys match exactly.
func tablesCheck(t *testing.T, file, mapName string, actual []string, classified map[string]Handling) {
	t.Helper()
	realSet := make(map[string]bool, len(actual))
	for _, name := range actual {
		realSet[name] = true
		if _, ok := classified[name]; !ok {
			t.Errorf("table %q in %s is not classified: classify it in internal/backup/tables.go (ADR 0038)", name, file)
		}
	}
	keys := make([]string, 0, len(classified))
	for name := range classified {
		keys = append(keys, name)
	}
	sort.Strings(keys)
	for _, name := range keys {
		if !realSet[name] {
			t.Errorf("%s entry %q does not exist in %s: remove it from internal/backup/tables.go (ADR 0038)", mapName, name, file)
		}
	}
}

func TestStateTablesClassified(t *testing.T) {
	dir := t.TempDir()
	s := sqlitetest.OpenState(t, dir)
	if err := s.Close(); err != nil {
		t.Fatalf("close state store: %v", err)
	}
	tablesCheck(t, sqlite.StateFile, "StateTables", tablesNames(t, filepath.Join(dir, sqlite.StateFile)), StateTables)
}

func TestMetricsTablesClassified(t *testing.T) {
	dir := t.TempDir()
	m, err := sqlite.OpenMetrics(context.Background(), dir, sqlite.MetricsOptions{})
	if err != nil {
		t.Fatalf("open metrics store: %v", err)
	}
	if err := m.Close(); err != nil {
		t.Fatalf("close metrics store: %v", err)
	}
	tablesCheck(t, sqlite.MetricsFile, "MetricsTables", tablesNames(t, filepath.Join(dir, sqlite.MetricsFile)), MetricsTables)
}
