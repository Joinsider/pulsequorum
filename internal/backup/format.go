// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package backup

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"unicode"
)

// FormatName and FormatVersion identify the backup format (ADR 0038). The
// NDJSON stream is: one header line, one line per record in TypeOrder, and a
// trailer line that carries the record counts and the SHA-256 over all
// previous lines. Version 2 added the push_monitor (ADR 0045) and status_page
// (ADR 0046) record types and the incident field restored (ADR 0038). Version 2
// is not released yet, so later additions did not get a version of their own: a
// version 1 incident record has no such key and decodes to restored=false. A
// reader accepts minFormatVersion..FormatVersion and a writer writes 2.
const (
	FormatName    = "pulsequorum-backup"
	FormatVersion = 2

	// minFormatVersion is the oldest format this binary reads. A version 1
	// file has no push_monitor records; the reader needs nothing special for it.
	minFormatVersion = 1
)

// maxLineBytes limits one line without its trailing newline.
const maxLineBytes = 16 << 20

// Record types. Their order in a file is fixed by TypeOrder.
const (
	TypeSecretKey               = "secret_key"
	TypePlan                    = "plan"
	TypeTenant                  = "tenant"
	TypeDeletedTenant           = "deleted_tenant"
	TypeUser                    = "user"
	TypeNotificationChannel     = "notification_channel"
	TypeMonitor                 = "monitor"
	TypePushMonitor             = "push_monitor"
	TypeStatusPage              = "status_page"
	TypeStatusPageSlugTombstone = "status_page_slug_tombstone"
	TypeMonitorChannel          = "monitor_channel"
	TypeMaintenanceWindow       = "maintenance_window"
	TypeAPIToken                = "api_token"
	TypeIncident                = "incident"
	TypeStatusHistory           = "status_history"
	TypeAudit                   = "audit"
	TypeSeries                  = "series"
	TypeUptimeRollup            = "uptime_rollup"
	TypeLatencyMinute           = "latency_minute"
)

// typeTrailer is the record type of the closing line.
const typeTrailer = "_end"

// TypeOrder is the mandatory order of record types. The metrics types come last.
var TypeOrder = []string{
	TypeSecretKey,
	TypePlan,
	TypeTenant,
	TypeDeletedTenant,
	TypeUser,
	TypeNotificationChannel,
	TypeMonitor,
	TypePushMonitor,
	TypeStatusPage,
	TypeStatusPageSlugTombstone,
	TypeMonitorChannel,
	TypeMaintenanceWindow,
	TypeAPIToken,
	TypeIncident,
	TypeStatusHistory,
	TypeAudit,
	TypeSeries,
	TypeUptimeRollup,
	TypeLatencyMinute,
}

// TypeVersions gives the current version of each record type.
var TypeVersions = map[string]int{
	TypeSecretKey:               1,
	TypePlan:                    1,
	TypeTenant:                  1,
	TypeDeletedTenant:           1,
	TypeUser:                    1,
	TypeNotificationChannel:     1,
	TypeMonitor:                 1,
	TypePushMonitor:             1,
	TypeStatusPage:              1,
	TypeStatusPageSlugTombstone: 1,
	TypeMonitorChannel:          1,
	TypeMaintenanceWindow:       1,
	TypeAPIToken:                1,
	TypeIncident:                1,
	TypeStatusHistory:           1,
	TypeAudit:                   1,
	TypeSeries:                  1,
	TypeUptimeRollup:            1,
	TypeLatencyMinute:           1,
}

// Sentinel errors. Reader and Writer wrap them with %w.
var (
	ErrNotBackup     = errors.New("backup: not a pulsequorum backup")
	ErrTooNew        = errors.New("backup: format version too new for this binary")
	ErrInvalidHeader = errors.New("backup: invalid header")
	ErrInvalidRecord = errors.New("backup: invalid record")
	ErrLineTooLong   = errors.New("backup: line exceeds size limit")
	ErrUnknownType   = errors.New("backup: unknown record type")
	ErrTypeVersion   = errors.New("backup: unsupported record type version")
	ErrOrder         = errors.New("backup: record out of order")
	ErrMetricsScope  = errors.New("backup: metrics record without metrics scope")
	ErrTruncated     = errors.New("backup: truncated, trailer missing")
	ErrChecksum      = errors.New("backup: checksum mismatch")
	ErrCountMismatch = errors.New("backup: record counts mismatch")
	ErrTrailingData  = errors.New("backup: data after trailer")
)

