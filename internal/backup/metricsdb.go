// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package backup

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/joinsider/pulsequorum/internal/store/sqlite"
)

// OpenMetricsReadOnly opens dataDir/metrics.db for an export: query_only, two
// connections, so the export never writes and never blocks the node's
// writer (ADR 0013 C4). The caller closes it.
func OpenMetricsReadOnly(ctx context.Context, dataDir string) (*sql.DB, error) {
	path := filepath.Join(dataDir, sqlite.MetricsFile)
	if strings.ContainsAny(path, "?#") {
		return nil, fmt.Errorf("data directory %q must not contain '?' or '#'", dataDir)
	}
	if _, err := os.Stat(path); err != nil {
		return nil, fmt.Errorf("no metrics in %s: %w", dataDir, err)
	}
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=query_only(1)")
	if err != nil {
		return nil, fmt.Errorf("open metrics: %w", err)
	}
	db.SetMaxOpenConns(2)
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("open metrics %s: %w", path, err)
	}
	return db, nil
}
