// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package sqlite

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/joinsider/pulsequorum/internal/store"
	"github.com/joinsider/pulsequorum/internal/store/storetest"
)

func openState(t *testing.T, dir string) *StateStore {
	t.Helper()
	s, err := OpenState(context.Background(), dir)
	if err != nil {
		t.Fatalf("OpenState: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func openMetrics(t *testing.T, dir string) *MetricsStore {
	t.Helper()
	m, err := OpenMetrics(context.Background(), dir, MetricsOptions{})
	if err != nil {
		t.Fatalf("OpenMetrics: %v", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	return m
}

func TestStateSuite(t *testing.T) {
	t.Parallel()
	storetest.RunState(t, func(t *testing.T) store.State { return openState(t, t.TempDir()) })
}

func TestMetricsSuite(t *testing.T) {
	t.Parallel()
	storetest.RunMetrics(t, func(t *testing.T) store.Metrics { return openMetrics(t, t.TempDir()) })
	storetest.RunReplicated(t, func(t *testing.T) store.Replicated { return openMetrics(t, t.TempDir()) })
}

func TestOpenAppliesPragmas(t *testing.T) {
	t.Parallel()
	s := openState(t, t.TempDir())
	ctx := context.Background()
	for pragma, want := range map[string]string{"journal_mode": "wal", "auto_vacuum": "2", "synchronous": "2"} {
		var got string
		if err := s.db.reader.QueryRowContext(ctx, "PRAGMA "+pragma).Scan(&got); err != nil || got != want {
			t.Errorf("PRAGMA %s = %q, %v; want %q", pragma, got, err, want)
		}
	}
	m := openMetrics(t, t.TempDir())
	var sync, cache string
	_ = m.db.writer.QueryRowContext(ctx, "PRAGMA synchronous").Scan(&sync)
	_ = m.db.writer.QueryRowContext(ctx, "PRAGMA cache_size").Scan(&cache)
	if sync != "1" || cache != fmt.Sprint(-DefaultMetricsCacheKiB) {
		t.Errorf("metrics writer synchronous=%s cache_size=%s", sync, cache)
	}
}

func TestReadersAreReadOnly(t *testing.T) {
	t.Parallel()
	s := openState(t, t.TempDir())
	_, err := s.db.reader.ExecContext(context.Background(), "INSERT INTO tenants (id, name, created_ms, updated_ms) VALUES ('x', 'x', 1, 1)")
	if err == nil {
		t.Fatal("write through the read pool succeeded")
	}
}

func TestSelfTestDetectsWrongPragma(t *testing.T) {
	t.Parallel()
	s := openState(t, t.TempDir())
	ctx := context.Background()
	// The writer pool has exactly one connection, so this change sticks.
	if _, err := s.db.writer.ExecContext(ctx, "PRAGMA busy_timeout = 1"); err != nil {
		t.Fatal(err)
	}
	err := s.db.SelfTest(ctx)
	if err == nil || !strings.Contains(err.Error(), "busy_timeout") {
		t.Fatalf("SelfTest error = %v, want busy_timeout mismatch", err)
	}
}

func TestOpenRejectsDSNCharacters(t *testing.T) {
	t.Parallel()
	_, err := Open(context.Background(), Options{Path: filepath.Join(t.TempDir(), "a?b.db"), Synchronous: SyncNormal})
	if err == nil {
		t.Fatal("path with '?' accepted")
	}
}

func TestMigrationsAreIdempotent(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := openState(t, dir)
	ctx := context.Background()
	err := s.Update(ctx, func(tx store.StateTx) error {
		return tx.PutTenant(ctx, store.Tenant{ID: "t1", Name: "t1", Plan: "default", CreatedMs: 1, UpdatedMs: 1})
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Close()

	s2 := openState(t, dir)
	if _, err := s2.GetTenant(ctx, "t1"); err != nil {
		t.Fatalf("data lost after reopen: %v", err)
	}
}

// TestIncarnation covers ADR 0012 B4: stable across restarts, new when
// metrics.db is recreated (PF-12).
func TestIncarnation(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	m := openMetrics(t, dir)
	first := m.Incarnation()
	_ = m.Close()

	m2 := openMetrics(t, dir)
	if m2.Incarnation() != first {
		t.Errorf("incarnation changed on reopen: %s -> %s", first, m2.Incarnation())
	}
	_ = m2.Close()

	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Remove(filepath.Join(dir, MetricsFile+suffix)); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
	m3 := openMetrics(t, dir)
	if m3.Incarnation() == first || len(m3.Incarnation()) != 32 {
		t.Errorf("incarnation after recreate = %q, want new 32-char value (old %q)", m3.Incarnation(), first)
	}
}

// TestConcurrentWritersNoBusy runs writers and readers in parallel; the single
// writer connection must serialize them without SQLITE_BUSY (PF-22).
func TestConcurrentWritersNoBusy(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := openState(t, dir)
	m := openMetrics(t, dir)
	ctx := context.Background()
	if err := s.Update(ctx, func(tx store.StateTx) error {
		return tx.PutTenant(ctx, store.Tenant{ID: "t", Name: "t", Plan: "default", CreatedMs: 1, UpdatedMs: 1})
	}); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	errs := make(chan error, 64)
	for w := range 8 {
		wg.Go(func() {
			for i := range 25 {
				id := fmt.Sprintf("w%d-%d", w, i)
				err := s.Update(ctx, func(tx store.StateTx) error {
					return tx.PutMonitor(ctx, store.Monitor{
						TenantID: "t", ID: id, Name: id, Type: "tcp", IntervalSeconds: 60, TimeoutSeconds: 10,
						Assignment: store.Assignment{Mode: "all"}, ConsensusPolicy: "majority",
					}, 0)
				})
				if err != nil {
					errs <- err
					return
				}
				hb := store.Heartbeat{NodeID: "n", Incarnation: m.Incarnation(), Seq: uint64(w*1000 + i + 1), //nolint:gosec // small test values
					TenantID: "t", MonitorID: id, TsMs: int64(i), Status: store.CheckUp}
				if _, err := m.InsertHeartbeats(ctx, []store.Heartbeat{hb}); err != nil {
					errs <- err
					return
				}
				if _, err := s.ListMonitors(ctx, "t", store.MonitorQuery{Limit: 10}); err != nil {
					errs <- err
					return
				}
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	page, err := s.ListMonitors(ctx, "t", store.MonitorQuery{Limit: 500})
	if err != nil || len(page.Items) != 200 {
		t.Errorf("monitors = %d, %v; want 200", len(page.Items), err)
	}
}

func TestMaintenance(t *testing.T) {
	t.Parallel()
	m := openMetrics(t, t.TempDir())
	ctx := context.Background()
	hbs := make([]store.Heartbeat, 0, 2000)
	for i := range 2000 {
		hbs = append(hbs, store.Heartbeat{NodeID: "n", Incarnation: "i", Seq: uint64(i + 1),
			TenantID: "t", MonitorID: "mon", TsMs: int64(i), Status: store.CheckUp, Message: strings.Repeat("x", 200)})
	}
	if _, err := m.InsertHeartbeats(ctx, hbs); err != nil {
		t.Fatal(err)
	}
	if size, err := m.DB().WALSize(); err != nil || size == 0 {
		t.Errorf("WALSize = %d, %v; want > 0 before checkpoint", size, err)
	}
	for {
		n, err := m.DeleteHeartbeatsBefore(ctx, 2000, 500)
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
	}
	if err := m.DB().IncrementalVacuum(ctx, 0); err != nil {
		t.Fatal(err)
	}
	res, err := m.DB().Checkpoint(ctx)
	if err != nil || res.Busy {
		t.Fatalf("Checkpoint = %+v, %v", res, err)
	}
	if size, err := m.DB().WALSize(); err != nil || size != 0 {
		t.Errorf("WALSize after TRUNCATE checkpoint = %d, %v; want 0", size, err)
	}
	var freelist int
	if err := m.db.writer.QueryRowContext(ctx, "PRAGMA freelist_count").Scan(&freelist); err != nil || freelist != 0 {
		t.Errorf("freelist_count = %d, %v; want 0 after incremental vacuum", freelist, err)
	}
}

func seedForSnapshot(t *testing.T, s *StateStore, tenant string, applied uint64) {
	t.Helper()
	ctx := context.Background()
	err := s.Update(ctx, func(tx store.StateTx) error {
		if err := tx.PutTenant(ctx, store.Tenant{ID: tenant, Name: tenant, Plan: "default", CreatedMs: 1, UpdatedMs: 1}); err != nil {
			return err
		}
		if err := tx.PutMonitor(ctx, store.Monitor{
			TenantID: tenant, ID: tenant + "-m", Name: "m", Type: "http", IntervalSeconds: 60, TimeoutSeconds: 10,
			Assignment: store.Assignment{Mode: "all"}, ConsensusPolicy: "majority", Tags: []string{"x"},
		}, 0); err != nil {
			return err
		}
		return tx.SetAppliedIndex(ctx, applied)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestSnapshotRestore covers ADR 0012 A1: VACUUM INTO on the read pool and
// restore by swapping the file.
func TestSnapshotRestore(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	src := openState(t, t.TempDir())
	seedForSnapshot(t, src, "a", 7)

	var buf bytes.Buffer
	if err := src.WriteSnapshot(ctx, &buf); err != nil {
		t.Fatalf("WriteSnapshot: %v", err)
	}
	// The read pool must stay read-only after the snapshot toggled query_only.
	for range 8 {
		if _, err := src.DB().reader.ExecContext(ctx, "DELETE FROM tenants"); err == nil {
			t.Fatal("read pool became writable after snapshot")
		}
	}

	dstDir := t.TempDir()
	dst := openState(t, dstDir)
	seedForSnapshot(t, dst, "b", 3)
	if err := dst.RestoreSnapshot(ctx, &buf); err != nil {
		t.Fatalf("RestoreSnapshot: %v", err)
	}

	if _, err := dst.GetTenant(ctx, "b"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("old data survived restore: %v", err)
	}
	if m, err := dst.GetMonitor(ctx, "a", "a-m"); err != nil || m.Tags[0] != "x" {
		t.Errorf("restored monitor = %+v, %v", m, err)
	}
	if idx, err := dst.AppliedIndex(ctx); err != nil || idx != 7 {
		t.Errorf("restored AppliedIndex = %d, %v; want 7", idx, err)
	}
	fa, err := src.Fingerprint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	fb, err := dst.Fingerprint(ctx)
	if err != nil || fa != fb {
		t.Errorf("fingerprints differ after restore: %s vs %s (%v)", fa, fb, err)
	}

	// The restored store is fully usable for writes.
	seedForSnapshot(t, dst, "c", 8)
	if fc, _ := dst.Fingerprint(ctx); fc == fa {
		t.Error("fingerprint did not change after a write")
	}
	if leftovers, _ := filepath.Glob(filepath.Join(dstDir, ".restore-*")); len(leftovers) != 0 {
		t.Errorf("temporary files left behind: %v", leftovers)
	}
}

func TestRestoreRejectsGarbageAndKeepsState(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openState(t, t.TempDir())
	seedForSnapshot(t, s, "a", 4)
	before, _ := s.Fingerprint(ctx)

	if err := s.RestoreSnapshot(ctx, strings.NewReader("not a database")); err == nil {
		t.Fatal("restoring garbage succeeded")
	}
	after, err := s.Fingerprint(ctx)
	if err != nil || after != before {
		t.Fatalf("state changed by a rejected restore: %v", err)
	}
	seedForSnapshot(t, s, "b", 5) // still writable
}

// TestMonitorSecretsRoundTrip covers ADR 0015: the secret map survives insert,
// update and clearing, and it is read back only for the monitor's own tenant.
func TestMonitorSecretsRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openState(t, t.TempDir())
	secretsA := map[string]string{"/auth/password": "enc:v1:key:AAAA", "/headers/X-Api-Key": "enc:v1:key:BBBB"} //nolint:gosec // G101: fake ciphertexts
	mon := func(tenant, id string, sec map[string]string) store.Monitor {
		return store.Monitor{
			TenantID: tenant, ID: id, Name: id, Type: "http",
			Config:          json.RawMessage(`{"url":"https://example.test","auth":{"password":"***"}}`),
			IntervalSeconds: 60, TimeoutSeconds: 10, Assignment: store.Assignment{Mode: "all"},
			ConsensusPolicy: "majority", Secrets: sec,
		}
	}
	err := s.Update(ctx, func(tx store.StateTx) error {
		for _, tn := range []string{"a", "b"} {
			if err := tx.PutTenant(ctx, store.Tenant{ID: tn, Name: tn, Plan: "default", CreatedMs: 1, UpdatedMs: 1}); err != nil {
				return err
			}
		}
		if err := tx.PutMonitor(ctx, mon("a", "m1", secretsA), 0); err != nil {
			return err
		}
		// Another tenant's monitor without secrets; IDs are unique across tenants.
		return tx.PutMonitor(ctx, mon("b", "m2", nil), 0)
	})
	if err != nil {
		t.Fatal(err)
	}

	got, err := s.GetMonitor(ctx, "a", "m1")
	if err != nil || !maps.Equal(got.Secrets, secretsA) {
		t.Fatalf("GetMonitor(a) secrets = %v, %v; want %v", got.Secrets, err, secretsA)
	}
	if string(got.Config) != `{"url":"https://example.test","auth":{"password":"***"}}` {
		t.Errorf("config = %s", got.Config)
	}
	other, err := s.GetMonitor(ctx, "b", "m2")
	if err != nil || len(other.Secrets) != 0 {
		t.Errorf("GetMonitor(b) secrets leaked: %v, %v", other.Secrets, err)
	}
	page, err := s.ListMonitors(ctx, "a", store.MonitorQuery{Limit: 10})
	if err != nil || len(page.Items) != 1 || !maps.Equal(page.Items[0].Secrets, secretsA) {
		t.Errorf("ListMonitors(a) = %+v, %v", page.Items, err)
	}
	if page, err := s.ListMonitors(ctx, "b", store.MonitorQuery{Limit: 10}); err != nil || len(page.Items) != 1 || len(page.Items[0].Secrets) != 0 {
		t.Errorf("ListMonitors(b) = %+v, %v", page.Items, err)
	}

	// Replacing the secrets keeps the new map; clearing them stores none.
	replaced := map[string]string{"/auth/token": "enc:v1:key:CCCC"} //nolint:gosec // G101: fake ciphertext
	if err := s.Update(ctx, func(tx store.StateTx) error { return tx.PutMonitor(ctx, mon("a", "m1", replaced), 1) }); err != nil {
		t.Fatal(err)
	}
	if got, err := s.GetMonitor(ctx, "a", "m1"); err != nil || !maps.Equal(got.Secrets, replaced) {
		t.Fatalf("after replace: secrets = %v, %v", got.Secrets, err)
	}
	if err := s.Update(ctx, func(tx store.StateTx) error { return tx.PutMonitor(ctx, mon("a", "m1", nil), 2) }); err != nil {
		t.Fatal(err)
	}
	if got, err := s.GetMonitor(ctx, "a", "m1"); err != nil || len(got.Secrets) != 0 {
		t.Fatalf("after clear: secrets = %v, %v", got.Secrets, err)
	}
}

// listHeartbeatsSQL returns the SQL of the generated ListHeartbeats query. The
// constant is unexported in metricsdb, so it is read from the sqlc output, which
// is exactly the text the store executes.
func listHeartbeatsSQL(t *testing.T) string {
	t.Helper()
	src, err := os.ReadFile(filepath.Join("metricsdb", "metrics.sql.go"))
	if err != nil {
		t.Fatal(err)
	}
	const start = "const listHeartbeats = `"
	body := string(src)
	i := strings.Index(body, start)
	if i < 0 {
		t.Fatal("const listHeartbeats not found in generated code")
	}
	body = body[i+len(start):]
	j := strings.Index(body, "`")
	if j < 0 {
		t.Fatal("unterminated listHeartbeats constant")
	}
	return body[:j]
}

// TestListHeartbeatsPlanUsesTsRange guards FA-UPT-06 performance: the keyset
// condition must give the planner a ts_ms range on both sides so that the
// monitor_ts index only visits the requested window, not every retained row.
func TestListHeartbeatsPlanUsesTsRange(t *testing.T) {
	t.Parallel()
	m := openMetrics(t, t.TempDir())
	ctx := context.Background()
	// Parameter order: tenant, monitor, node, to_ms, after_ts, after_node, after_inc, after_seq, row_limit.
	rows, err := m.db.reader.QueryContext(ctx, "EXPLAIN QUERY PLAN "+listHeartbeatsSQL(t),
		"t", "m", "", int64(2_000_000), int64(1_000_000), "", "", int64(0), int64(1001))
	if err != nil {
		t.Fatalf("EXPLAIN QUERY PLAN: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var plan []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(plan, "\n")
	t.Logf("query plan:\n%s", joined)
	if strings.Contains(joined, "SCAN heartbeats") {
		t.Errorf("plan scans all heartbeats:\n%s", joined)
	}
	for _, want := range []string{"ts_ms>?", "ts_ms<?"} {
		if !strings.Contains(joined, want) {
			t.Errorf("plan lacks range %q on ts_ms:\n%s", want, joined)
		}
	}
}