// Scope describes what a backup contains beyond the core tables.
type Scope struct {
	Metrics       bool  `json:"metrics"`
	MetricsFromMs int64 `json:"metrics_from_ms"`
	CutoffMs      int64 `json:"cutoff_ms"`
}

// Header is line 1 of a backup.
type Header struct {
	Format         string `json:"format"`
	FormatVersion  int    `json:"format_version"`
	ProgramVersion string `json:"program_version"`
	BackupID       string `json:"backup_id"`
	CreatedMs      int64  `json:"created_ms"`
	SourceNode     string `json:"source_node"`
	AppliedIndex   uint64 `json:"applied_index"`
	CommandLevel   uint32 `json:"command_level"`
	Fingerprint    string `json:"fingerprint"`
	AuthMode       string `json:"auth_mode"`
	Scope          Scope  `json:"scope"`
}

// Record is one data line: its type, its type version and its raw payload.
type Record struct {
	Type    string
	Version int
	Data    json.RawMessage
}

// IsMetricsType reports whether t is one of the optional metrics types.
func IsMetricsType(t string) bool {
	switch t {
	case TypeSeries, TypeUptimeRollup, TypeLatencyMinute:
		return true
	}
	return false
}

// typeIndex returns the position of t in TypeOrder, or -1.
func typeIndex(t string) int {
	for i, x := range TypeOrder {
		if x == t {
			return i
		}
	}
	return -1
}

// trailer is the payload of the closing line.
type trailer struct {
	Counts map[string]int64 `json:"counts"`
	SHA256 string           `json:"sha256"`
}

// wireRecord is the envelope of a data or trailer line when reading.
type wireRecord struct {
	T string          `json:"t"`
	V int             `json:"v"`
	D json.RawMessage `json:"d"`
}

// strictUnmarshal decodes exactly one JSON value, rejecting unknown fields
// and any trailing data.
func strictUnmarshal(b []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("trailing data after JSON value")
	}
	return nil
}

// Writer writes a backup stream. It does not close the underlying writer.
type Writer struct {
	w      io.Writer
	h      Header
	digest hash.Hash
	counts map[string]int64
	last   int
	closed bool
	err    error
}

// NewWriter validates h, fills in Format and FormatVersion if they are unset,
// and writes the header line.
func NewWriter(w io.Writer, h Header) (*Writer, error) {
	if h.Format == "" {
		h.Format = FormatName
	}
	if h.Format != FormatName {
		return nil, fmt.Errorf("backup: format %q, want %q", h.Format, FormatName)
	}
	if h.FormatVersion == 0 {
		h.FormatVersion = FormatVersion
	}
	if h.FormatVersion != FormatVersion {
		return nil, fmt.Errorf("backup: format version %d, want %d", h.FormatVersion, FormatVersion)
	}
	if h.BackupID == "" {
		return nil, errors.New("backup: header without backup_id")
	}
	wr := &Writer{w: w, h: h, digest: sha256.New(), counts: make(map[string]int64), last: -1}
	if err := wr.writeLine(h); err != nil {
		return nil, err
	}
	return wr, nil
}

// Write appends one record of type typ with payload d (encoded as JSON).
func (w *Writer) Write(typ string, d any) error {
	if w.err != nil {
		return w.err
	}
	if w.closed {
		return errors.New("backup: write after close")
	}
	ver, ok := TypeVersions[typ]
	if !ok {
		return fmt.Errorf("%w: %q", ErrUnknownType, typ)
	}
	idx := typeIndex(typ)
	if idx < w.last {
		return fmt.Errorf("%w: %q after %q", ErrOrder, typ, TypeOrder[w.last])
	}
	if IsMetricsType(typ) && !w.h.Scope.Metrics {
		return fmt.Errorf("%w: %q", ErrMetricsScope, typ)
	}
	if err := w.writeRecord(typ, ver, d); err != nil {
		return err
	}
	w.last = idx
	w.counts[typ]++
	return nil
}

// Close writes the trailer. It must be called exactly once after the last record.
func (w *Writer) Close() error {
	if w.closed {
		return errors.New("backup: writer already closed")
	}
	if w.err != nil {
		return w.err
	}
	w.closed = true
	return w.writeRecord(typeTrailer, 1, trailer{
		Counts: w.Counts(),
		SHA256: hex.EncodeToString(w.digest.Sum(nil)),
	})
}

