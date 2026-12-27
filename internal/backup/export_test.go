// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package backup

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"filippo.io/age"

	"github.com/joinsider/pulsequorum/internal/secrets"
	"github.com/joinsider/pulsequorum/internal/store/sqlite"
	"github.com/joinsider/pulsequorum/internal/store/sqlite/sqlitetest"
)

const (
	expBackupID   = "0190a6c2-7d1e-7b00-8000-000000000001"
	expCreatedMs  = int64(1700000000000)
	expInWindowMs = int64(1699999920000) // before the cutoff (CreatedMs)
	expAfterMs    = int64(1700000060000) // after the cutoff, must not be exported
)

// expKEK returns a freshly generated master key.
func expKEK(t *testing.T) *secrets.KEK {
	t.Helper()
	kek, err := secrets.LoadKEK(t.TempDir(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	return kek
}

// expIdentity returns an age identity and a sealer for its recipient.
func expIdentity(t *testing.T) (*age.X25519Identity, Sealer) {
	t.Helper()
	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	recips, err := ParseRecipients(id.Recipient().String())
	if err != nil {
		t.Fatal(err)
	}
	sealer, err := ForRecipients(recips)
	if err != nil {
		t.Fatal(err)
	}
	return id, sealer
}

// expOptions returns export options for a sealer and KEK.
func expOptions(sealer Sealer, kek *secrets.KEK, metrics bool) Options {
	return Options{
		Sealer:         sealer,
		KEK:            kek,
		ProgramVersion: "test",
		BackupID:       expBackupID,
		CreatedMs:      expCreatedMs,
		SourceNode:     "n1",
		AuthMode:       "local",
		Metrics:        metrics,
	}
}

// expOpenDB opens path with the driver the production store uses. The caller closes it.
func expOpenDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	return db
}

// expNewState returns an opened state store with one data key, one tenant, one
// monitor with two tags and fsm_meta values, but without last_issued_at_ms, so
// the cutoff falls back to CreatedMs. It also returns the raw data key and the
// directory of the store.
func expNewState(t *testing.T, kek *secrets.KEK) (*sqlite.StateStore, string, []byte) {
	t.Helper()
	dir := t.TempDir()
	first := sqlitetest.OpenState(t, dir)
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	dek, err := secrets.NewDEK()
	if err != nil {
		t.Fatal(err)
	}
	wrapped, err := kek.Wrap("k1", dek)
	if err != nil {
		t.Fatal(err)
	}

	db := expOpenDB(t, filepath.Join(dir, sqlite.StateFile))
	stmts := []string{
		`INSERT INTO plans (id, name, limits_json, created_ms, updated_ms)
			VALUES ('free', 'Free', '{"monitors":5}', 10, 11)`,
		`INSERT INTO tenants (id, name, zitadel_org_id, plan, limits_json, suspended, created_ms, updated_ms, source)
			VALUES ('t-a', 'Alpha', NULL, 'free', '{}', 0, 30, 31, 'bootstrap')`,
		`INSERT INTO monitors (tenant_id, id, name, description, type, config_json, interval_s, timeout_s,
			retries, recovery_threshold, resend_interval_min, assignment_json, consensus_policy, paused,
			revision, created_ms, updated_ms, secrets_json)
			VALUES ('t-a', 'm-1', 'First', 'desc', 'http', '{"url":"x"}', 30, 5, 0, 1, 0, '{}', 'majority', 1,
			2, 62, 63, '{}')`,
		`INSERT INTO monitor_tags (tenant_id, monitor_id, tag)
			VALUES ('t-a', 'm-1', 'zeta'), ('t-a', 'm-1', 'alpha')`,
		`INSERT OR REPLACE INTO fsm_meta (key, value) VALUES ('applied_index', 42), ('command_level', 11)`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("seed: %v\n%s", err, s)
		}
	}
	if _, err := db.Exec(`INSERT INTO secret_keys (key_id, wrapped_dek, kek_fingerprint, created_ms, retired_ms)
		VALUES (?, ?, ?, ?, ?)`, "k1", wrapped, kek.Fingerprint, 100, 0); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	st := sqlitetest.OpenState(t, dir)
	t.Cleanup(func() { _ = st.Close() })
	return st, dir, dek
}

// expExec runs one statement with args and fails the test on error.
func expExec(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), q, args...); err != nil {
		t.Fatalf("exec %q: %v", q, err)
	}
}

