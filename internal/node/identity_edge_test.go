// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package node

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestLoadOrCreateIDStoredValue(t *testing.T) {
	want := uuid.NewString()
	tests := []struct {
		name    string
		content string
		wantErr bool
	}{
		{name: "trailing newline is trimmed", content: want + "\n", wantErr: false},
		{name: "surrounding whitespace is trimmed", content: "  \t" + want + " \r\n", wantErr: false},
		{name: "empty file is invalid", content: "", wantErr: true},
		{name: "truncated UUID is invalid", content: want[:10] + "\n", wantErr: true},
		{name: "two IDs are invalid", content: want + "\n" + want + "\n", wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, IDFile)
			if err := os.WriteFile(path, []byte(tc.content), 0o600); err != nil {
				t.Fatal(err)
			}
			id, err := LoadOrCreateID(dir)
			if tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), path) {
					t.Fatalf("err = %v, want an error naming %s", err, path)
				}
				if id != "" {
					t.Fatalf("id = %q with error", id)
				}
				// An invalid file is never replaced silently.
				raw, _ := os.ReadFile(path) //nolint:gosec // G304: test directory
				if string(raw) != tc.content {
					t.Fatalf("invalid node ID file was rewritten: %q", raw)
				}
				return
			}
			if err != nil || id != want {
				t.Fatalf("id = %q, %v; want %q", id, err, want)
			}
		})
	}
}

func TestLoadOrCreateIDUnreadablePath(t *testing.T) {
	dir := t.TempDir()
	// A directory where the ID file should be: reading fails and nothing is created.
	if err := os.Mkdir(filepath.Join(dir, IDFile), 0o700); err != nil {
		t.Fatal(err)
	}
	id, err := LoadOrCreateID(dir)
	if err == nil || !strings.Contains(err.Error(), "read node ID") {
		t.Fatalf("err = %v, want read error", err)
	}
	if id != "" {
		t.Fatalf("id = %q with error", id)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 || !entries[0].IsDir() {
		t.Fatalf("data dir changed: %v", entries)
	}
}

func TestLoadOrCreateIDMissingDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "does-not-exist")
	id, err := LoadOrCreateID(dir)
	if err == nil || !strings.Contains(err.Error(), "create node ID") {
		t.Fatalf("err = %v, want create error", err)
	}
	if id != "" {
		t.Fatalf("id = %q with error", id)
	}
	if _, statErr := os.Stat(dir); statErr == nil {
		t.Fatal("missing data directory was created")
	}
}
