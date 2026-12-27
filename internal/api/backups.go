// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/joinsider/pulsequorum/internal/api/gen"
	"github.com/joinsider/pulsequorum/internal/backup"
	"github.com/joinsider/pulsequorum/internal/checker"
	"github.com/joinsider/pulsequorum/internal/cluster"
)

// BackupExporter runs one backup export at a time per node (ADR 0038, 3).
type BackupExporter interface {
	Begin(ctx context.Context, req backup.ExportRequest) (*backup.Prepared, error)
}

// maxMetricsSince bounds metricsSince; older metrics are exported with no
// limit at all.
const maxMetricsSince = 10 * 365 * 24 * time.Hour

// CreateBackup streams an age-encrypted backup (ADR 0038, 3). Platform admins
// with a session only: the middleware refuses API tokens for the cluster tag,
// and the check here repeats it. Passphrases are not accepted over HTTP; the
// node cannot read the file it produces.
func (h *Handlers) CreateBackup(ctx context.Context, req gen.CreateBackupRequestObject) (gen.CreateBackupResponseObject, error) {
	p, err := principal(ctx, platformAccess)
	if err != nil {
		return nil, err
	}
	if p.ViaToken {
		return nil, &Problem{Status: http.StatusForbidden, Title: "Forbidden", Detail: "API tokens cannot export backups"}
	}
	if h.deps.Backups == nil {
		return nil, &Problem{Status: http.StatusServiceUnavailable, Title: problemTitleServiceUnavailable, Detail: "backups are not available on this node"}
	}
	if req.Body == nil {
		return nil, &Problem{Status: http.StatusBadRequest, Title: problemTitleBadRequest, Detail: "request body required"}
	}
	er, verr := backupRequest(*req.Body)
	if verr != nil {
		return nil, verr
	}
	er.ActorUserID, er.ActorName = p.UserID, p.Username

	prep, err := h.deps.Backups.Begin(ctx, er)
	if err != nil {
		return nil, backupError(err)
	}
	h.log.Info("backup export started", "backup_id", prep.BackupID, "by", p.UserID,
		"recipients", er.Recipients.Fingerprints(), "metrics", er.Metrics)

	pr, pw := io.Pipe()
	go func() {
		_, werr := prep.WriteTo(ctx, pw)
		// A failed export closes the pipe with the error: the client sees a
		// broken download, and the unfinished age stream is unreadable anyway.
		_ = pw.CloseWithError(werr)
	}()
	id := prep.BackupID
	disposition := `attachment; filename="pulsequorum-` + id + `.ucbak"`
	noStore := "no-store"
	return gen.CreateBackup200ApplicationoctetStreamResponse{
		Body: pr,
		Headers: gen.CreateBackup200ResponseHeaders{
			CacheControl:       &noStore,
			ContentDisposition: &disposition,
			XBackupId:          &id,
		},
	}, nil
}

func backupRequest(b gen.BackupRequest) (backup.ExportRequest, error) {
	var fields []checker.FieldError
	rs, err := backup.ParseRecipients(b.Recipients...)
	if err != nil {
		fields = append(fields, checker.FieldError{Field: "recipients", Message: err.Error()})
	} else if n := len(rs.Fingerprints()); n > cluster.MaxBackupRecipients {
		fields = append(fields, checker.FieldError{Field: "recipients", Message: "too many recipients"})
	}
	er := backup.ExportRequest{Recipients: rs, Metrics: b.IncludeMetrics != nil && *b.IncludeMetrics}
	if b.MetricsSince != nil && *b.MetricsSince != "" {
		d, err := time.ParseDuration(*b.MetricsSince)
		switch {
		case !er.Metrics:
			fields = append(fields, checker.FieldError{Field: "metricsSince", Message: "only allowed with includeMetrics"})
		case err != nil || d <= 0 || d > maxMetricsSince:
			fields = append(fields, checker.FieldError{Field: "metricsSince", Message: "must be a positive duration such as 720h"})
		default:
			er.MetricsSince = d
		}
	}
	if len(fields) > 0 {
		return backup.ExportRequest{}, &Problem{Status: http.StatusUnprocessableEntity, Title: problemTitleValidationFailed, Fields: fields}
	}
	return er, nil
}

func backupError(err error) error {
	switch {
	case errors.Is(err, backup.ErrExportBusy):
		return &Problem{Status: http.StatusTooManyRequests, Title: "Too Many Requests", Detail: "an export is already running on this node", RetryAfter: 30}
	case errors.Is(err, cluster.ErrNotApplied), errors.Is(err, context.DeadlineExceeded):
		return &Problem{Status: http.StatusServiceUnavailable, Title: problemTitleServiceUnavailable, Detail: "this node has not caught up with the leader; retry", RetryAfter: 5}
	}
	return err
}

// backupDownloadTimeout replaces the server's write timeout for a backup
// download, which can take far longer than an ordinary response.
const backupDownloadTimeout = 6 * time.Hour

// backupWriteDeadline lifts the write deadline for createBackup. It runs
// inside authenticate (later in the middleware list means further out), and
// only a platform admin with a session gets the longer deadline.
func backupWriteDeadline(f gen.StrictHandlerFunc, operationID string) gen.StrictHandlerFunc {
	if operationID != "CreateBackup" {
		return f
	}
	return func(ctx context.Context, w http.ResponseWriter, r *http.Request, req any) (any, error) {
		// Only a request the handler will serve gets the long deadline.
		if p, err := principal(ctx, platformAccess); err == nil && !p.ViaToken {
			_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(backupDownloadTimeout))
		}
		return f(ctx, w, r, req)
	}
}
