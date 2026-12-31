// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package backup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/joinsider/pulsequorum/internal/store"
)

// impSealRaw seals plain (an NDJSON backup body) for a fresh identity and
// returns the ciphertext with the matching opener.
func impSealRaw(t *testing.T, plain []byte) ([]byte, Opener) {
	t.Helper()
	id, sealer := expIdentity(t)
	var buf bytes.Buffer
	w, err := sealer.Seal(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(plain); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes(), tgtOpener(t, id)
}

// impHeader is a valid header line without metrics.
const impHeader = `{"format":"pulsequorum-backup","format_version":1,"backup_id":"` + expBackupID +
	`","created_ms":1700000000000,"scope":{"metrics":false,"cutoff_ms":1700000000000}}`

// impHeaderMetrics is a valid header line with the metrics scope.
const impHeaderMetrics = `{"format":"pulsequorum-backup","format_version":1,"backup_id":"` + expBackupID +
	`","created_ms":1700000000000,"scope":{"metrics":true,"metrics_from_ms":1,"cutoff_ms":1700000000000}}`

// impDEK is a base64 encoding of 32 zero bytes, the size of a data key.
const impDEK = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="

// impRecorder is a Target that records what Import hands it and fails on request.
type impRecorder struct {
	keysErr   error
	putErr    error
	finishErr error

	keys     []store.SecretKey
	puts     []string
	finished bool
}

func (r *impRecorder) PutSecretKeys(_ context.Context, keys []store.SecretKey) error {
	r.keys = append(r.keys, keys...)
	return r.keysErr
}

func (r *impRecorder) Put(_ context.Context, typ string, _ any) error {
	r.puts = append(r.puts, typ)
	return r.putErr
}

func (r *impRecorder) Finish(context.Context, Header) error {
	r.finished = true
	return r.finishErr
}

// impMetricsRecorder is a MetricsTarget with the same failure switches.
type impMetricsRecorder struct {
	putErr    error
	finishErr error
	puts      []string
	finished  bool
}

func (r *impMetricsRecorder) Put(_ context.Context, typ string, _ any) error {
	r.puts = append(r.puts, typ)
	return r.putErr
}

func (r *impMetricsRecorder) Finish(context.Context, Header) error {
	r.finished = true
	return r.finishErr
}

func TestImportRequiresKeyAndTarget(t *testing.T) {
	t.Parallel()
	data, o := rstBackup(t)
	if _, err := Import(t.Context(), bytes.NewReader(data), o, nil, &impRecorder{}); err == nil {
		t.Error("Import accepted a nil master key")
	}
	if _, err := Import(t.Context(), bytes.NewReader(data), o, expKEK(t), nil); err == nil {
		t.Error("Import accepted a nil target")
	}
}

func TestImportMetricsRequiresTarget(t *testing.T) {
	t.Parallel()
	data, o := rstBackup(t)
	if _, err := ImportMetrics(t.Context(), bytes.NewReader(data), o, nil); err == nil {
		t.Error("ImportMetrics accepted a nil target")
	}
}

func TestImportMetricsWithoutScopeIsRejected(t *testing.T) {
	t.Parallel()
	data, o := rstBackup(t)
	tgt := &impMetricsRecorder{}
	if _, err := ImportMetrics(t.Context(), bytes.NewReader(data), o, tgt); !errors.Is(err, ErrNoMetrics) {
		t.Fatalf("err = %v, want ErrNoMetrics", err)
	}
	if len(tgt.puts) != 0 || tgt.finished {
		t.Error("metrics target written for a backup without metrics")
	}
}

func TestImportMetricsTargetFailures(t *testing.T) {
	t.Parallel()
	// A backup with metrics: two series and a minute of each.
	plain := craftMetricsBody(t)
	data, o := impSealRaw(t, plain)
	tests := []struct {
		name    string
		tgt     *impMetricsRecorder
		wantErr string
	}{
		{name: "put fails", tgt: &impMetricsRecorder{putErr: errors.New("disk")}, wantErr: "import series"},
		{name: "finish fails", tgt: &impMetricsRecorder{finishErr: errors.New("disk")}, wantErr: "finish metrics import"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := ImportMetrics(t.Context(), bytes.NewReader(data), o, tt.tgt)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

func TestImportMetricsFeedsOnlyMetrics(t *testing.T) {
	t.Parallel()
	data, o := impSealRaw(t, craftMetricsBody(t))
	tgt := &impMetricsRecorder{}
	sum, err := ImportMetrics(t.Context(), bytes.NewReader(data), o, tgt)
	if err != nil {
		t.Fatalf("ImportMetrics: %v", err)
	}
	if !tgt.finished {
		t.Error("metrics target not finished")
	}
	for _, typ := range tgt.puts {
		if !IsMetricsType(typ) {
			t.Errorf("metrics target received state record %s", typ)
		}
	}
	if sum.Counts[TypeSeries] != 1 {
		t.Errorf("summary counts = %v, want one series", sum.Counts)
	}
}

// craftMetricsBody is the NDJSON body of a backup with metrics: one series,
// one rollup and one minute.
func craftMetricsBody(t *testing.T) []byte {
	t.Helper()
	return craft(t, impHeaderMetrics,
		`{"t":"series","v":1,"d":{"id":1,"tenant_id":"t-a","monitor_id":"m-1","node_id":"n1"}}`,
		`{"t":"uptime_rollup","v":1,"d":{"series_id":1,"bucket_ms":60000,"start_ms":1700000000000,"up_ms":1,"down_ms":0,"maint_ms":0,"unknown_ms":0,"latency_count":0,"latency_avg_us":0,"latency_p95_us":0}}`,
		`{"t":"latency_minute","v":1,"d":{"series_id":1,"minute_ms":1700000000000,"min_ms":1,"max_ms":2,"avg_us":3,"p95_us":4,"ok_count":1,"err_count":0}}`,
	)
}

func TestImportTargetFailures(t *testing.T) {
	t.Parallel()
	plan := `{"t":"plan","v":1,"d":{"id":"p1","name":"P1","limits_json":"{}","created_ms":1,"updated_ms":1}}`
	key := `{"t":"secret_key","v":1,"d":{"key_id":"k1","dek":"` + impDEK + `","created_ms":1,"retired_ms":0}}`
	data, o := impSealRaw(t, craft(t, impHeader, key, plan))
	tests := []struct {
		name    string
		tgt     *impRecorder
		wantErr string
	}{
		{name: "keys fail", tgt: &impRecorder{keysErr: errors.New("db")}, wantErr: "db"},
		{name: "record fails", tgt: &impRecorder{putErr: errors.New("db")}, wantErr: "import plan"},
		{name: "finish fails", tgt: &impRecorder{finishErr: errors.New("db")}, wantErr: "finish import"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := Import(t.Context(), bytes.NewReader(data), o, expKEK(t), tt.tgt)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

func TestImportFlushesKeysWithoutRecords(t *testing.T) {
	t.Parallel()
	// A backup with keys and no state records still hands its keys over.
	key := `{"t":"secret_key","v":1,"d":{"key_id":"k1","dek":"` + impDEK + `","created_ms":1,"retired_ms":0}}`
	data, o := impSealRaw(t, craft(t, impHeader, key))
	tgt := &impRecorder{}
	if _, err := Import(t.Context(), bytes.NewReader(data), o, expKEK(t), tgt); err != nil {
		t.Fatalf("Import: %v", err)
	}
	if len(tgt.keys) != 1 || tgt.keys[0].KeyID != "k1" {
		t.Errorf("keys handed over = %v, want k1", tgt.keys)
	}
	if !tgt.finished {
		t.Error("target not finished")
	}
}

func TestImportRejectsInvalidSecretKey(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		line string
	}{
		{"empty key id", `{"t":"secret_key","v":1,"d":{"key_id":"","dek":"AAAA","created_ms":1,"retired_ms":0}}`},
		{"short dek", `{"t":"secret_key","v":1,"d":{"key_id":"k1","dek":"AAAA","created_ms":1,"retired_ms":0}}`},
		{"no creation time", `{"t":"secret_key","v":1,"d":{"key_id":"k1","dek":"` + impDEK + `","created_ms":0,"retired_ms":0}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			data, o := impSealRaw(t, craft(t, impHeader, tt.line))
			_, err := Verify(t.Context(), bytes.NewReader(data), o)
			if !errors.Is(err, ErrKeyRecord) {
				t.Fatalf("err = %v, want ErrKeyRecord", err)
			}
		})
	}
}

func TestVerifyRejectsDamagedRecordStreams(t *testing.T) {
	t.Parallel()
	plan := `{"t":"plan","v":1,"d":{"id":"p1","name":"P1","limits_json":"{}","created_ms":1,"updated_ms":1}}`
	tenant := `{"t":"tenant","v":1,"d":{"id":"t-a","name":"A","zitadel_org_id":null,"plan":"p1","limits_json":"{}","suspended":false,"created_ms":1,"updated_ms":1,"source":"bootstrap"}}`
	tests := []struct {
		name    string
		header  string
		lines   []string
		wantErr error
	}{
		{
			name:    "unknown record type",
			header:  impHeader,
			lines:   []string{`{"t":"bogus","v":1,"d":{}}`},
			wantErr: ErrUnknownType,
		},
		{
			name:    "record version too new",
			header:  impHeader,
			lines:   []string{`{"t":"plan","v":2,"d":{"id":"p1","name":"P1","limits_json":"{}","created_ms":1,"updated_ms":1}}`},
			wantErr: ErrTypeVersion,
		},
		{
			name:    "record version zero",
			header:  impHeader,
			lines:   []string{`{"t":"plan","v":0,"d":{"id":"p1","name":"P1","limits_json":"{}","created_ms":1,"updated_ms":1}}`},
			wantErr: ErrTypeVersion,
		},
		{
			name:    "records out of order",
			header:  impHeader,
			lines:   []string{tenant, plan},
			wantErr: ErrOrder,
		},
		{
			name:    "metrics record without metrics scope",
			header:  impHeader,
			lines:   []string{`{"t":"series","v":1,"d":{"id":1,"tenant_id":"t-a","monitor_id":"m-1","node_id":"n1"}}`},
			wantErr: ErrMetricsScope,
		},
		{
			name:    "record without payload",
			header:  impHeader,
			lines:   []string{`{"t":"plan","v":1}`},
			wantErr: ErrInvalidRecord,
		},
		{
			name:    "record with unknown field",
			header:  impHeader,
			lines:   []string{`{"t":"plan","v":1,"d":{"id":"p1","name":"P1","limits_json":"{}","created_ms":1,"updated_ms":1,"extra":true}}`},
			wantErr: ErrInvalidRecord,
		},
		{
			name:    "header from a newer format",
			header:  `{"format":"pulsequorum-backup","format_version":3,"backup_id":"` + expBackupID + `","created_ms":1,"scope":{}}`,
			lines:   nil,
			wantErr: ErrTooNew,
		},
		{
			name:    "foreign format",
			header:  `{"format":"other","format_version":1,"backup_id":"x","created_ms":1,"scope":{}}`,
			lines:   nil,
			wantErr: ErrNotBackup,
		},
		{
			name:    "header without backup id",
			header:  `{"format":"pulsequorum-backup","format_version":1,"created_ms":1,"scope":{}}`,
			lines:   nil,
			wantErr: ErrInvalidHeader,
		},
		{
			name:    "header with unknown field",
			header:  `{"format":"pulsequorum-backup","format_version":1,"backup_id":"b","surprise":1,"scope":{}}`,
			lines:   nil,
			wantErr: ErrInvalidHeader,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			data, o := impSealRaw(t, craft(t, tt.header, tt.lines...))
			_, err := Verify(t.Context(), bytes.NewReader(data), o)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

func TestVerifyRejectsBadEnvelopeAndCipher(t *testing.T) {
	t.Parallel()
	id, _ := expIdentity(t)
	o := tgtOpener(t, id)
	data, _ := impSealRaw(t, craft(t, impHeader))

	if _, err := Verify(t.Context(), bytes.NewReader([]byte("plain text")), o); !errors.Is(err, ErrDecrypt) {
		t.Errorf("plain text: err = %v, want ErrDecrypt", err)
	}
	if _, err := Verify(t.Context(), bytes.NewReader(data), Opener{}); !errors.Is(err, ErrNoIdentities) {
		t.Errorf("no identity: err = %v, want ErrNoIdentities", err)
	}
	if _, err := Verify(t.Context(), bytes.NewReader(data), o); !errors.Is(err, ErrDecrypt) {
		t.Errorf("wrong identity: err = %v, want ErrDecrypt", err)
	}
}

func TestVerifyHonorsCancelledContext(t *testing.T) {
	t.Parallel()
	data, o := impSealRaw(t, craft(t, impHeader))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Verify(ctx, bytes.NewReader(data), o); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

// expFakeSource is a StateSource with injectable failures.
type expFakeSource struct {
	metaErr error
	keysErr error
	eachErr map[string]error
	meta    SourceMeta
	keys    []store.SecretKey
	// emit is written for every state type of Each, if set.
	emit any
}

func (s *expFakeSource) Meta(context.Context) (SourceMeta, error) {
	return s.meta, s.metaErr
}

func (s *expFakeSource) SecretKeys(context.Context) ([]store.SecretKey, error) {
	return s.keys, s.keysErr
}

func (s *expFakeSource) Each(_ context.Context, typ string, fn func(d any) error) error {
	if err := s.eachErr[typ]; err != nil {
		return err
	}
	if typ == TypePlan && s.emit != nil {
		return fn(s.emit)
	}
	return nil
}

// expFakeMetrics is a MetricsSource with injectable failures.
type expFakeMetrics struct {
	err error
}

func (m *expFakeMetrics) Each(_ context.Context, _ string, _, _ int64, fn func(d any) error) error {
	if m.err != nil {
		return m.err
	}
	return fn(Series{ID: 1, TenantID: "t-a", MonitorID: "m-1", NodeID: "n1"})
}

func expExportOpts(t *testing.T, metrics bool) Options {
	t.Helper()
	_, sealer := expIdentity(t)
	return expOptions(sealer, expKEK(t), metrics)
}

func TestExportFailuresReportTheStep(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		src     *expFakeSource
		wantErr string
	}{
		{name: "meta fails", src: &expFakeSource{metaErr: errors.New("db")}, wantErr: "source meta"},
		{name: "keys fail", src: &expFakeSource{keysErr: errors.New("db")}, wantErr: "read data keys"},
		{name: "each fails", src: &expFakeSource{eachErr: map[string]error{TypeTenant: errors.New("db")}},
			wantErr: "export tenant"},
		{name: "unencodable record", src: &expFakeSource{emit: make(chan int)}, wantErr: "encode line"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := Export(t.Context(), tt.src, nil, &bytes.Buffer{}, expExportOpts(t, false))
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

func TestExportMetricsFailures(t *testing.T) {
	t.Parallel()
	src := &expFakeSource{}
	t.Run("metrics requested without source", func(t *testing.T) {
		t.Parallel()
		_, err := Export(t.Context(), src, nil, &bytes.Buffer{}, expExportOpts(t, true))
		if !errors.Is(err, ErrNoMetricsSource) {
			t.Fatalf("err = %v, want ErrNoMetricsSource", err)
		}
	})
	t.Run("metrics each fails", func(t *testing.T) {
		t.Parallel()
		m := &expFakeMetrics{err: fmt.Errorf("metrics db gone")}
		_, err := Export(t.Context(), src, m, &bytes.Buffer{}, expExportOpts(t, true))
		if err == nil || !strings.Contains(err.Error(), "export "+TypeSeries) {
			t.Fatalf("err = %v, want an export series error", err)
		}
	})
}

func TestExportCutoffAndMetricsScope(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		lastIssued int64
		metrics    bool
		wantCutoff int64
		wantFrom   int64
	}{
		{name: "cutoff from last command", lastIssued: 1_700_000_050_000, wantCutoff: 1_700_000_050_000},
		{name: "cutoff falls back to creation", lastIssued: 0, wantCutoff: expCreatedMs},
		{name: "metrics window recorded", lastIssued: 0, metrics: true, wantCutoff: expCreatedMs, wantFrom: 1234},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			src := &expFakeSource{meta: SourceMeta{AppliedIndex: 9, CommandLevel: 12, Fingerprint: "fp",
				LastIssuedAtMs: tt.lastIssued}}
			opts := expExportOpts(t, tt.metrics)
			opts.MetricsFromMs = 1234
			var m MetricsSource
			if tt.metrics {
				m = &expFakeMetrics{}
			}
			var buf bytes.Buffer
			res, err := Export(t.Context(), src, m, &buf, opts)
			if err != nil {
				t.Fatalf("Export: %v", err)
			}
			if res.Header.Scope.CutoffMs != tt.wantCutoff {
				t.Errorf("cutoff = %d, want %d", res.Header.Scope.CutoffMs, tt.wantCutoff)
			}
			if res.Header.Scope.MetricsFromMs != tt.wantFrom {
				t.Errorf("metrics from = %d, want %d", res.Header.Scope.MetricsFromMs, tt.wantFrom)
			}
			if res.Header.AppliedIndex != 9 || res.Header.Fingerprint != "fp" {
				t.Errorf("header = %+v, want the source's meta", res.Header)
			}
			if tt.metrics && res.Counts[TypeSeries] != 1 {
				t.Errorf("series count = %d, want 1", res.Counts[TypeSeries])
			}
		})
	}
}

func TestExportCancelledMidStream(t *testing.T) {
	t.Parallel()
	src := &expFakeSource{emit: Plan{ID: "p1", Name: "P1", LimitsJSON: "{}"}}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := Export(ctx, src, nil, &bytes.Buffer{}, expExportOpts(t, false))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestExportSealerWithoutRecipients(t *testing.T) {
	t.Parallel()
	opts := expOptions(Sealer{}, expKEK(t), false)
	if _, err := Export(t.Context(), &expFakeSource{}, nil, &bytes.Buffer{}, opts); !errors.Is(err, ErrNoRecipients) {
		t.Fatalf("err = %v, want ErrNoRecipients", err)
	}
}

func TestExportFailingWriter(t *testing.T) {
	t.Parallel()
	src := &expFakeSource{emit: Plan{ID: "p1", Name: "P1", LimitsJSON: "{}"}}
	if _, err := Export(t.Context(), src, nil, &svcFailWriter{limit: 0}, expExportOpts(t, false)); err == nil {
		t.Fatal("Export to a failing writer succeeded")
	}
}

func TestExportNeedsKEK(t *testing.T) {
	t.Parallel()
	_, sealer := expIdentity(t)
	opts := expOptions(sealer, nil, false)
	if _, err := Export(t.Context(), &expFakeSource{}, nil, &bytes.Buffer{}, opts); err == nil {
		t.Fatal("Export without a master key succeeded")
	}
}

// Compile-time checks that the fakes implement the interfaces they stand in for.
var (
	_ Target        = (*impRecorder)(nil)
	_ MetricsTarget = (*impMetricsRecorder)(nil)
	_ StateSource   = (*expFakeSource)(nil)
	_ MetricsSource = (*expFakeMetrics)(nil)
)

func TestImportRejectsDuplicateAndExcessSecretKeys(t *testing.T) {
	t.Parallel()
	k1 := `{"t":"secret_key","v":1,"d":{"key_id":"k1","dek":"` + impDEK + `","created_ms":1,"retired_ms":0}}`
	data, o := impSealRaw(t, craft(t, impHeader, k1, k1))
	if _, err := Verify(t.Context(), bytes.NewReader(data), o); err == nil || !strings.Contains(err.Error(), "duplicate secret_key") {
		t.Fatalf("duplicate key err = %v, want duplicate secret_key", err)
	}

	lines := make([]string, maxBackupSecretKeys+1)
	for i := range lines {
		lines[i] = fmt.Sprintf(`{"t":"secret_key","v":1,"d":{"key_id":"k-%d","dek":"%s","created_ms":1,"retired_ms":0}}`, i, impDEK)
	}
	data, o = impSealRaw(t, craft(t, impHeader, lines...))
	if _, err := Verify(t.Context(), bytes.NewReader(data), o); !errors.Is(err, ErrTooManySecretKeys) {
		t.Fatalf("excess keys err = %v, want ErrTooManySecretKeys", err)
	}
}

func TestVerifyCountsPublishedStatusPages(t *testing.T) {
	t.Parallel()
	sp1 := `{"t":"status_page","v":1,"d":{"tenant_id":"t-a","id":"sp-1","slug":"s1","published":true,"document_json":"{}","revision":1,"created_ms":1,"updated_ms":1}}`
	sp2 := `{"t":"status_page","v":1,"d":{"tenant_id":"t-a","id":"sp-2","slug":"s2","published":false,"document_json":"{}","revision":1,"created_ms":1,"updated_ms":1}}`
	data, o := impSealRaw(t, craft(t, impHeader, sp1, sp2))
	sum, err := Verify(t.Context(), bytes.NewReader(data), o)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if sum.PublishedStatusPages != 1 {
		t.Errorf("PublishedStatusPages = %d, want 1", sum.PublishedStatusPages)
	}
}
