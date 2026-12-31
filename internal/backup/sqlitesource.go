// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package backup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"

	"github.com/joinsider/pulsequorum/internal/store"
)

// fsm_meta keys read by Meta. They match the keys written by the FSM in
// internal/store/sqlite (state_snapshot.go and degraded.go).
const (
	metaKeyAppliedIndex = "applied_index"
	metaKeyCommandLevel = "command_level"
	metaKeyLastIssuedAt = "last_issued_at_ms"
)

// SQLiteSource reads a consistent VACUUM INTO copy of state.db (ADR 0038, 3B).
// The copy is not written while it is read, so every query sees the same
// state. The source never decrypts anything: ciphertext columns are copied
// verbatim.
type SQLiteSource struct {
	db          *sql.DB
	fingerprint string
}

var _ StateSource = (*SQLiteSource)(nil)

// NewSQLiteSource reads from db, which must be opened on the copy of state.db.
// fingerprint is the state fingerprint of the source cluster and is returned
// by Meta.
func NewSQLiteSource(db *sql.DB, fingerprint string) *SQLiteSource {
	return &SQLiteSource{db: db, fingerprint: fingerprint}
}

// Meta returns the applied index, command level and command time of the copy
// from fsm_meta. A missing last_issued_at_ms yields 0.
func (s *SQLiteSource) Meta(ctx context.Context) (SourceMeta, error) {
	applied, err := s.metaValue(ctx, metaKeyAppliedIndex)
	if err != nil {
		return SourceMeta{}, err
	}
	level, err := s.metaValue(ctx, metaKeyCommandLevel)
	if err != nil {
		return SourceMeta{}, err
	}
	lastIssued, err := s.metaValue(ctx, metaKeyLastIssuedAt)
	if err != nil {
		return SourceMeta{}, err
	}
	return SourceMeta{
		AppliedIndex:   uint64(max(applied, 0)),
		CommandLevel:   uint32(min(max(level, 0), math.MaxUint32)),
		Fingerprint:    s.fingerprint,
		LastIssuedAtMs: lastIssued,
	}, nil
}

// metaValue reads one fsm_meta value. A missing key yields 0.
func (s *SQLiteSource) metaValue(ctx context.Context, key string) (int64, error) {
	var v int64
	err := s.db.QueryRowContext(ctx, "SELECT value FROM fsm_meta WHERE key = ?", key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("backup: read fsm_meta %s: %w", key, err)
	}
	return v, nil
}