// Counts returns a copy of the number of records written per type.
func (w *Writer) Counts() map[string]int64 {
	out := make(map[string]int64, len(w.counts))
	for k, v := range w.counts {
		out[k] = v
	}
	return out
}

// recordOut is the envelope of a line when writing.
type recordOut struct {
	T string `json:"t"`
	V int    `json:"v"`
	D any    `json:"d"`
}

func (w *Writer) writeRecord(typ string, ver int, d any) error {
	return w.writeLine(recordOut{T: typ, V: ver, D: d})
}

// writeLine encodes v as one compact JSON line, writes it and adds it to the digest.
func (w *Writer) writeLine(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("backup: encode line: %w", err)
	}
	if len(b) > maxLineBytes {
		return fmt.Errorf("backup: encoded line of %d bytes: %w", len(b), ErrLineTooLong)
	}
	b = append(b, '\n')
	if _, err := w.w.Write(b); err != nil {
		w.err = err
		return err
	}
	w.digest.Write(b)
	return nil
}

// Reader reads and verifies a backup stream.
type Reader struct {
	br     *bufio.Reader
	digest hash.Hash
	header Header
	counts map[string]int64
	last   int
	line   int
	err    error
}

// NewReader reads and validates the header line.
func NewReader(r io.Reader) (*Reader, error) {
	rd := &Reader{br: bufio.NewReader(r), digest: sha256.New(), counts: make(map[string]int64), last: -1}
	raw, err := rd.readLine()
	if errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("line 1: %w: no header", ErrInvalidHeader)
	}
	if err != nil {
		return nil, err
	}
	rd.line = 1
	rd.digest.Write(raw)
	content := raw[:len(raw)-1]

	// Check format and version before the strict decode, so that a header
	// from a newer version with unknown fields still yields ErrTooNew.
	var probe struct {
		Format        string `json:"format"`
		FormatVersion int    `json:"format_version"`
	}
	if err := json.Unmarshal(content, &probe); err != nil {
		return nil, fmt.Errorf("line 1: %w: %w", ErrInvalidHeader, err)
	}
	if probe.Format != FormatName {
		return nil, fmt.Errorf("line 1: %w: format %q", ErrNotBackup, probe.Format)
	}
	if probe.FormatVersion < minFormatVersion {
		return nil, fmt.Errorf("line 1: %w: format_version %d", ErrInvalidHeader, probe.FormatVersion)
	}
	if probe.FormatVersion > FormatVersion {
		return nil, fmt.Errorf("line 1: %w: at least format version %d required (this binary reads up to %d)",
			ErrTooNew, probe.FormatVersion, FormatVersion)
	}
	if err := strictUnmarshal(content, &rd.header); err != nil {
		return nil, fmt.Errorf("line 1: %w: %w", ErrInvalidHeader, err)
	}
	if rd.header.BackupID == "" {
		return nil, fmt.Errorf("line 1: %w: backup_id missing", ErrInvalidHeader)
	}
	for name, val := range map[string]string{
		"backup_id":       rd.header.BackupID,
		"source_node":     rd.header.SourceNode,
		"auth_mode":       rd.header.AuthMode,
		"program_version": rd.header.ProgramVersion,
		"fingerprint":     rd.header.Fingerprint,
	} {
		if hasControlChar(val) {
			return nil, fmt.Errorf("line 1: %w: %s contains control characters", ErrInvalidHeader, name)
		}
	}
	return rd, nil
}

