// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package backup

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/joinsider/pulsequorum/internal/secrets"
	"github.com/joinsider/pulsequorum/internal/store"
)

// SourceMeta describes the consistent copy of state.db an export reads from
// (ADR 0038, 3B). All values come from the copy itself.
type SourceMeta struct {
	AppliedIndex uint64
	CommandLevel uint32
	Fingerprint  string
	// LastIssuedAtMs is the issued_at_ms of the last applied command, the
	// cutoff for metrics. 0 if the copy does not track it.
	LastIssuedAtMs int64
}

// StateSource reads the records of one consistent copy of state.db.
type StateSource interface {
	Meta(ctx context.Context) (SourceMeta, error)
	// SecretKeys returns the KEK-wrapped data keys of the copy.
	SecretKeys(ctx context.Context) ([]store.SecretKey, error)
	// Each calls fn for every record of typ in a deterministic order. typ is
	// any state type of TypeOrder except TypeSecretKey; d is the record value
	// of that type (see records.go).
	Each(ctx context.Context, typ string, fn func(d any) error) error
}

// MetricsSource reads condensed metrics from metrics.db in short read
// transactions (ADR 0013 C4). Rows are not exactly consistent (class B).
type MetricsSource interface {
	// Each calls fn for every record of the metrics type typ with a time in
	// [fromMs, cutoffMs]. Series records ignore the time range.
	Each(ctx context.Context, typ string, fromMs, cutoffMs int64, fn func(d any) error) error
}

// Options configure an export.
type Options struct {
	Sealer Sealer
	// KEK unwraps the data keys of the source cluster.
	KEK *secrets.KEK

	ProgramVersion string
	BackupID       string // UUIDv7
	CreatedMs      int64
	SourceNode     string
	AuthMode       string

	Metrics       bool
	MetricsFromMs int64
}

// Result describes a finished export.
type Result struct {
	Header Header
	Counts map[string]int64
}

// ErrNoMetricsSource reports Metrics without a MetricsSource.
var ErrNoMetricsSource = errors.New("backup: metrics requested without a metrics source")

// Export writes a sealed backup of src (and metrics, if requested) to w. Only
// a nil error means the file is complete: on failure the age stream is left
// unfinished, so a reader rejects the partial file. Raw data keys exist only
// in memory while they are written and are wiped afterwards (ADR 0038, 4C).
func Export(ctx context.Context, src StateSource, metrics MetricsSource, w io.Writer, opts Options) (Result, error) {
	if opts.Metrics && metrics == nil {
		return Result{}, ErrNoMetricsSource
	}
	meta, err := src.Meta(ctx)
	if err != nil {
		return Result{}, fmt.Errorf("backup: source meta: %w", err)
	}
	cutoff := meta.LastIssuedAtMs
	if cutoff <= 0 {
		cutoff = opts.CreatedMs
	}
	h := Header{
		ProgramVersion: opts.ProgramVersion,
		BackupID:       opts.BackupID,
		CreatedMs:      opts.CreatedMs,
		SourceNode:     opts.SourceNode,
		AppliedIndex:   meta.AppliedIndex,
		CommandLevel:   meta.CommandLevel,
		Fingerprint:    meta.Fingerprint,
		AuthMode:       opts.AuthMode,
		Scope:          Scope{Metrics: opts.Metrics, CutoffMs: cutoff},
	}
	if opts.Metrics {
		h.Scope.MetricsFromMs = opts.MetricsFromMs
	}

	wrapped, err := src.SecretKeys(ctx)
	if err != nil {
		return Result{}, fmt.Errorf("backup: read data keys: %w", err)
	}
	keys, err := UnwrapKeys(opts.KEK, wrapped)
	if err != nil {
		return Result{}, err
	}
	defer Wipe(keys)

	sealed, err := opts.Sealer.Seal(w)
	if err != nil {
		return Result{}, err
	}
	nw, err := NewWriter(sealed, h)
	if err != nil {
		return Result{}, err
	}
	for _, k := range keys {
		if err := nw.Write(TypeSecretKey, k); err != nil {
			return Result{}, err
		}
	}
	write := func(typ string) func(d any) error {
		return func(d any) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			return nw.Write(typ, d)
		}
	}
	for _, typ := range TypeOrder {
		switch {
		case typ == TypeSecretKey:
			continue
		case IsMetricsType(typ):
			if !opts.Metrics {
				continue
			}
			if err := metrics.Each(ctx, typ, h.Scope.MetricsFromMs, cutoff, write(typ)); err != nil {
				return Result{}, fmt.Errorf("backup: export %s: %w", typ, err)
			}
		default:
			if err := src.Each(ctx, typ, write(typ)); err != nil {
				return Result{}, fmt.Errorf("backup: export %s: %w", typ, err)
			}
		}
	}
	if err := nw.Close(); err != nil {
		return Result{}, err
	}
	if err := sealed.Close(); err != nil {
		return Result{}, err
	}
	return Result{Header: h, Counts: nw.Counts()}, nil
}
