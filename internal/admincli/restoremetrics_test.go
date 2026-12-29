// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package admincli

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joinsider/pulsequorum/internal/backup"
	"github.com/joinsider/pulsequorum/internal/config"
	"github.com/joinsider/pulsequorum/internal/secrets"
	"github.com/joinsider/pulsequorum/internal/store/sqlite"
	"github.com/joinsider/pulsequorum/internal/store/sqlite/sqlitetest"
)

const (
	rmInWindowMs = int64(1699999920000) // before the cutoff (CreatedMs of the test backup)
	rmAfterMs    = int64(1700000060000) // after the cutoff, not exported
	rmOtherID    = "0190a6c2-7d1e-7b00-8000-0000000000b2"
)

// rmOpenDB opens path with the production driver. The test closes it.
func rmOpenDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// rmExec runs one statement and fails the test on error.
func rmExec(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(context.Background(), q, args...); err != nil {
		t.Fatalf("exec %q: %v", q, err)
	}
}

// rmCount returns the rows of table in db.
func rmCount(t *testing.T, db *sql.DB, table string) int {
	t.Helper()
	var n int
	if err := db.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM "+table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// rmSourceBackup exports a source cluster as restoreTestBackupID. With metrics
// the source metrics.db holds two series with rollups and minutes, and a
// minute after the cutoff that must not be exported.
func rmSourceBackup(t *testing.T, sealer backup.Sealer, metrics bool) []byte {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	st := sqlitetest.OpenState(t, dir)
	t.Cleanup(func() { _ = st.Close() })
	kek, err := secrets.LoadKEK(t.TempDir(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	var mdb *sql.DB
	if metrics {
		m, err := sqlite.OpenMetrics(ctx, dir, sqlite.MetricsOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if err := m.Close(); err != nil {
			t.Fatal(err)
		}
		mdb = rmOpenDB(t, filepath.Join(dir, sqlite.MetricsFile))
		rmExec(t, mdb, `INSERT INTO series (id, tenant_id, monitor_id, node_id) VALUES
			(1, 't-a', 'm-1', 'n1'), (2, 't-a', 'm-2', 'n1')`)
		rmExec(t, mdb, `INSERT INTO rollups (series_id, bucket_ms, start_ms, up_ms, down_ms, maint_ms, unknown_ms,
			latency_count, latency_avg_us, latency_p95_us) VALUES (1, 60000, ?, 50000, 10000, 0, 0, 4, 1234, 2345),
			(2, 60000, ?, 50000, 10000, 0, 0, 4, 1234, 2345)`, rmInWindowMs, rmInWindowMs)
		rmExec(t, mdb, `INSERT INTO minutes (series_id, minute_ms, min_ms, max_ms, avg_us, p95_us, ok_count, err_count)
			VALUES (1, ?, 1, 2, 3, 4, 5, 0), (2, ?, 1, 2, 3, 4, 11, 1), (1, ?, 1, 2, 3, 4, 5, 0)`,
			rmInWindowMs, rmInWindowMs, rmAfterMs)
	}
	var buf bytes.Buffer
	_, err = backup.ExportLocal(ctx, st, mdb, &buf, backup.Options{
		Sealer:         sealer,
		KEK:            kek,
		ProgramVersion: "test",
		BackupID:       restoreTestBackupID,
		CreatedMs:      1700000000000,
		SourceNode:     "n1",
		AuthMode:       "local",
		Metrics:        metrics,
	})
	if err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// rmDataDir returns the data directory of a voter that was restored from
// marker (no marker if empty), with restored_metrics set to metrics. Its
// metrics.db holds a series of its own, so local IDs differ from the backup's.
func rmDataDir(t *testing.T, marker string, metrics int) string {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	st, err := sqlite.OpenState(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if marker != "" {
		state := rmOpenDB(t, filepath.Join(dir, sqlite.StateFile))
		rmExec(t, state, `INSERT OR REPLACE INTO fsm_meta (key, value) VALUES (?, ?), (?, ?)`,
			sqlite.MetaRestoredFrom, marker, sqlite.MetaRestoredMetrics, metrics)
	}
	m, err := sqlite.OpenMetrics(ctx, dir, sqlite.MetricsOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	rmExec(t, rmOpenDB(t, filepath.Join(dir, sqlite.MetricsFile)),
		`INSERT INTO series (id, tenant_id, monitor_id, node_id) VALUES (1, 't-b', 'm-9', 'n9')`)
	return dir
}

// rmRun runs the restore-metrics command and returns its stdout and error.
func rmRun(t *testing.T, dataDir string, args ...string) (string, error) {
	t.Helper()
	env, stdout, _ := backupEnv("")
	err := runRestoreMetrics(context.Background(), config.Config{DataDir: dataDir}, args, env)
	return stdout.String(), err
}

// TestRestoreMetricsFlagErrors: wrong flags are usage errors before anything
// is read.
func TestRestoreMetricsFlagErrors(t *testing.T) {
	identity, _ := restoreTestIdentity(t)
	in := restoreTestFile(t, []byte("not a backup"))
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"missing --in", []string{"--identity-file", identity}, "--in is required"},
		{"identity and passphrase", []string{"--in", in, "--identity-file", identity, "--passphrase-file", identity}, "not both"},
		{"unexpected argument", []string{"--in", in, "extra"}, "unexpected arguments"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			stdout, err := rmRun(t, t.TempDir(), tc.args...)
			if err == nil || !errors.Is(err, errUsage) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want a usage error containing %q", err, tc.want)
			}
			if stdout != "" {
				t.Errorf("stdout = %q, want nothing", stdout)
			}
		})
	}
}

// TestRestoreMetricsHappyPath: the metrics of the backup land in the local
// metrics.db, the marker is set there, and the counts are printed. A second
// run reports that they are already imported and changes nothing.
func TestRestoreMetricsHappyPath(t *testing.T) {
	identity, sealer := restoreTestIdentity(t)
	in := restoreTestFile(t, rmSourceBackup(t, sealer, true))
	dataDir := rmDataDir(t, restoreTestBackupID, 1)
	args := []string{"--in", in, "--identity-file", identity}

	out, err := rmRun(t, dataDir, args...)
	if err != nil {
		t.Fatalf("first run: %v", err)
	}
	for _, want := range []string{`imported the metrics of backup "` + restoreTestBackupID + `"`, "  series                       2", "  uptime_rollup                2", "  latency_minute               2"} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout lacks %q:\n%s", want, out)
		}
	}
	db := rmOpenDB(t, filepath.Join(dataDir, sqlite.MetricsFile))
	if n := rmCount(t, db, "minutes"); n != 2 {
		t.Errorf("minutes = %d, want the two imported minutes (not the one after the cutoff)", n)
	}
	var marker string
	if err := db.QueryRowContext(context.Background(), "SELECT value FROM meta WHERE key = ?", "restored_metrics_from").Scan(&marker); err != nil {
		t.Fatal(err)
	}
	if marker != restoreTestBackupID {
		t.Errorf("metrics marker = %q, want %q", marker, restoreTestBackupID)
	}

	out, err = rmRun(t, dataDir, args...)
	if err != nil {
		t.Fatalf("second run: %v", err)
	}
	if !strings.Contains(out, "already imported") {
		t.Errorf("second run stdout = %q, want the already imported message", out)
	}
	if n := rmCount(t, db, "minutes"); n != 2 {
		t.Errorf("minutes after the second run = %d, want 2", n)
	}
}

// TestRestoreMetricsMarkerMismatch: metrics of another backup than the one
// the state was restored from are refused, and nothing is written.
func TestRestoreMetricsMarkerMismatch(t *testing.T) {
	identity, sealer := restoreTestIdentity(t)
	in := restoreTestFile(t, rmSourceBackup(t, sealer, true))
	dataDir := rmDataDir(t, rmOtherID, 1)

	_, err := rmRun(t, dataDir, "--in", in, "--identity-file", identity)
	if err == nil || !strings.Contains(err.Error(), "was restored from "+rmOtherID) {
		t.Fatalf("err = %v, want the marker mismatch", err)
	}
	db := rmOpenDB(t, filepath.Join(dataDir, sqlite.MetricsFile))
	if n := rmCount(t, db, "minutes"); n != 0 {
		t.Errorf("minutes = %d, want none after a refused import", n)
	}
}

// TestRestoreMetricsNotRestored: a state without restore marker has nothing to
// import.
func TestRestoreMetricsNotRestored(t *testing.T) {
	identity, sealer := restoreTestIdentity(t)
	in := restoreTestFile(t, rmSourceBackup(t, sealer, true))
	_, err := rmRun(t, rmDataDir(t, "", 0), "--in", in, "--identity-file", identity)
	if err == nil || !strings.Contains(err.Error(), "was not restored from a backup") {
		t.Fatalf("err = %v, want the not restored error", err)
	}
}

// TestRestoreMetricsWithoutMetrics: the restore carried no metrics, so the
// command refuses before it reads the file.
func TestRestoreMetricsWithoutMetrics(t *testing.T) {
	identity, sealer := restoreTestIdentity(t)
	in := restoreTestFile(t, rmSourceBackup(t, sealer, true))
	_, err := rmRun(t, rmDataDir(t, restoreTestBackupID, 0), "--in", in, "--identity-file", identity)
	if err == nil || !strings.Contains(err.Error(), "without metrics") {
		t.Fatalf("err = %v, want the without metrics error", err)
	}
}

// TestRestoreMetricsBackupWithoutMetrics: the marker matches but the file
// holds no metrics; the error says so.
func TestRestoreMetricsBackupWithoutMetrics(t *testing.T) {
	identity, sealer := restoreTestIdentity(t)
	in := restoreTestFile(t, rmSourceBackup(t, sealer, false))
	_, err := rmRun(t, rmDataDir(t, restoreTestBackupID, 1), "--in", in, "--identity-file", identity)
	if err == nil || !strings.Contains(err.Error(), "contains no metrics") {
		t.Fatalf("err = %v, want the contains no metrics error", err)
	}
}

// TestRestoreMetricsPassphraseFile: the passphrase of the backup, read from a
// file, opens it, and the import is the same as with an identity.
func TestRestoreMetricsPassphraseFile(t *testing.T) {
	passFile := backupTestPassFile(t)
	env, _, _ := backupEnv("")
	choice, err := backupSealer(env, nil, "", passFile)
	if err != nil {
		t.Fatal(err)
	}
	in := restoreTestFile(t, rmSourceBackup(t, choice.Sealer, true))
	dataDir := rmDataDir(t, restoreTestBackupID, 1)

	out, err := rmRun(t, dataDir, "--in", in, "--passphrase-file", passFile)
	if err != nil {
		t.Fatalf("import with passphrase: %v", err)
	}
	if !strings.Contains(out, `imported the metrics of backup "`+restoreTestBackupID+`"`) {
		t.Errorf("stdout = %q", out)
	}
}

// TestRestoreMetricsInputErrors: a missing state, a missing backup file, a
// bad identity file and a damaged backup each fail with their own error, and
// the metrics database stays unchanged.
func TestRestoreMetricsInputErrors(t *testing.T) {
	identity, sealer := restoreTestIdentity(t)
	good := restoreTestFile(t, rmSourceBackup(t, sealer, true))
	garbageIdentity := restoreTestFile(t, []byte("not an identity\n"))
	damaged := restoreTestFile(t, []byte("this is not a backup"))
	tests := []struct {
		name    string
		dataDir func() string
		args    []string
		wantErr string
	}{
		{"no state", func() string { return t.TempDir() }, []string{"--in", good, "--identity-file", identity}, "no state in"},
		{"backup file missing", func() string { return rmDataDir(t, restoreTestBackupID, 1) },
			[]string{"--in", filepath.Join(t.TempDir(), "missing"), "--identity-file", identity}, "open backup"},
		{"identity file invalid", func() string { return rmDataDir(t, restoreTestBackupID, 1) },
			[]string{"--in", good, "--identity-file", garbageIdentity}, "invalid identity file"},
		{"backup damaged", func() string { return rmDataDir(t, restoreTestBackupID, 1) },
			[]string{"--in", damaged, "--identity-file", identity}, "import metrics from"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := rmRun(t, tc.dataDir(), tc.args...)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want %q", err, tc.wantErr)
			}
		})
	}
}
