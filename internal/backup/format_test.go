// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package backup

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
)

const testHeader = `{"format":"pulsequorum-backup","format_version":1,"program_version":"test","backup_id":"0195f0a0-0000-7000-8000-000000000001","created_ms":1000,"source_node":"node-1","applied_index":42,"command_level":3,"fingerprint":"fp-1","auth_mode":"password","scope":{"metrics":true,"metrics_from_ms":500,"cutoff_ms":2000}}`

// craft builds a backup from a raw header line and raw data lines, with a
// correct trailer. Tests mutate the result to provoke specific errors.
func craft(t *testing.T, header string, lines ...string) []byte {
	t.Helper()
	var buf bytes.Buffer
	digest := sha256.New()
	counts := map[string]int64{}
	emit := func(s string) {
		buf.WriteString(s + "\n")
		digest.Write([]byte(s + "\n"))
	}
	emit(header)
	for _, l := range lines {
		var env struct {
			T string `json:"t"`
		}
		if err := json.Unmarshal([]byte(l), &env); err != nil {
			t.Fatalf("craft: bad line %q: %v", l, err)
		}
		counts[env.T]++
		emit(l)
	}
	tr, err := json.Marshal(map[string]any{"counts": counts, "sha256": hex.EncodeToString(digest.Sum(nil))})
	if err != nil {
		t.Fatal(err)
	}
	emit(`{"t":"_end","v":1,"d":` + string(tr) + `}`)
	return buf.Bytes()
}

// readAll reads a whole stream. It returns the records read before any error.
func readAll(data []byte) (*Reader, []Record, error) {
	r, err := NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, nil, err
	}
	var recs []Record
	for {
		rec, err := r.Next()
		if errors.Is(err, io.EOF) {
			return r, recs, nil
		}
		if err != nil {
			return r, recs, err
		}
		recs = append(recs, rec)
	}
}

func TestRoundTrip(t *testing.T) {
	type item struct {
		typ string
		d   any
	}
	tests := []struct {
		name    string
		metrics bool
		items   []item
	}{
		{"core types", false, []item{
			{TypeSecretKey, map[string]any{"key_id": "k1", "dek": "AAE="}},
			{TypePlan, map[string]any{"id": "p1", "name": "free"}},
			{TypeTenant, map[string]any{"id": "t1"}},
			{TypeTenant, map[string]any{"id": "t2"}},
			{TypeAudit, map[string]any{"seq": 1}},
		}},
		{"with metrics", true, []item{
			{TypePlan, map[string]any{"id": "p1"}},
			{TypeSeries, map[string]any{"id": 7}},
			{TypeUptimeRollup, map[string]any{"series": 7, "minute": 1}},
			{TypeLatencyMinute, map[string]any{"series": 7, "minute": 1, "p95": 12.5}},
		}},
		{"empty", false, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			hdr := Header{
				BackupID:       "b-1",
				ProgramVersion: "test",
				CreatedMs:      1000,
				Scope:          Scope{Metrics: tc.metrics, MetricsFromMs: 500, CutoffMs: 2000},
			}
			w, err := NewWriter(&buf, hdr)
			if err != nil {
				t.Fatal(err)
			}
			want := map[string]int64{}
			for _, it := range tc.items {
				if err := w.Write(it.typ, it.d); err != nil {
					t.Fatalf("Write(%s): %v", it.typ, err)
				}
				want[it.typ]++
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			if got := w.Counts(); !reflect.DeepEqual(got, want) {
				t.Fatalf("writer counts = %v, want %v", got, want)
			}

			r, recs, err := readAll(buf.Bytes())
			if err != nil {
				t.Fatalf("readAll: %v", err)
			}
			if len(recs) != len(tc.items) {
				t.Fatalf("got %d records, want %d", len(recs), len(tc.items))
			}
			for i, it := range tc.items {
				wantData, _ := json.Marshal(it.d)
				if recs[i].Type != it.typ || recs[i].Version != 1 || string(recs[i].Data) != string(wantData) {
					t.Errorf("record %d = %+v, want type %s data %s", i, recs[i], it.typ, wantData)
				}
			}
			if got := r.Counts(); !reflect.DeepEqual(got, want) {
				t.Errorf("reader counts = %v, want %v", got, want)
			}
			h := r.Header()
			if h.Format != FormatName || h.FormatVersion != FormatVersion || h.BackupID != hdr.BackupID || h.Scope != hdr.Scope {
				t.Errorf("header = %+v", h)
			}
		})
	}
}

