// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/joinsider/pulsequorum/internal/store"
	"github.com/joinsider/pulsequorum/internal/store/sqlite/statedb"
)

// GetChannel returns a notification channel of the tenant.
func (s *StateStore) GetChannel(ctx context.Context, tenantID, id string) (store.NotificationChannel, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return getChannel(ctx, s.q, tenantID, id)
}

// ListChannels returns the tenant's channels ordered by name.
func (s *StateStore) ListChannels(ctx context.Context, tenantID string) ([]store.NotificationChannel, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.q.ListChannels(ctx, tenantID)
	if err != nil {
		return nil, mapErr(err)
	}
	out := make([]store.NotificationChannel, 0, len(rows))
	for _, r := range rows {
		c, err := channelFromRow(r)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

// DueAlerts returns pending deliveries due at nowMs.
func (s *StateStore) DueAlerts(ctx context.Context, nowMs int64, limit int) ([]store.AlertDelivery, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.q.DueAlerts(ctx, statedb.DueAlertsParams{NowMs: nowMs, RowLimit: int64(clampLimit(limit, defaultPageSize, maxPageSize))})
	if err != nil {
		return nil, mapErr(err)
	}
	out := make([]store.AlertDelivery, 0, len(rows))
	for _, r := range rows {
		out = append(out, alertFromRow(r))
	}
	return out, nil
}

// dueAlertsFairSQL selects due pending deliveries excluding suspended tenants,
// capped per channel and interleaved fairly across tenants and channels. It is
// written by hand because sqlc cannot parse ROW_NUMBER() window aliases in CTEs.
const dueAlertsFairSQL = `
WITH per_channel AS (
    SELECT o.*,
           ROW_NUMBER() OVER (
               PARTITION BY o.tenant_id, o.channel_id
               ORDER BY o.next_attempt_ms, o.alert_key
           ) AS rn
    FROM alert_outbox AS o
    LEFT JOIN tenants AS t ON t.id = o.tenant_id
    WHERE o.state = 'pending'
      AND o.next_attempt_ms <= ?
      AND (o.tenant_id = '_system' OR COALESCE(t.suspended, 0) = 0)
),
per_tenant AS (
    SELECT *,
           ROW_NUMBER() OVER (
               PARTITION BY tenant_id
               ORDER BY rn, next_attempt_ms, alert_key, channel_id
           ) AS trn
    FROM per_channel
    WHERE rn <= ?
)
SELECT tenant_id, alert_key, channel_id, monitor_id, payload_json, attempts,
       next_attempt_ms, state, last_error, created_ms, updated_ms
FROM per_tenant
ORDER BY trn, next_attempt_ms, alert_key, channel_id
LIMIT ?`

// DueAlertsFair returns pending deliveries of non-suspended tenants due at
// nowMs, capped at perChannel entries per channel and interleaved fairly.
func (s *StateStore) DueAlertsFair(ctx context.Context, nowMs int64, perChannel, limit int) ([]store.AlertDelivery, error) {
	perChannel = clampLimit(perChannel, 5, 50)
	limit = clampLimit(limit, defaultPageSize, 5000)
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.db.reader.QueryContext(ctx, dueAlertsFairSQL, nowMs, perChannel, limit)
	if err != nil {
		return nil, mapErr(err)
	}
	defer func() { _ = rows.Close() }()
	out := make([]store.AlertDelivery, 0)
	for rows.Next() {
		var r statedb.AlertOutbox
		if err := rows.Scan(&r.TenantID, &r.AlertKey, &r.ChannelID, &r.MonitorID, &r.PayloadJson,
			&r.Attempts, &r.NextAttemptMs, &r.State, &r.LastError, &r.CreatedMs, &r.UpdatedMs); err != nil {
			return nil, mapErr(err)
		}
		out = append(out, alertFromRow(r))
	}
	if err := rows.Err(); err != nil {
		return nil, mapErr(err)
	}
	return out, nil
}

// CountPendingAlerts returns the number of outbox entries that are not delivered
// yet (the pulsequorum_outbox_pending metric, ADR 0025).
func (s *StateStore) CountPendingAlerts(ctx context.Context) (int, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	n, err := s.q.CountPendingAlerts(ctx)
	if err != nil {
		return 0, mapErr(err)
	}
	return int(n), nil
}

// GetAlert returns one outbox entry.
func (s *StateStore) GetAlert(ctx context.Context, alertKey, channelID string) (store.AlertDelivery, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return getAlert(ctx, s.q, alertKey, channelID)
}

func (t *stateTx) GetMonitor(ctx context.Context, tenantID, id string) (store.Monitor, error) {
	row, err := t.q.GetMonitor(ctx, statedb.GetMonitorParams{TenantID: tenantID, ID: id})
	if err != nil {
		return store.Monitor{}, mapErr(err)
	}
	m, err := monitorWithTags(ctx, t.q, row.Monitor)
	m.State = monitorState(row.StateStatus, row.StateConfirmed, row.StateSinceMs, row.StateFlapping, row.StateFlappingSinceMs)
	return m, err
}

func (t *stateTx) PutChannel(ctx context.Context, c store.NotificationChannel, expectedRevision uint64) error {
	if c.TenantID == "" || c.ID == "" {
		return errors.New("put channel: empty tenant or channel ID")
	}
	headers := c.WebhookHeaders
	if headers == nil {
		headers = map[string]string{}
	}
	headersJSON, err := json.Marshal(headers) // map keys are sorted: deterministic
	if err != nil {
		return fmt.Errorf("put channel: headers: %w", err)
	}
	templateSecrets := c.WebhookTemplateSecrets
	if templateSecrets == nil {
		templateSecrets = map[string]string{}
	}
	templateSecretsJSON, err := json.Marshal(templateSecrets)
	if err != nil {
		return fmt.Errorf("put channel: template secrets: %w", err)
	}
	events := normalizeTags(c.Events)
	eventsJSON, err := json.Marshal(events)
	if err != nil {
		return fmt.Errorf("put channel: events: %w", err)
	}
	revision, err := toInt64(expectedRevision + 1)
	if err != nil {
		return err
	}
	if expectedRevision == 0 {
		return mapErr(t.q.InsertChannel(ctx, statedb.InsertChannelParams{
			TenantID: c.TenantID, ID: c.ID, Name: c.Name, Kind: c.Kind, UrlEnc: c.URLEnc,
			WebhookMethod: c.WebhookMethod, WebhookHeadersJson: string(headersJSON), WebhookTemplate: c.WebhookTemplate,
			WebhookSecretsJson: string(templateSecretsJSON), EventsJson: string(eventsJSON), IsDefault: boolToInt(c.IsDefault),
			Revision: revision, CreatedMs: c.CreatedMs, UpdatedMs: c.UpdatedMs,
		}))
	}
	expected, err := toInt64(expectedRevision)
	if err != nil {
		return err
	}
	n, err := t.q.UpdateChannel(ctx, statedb.UpdateChannelParams{
		Name: c.Name, Kind: c.Kind, UrlEnc: c.URLEnc, WebhookMethod: c.WebhookMethod,
		WebhookHeadersJson: string(headersJSON), WebhookTemplate: c.WebhookTemplate,
		WebhookSecretsJson: string(templateSecretsJSON), EventsJson: string(eventsJSON),
		IsDefault: boolToInt(c.IsDefault), Revision: revision, UpdatedMs: c.UpdatedMs,
		TenantID: c.TenantID, ID: c.ID, ExpectedRevision: expected,
	})
	if err != nil {
		return mapErr(err)
	}
	if n == 0 {
		if _, err := t.q.ChannelRevision(ctx, statedb.ChannelRevisionParams{TenantID: c.TenantID, ID: c.ID}); err != nil {
			return mapErr(err)
		}
		return fmt.Errorf("channel %s: revision is not %d: %w", c.ID, expectedRevision, store.ErrConflict)
	}
	return nil
}

func (t *stateTx) DeleteChannel(ctx context.Context, tenantID, id string) error {
	n, err := t.q.DeleteChannel(ctx, statedb.DeleteChannelParams{TenantID: tenantID, ID: id})
	if err != nil {
		return mapErr(err)
	}
	if n == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (t *stateTx) GetChannel(ctx context.Context, tenantID, id string) (store.NotificationChannel, error) {
	return getChannel(ctx, t.q, tenantID, id)
}

func (t *stateTx) ListChannels(ctx context.Context, tenantID string) ([]store.NotificationChannel, error) {
	rows, err := t.q.ListChannels(ctx, tenantID)
	if err != nil {
		return nil, mapErr(err)
	}
	out := make([]store.NotificationChannel, 0, len(rows))
	for _, r := range rows {
		c, err := channelFromRow(r)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

func (t *stateTx) SetChannelState(ctx context.Context, tenantID, id, state, lastError string) error {
	return mapErr(t.q.SetChannelState(ctx, statedb.SetChannelStateParams{State: state, LastError: lastError, TenantID: tenantID, ID: id}))
}

func (t *stateTx) EnqueueAlert(ctx context.Context, a store.AlertDelivery) error {
	return mapErr(t.q.InsertAlert(ctx, statedb.InsertAlertParams{
		TenantID: a.TenantID, AlertKey: a.AlertKey, ChannelID: a.ChannelID,
		// A system alert has no monitor: NULL, so the monitor foreign key is not checked (ADR 0025).
		MonitorID:   sql.NullString{String: a.MonitorID, Valid: a.MonitorID != ""},
		PayloadJson: string(a.Payload), NextAttemptMs: a.NextAttemptMs, CreatedMs: a.CreatedMs, UpdatedMs: a.UpdatedMs,
	}))
}

func (t *stateTx) GetAlert(ctx context.Context, alertKey, channelID string) (store.AlertDelivery, error) {
	return getAlert(ctx, t.q, alertKey, channelID)
}

func (t *stateTx) UpdateAlert(ctx context.Context, a store.AlertDelivery) error {
	return mapErr(t.q.UpdateAlert(ctx, statedb.UpdateAlertParams{
		Attempts: int64(a.Attempts), NextAttemptMs: a.NextAttemptMs, State: a.State, LastError: a.LastError,
		UpdatedMs: a.UpdatedMs, AlertKey: a.AlertKey, ChannelID: a.ChannelID,
	}))
}

func (t *stateTx) PruneAlerts(ctx context.Context, beforeMs int64) error {
	return mapErr(t.q.PruneAlerts(ctx, beforeMs))
}

func getChannel(ctx context.Context, q *statedb.Queries, tenantID, id string) (store.NotificationChannel, error) {
	r, err := q.GetChannel(ctx, statedb.GetChannelParams{TenantID: tenantID, ID: id})
	if err != nil {
		return store.NotificationChannel{}, mapErr(err)
	}
	return channelFromRow(r)
}

func getAlert(ctx context.Context, q *statedb.Queries, alertKey, channelID string) (store.AlertDelivery, error) {
	r, err := q.GetAlert(ctx, statedb.GetAlertParams{AlertKey: alertKey, ChannelID: channelID})
	if err != nil {
		return store.AlertDelivery{}, mapErr(err)
	}
	return alertFromRow(r), nil
}

func channelFromRow(r statedb.NotificationChannel) (store.NotificationChannel, error) {
	c := store.NotificationChannel{
		TenantID: r.TenantID, ID: r.ID, Name: r.Name, Kind: r.Kind, URLEnc: r.UrlEnc,
		WebhookMethod: r.WebhookMethod, WebhookTemplate: r.WebhookTemplate, IsDefault: r.IsDefault != 0,
		State: r.State, LastError: r.LastError, Revision: uint64(max(r.Revision, 0)),
		CreatedMs: r.CreatedMs, UpdatedMs: r.UpdatedMs,
	}
	if err := json.Unmarshal([]byte(r.WebhookHeadersJson), &c.WebhookHeaders); err != nil {
		return store.NotificationChannel{}, fmt.Errorf("channel %s: headers: %w", r.ID, err)
	}
	if r.WebhookSecretsJson != "" && r.WebhookSecretsJson != "{}" {
		if err := json.Unmarshal([]byte(r.WebhookSecretsJson), &c.WebhookTemplateSecrets); err != nil {
			return store.NotificationChannel{}, fmt.Errorf("channel %s: template secrets: %w", r.ID, err)
		}
	}
	if err := json.Unmarshal([]byte(r.EventsJson), &c.Events); err != nil {
		return store.NotificationChannel{}, fmt.Errorf("channel %s: events: %w", r.ID, err)
	}
	return c, nil
}

func alertFromRow(r statedb.AlertOutbox) store.AlertDelivery {
	return store.AlertDelivery{
		TenantID: r.TenantID, AlertKey: r.AlertKey, ChannelID: r.ChannelID, MonitorID: r.MonitorID.String,
		Payload: json.RawMessage(r.PayloadJson), Attempts: int(r.Attempts), NextAttemptMs: r.NextAttemptMs,
		State: r.State, LastError: r.LastError, CreatedMs: r.CreatedMs, UpdatedMs: r.UpdatedMs,
	}
}