func hasControlChar(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

// Header returns the header of the stream.
func (r *Reader) Header() Header {
	return r.header
}

// Counts returns a copy of the number of records read per type so far.
func (r *Reader) Counts() map[string]int64 {
	out := make(map[string]int64, len(r.counts))
	for k, v := range r.counts {
		out[k] = v
	}
	return out
}

// Next returns the next record. It returns io.EOF only after a valid trailer
// has been read, its checksum and counts match, and no data follows it.
// Any other error is sticky.
func (r *Reader) Next() (Record, error) {
	if r.err != nil {
		return Record{}, r.err
	}
	rec, err := r.next()
	if err != nil {
		r.err = err
		return Record{}, err
	}
	return rec, nil
}

func (r *Reader) next() (Record, error) {
	raw, err := r.readLine()
	if errors.Is(err, io.EOF) {
		return Record{}, fmt.Errorf("line %d: %w", r.line+1, ErrTruncated)
	}
	if err != nil {
		return Record{}, err
	}
	r.line++
	var env wireRecord
	if err := strictUnmarshal(raw[:len(raw)-1], &env); err != nil {
		return Record{}, fmt.Errorf("line %d: %w: %w", r.line, ErrInvalidRecord, err)
	}
	if env.T == typeTrailer {
		return Record{}, r.finish(env)
	}
	r.digest.Write(raw)

	ver, ok := TypeVersions[env.T]
	if !ok {
		return Record{}, fmt.Errorf("line %d: %w: %q", r.line, ErrUnknownType, env.T)
	}
	idx := typeIndex(env.T)
	if idx < r.last {
		return Record{}, fmt.Errorf("line %d: %w: %q after %q", r.line, ErrOrder, env.T, TypeOrder[r.last])
	}
	if IsMetricsType(env.T) && !r.header.Scope.Metrics {
		return Record{}, fmt.Errorf("line %d: %w: %q", r.line, ErrMetricsScope, env.T)
	}
	if env.V < 1 || env.V > ver {
		return Record{}, fmt.Errorf("line %d: %w: %q version %d, supported 1..%d",
			r.line, ErrTypeVersion, env.T, env.V, ver)
	}
	if len(env.D) == 0 {
		return Record{}, fmt.Errorf("line %d: %w: missing d", r.line, ErrInvalidRecord)
	}
	r.last = idx
	r.counts[env.T]++
	return Record{Type: env.T, Version: env.V, Data: env.D}, nil
}

// finish verifies the trailer. Its checksum covers all lines read before it.
func (r *Reader) finish(env wireRecord) error {
	if env.V != 1 {
		return fmt.Errorf("line %d: %w: trailer version %d", r.line, ErrInvalidRecord, env.V)
	}
	var t trailer
	if err := strictUnmarshal(env.D, &t); err != nil {
		return fmt.Errorf("line %d: %w: trailer: %w", r.line, ErrInvalidRecord, err)
	}
	if t.Counts == nil {
		return fmt.Errorf("line %d: %w: trailer without counts", r.line, ErrInvalidRecord)
	}
	if hex.EncodeToString(r.digest.Sum(nil)) != t.SHA256 {
		return fmt.Errorf("line %d: %w", r.line, ErrChecksum)
	}
	for k, n := range t.Counts {
		if r.counts[k] != n {
			return fmt.Errorf("line %d: %w: %q: trailer %d, read %d", r.line, ErrCountMismatch, k, n, r.counts[k])
		}
	}
	for k, n := range r.counts {
		if t.Counts[k] != n {
			return fmt.Errorf("line %d: %w: %q: trailer %d, read %d", r.line, ErrCountMismatch, k, t.Counts[k], n)
		}
	}
	if _, err := r.br.Peek(1); err == nil {
		return fmt.Errorf("line %d: %w", r.line+1, ErrTrailingData)
	} else if !errors.Is(err, io.EOF) {
		return err
	}
	return io.EOF
}

// readLine returns the next line including its "\n". It returns io.EOF if no
// bytes remain, and an error wrapping ErrTruncated if the last line has no "\n".
func (r *Reader) readLine() ([]byte, error) {
	var buf []byte
	for {
		chunk, err := r.br.ReadSlice('\n')
		buf = append(buf, chunk...)
		if len(buf) > maxLineBytes+1 {
			return nil, fmt.Errorf("line %d: %w", r.line+1, ErrLineTooLong)
		}
		switch {
		case err == nil:
			return buf, nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF):
			if len(buf) == 0 {
				return nil, io.EOF
			}
			return nil, fmt.Errorf("line %d: incomplete line: %w", r.line+1, ErrTruncated)
		default:
			return nil, err
		}
	}
}

// Decode decodes the payload of rec into T. Unknown fields and trailing data are errors.
func Decode[T any](rec Record) (T, error) {
	var v T
	if err := strictUnmarshal(rec.Data, &v); err != nil {
		return v, fmt.Errorf("%w: %s: %w", ErrInvalidRecord, rec.Type, err)
	}
	return v, nil
}