// SecretKeys returns the KEK-wrapped data keys of the copy, ordered by
// creation time and key ID.
func (s *SQLiteSource) SecretKeys(ctx context.Context) ([]store.SecretKey, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT key_id, wrapped_dek, kek_fingerprint, created_ms, retired_ms
		FROM secret_keys ORDER BY created_ms, key_id`)
	if err != nil {
		return nil, fmt.Errorf("backup: query secret_keys: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []store.SecretKey
	for rows.Next() {
		var k store.SecretKey
		if err := rows.Scan(&k.KeyID, &k.WrappedDEK, &k.KEKFingerprint, &k.CreatedMs, &k.RetiredMs); err != nil {
			return nil, fmt.Errorf("backup: scan secret_keys: %w", err)
		}
		out = append(out, k)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("backup: iterate secret_keys: %w", err)
	}
	return out, nil
}

// Each calls fn with the record value of every row of the state table of typ,
// in primary key order. Rows are streamed, not loaded at once. typ must be a
// state type other than TypeSecretKey (read it with SecretKeys) and not a
// metrics type. fn returning an error stops the iteration and returns it.
func (s *SQLiteSource) Each(ctx context.Context, typ string, fn func(d any) error) error {
	switch typ {
	case TypePlan:
		return stateEachRows(ctx, s.db, `SELECT id, name, limits_json, created_ms, updated_ms
			FROM plans ORDER BY id`, fn, func(r *sql.Rows) (Plan, error) {
			var v Plan
			err := r.Scan(&v.ID, &v.Name, &v.LimitsJSON, &v.CreatedMs, &v.UpdatedMs)
			return v, err
		})
	case TypeTenant:
		return stateEachRows(ctx, s.db, `SELECT id, name, zitadel_org_id, plan, limits_json, suspended,
			created_ms, updated_ms, source FROM tenants ORDER BY id`, fn, func(r *sql.Rows) (Tenant, error) {
			var v Tenant
			err := r.Scan(&v.ID, &v.Name, &v.ZitadelOrgID, &v.Plan, &v.LimitsJSON, &v.Suspended,
				&v.CreatedMs, &v.UpdatedMs, &v.Source)
			return v, err
		})
	case TypeDeletedTenant:
		return stateEachRows(ctx, s.db, `SELECT id, deleted_ms FROM deleted_tenants ORDER BY id`, fn,
			func(r *sql.Rows) (DeletedTenant, error) {
				var v DeletedTenant
				err := r.Scan(&v.ID, &v.DeletedMs)
				return v, err
			})
	case TypeUser:
		return stateEachRows(ctx, s.db, `SELECT tenant_id, id, username, display_name, password_hash, role,
			disabled, revision, created_ms, updated_ms, last_login_ms FROM users ORDER BY tenant_id, id`, fn,
			func(r *sql.Rows) (User, error) {
				var v User
				err := r.Scan(&v.TenantID, &v.ID, &v.Username, &v.DisplayName, &v.PasswordHash, &v.Role,
					&v.Disabled, &v.Revision, &v.CreatedMs, &v.UpdatedMs, &v.LastLoginMs)
				return v, err
			})
	case TypeNotificationChannel:
		return stateEachRows(ctx, s.db, `SELECT tenant_id, id, name, kind, url_enc, webhook_method,
			webhook_headers_json, webhook_template, webhook_secrets_json, events_json, is_default, state, last_error, revision,
			created_ms, updated_ms FROM notification_channels ORDER BY tenant_id, id`, fn,
			func(r *sql.Rows) (NotificationChannel, error) {
				var v NotificationChannel
				err := r.Scan(&v.TenantID, &v.ID, &v.Name, &v.Kind, &v.URLEnc, &v.WebhookMethod,
					&v.WebhookHeadersJSON, &v.WebhookTemplate, &v.WebhookSecretsJSON, &v.EventsJSON, &v.IsDefault, &v.State,
					&v.LastError, &v.Revision, &v.CreatedMs, &v.UpdatedMs)
				return v, err
			})
	case TypeMonitor:
		return s.eachMonitor(ctx, fn)
	case TypePushMonitor:
		return stateEachRows(ctx, s.db, `SELECT tenant_id, monitor_id, token_hash, token_ms, last_ms,
			last_down, last_message FROM push_monitors ORDER BY tenant_id, monitor_id`, fn,
			func(r *sql.Rows) (PushMonitor, error) {
				var v PushMonitor
				err := r.Scan(&v.TenantID, &v.MonitorID, &v.TokenHash, &v.TokenMs, &v.LastMs,
					&v.LastDown, &v.LastMessage)
				return v, err
			})
	case TypeMonitorChannel:
		return stateEachRows(ctx, s.db, `SELECT tenant_id, monitor_id, channel_id FROM monitor_channels
			ORDER BY tenant_id, monitor_id, channel_id`, fn, func(r *sql.Rows) (MonitorChannel, error) {
			var v MonitorChannel
			err := r.Scan(&v.TenantID, &v.MonitorID, &v.ChannelID)
			return v, err
		})
	case TypeMaintenanceWindow:
		return stateEachRows(ctx, s.db, `SELECT tenant_id, id, name, description, monitor_ids_json,
			schedule_json, active, revision, created_ms, updated_ms FROM maintenance_windows
			ORDER BY tenant_id, id`, fn, func(r *sql.Rows) (MaintenanceWindow, error) {
			var v MaintenanceWindow
			err := r.Scan(&v.TenantID, &v.ID, &v.Name, &v.Description, &v.MonitorIDsJSON,
				&v.ScheduleJSON, &v.Active, &v.Revision, &v.CreatedMs, &v.UpdatedMs)
			return v, err
		})
	case TypeStatusPage:
		return stateEachRows(ctx, s.db, `SELECT tenant_id, id, slug, published, document_json, revision,
			created_ms, updated_ms FROM status_pages ORDER BY tenant_id, id`, fn, func(r *sql.Rows) (StatusPage, error) {
			var v StatusPage
			err := r.Scan(&v.TenantID, &v.ID, &v.Slug, &v.Published, &v.DocumentJSON, &v.Revision,
				&v.CreatedMs, &v.UpdatedMs)
			return v, err
		})
	case TypeStatusPageSlugTombstone:
		return stateEachRows(ctx, s.db, `SELECT slug, owner_tenant_id, deleted_ms, expires_ms
			FROM status_page_slug_tombstones ORDER BY slug`, fn, func(r *sql.Rows) (StatusPageSlugTombstone, error) {
			var v StatusPageSlugTombstone
			err := r.Scan(&v.Slug, &v.OwnerTenantID, &v.DeletedMs, &v.ExpiresMs)
			return v, err
		})
	case TypeAPIToken:
		return stateEachRows(ctx, s.db, `SELECT id, tenant_id, scope, name, role, secret_hash, created_ms,
			expires_ms, created_by_kind, created_by_id, created_by_name FROM api_tokens ORDER BY id`, fn,
			func(r *sql.Rows) (APIToken, error) {
				var v APIToken
				err := r.Scan(&v.ID, &v.TenantID, &v.Scope, &v.Name, &v.Role, &v.SecretHash, &v.CreatedMs,
					&v.ExpiresMs, &v.CreatedByKind, &v.CreatedByID, &v.CreatedByName)
				return v, err
			})
	case TypeIncident:
		return stateEachRows(ctx, s.db, `SELECT tenant_id, id, monitor_id, started_ms, resolved_ms, cause,
			error_class, affected_nodes_json, confirmed, reevaluated, restored FROM incidents ORDER BY tenant_id, id`, fn,
			func(r *sql.Rows) (Incident, error) {
				var v Incident
				err := r.Scan(&v.TenantID, &v.ID, &v.MonitorID, &v.StartedMs, &v.ResolvedMs, &v.Cause,
					&v.ErrorClass, &v.AffectedNodesJSON, &v.Confirmed, &v.Reevaluated, &v.Restored)
				return v, err
			})
	case TypeStatusHistory:
		return stateEachRows(ctx, s.db, `SELECT tenant_id, monitor_id, since_ms, status
			FROM monitor_status_history ORDER BY tenant_id, monitor_id, since_ms`, fn,
			func(r *sql.Rows) (StatusHistory, error) {
				var v StatusHistory
				err := r.Scan(&v.TenantID, &v.MonitorID, &v.SinceMs, &v.Status)
				return v, err
			})
	case TypeAudit:
		return stateEachRows(ctx, s.db, `SELECT raft_index, sub, at_ms, tenant_id, actor_kind, actor_id,
			actor_name, action, object_kind, object_id, request_id FROM audit_log ORDER BY raft_index, sub`, fn,
			func(r *sql.Rows) (Audit, error) {
				var v Audit
				err := r.Scan(&v.RaftIndex, &v.Sub, &v.AtMs, &v.TenantID, &v.ActorKind, &v.ActorID,
					&v.ActorName, &v.Action, &v.ObjectKind, &v.ObjectID, &v.RequestID)
				return v, err
			})
	case TypeSecretKey:
		return fmt.Errorf("backup: %q is read with SecretKeys, not Each", typ)
	case TypeSeries, TypeUptimeRollup, TypeLatencyMinute:
		return fmt.Errorf("backup: %q is a metrics type, read it from the metrics source", typ)
	}
	return fmt.Errorf("%w: %q", ErrUnknownType, typ)
}

// eachMonitor streams the monitors with their tags. One ordered LEFT JOIN
// returns the tags of a monitor next to it, so the tags of one monitor are
// adjacent and no second query per monitor is needed.
func (s *SQLiteSource) eachMonitor(ctx context.Context, fn func(d any) error) error {
	rows, err := s.db.QueryContext(ctx, `SELECT m.tenant_id, m.id, m.name, m.description, m.type,
		m.config_json, m.interval_s, m.timeout_s, m.retries, m.recovery_threshold, m.resend_interval_min,
		m.assignment_json, m.consensus_policy, m.paused, m.revision, m.created_ms, m.updated_ms,
		m.secrets_json, t.tag
		FROM monitors m
		LEFT JOIN monitor_tags t ON t.tenant_id = m.tenant_id AND t.monitor_id = m.id
		ORDER BY m.tenant_id, m.id, t.tag`)
	if err != nil {
		return fmt.Errorf("backup: query monitors: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var cur *Monitor
	flush := func() error {
		if cur == nil {
			return nil
		}
		v := *cur
		cur = nil
		return fn(v)
	}
	for rows.Next() {
		var m Monitor
		var tag sql.NullString
		if err := rows.Scan(&m.TenantID, &m.ID, &m.Name, &m.Description, &m.Type, &m.ConfigJSON,
			&m.IntervalS, &m.TimeoutS, &m.Retries, &m.RecoveryThreshold, &m.ResendIntervalMin,
			&m.AssignmentJSON, &m.ConsensusPolicy, &m.Paused, &m.Revision, &m.CreatedMs, &m.UpdatedMs,
			&m.SecretsJSON, &tag); err != nil {
			return fmt.Errorf("backup: scan monitors: %w", err)
		}
		if cur != nil && cur.TenantID == m.TenantID && cur.ID == m.ID {
			if tag.Valid {
				cur.Tags = append(cur.Tags, tag.String)
			}
			continue
		}
		if err := flush(); err != nil {
			return err
		}
		m.Tags = []string{}
		if tag.Valid {
			m.Tags = append(m.Tags, tag.String)
		}
		cur = &m
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("backup: iterate monitors: %w", err)
	}
	if err := flush(); err != nil {
		return err
	}
	return rows.Close()
}

// stateEachRows runs query and calls fn with the value scan returns for each
// row. Rows are streamed and closed before it returns.
func stateEachRows[T any](ctx context.Context, db *sql.DB, query string, fn func(d any) error,
	scan func(r *sql.Rows) (T, error)) error {
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return fmt.Errorf("backup: query: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return fmt.Errorf("backup: scan: %w", err)
		}
		if err := fn(v); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("backup: iterate: %w", err)
	}
	return rows.Close()
}
