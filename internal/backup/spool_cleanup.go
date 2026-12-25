// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package backup

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
)

// spoolPattern is the file name pattern of incoming restore files (see Spool).
const spoolPattern = ".restore-*.ucbak"

// RemoveStaleSpools deletes leftover restore files of an interrupted upload
// from dir. Other files are kept. It must only run while no restore is in
// progress, such as at startup. Each removal is logged at Info.
func RemoveStaleSpools(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("remove stale restore files: %w", err)
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		ok, err := filepath.Match(spoolPattern, e.Name())
		if err != nil {
			return fmt.Errorf("remove stale restore files: %w", err)
		}
		if !ok {
			continue
		}
		name := filepath.Join(dir, e.Name())
		if err := os.Remove(name); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return fmt.Errorf("remove stale restore file: %w", err)
		}
		slog.Default().Info("removed stale restore file", "path", name)
	}
	return nil
}
