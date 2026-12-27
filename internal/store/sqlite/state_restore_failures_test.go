// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package sqlite

import (
	"bytes"
	"database/sql"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// failingReader yields its head and then fails, like a dropped connection.
type failingReader struct{ head io.Reader }

func (r failingReader) Read(p []byte) (int, error) {
	if r.head != nil {
		n, err := r.head.Read(p)
		if err == io.EOF {
			return n, errors.New("connection reset")
		}
		return n, err
	}
	return 0, errors.New("connection reset")
}

// restoreFixture returns a store with data and a valid snapshot of it.
func restoreFixture(t *testing.T) (*StateStore, []byte) {
	t.Helper()
	ctx := t.Context()
	s := openState(t, t.TempDir())
	seedForSnapshot(t, s, "a", 9)
	var buf bytes.Buffer
	if err := s.WriteSnapshot(ctx, &buf); err != nil {
		t.Fatal(err)
	}
	return s, buf.Bytes()
}

// assertRestoreRejected checks that a rejected restore leaves the state and the
// directory as they were: the data is unchanged and no temporary file remains.
func assertRestoreRejected(t *testing.T, s *StateStore, dir, before string) {
	t.Helper()
	after, ferr := s.Fingerprint(t.Context())
	if ferr != nil || after != before {
		t.Fatalf("state changed by a rejected restore: %v", ferr)
	}
	if leftovers, _ := filepath.Glob(filepath.Join(dir, ".restore-*")); len(leftovers) != 0 {
		t.Errorf("temporary files left behind: %v", leftovers)
	}
}

// TestRestoreRejectsDamagedSnapshots: a snapshot that is cut short, that is an
// empty database, or whose copy fails midway is refused, and the state stays.
func TestRestoreRejectsDamagedSnapshots(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, snapshot := restoreFixture(t)
	dir := filepath.Dir(s.path)

	emptyPath := filepath.Join(t.TempDir(), "empty.db")
	empty, err := sql.Open("sqlite", "file:"+emptyPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := empty.ExecContext(ctx, "CREATE TABLE other (x INTEGER)"); err != nil {
		t.Fatal(err)
	}
	if err := empty.Close(); err != nil {
		t.Fatal(err)
	}
	emptyBytes, err := os.ReadFile(emptyPath) //nolint:gosec // G304: test file in a temporary directory
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name   string
		reader io.Reader
		want   string
	}{
		{"truncated", bytes.NewReader(snapshot[:len(snapshot)/2]), "invalid snapshot"},
		{"not a state database", bytes.NewReader(emptyBytes), "not an Pulsequorum state database"},
		{"copy fails midway", failingReader{head: bytes.NewReader(snapshot[:100])}, "restore: copy"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before, err := s.Fingerprint(ctx)
			if err != nil {
				t.Fatal(err)
			}
			err = s.RestoreSnapshot(ctx, tt.reader)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("RestoreSnapshot = %v, want an error containing %q", err, tt.want)
			}
			assertRestoreRejected(t, s, dir, before)
		})
	}
}