// expNewMetricsDB returns a plain handle on a fresh, migrated metrics.db in dir.
func expNewMetricsDB(t *testing.T, dir string) *sql.DB {
	t.Helper()
	m, err := sqlite.OpenMetrics(t.Context(), dir, sqlite.MetricsOptions{})
	if err != nil {
		t.Fatalf("open metrics db: %v", err)
	}
	if err := m.Close(); err != nil {
		t.Fatalf("close metrics db: %v", err)
	}
	db := expOpenDB(t, filepath.Join(dir, sqlite.MetricsFile))
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// expRead opens and verifies a backup and returns its header, all records and
// the counts the reader saw. It fails the test on any error.
func expRead(t *testing.T, data []byte, id *age.X25519Identity) (Header, []Record, map[string]int64) {
	t.Helper()
	opener, err := ParseIdentities(strings.NewReader(id.String()))
	if err != nil {
		t.Fatal(err)
	}
	plain, err := opener.Open(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	rd, err := NewReader(plain)
	if err != nil {
		t.Fatal(err)
	}
	var recs []Record
	for {
		rec, err := rd.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("read record %d: %v", len(recs), err)
		}
		recs = append(recs, rec)
	}
	return rd.Header(), recs, rd.Counts()
}

// expOfType returns the records of typ in file order.
func expOfType(recs []Record, typ string) []Record {
	var out []Record
	for _, r := range recs {
		if r.Type == typ {
			out = append(out, r)
		}
	}
	return out
}

// expNoCopies fails if dir still holds a copy of an export or one of its sidecars.
func expNoCopies(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".backup-") {
			t.Errorf("export copy %s left behind", e.Name())
		}
	}
}

func TestExportLocalRoundTrip(t *testing.T) {
	ctx := t.Context()
	kek := expKEK(t)
	st, dir, dek := expNewState(t, kek)
	id, sealer := expIdentity(t)

	var buf bytes.Buffer
	res, err := ExportLocal(ctx, st, nil, &buf, expOptions(sealer, kek, false))
	if err != nil {
		t.Fatalf("ExportLocal: %v", err)
	}
	hdr, recs, counts := expRead(t, buf.Bytes(), id)

	wantApplied, err := st.AppliedIndex(ctx)
	if err != nil {
		t.Fatal(err)
	}
	wantLevel, err := st.CommandLevel(ctx)
	if err != nil {
		t.Fatal(err)
	}
	wantFP, err := st.Fingerprint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if hdr.BackupID != expBackupID || hdr.CreatedMs != expCreatedMs || hdr.SourceNode != "n1" ||
		hdr.AuthMode != "local" || hdr.ProgramVersion != "test" {
		t.Errorf("header identity fields = %+v", hdr)
	}
	if hdr.AppliedIndex != wantApplied || hdr.AppliedIndex != 42 {
		t.Errorf("AppliedIndex = %d, want %d (store) and 42 (seed)", hdr.AppliedIndex, wantApplied)
	}
	if hdr.CommandLevel != wantLevel || hdr.CommandLevel != 11 {
		t.Errorf("CommandLevel = %d, want %d (store) and 11 (seed)", hdr.CommandLevel, wantLevel)
	}
	if hdr.Fingerprint != wantFP {
		t.Errorf("Fingerprint = %q, want %q", hdr.Fingerprint, wantFP)
	}
	if hdr.Scope.Metrics || hdr.Scope.CutoffMs != expCreatedMs {
		t.Errorf("Scope = %+v, want no metrics and CutoffMs %d", hdr.Scope, expCreatedMs)
	}
	if res.Header.BackupID != hdr.BackupID {
		t.Errorf("Result.Header.BackupID = %q, file has %q", res.Header.BackupID, hdr.BackupID)
	}
	if !reflect.DeepEqual(res.Counts, counts) {
		t.Errorf("Result.Counts = %v, reader counted %v", res.Counts, counts)
	}

	keys := expOfType(recs, TypeSecretKey)
	if len(keys) != 1 {
		t.Fatalf("got %d secret_key records, want 1", len(keys))
	}
	sk, err := Decode[SecretKey](keys[0])
	if err != nil {
		t.Fatal(err)
	}
	if sk.KeyID != "k1" || !bytes.Equal(sk.DEK, dek) {
		t.Errorf("secret_key = %s, DEK match %v; want k1 with the original DEK", sk.KeyID, bytes.Equal(sk.DEK, dek))
	}

	tenants := expOfType(recs, TypeTenant)
	if len(tenants) != 1 {
		t.Fatalf("got %d tenant records, want 1", len(tenants))
	}
	if tn, err := Decode[Tenant](tenants[0]); err != nil || tn.ID != "t-a" {
		t.Errorf("tenant = %+v, err %v", tn, err)
	}

	monitors := expOfType(recs, TypeMonitor)
	if len(monitors) != 1 {
		t.Fatalf("got %d monitor records, want 1", len(monitors))
	}
	mon, err := Decode[Monitor](monitors[0])
	if err != nil {
		t.Fatal(err)
	}
	if mon.ID != "m-1" || !reflect.DeepEqual(mon.Tags, []string{"alpha", "zeta"}) {
		t.Errorf("monitor = %s with tags %v, want m-1 with [alpha zeta]", mon.ID, mon.Tags)
	}

	if bytes.Contains(buf.Bytes(), dek) {
		t.Error("raw data key bytes appear in the encrypted output")
	}
	expNoCopies(t, dir)
}

