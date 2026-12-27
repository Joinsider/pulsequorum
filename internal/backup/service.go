// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package backup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/joinsider/pulsequorum/internal/cluster"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/secrets"
	"github.com/joinsider/pulsequorum/internal/store/sqlite"
)

// readIndexTimeout bounds the wait for the leader's commit index.
const readIndexTimeout = 30 * time.Second

// ErrExportBusy reports that this node already runs an export (ADR 0038, 3:
// at most one export per node).
var ErrExportBusy = errors.New("backup: an export is already running on this node")

// ExportNode is the part of the Raft node an API export needs.
type ExportNode interface {
	ID() string
	WaitReadIndex(ctx context.Context, timeout time.Duration) (uint64, error)
	Apply(ctx context.Context, cmd *pb.Command) (cluster.ApplyResult, error)
}

// Exporter runs exports requested through the API (ADR 0038, 3). The API has
// authorized a platform admin with a session (no API token) before.
type Exporter struct {
	Node           ExportNode
	State          *sqlite.StateStore
	KEK            *secrets.KEK
	DataDir        string
	ProgramVersion string
	AuthMode       string
	Now            func() time.Time
	Log            *slog.Logger

	busy atomic.Bool
}

// ExportRequest is one API export.
type ExportRequest struct {
	Recipients   Recipients // public-key recipients only; no passphrase over HTTP
	Metrics      bool
	MetricsSince time.Duration // 0 = all metrics
	ActorUserID  string
	ActorName    string
}

// Prepared is an export that holds this node's export slot, has reached the
// read index and is recorded in the audit log. Exactly one of WriteTo and
// Abort must be called.
type Prepared struct {
	BackupID string

	e         *Exporter
	opts      Options
	readIndex uint64
	released  atomic.Bool
}

// Begin reserves the export slot, waits for the read index and records the
// export (backup.export) before any byte leaves the node, so no download
// happens without an audit entry. Errors here can still become an HTTP
// status; once WriteTo starts the response is streaming.
func (e *Exporter) Begin(ctx context.Context, req ExportRequest) (*Prepared, error) {
	if req.ActorUserID == "" {
		return nil, errors.New("backup: export without actor")
	}
	sealer, err := ForRecipients(req.Recipients)
	if err != nil {
		return nil, err
	}
	if n := len(req.Recipients.Fingerprints()); n > cluster.MaxBackupRecipients {
		return nil, fmt.Errorf("backup: at most %d recipients are allowed, got %d", cluster.MaxBackupRecipients, n)
	}
	if !e.busy.CompareAndSwap(false, true) {
		return nil, ErrExportBusy
	}
	p := &Prepared{e: e}
	ok := false
	defer func() {
		if !ok {
			p.release()
		}
	}()

	idx, err := e.Node.WaitReadIndex(ctx, readIndexTimeout)
	if err != nil {
		return nil, fmt.Errorf("backup: wait for the read index: %w", err)
	}
	now := e.now()
	var fromMs int64
	if req.Metrics && req.MetricsSince > 0 {
		fromMs = now.Add(-req.MetricsSince).UnixMilli()
	}
	id, err := uuid.NewV7()
	if err != nil {
		return nil, fmt.Errorf("backup: backup id: %w", err)
	}
	p.BackupID = id.String()
	p.readIndex = idx
	p.opts = Options{
		Sealer:         sealer,
		KEK:            e.KEK,
		ProgramVersion: e.ProgramVersion,
		BackupID:       p.BackupID,
		CreatedMs:      now.UnixMilli(),
		SourceNode:     e.Node.ID(),
		AuthMode:       e.AuthMode,
		Metrics:        req.Metrics,
		MetricsFromMs:  fromMs,
	}
	if err := e.record(ctx, p, req); err != nil {
		return nil, err
	}
	ok = true
	return p, nil
}

// WriteTo writes the sealed backup to w and releases the slot. On error the
// output is incomplete and unreadable by design (see Export).
func (p *Prepared) WriteTo(ctx context.Context, w io.Writer) (Result, error) {
	defer p.release()
	var metrics *sql.DB
	if p.opts.Metrics {
		db, err := OpenMetricsReadOnly(ctx, p.e.DataDir)
		if err != nil {
			return Result{}, err
		}
		defer func() { _ = db.Close() }()
		metrics = db
	}
	res, err := ExportLocal(ctx, p.e.State, metrics, w, p.opts)
	if err != nil {
		p.e.log().Error("backup export failed", "backup_id", p.BackupID, "error", err)
		return Result{}, err
	}
	p.e.log().Info("backup exported", "backup_id", p.BackupID, "applied_index", res.Header.AppliedIndex)
	return res, nil
}

// Abort releases the slot without exporting.
func (p *Prepared) Abort() { p.release() }

func (p *Prepared) release() {
	if p.released.CompareAndSwap(false, true) {
		p.e.busy.Store(false)
	}
}

func (e *Exporter) record(ctx context.Context, p *Prepared, req ExportRequest) error {
	rb := &pb.RecordBackup{
		BackupId:              p.BackupID,
		Kind:                  pb.RecordBackup_KIND_EXPORT,
		RecipientFingerprints: req.Recipients.Fingerprints(),
		Metrics:               p.opts.Metrics,
		MetricsFromMs:         p.opts.MetricsFromMs,
		SourceAppliedIndex:    p.readIndex,
		SourceNode:            p.opts.SourceNode,
	}
	level, err := e.State.CommandLevel(ctx)
	if err != nil {
		return fmt.Errorf("backup: read command level: %w", err)
	}
	if level < cluster.BackupCommandLevel {
		e.log().Warn("backup export recorded locally only", "backup_id", p.BackupID,
			"actor", req.ActorUserID, "recipients", rb.GetRecipientFingerprints(), "command_level", level)
		return nil
	}
	cmd, err := cluster.NewRecordBackup(uuid.NewString(), rb)
	if err != nil {
		return err
	}
	cmd.Actor = &pb.Actor{Kind: pb.Actor_KIND_USER, Id: req.ActorUserID, Name: req.ActorName}
	res, err := e.Node.Apply(ctx, cmd)
	if err != nil {
		return fmt.Errorf("backup: record export: %w", err)
	}
	if res.Err != nil {
		return fmt.Errorf("backup: record export: %w", res.Err)
	}
	return nil
}

func (e *Exporter) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

func (e *Exporter) log() *slog.Logger {
	if e.Log != nil {
		return e.Log
	}
	return slog.Default()
}