func TestWriterErrors(t *testing.T) {
	tests := []struct {
		name string
		run  func(w *Writer) error
		want error // nil: any error is accepted
	}{
		{"order violation", func(w *Writer) error {
			if err := w.Write(TypePlan, map[string]int{}); err != nil {
				return err
			}
			return w.Write(TypeSecretKey, map[string]int{})
		}, ErrOrder},
		{"unknown type", func(w *Writer) error {
			return w.Write("bogus", map[string]int{})
		}, ErrUnknownType},
		{"metrics type without scope", func(w *Writer) error {
			return w.Write(TypeSeries, map[string]int{})
		}, ErrMetricsScope},
		{"record too large", func(w *Writer) error {
			return w.Write(TypePlan, strings.Repeat("a", maxLineBytes))
		}, ErrLineTooLong},
		{"write after close", func(w *Writer) error {
			_ = w.Close()
			return w.Write(TypePlan, 1)
		}, nil},
		{"close twice", func(w *Writer) error {
			_ = w.Close()
			return w.Close()
		}, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w, err := NewWriter(io.Discard, Header{BackupID: "b"})
			if err != nil {
				t.Fatal(err)
			}
			err = tc.run(w)
			if tc.want == nil {
				if err == nil {
					t.Fatal("want error, got nil")
				}
				return
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestNewWriterRejectsHeader(t *testing.T) {
	tests := map[string]func(h *Header){
		"other format":  func(h *Header) { h.Format = "other" },
		"other version": func(h *Header) { h.FormatVersion = 3 },
		"no backup id":  func(h *Header) { h.BackupID = "" },
	}
	for name, mod := range tests {
		t.Run(name, func(t *testing.T) {
			h := Header{BackupID: "b"}
			mod(&h)
			if _, err := NewWriter(io.Discard, h); err == nil {
				t.Fatal("want error, got nil")
			}
		})
	}
}

func TestReaderRejects(t *testing.T) {
	const (
		plan     = `{"t":"plan","v":1,"d":{"name":"alpha"}}`
		planEnd  = `"d":{"name":"alpha"}}`
		noMetric = `"metrics":false`
	)
	noMetrics := strings.Replace(testHeader, `"metrics":true`, noMetric, 1)
	tests := []struct {
		name string
		data func(t *testing.T) []byte
		want error
	}{
		{"empty input", func(*testing.T) []byte { return nil }, ErrInvalidHeader},
		{"not a backup", func(t *testing.T) []byte {
			return craft(t, `{"format":"other","format_version":1,"backup_id":"x"}`)
		}, ErrNotBackup},
		{"header without backup id", func(t *testing.T) []byte {
			return craft(t, `{"format":"pulsequorum-backup","format_version":1}`)
		}, ErrInvalidHeader},
		{"too new format version", func(t *testing.T) []byte {
			return craft(t, strings.Replace(testHeader, `"format_version":1`, `"format_version":3`, 1), plan)
		}, ErrTooNew},
		{"tampered data line", func(t *testing.T) []byte {
			return bytes.Replace(craft(t, testHeader, plan), []byte("alpha"), []byte("alpHa"), 1)
		}, ErrChecksum},
		{"truncated, trailer dropped", func(t *testing.T) []byte {
			d := craft(t, testHeader, plan)
			return d[:bytes.LastIndex(d[:len(d)-1], []byte("\n"))+1]
		}, ErrTruncated},
		{"truncated mid-line", func(t *testing.T) []byte {
			d := craft(t, testHeader, plan)
			return d[:len(d)-10]
		}, ErrTruncated},
		{"extra line after trailer", func(t *testing.T) []byte {
			return append(craft(t, testHeader, plan), []byte(plan+"\n")...)
		}, ErrTrailingData},
		{"garbage after trailer", func(t *testing.T) []byte {
			return append(craft(t, testHeader, plan), []byte("x")...)
		}, ErrTrailingData},
		{"count mismatch", func(t *testing.T) []byte {
			return bytes.Replace(craft(t, testHeader, plan), []byte(`"plan":1`), []byte(`"plan":2`), 1)
		}, ErrCountMismatch},
		{"invalid JSON line", func(t *testing.T) []byte {
			return bytes.Replace(craft(t, testHeader, plan), []byte(planEnd), []byte(planEnd[:len(planEnd)-1]), 1)
		}, ErrInvalidRecord},
		{"unknown field in envelope", func(t *testing.T) []byte {
			return craft(t, testHeader, `{"t":"plan","v":1,"d":{"name":"alpha"},"x":1}`)
		}, ErrInvalidRecord},
		{"unknown type", func(t *testing.T) []byte {
			return craft(t, testHeader, `{"t":"bogus","v":1,"d":{}}`)
		}, ErrUnknownType},
		{"order violation", func(t *testing.T) []byte {
			return craft(t, testHeader, `{"t":"tenant","v":1,"d":{}}`, plan)
		}, ErrOrder},
		{"type version too high", func(t *testing.T) []byte {
			return craft(t, testHeader, `{"t":"plan","v":2,"d":{}}`)
		}, ErrTypeVersion},
		{"metrics type without scope", func(t *testing.T) []byte {
			return craft(t, noMetrics, `{"t":"series","v":1,"d":{}}`)
		}, ErrMetricsScope},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := readAll(tc.data(t))
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestTooNewMessage(t *testing.T) {
	data := craft(t, strings.Replace(testHeader, `"format_version":1`, `"format_version":3`, 1))
	_, err := NewReader(bytes.NewReader(data))
	if !errors.Is(err, ErrTooNew) {
		t.Fatalf("err = %v, want ErrTooNew", err)
	}
	if !strings.Contains(err.Error(), "at least format version 3 required") {
		t.Fatalf("message %q lacks required version", err)
	}
}

// TestReaderFormatVersions checks which header versions are read. Version 1
// files have no push_monitor records and must still restore (ADR 0038, 0045).
func TestReaderFormatVersions(t *testing.T) {
	const plan = `{"t":"plan","v":1,"d":{"name":"alpha"}}`
	tests := []struct {
		name    string
		version string
		wantErr error
	}{
		{"version 1 without push monitors", "1", nil},
		{"version 2", "2", nil},
		{"version 0", "0", ErrInvalidHeader},
		{"version 3", "3", ErrTooNew},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			header := strings.Replace(testHeader, `"format_version":1`, `"format_version":`+tc.version, 1)
			_, recs, err := readAll(craft(t, header, plan))
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if tc.wantErr == nil && (len(recs) != 1 || recs[0].Type != TypePlan) {
				t.Fatalf("records = %+v, want one plan", recs)
			}
		})
	}
}

func TestLineLimit(t *testing.T) {
	const prefix = `{"t":"plan","v":1,"d":{"s":"`
	const suffix = `"}}`
	fill := maxLineBytes - len(prefix) - len(suffix)

	atLimit := craft(t, testHeader, prefix+strings.Repeat("a", fill)+suffix)
	if _, recs, err := readAll(atLimit); err != nil || len(recs) != 1 {
		t.Fatalf("line at limit: recs=%d err=%v", len(recs), err)
	}

	tooLong := craft(t, testHeader, prefix+strings.Repeat("a", fill+1)+suffix)
	if _, _, err := readAll(tooLong); !errors.Is(err, ErrLineTooLong) {
		t.Fatalf("line over limit: err = %v, want ErrLineTooLong", err)
	}
}

func TestDecode(t *testing.T) {
	type payload struct {
		Name string `json:"name"`
	}
	tests := []struct {
		name    string
		data    string
		wantErr bool
	}{
		{"valid", `{"name":"a"}`, false},
		{"unknown field", `{"name":"a","extra":1}`, true},
		{"trailing value", `{"name":"a"} {}`, true},
		{"empty", ``, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Decode[payload](Record{Type: TypePlan, Version: 1, Data: json.RawMessage(tc.data)})
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if err != nil && !errors.Is(err, ErrInvalidRecord) {
				t.Fatalf("err = %v, want ErrInvalidRecord", err)
			}
			if err == nil && got.Name != "a" {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

// TestDecodeIncidentRestoredDefault covers the restored field of an incident
// (ADR 0038): a version 1 record has no such key and decodes to false.
func TestDecodeIncidentRestoredDefault(t *testing.T) {
	without := `{"tenant_id":"t-a","id":"i-1","monitor_id":"m-1","started_ms":1,"resolved_ms":2,"cause":"",` +
		`"error_class":"","affected_nodes_json":"[]","confirmed":true,"reevaluated":false}`
	got, err := Decode[Incident](Record{Type: TypeIncident, Version: 1, Data: json.RawMessage(without)})
	if err != nil {
		t.Fatalf("decode without restored: %v", err)
	}
	if got.Restored {
		t.Errorf("restored = true for a record without the key")
	}
	with := strings.Replace(without, `"reevaluated":false}`, `"reevaluated":false,"restored":true}`, 1)
	got, err = Decode[Incident](Record{Type: TypeIncident, Version: 1, Data: json.RawMessage(with)})
	if err != nil {
		t.Fatalf("decode with restored: %v", err)
	}
	if !got.Restored {
		t.Errorf("restored = false for a record with restored true")
	}
}

func TestTypeTables(t *testing.T) {
	if len(TypeOrder) != len(TypeVersions) {
		t.Fatalf("TypeOrder has %d types, TypeVersions %d", len(TypeOrder), len(TypeVersions))
	}
	for _, typ := range TypeOrder {
		if TypeVersions[typ] != 1 {
			t.Errorf("%s: version %d, want 1", typ, TypeVersions[typ])
		}
	}
	for _, typ := range []string{TypeSeries, TypeUptimeRollup, TypeLatencyMinute} {
		if !IsMetricsType(typ) {
			t.Errorf("IsMetricsType(%s) = false", typ)
		}
	}
	if IsMetricsType(TypePlan) {
		t.Error("IsMetricsType(plan) = true")
	}
}

func TestNewReaderRejectsControlCharsInHeader(t *testing.T) {
	for _, hdr := range []string{
		strings.Replace(testHeader, `"source_node":"node-1"`, `"source_node":"node-1\u001b[31m"`, 1),
		strings.Replace(testHeader, `"backup_id":"0195f0a0-0000-7000-8000-000000000001"`, `"backup_id":"bad\nid"`, 1),
	} {
		data := craft(t, hdr)
		if _, err := NewReader(bytes.NewReader(data)); !errors.Is(err, ErrInvalidHeader) {
			t.Errorf("header %s: err = %v, want ErrInvalidHeader", hdr, err)
		}
	}
}
