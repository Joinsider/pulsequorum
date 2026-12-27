// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package sqlite

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestOpenRefusesBadPaths: a path that cannot name a database file is refused,
// and so is a path below a regular file, which no pool can open.
func TestOpenRefusesBadPaths(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := filepath.Join(dir, "plain")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name, path, want string
	}{
		{"query in path", filepath.Join(dir, "a?b.db"), "must not contain"},
		{"fragment in path", filepath.Join(dir, "a#b.db"), "must not contain"},
		{"below a regular file", filepath.Join(file, "state.db"), "open writer"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			db, err := Open(t.Context(), Options{Path: tt.path, Synchronous: SyncFull, ReadConns: 1})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				if db != nil {
					_ = db.Close()
				}
				t.Fatalf("Open = %v, want an error containing %q", err, tt.want)
			}
		})
	}
}

// TestWALSizeReportsMissingAndBrokenFiles: a database without a log has no WAL
// size; the size is the file size; a path the OS cannot stat is an error.
func TestWALSizeReportsMissingAndBrokenFiles(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	db := &DB{path: filepath.Join(dir, "state.db")}
	if n, err := db.WALSize(); err != nil || n != 0 {
		t.Fatalf("no WAL: size = %d, %v; want 0, nil", n, err)
	}
	if err := os.WriteFile(db.path+"-wal", make([]byte, 123), 0o600); err != nil {
		t.Fatal(err)
	}
	if n, err := db.WALSize(); err != nil || n != 123 {
		t.Fatalf("WAL of 123 bytes: size = %d, %v", n, err)
	}
	broken := &DB{path: "bad\x00name.db"}
	if _, err := broken.WALSize(); err == nil || !strings.Contains(err.Error(), "stat wal") {
		t.Errorf("WAL of an unstatable path: error = %v, want stat wal", err)
	}
}

// TestMaintenanceFailsOnClosedDatabase: checkpoint and vacuum report the failure
// of a closed database instead of reporting success.
func TestMaintenanceFailsOnClosedDatabase(t *testing.T) {
	t.Parallel()
	db, err := Open(t.Context(), Options{Path: filepath.Join(t.TempDir(), "m.db"), Synchronous: SyncFull, ReadConns: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Checkpoint(t.Context()); err == nil || !strings.Contains(err.Error(), "checkpoint") {
		t.Errorf("Checkpoint on a closed database = %v", err)
	}
	if err := db.IncrementalVacuum(t.Context(), 0); err == nil || !strings.Contains(err.Error(), "incremental vacuum") {
		t.Errorf("IncrementalVacuum on a closed database = %v", err)
	}
}

// warnSignal is a log handler that signals the first warning it logs.
type warnSignal struct {
	once sync.Once
	warn chan string
}

func (w *warnSignal) Enabled(context.Context, slog.Level) bool { return true }
func (w *warnSignal) Handle(_ context.Context, r slog.Record) error {
	if r.Level >= slog.LevelWarn {
		w.once.Do(func() { w.warn <- r.Message })
	}
	return nil
}
func (w *warnSignal) WithAttrs([]slog.Attr) slog.Handler { return w }
func (w *warnSignal) WithGroup(string) slog.Handler      { return w }

// TestCheckpointerWarnsWhenCheckpointFails: a checkpointer on a closed database
// logs the failure and keeps running until its context ends.
func TestCheckpointerWarnsWhenCheckpointFails(t *testing.T) {
	t.Parallel()
	db, err := Open(t.Context(), Options{Path: filepath.Join(t.TempDir(), "c.db"), Synchronous: SyncFull, ReadConns: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	sig := &warnSignal{warn: make(chan string, 1)}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		db.RunCheckpointer(ctx, time.Millisecond, slog.New(sig))
	}()
	if msg := <-sig.warn; msg != "wal checkpoint failed" {
		t.Errorf("first warning = %q, want wal checkpoint failed", msg)
	}
	cancel()
	<-done
}