func TestExportLocalWithMetrics(t *testing.T) {
	ctx := t.Context()
	kek := expKEK(t)
	st, dir, _ := expNewState(t, kek)
	mdb := expNewMetricsDB(t, dir)
	id, sealer := expIdentity(t)

	expExec(t, mdb, `INSERT INTO series (id, tenant_id, monitor_id, node_id) VALUES (1, 't-a', 'm-1', 'n1')`)
	const minuteQ = `INSERT INTO minutes (series_id, minute_ms, min_ms, max_ms, avg_us, p95_us, ok_count, err_count)
		VALUES (1, ?, 1, 2, 3, 4, 5, 0)`
	expExec(t, mdb, minuteQ, expInWindowMs)
	expExec(t, mdb, minuteQ, expAfterMs)

	var buf bytes.Buffer
	res, err := ExportLocal(ctx, st, mdb, &buf, expOptions(sealer, kek, true))
	if err != nil {
		t.Fatalf("ExportLocal with metrics: %v", err)
	}
	hdr, recs, counts := expRead(t, buf.Bytes(), id)

	if !hdr.Scope.Metrics || hdr.Scope.MetricsFromMs != 0 || hdr.Scope.CutoffMs != expCreatedMs {
		t.Errorf("Scope = %+v", hdr.Scope)
	}
	if counts[TypeSeries] != 1 || counts[TypeLatencyMinute] != 1 {
		t.Errorf("counts = %v, want one series and one latency_minute", counts)
	}
	if !reflect.DeepEqual(res.Counts, counts) {
		t.Errorf("Result.Counts = %v, reader counted %v", res.Counts, counts)
	}
	mins := expOfType(recs, TypeLatencyMinute)
	if len(mins) == 1 {
		lm, err := Decode[LatencyMinute](mins[0])
		if err != nil {
			t.Fatal(err)
		}
		if lm.SeriesID != 1 || lm.MinuteMs != expInWindowMs {
			t.Errorf("latency_minute = %+v, want series 1 at %d", lm, expInWindowMs)
		}
	}
	series := expOfType(recs, TypeSeries)
	if len(series) == 1 {
		s, err := Decode[Series](series[0])
		if err != nil {
			t.Fatal(err)
		}
		if s.ID != 1 || s.MonitorID != "m-1" {
			t.Errorf("series = %+v", s)
		}
	}
	expNoCopies(t, dir)
}

func TestExportLocalNoCopyLeftOnFailure(t *testing.T) {
	kek := expKEK(t)
	st, dir, _ := expNewState(t, kek)
	_, sealer := expIdentity(t)

	t.Run("metrics without metrics db", func(t *testing.T) {
		var buf bytes.Buffer
		_, err := ExportLocal(t.Context(), st, nil, &buf, expOptions(sealer, kek, true))
		if !errors.Is(err, ErrNoMetricsSource) {
			t.Fatalf("err = %v, want ErrNoMetricsSource", err)
		}
		expNoCopies(t, dir)
	})

	t.Run("cancelled context", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		var buf bytes.Buffer
		if _, err := ExportLocal(ctx, st, nil, &buf, expOptions(sealer, kek, false)); err == nil {
			t.Fatal("export with cancelled context succeeded")
		}
		expNoCopies(t, dir)
	})
}

func TestExportLocalWrongKEK(t *testing.T) {
	kek := expKEK(t)
	other := expKEK(t)
	st, dir, _ := expNewState(t, kek)
	_, sealer := expIdentity(t)

	var buf bytes.Buffer
	if _, err := ExportLocal(t.Context(), st, nil, &buf, expOptions(sealer, other, false)); err == nil {
		t.Fatal("export with a KEK that does not wrap the data keys succeeded")
	}
	expNoCopies(t, dir)
}
