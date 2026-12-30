/*
 * SPDX-License-Identifier: AGPL-3.0-only
 * Copyright (C) 2026 The Pulsequorum Authors
 *
 * Queries for state.db. Run `make generate` after changes.
 */

-- name: GetTenant :one
SELECT * FROM tenants WHERE id = ?;

-- name: GetTenantByOrg :one
SELECT * FROM tenants WHERE zitadel_org_id = ?;

-- name: ListTenants :many
SELECT * FROM tenants ORDER BY id;

-- name: UpsertTenant :exec
-- created_ms and source are kept on conflict: they are set once by the creation (ADR 0029).
INSERT INTO tenants (id, name, zitadel_org_id, plan, limits_json, suspended, source, created_ms, updated_ms)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (id) DO UPDATE SET
    name           = excluded.name,
    zitadel_org_id = excluded.zitadel_org_id,
    plan           = excluded.plan,
    limits_json    = excluded.limits_json,
    suspended      = excluded.suspended,
    updated_ms     = excluded.updated_ms;

-- name: CountTenantsBySource :one
SELECT CAST(COUNT(*) AS INTEGER) FROM tenants WHERE source = ?;

-- name: CountTenantsWithPlan :one
SELECT CAST(COUNT(*) AS INTEGER) FROM tenants WHERE plan = ?;

-- name: CountTenantMonitors :one
SELECT CAST(COUNT(*) AS INTEGER) FROM monitors WHERE tenant_id = ?;

-- name: CountTenantChannels :one
SELECT CAST(COUNT(*) AS INTEGER) FROM notification_channels WHERE tenant_id = ?;

-- name: MinTenantMonitorInterval :one
-- The shortest monitor interval of the tenant, 0 without monitors.
SELECT CAST(COALESCE(MIN(interval_s), 0) AS INTEGER) FROM monitors WHERE tenant_id = ?;

-- name: GetPlan :one
SELECT * FROM plans WHERE id = ?;

-- name: ListPlans :many
SELECT * FROM plans ORDER BY id;

-- name: UpsertPlan :exec
-- created_ms is kept on update (ADR 0029).
INSERT INTO plans (id, name, limits_json, created_ms, updated_ms)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT (id) DO UPDATE SET
    name        = excluded.name,
    limits_json = excluded.limits_json,
    updated_ms  = excluded.updated_ms;

-- name: DeletePlan :execrows
DELETE FROM plans WHERE id = ?;

-- name: IsTenantDeleted :one
SELECT CAST(COUNT(*) AS INTEGER) FROM deleted_tenants WHERE id = ?;

-- name: InsertDeletedTenant :exec
INSERT INTO deleted_tenants (id, deleted_ms) VALUES (?, ?);

-- name: ListDeletedTenants :many
SELECT * FROM deleted_tenants ORDER BY id;

-- The deletes below remove every row of one tenant from one table of state.db
-- (ADR 0029). DeleteTenant runs them in this order; the tenants row goes last.

-- name: DeleteTenantAlerts :exec
DELETE FROM alert_outbox WHERE tenant_id = ?;

-- name: DeleteTenantMonitorChannels :exec
DELETE FROM monitor_channels WHERE tenant_id = ?;

-- name: DeleteTenantSessions :exec
DELETE FROM refresh_sessions WHERE tenant_id = ?;

-- name: DeleteTenantUsers :exec
DELETE FROM users WHERE tenant_id = ?;

-- name: DeleteTenantMaintenanceWindows :exec
DELETE FROM maintenance_windows WHERE tenant_id = ?;

-- name: DeleteTenantStatusPages :exec
DELETE FROM status_pages WHERE tenant_id = ?;

-- name: DeleteTenantChannels :exec
DELETE FROM notification_channels WHERE tenant_id = ?;

-- name: DeleteTenantIncidents :exec
DELETE FROM incidents WHERE tenant_id = ?;

-- name: DeleteTenantStatusHistory :exec
DELETE FROM monitor_status_history WHERE tenant_id = ?;

-- name: DeleteTenantMonitorStates :exec
DELETE FROM monitor_states WHERE tenant_id = ?;

-- name: DeleteTenantMonitorTags :exec
DELETE FROM monitor_tags WHERE tenant_id = ?;

-- name: DeleteTenantMonitors :exec
DELETE FROM monitors WHERE tenant_id = ?;

-- name: DeleteTenantUnconfirmedAlerts :exec
DELETE FROM unconfirmed_alerts WHERE tenant_id = ?;

-- name: DeleteTenantJoinTokens :exec
-- Only probe tokens of a private tenant carry the tenant ID (no foreign key).
DELETE FROM join_tokens WHERE tenant_id = ?;

-- name: DeleteTenantAPITokens :exec
DELETE FROM api_tokens WHERE tenant_id = ?;

-- name: DeleteTenantAudit :exec
DELETE FROM audit_log WHERE tenant_id = ?;

-- name: DeleteTenantProbeAlerts :exec
DELETE FROM probe_alerts WHERE tenant_id = ?;

-- name: DeleteTenantPushMonitors :exec
DELETE FROM push_monitors WHERE tenant_id = ?;

-- name: DeleteTenantRow :execrows
DELETE FROM tenants WHERE id = ?;

-- name: GetMonitor :one
-- Monitors and their state are written in the same FSM transaction; the
-- defaults only cover monitors stored without the FSM (store tests).
SELECT sqlc.embed(m),
       CAST(COALESCE(s.status, 'PENDING') AS TEXT)          AS state_status,
       CAST(COALESCE(s.confirmed, 1) AS INTEGER)            AS state_confirmed,
       CAST(COALESCE(s.since_ms, m.created_ms) AS INTEGER)  AS state_since_ms,
       CAST(COALESCE(s.flapping, 0) AS INTEGER)             AS state_flapping,
       CAST(COALESCE(s.flapping_since_ms, 0) AS INTEGER)    AS state_flapping_since_ms
FROM monitors m
LEFT JOIN monitor_states s ON s.tenant_id = m.tenant_id AND s.monitor_id = m.id
WHERE m.tenant_id = sqlc.arg(tenant_id) AND m.id = sqlc.arg(id);

-- name: ListMonitors :many
SELECT sqlc.embed(m),
       CAST(COALESCE(s.status, 'PENDING') AS TEXT)          AS state_status,
       CAST(COALESCE(s.confirmed, 1) AS INTEGER)            AS state_confirmed,
       CAST(COALESCE(s.since_ms, m.created_ms) AS INTEGER)  AS state_since_ms,
       CAST(COALESCE(s.flapping, 0) AS INTEGER)             AS state_flapping,
       CAST(COALESCE(s.flapping_since_ms, 0) AS INTEGER)    AS state_flapping_since_ms
FROM monitors m
LEFT JOIN monitor_states s ON s.tenant_id = m.tenant_id AND s.monitor_id = m.id
WHERE m.tenant_id = sqlc.arg(tenant_id)
  AND m.id > sqlc.arg(after_id)
  AND (CAST(sqlc.arg(status) AS TEXT) = '' OR COALESCE(s.status, 'PENDING') = sqlc.arg(status))
  AND (CAST(sqlc.arg(search) AS TEXT) = '' OR m.name LIKE '%' || sqlc.arg(search) || '%')
  AND (CAST(sqlc.arg(tag) AS TEXT) = '' OR EXISTS (
        SELECT 1 FROM monitor_tags t
        WHERE t.tenant_id = m.tenant_id AND t.monitor_id = m.id AND t.tag = sqlc.arg(tag)))
ORDER BY m.id
LIMIT sqlc.arg(row_limit);

-- name: InsertMonitor :exec
INSERT INTO monitors (
    tenant_id, id, name, description, type, config_json, secrets_json, interval_s, timeout_s, retries,
    recovery_threshold, resend_interval_min, assignment_json, consensus_policy, paused,
    revision, created_ms, updated_ms
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: UpdateMonitor :execrows
UPDATE monitors SET
    name                = sqlc.arg(name),
    description         = sqlc.arg(description),
    type                = sqlc.arg(type),
    config_json         = sqlc.arg(config_json),
    secrets_json        = sqlc.arg(secrets_json),
    interval_s          = sqlc.arg(interval_s),
    timeout_s           = sqlc.arg(timeout_s),
    retries             = sqlc.arg(retries),
    recovery_threshold  = sqlc.arg(recovery_threshold),
    resend_interval_min = sqlc.arg(resend_interval_min),
    assignment_json     = sqlc.arg(assignment_json),
    consensus_policy    = sqlc.arg(consensus_policy),
    paused              = sqlc.arg(paused),
    revision            = sqlc.arg(revision),
    updated_ms          = sqlc.arg(updated_ms)
WHERE tenant_id = sqlc.arg(tenant_id) AND id = sqlc.arg(id) AND revision = sqlc.arg(expected_revision);

-- name: MonitorRevision :one
SELECT revision FROM monitors WHERE tenant_id = ? AND id = ?;

-- name: DeleteMonitor :execrows
DELETE FROM monitors WHERE tenant_id = ? AND id = ?;

-- name: ListMonitorTags :many
SELECT tag FROM monitor_tags WHERE tenant_id = ? AND monitor_id = ? ORDER BY tag;

-- name: DeleteMonitorTags :exec
DELETE FROM monitor_tags WHERE tenant_id = ? AND monitor_id = ?;

-- name: InsertMonitorTag :exec
INSERT INTO monitor_tags (tenant_id, monitor_id, tag) VALUES (?, ?, ?);

-- name: GetFSMMeta :one
SELECT value FROM fsm_meta WHERE key = ?;

-- name: SetFSMMeta :exec
INSERT INTO fsm_meta (key, value) VALUES (?, ?)
ON CONFLICT (key) DO UPDATE SET value = excluded.value;

-- name: GetDedup :one
SELECT * FROM request_dedup WHERE request_id = ?;

-- name: InsertDedup :exec
INSERT INTO request_dedup (request_id, applied_index, issued_at_ms, result_json, error_code, error_message)
VALUES (?, ?, ?, ?, ?, ?);

-- name: PruneDedup :execrows
DELETE FROM request_dedup WHERE issued_at_ms < ?;

-- name: ListSecretKeys :many
SELECT * FROM secret_keys ORDER BY created_ms, key_id;

-- name: UpsertSecretKey :exec
-- created_ms is kept on update; rewrapping (KEK rotation) and retiring update the row.
INSERT INTO secret_keys (key_id, wrapped_dek, kek_fingerprint, created_ms, retired_ms)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT (key_id) DO UPDATE SET
    wrapped_dek     = excluded.wrapped_dek,
    kek_fingerprint = excluded.kek_fingerprint,
    retired_ms      = excluded.retired_ms;

-- name: GetMonitorState :one
SELECT * FROM monitor_states WHERE tenant_id = ? AND monitor_id = ?;

-- name: UpsertMonitorState :exec
-- The flapping columns are not touched: only SetMonitorFlapping writes them.
INSERT INTO monitor_states (tenant_id, monitor_id, status, confirmed, since_ms)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT (tenant_id, monitor_id) DO UPDATE SET
    status    = excluded.status,
    confirmed = excluded.confirmed,
    since_ms  = excluded.since_ms;

-- name: SetMonitorFlapping :execrows
UPDATE monitor_states SET flapping = sqlc.arg(flapping), flapping_since_ms = sqlc.arg(flapping_since_ms)
WHERE tenant_id = sqlc.arg(tenant_id) AND monitor_id = sqlc.arg(monitor_id);

-- name: InsertIncident :exec
-- resolved_ms is 0 for an open incident; a re-evaluated gap is stored closed.
INSERT INTO incidents (tenant_id, id, monitor_id, started_ms, resolved_ms, cause, error_class, affected_nodes_json, confirmed, reevaluated, restored)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: ResolveIncident :execrows
UPDATE incidents SET resolved_ms = sqlc.arg(resolved_ms)
WHERE tenant_id = sqlc.arg(tenant_id) AND monitor_id = sqlc.arg(monitor_id) AND resolved_ms = 0;

-- name: PruneIncidents :exec
DELETE FROM incidents WHERE resolved_ms > 0 AND resolved_ms < ?;

-- name: TrimMonitorIncidents :exec
DELETE FROM incidents
WHERE incidents.tenant_id = sqlc.arg(tenant_id)
  AND incidents.monitor_id = sqlc.arg(monitor_id)
  AND incidents.resolved_ms > 0
  AND incidents.id NOT IN (
      SELECT k.id FROM incidents k
      WHERE k.tenant_id = sqlc.arg(tenant_id)
        AND k.monitor_id = sqlc.arg(monitor_id)
        AND k.resolved_ms > 0
      ORDER BY k.resolved_ms DESC, k.started_ms DESC, k.id DESC
      LIMIT sqlc.arg(keep)
  );

-- name: GetIncident :one
SELECT sqlc.embed(i), m.name AS monitor_name
FROM incidents i
JOIN monitors m ON m.tenant_id = i.tenant_id AND m.id = i.monitor_id
WHERE i.tenant_id = sqlc.arg(tenant_id) AND i.id = sqlc.arg(id);

-- name: ListIncidents :many
-- Newest first with keyset (started_ms, id) descending. An incident matches
-- the period if it overlaps [from_ms, to_ms].
SELECT sqlc.embed(i), m.name AS monitor_name
FROM incidents i
JOIN monitors m ON m.tenant_id = i.tenant_id AND m.id = i.monitor_id
WHERE i.tenant_id = sqlc.arg(tenant_id)
  AND (CAST(sqlc.arg(monitor_id) AS TEXT) = '' OR i.monitor_id = sqlc.arg(monitor_id))
  AND i.started_ms <= sqlc.arg(to_ms)
  AND (i.resolved_ms = 0 OR i.resolved_ms >= sqlc.arg(from_ms))
  AND (CAST(sqlc.arg(open_only) AS INTEGER) = 0 OR i.resolved_ms = 0)
  AND (i.started_ms < sqlc.arg(before_started_ms)
       OR (i.started_ms = sqlc.arg(before_started_ms) AND i.id < sqlc.arg(before_id)))
ORDER BY i.started_ms DESC, i.id DESC
LIMIT sqlc.arg(row_limit);

-- name: DeleteStatusHistoryBetween :exec
-- Removes the changes in [from_ms, to_ms) of one monitor (FA-UPT-07).
DELETE FROM monitor_status_history
WHERE tenant_id = sqlc.arg(tenant_id) AND monitor_id = sqlc.arg(monitor_id)
  AND since_ms >= sqlc.arg(from_ms) AND since_ms < sqlc.arg(to_ms);

-- name: UpsertStatusHistory :exec
-- A second change at the same instant (PENDING, then DOWN dated back to the
-- same failure) replaces the first.
INSERT INTO monitor_status_history (tenant_id, monitor_id, since_ms, status)
VALUES (?, ?, ?, ?)
ON CONFLICT (tenant_id, monitor_id, since_ms) DO UPDATE SET status = excluded.status;

-- name: PruneStatusHistory :exec
-- Removes changes before before_ms but keeps the last one at or before it,
-- which still defines the status at before_ms.
DELETE FROM monitor_status_history AS h
WHERE h.tenant_id = sqlc.arg(tenant_id) AND h.monitor_id = sqlc.arg(monitor_id)
  AND h.since_ms < sqlc.arg(before_ms)
  AND h.since_ms < (
        SELECT MAX(n.since_ms) FROM monitor_status_history n
        WHERE n.tenant_id = sqlc.arg(tenant_id) AND n.monitor_id = sqlc.arg(monitor_id)
          AND n.since_ms <= sqlc.arg(before_ms));

-- name: StatusHistory :many
-- Changes in [from_ms, to_ms) plus the last change before from_ms.
SELECT h.since_ms, h.status FROM monitor_status_history h
WHERE h.tenant_id = sqlc.arg(tenant_id) AND h.monitor_id = sqlc.arg(monitor_id)
  AND h.since_ms < sqlc.arg(to_ms)
  AND h.since_ms >= COALESCE((
        SELECT MAX(p.since_ms) FROM monitor_status_history p
        WHERE p.tenant_id = sqlc.arg(tenant_id) AND p.monitor_id = sqlc.arg(monitor_id)
          AND p.since_ms <= sqlc.arg(from_ms)), sqlc.arg(from_ms))
ORDER BY h.since_ms;

-- name: GetChannel :one
SELECT * FROM notification_channels WHERE tenant_id = ? AND id = ?;

-- name: ListChannels :many
SELECT * FROM notification_channels WHERE tenant_id = ? ORDER BY name, id;

-- name: InsertChannel :exec
INSERT INTO notification_channels (
    tenant_id, id, name, kind, url_enc, webhook_method, webhook_headers_json, webhook_template,
    webhook_secrets_json, events_json, is_default, state, last_error, revision, created_ms, updated_ms
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'ok', '', ?, ?, ?);

-- name: UpdateChannel :execrows
-- An update by the user resets the delivery state (the channel may be fixed).
UPDATE notification_channels SET
    name                 = sqlc.arg(name),
    kind                 = sqlc.arg(kind),
    url_enc              = sqlc.arg(url_enc),
    webhook_method       = sqlc.arg(webhook_method),
    webhook_headers_json = sqlc.arg(webhook_headers_json),
    webhook_template     = sqlc.arg(webhook_template),
    webhook_secrets_json = sqlc.arg(webhook_secrets_json),
    events_json          = sqlc.arg(events_json),
    is_default           = sqlc.arg(is_default),
    state                = 'ok',
    last_error           = '',
    revision             = sqlc.arg(revision),
    updated_ms           = sqlc.arg(updated_ms)
WHERE tenant_id = sqlc.arg(tenant_id) AND id = sqlc.arg(id) AND revision = sqlc.arg(expected_revision);

-- name: ChannelRevision :one
SELECT revision FROM notification_channels WHERE tenant_id = ? AND id = ?;

-- name: SetChannelState :exec
UPDATE notification_channels SET state = ?, last_error = ?
WHERE tenant_id = ? AND id = ?;

-- name: DeleteChannel :execrows
DELETE FROM notification_channels WHERE tenant_id = ? AND id = ?;

-- name: ListMonitorChannelIDs :many
SELECT channel_id FROM monitor_channels WHERE tenant_id = ? AND monitor_id = ? ORDER BY channel_id;

-- name: DeleteMonitorChannels :exec
DELETE FROM monitor_channels WHERE tenant_id = ? AND monitor_id = ?;

-- name: InsertMonitorChannel :exec
INSERT INTO monitor_channels (tenant_id, monitor_id, channel_id) VALUES (?, ?, ?);

-- name: InsertAlert :exec
-- The same alert for the same channel is enqueued once (FA-ALR-03).
INSERT INTO alert_outbox (
    tenant_id, alert_key, channel_id, monitor_id, payload_json, next_attempt_ms, created_ms, updated_ms
) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (alert_key, channel_id) DO NOTHING;

-- name: GetAlert :one
SELECT * FROM alert_outbox WHERE alert_key = ? AND channel_id = ?;

-- name: UpdateAlert :exec
UPDATE alert_outbox SET attempts = ?, next_attempt_ms = ?, state = ?, last_error = ?, updated_ms = ?
WHERE alert_key = ? AND channel_id = ?;

-- name: DueAlerts :many
SELECT * FROM alert_outbox
WHERE state = 'pending' AND next_attempt_ms <= sqlc.arg(now_ms)
ORDER BY next_attempt_ms, alert_key, channel_id
LIMIT sqlc.arg(row_limit);

-- name: CountPendingAlerts :one
SELECT COUNT(*) FROM alert_outbox WHERE state = 'pending';

-- name: PruneAlerts :exec
DELETE FROM alert_outbox WHERE state <> 'pending' AND updated_ms < ?;

-- name: GetMaintenanceWindow :one
SELECT * FROM maintenance_windows WHERE tenant_id = ? AND id = ?;

-- name: ListMaintenanceWindows :many
SELECT * FROM maintenance_windows WHERE tenant_id = ? ORDER BY name, id;

-- name: ListAllMaintenanceWindows :many
SELECT * FROM maintenance_windows ORDER BY tenant_id, id;

-- name: InsertMaintenanceWindow :exec
INSERT INTO maintenance_windows (
    tenant_id, id, name, description, monitor_ids_json, schedule_json, active, revision, created_ms, updated_ms
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: UpdateMaintenanceWindow :execrows
-- created_ms is kept: it is set once by the create.
UPDATE maintenance_windows SET
    name             = sqlc.arg(name),
    description      = sqlc.arg(description),
    monitor_ids_json = sqlc.arg(monitor_ids_json),
    schedule_json    = sqlc.arg(schedule_json),
    active           = sqlc.arg(active),
    revision         = sqlc.arg(revision),
    updated_ms       = sqlc.arg(updated_ms)
WHERE tenant_id = sqlc.arg(tenant_id) AND id = sqlc.arg(id) AND revision = sqlc.arg(expected_revision);

-- name: MaintenanceWindowRevision :one
SELECT revision FROM maintenance_windows WHERE tenant_id = ? AND id = ?;

-- name: DeleteMaintenanceWindow :execrows
DELETE FROM maintenance_windows WHERE tenant_id = ? AND id = ?;

-- name: CountTenantMaintenanceWindows :one
SELECT CAST(COUNT(*) AS INTEGER) FROM maintenance_windows WHERE tenant_id = ?;

-- name: GetStatusPage :one
SELECT * FROM status_pages WHERE tenant_id = ? AND id = ?;

-- name: GetStatusPageBySlug :one
SELECT * FROM status_pages WHERE slug = ?;

-- name: ListStatusPages :many
SELECT * FROM status_pages WHERE tenant_id = ? ORDER BY id;

-- name: InsertStatusPage :exec
INSERT INTO status_pages (
    tenant_id, id, slug, published, document_json, revision, created_ms, updated_ms
) VALUES (?, ?, ?, 0, ?, ?, ?, ?);

-- name: UpdateStatusPage :execrows
-- created_ms and published are kept: the document never changes publication.
UPDATE status_pages SET
    slug          = sqlc.arg(slug),
    document_json = sqlc.arg(document_json),
    revision      = sqlc.arg(revision),
    updated_ms    = sqlc.arg(updated_ms)
WHERE tenant_id = sqlc.arg(tenant_id) AND id = sqlc.arg(id) AND revision = sqlc.arg(expected_revision);

-- name: SetStatusPagePublished :execrows
UPDATE status_pages SET
    published  = sqlc.arg(published),
    revision   = sqlc.arg(revision),
    updated_ms = sqlc.arg(updated_ms)
WHERE tenant_id = sqlc.arg(tenant_id) AND id = sqlc.arg(id) AND revision = sqlc.arg(expected_revision);

-- name: StatusPageRevision :one
SELECT revision FROM status_pages WHERE tenant_id = ? AND id = ?;

-- name: DeleteStatusPage :execrows
DELETE FROM status_pages WHERE tenant_id = ? AND id = ?;

-- name: CountTenantStatusPages :one
SELECT CAST(COUNT(*) AS INTEGER) FROM status_pages WHERE tenant_id = ?;

-- name: GetStatusPageSlugTombstone :one
SELECT slug, owner_tenant_id, deleted_ms, expires_ms FROM status_page_slug_tombstones WHERE slug = ?;

-- name: PutStatusPageSlugTombstone :exec
INSERT INTO status_page_slug_tombstones (slug, owner_tenant_id, deleted_ms, expires_ms)
VALUES (?, ?, ?, ?)
ON CONFLICT (slug) DO UPDATE SET
    owner_tenant_id = excluded.owner_tenant_id,
    deleted_ms      = excluded.deleted_ms,
    expires_ms      = excluded.expires_ms;

-- name: DeleteStatusPageSlugTombstone :exec
DELETE FROM status_page_slug_tombstones WHERE slug = ?;

-- name: TrimStatusPageSlugTombstones :exec
DELETE FROM status_page_slug_tombstones
WHERE status_page_slug_tombstones.owner_tenant_id = sqlc.arg(owner_tenant_id) AND status_page_slug_tombstones.slug NOT IN (
    SELECT k.slug FROM status_page_slug_tombstones k
    WHERE k.owner_tenant_id = sqlc.arg(owner_tenant_id)
    ORDER BY k.deleted_ms DESC, k.slug LIMIT sqlc.arg(keep)
);

-- name: PruneStatusPageSlugTombstones :exec
DELETE FROM status_page_slug_tombstones WHERE expires_ms <= ?;

-- name: GetUser :one
SELECT * FROM users WHERE tenant_id = ? AND id = ?;

-- name: GetUserByUsername :one
SELECT * FROM users WHERE username = ?;

-- name: ListUsers :many
SELECT * FROM users WHERE tenant_id = ? ORDER BY username, id;

-- name: CountUsers :one
SELECT CAST(COUNT(*) AS INTEGER) FROM users;

-- name: CountEnabledUsersWithRole :one
SELECT CAST(COUNT(*) AS INTEGER) FROM users
WHERE tenant_id = ? AND role = ? AND disabled = 0 AND id != ?;

-- name: UserRevision :one
SELECT revision FROM users WHERE tenant_id = ? AND id = ?;

-- name: InsertUser :exec
INSERT INTO users (
    tenant_id, id, username, display_name, password_hash, role, disabled, revision, created_ms, updated_ms, last_login_ms
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: UpdateUser :execrows
-- created_ms and last_login_ms are kept: they are not part of the update.
UPDATE users SET
    username      = sqlc.arg(username),
    display_name  = sqlc.arg(display_name),
    password_hash = sqlc.arg(password_hash),
    role          = sqlc.arg(role),
    disabled      = sqlc.arg(disabled),
    revision      = sqlc.arg(revision),
    updated_ms    = sqlc.arg(updated_ms)
WHERE tenant_id = sqlc.arg(tenant_id) AND id = sqlc.arg(id) AND revision = sqlc.arg(expected_revision);

-- name: DeleteUser :execrows
DELETE FROM users WHERE tenant_id = ? AND id = ?;

-- name: DeleteUserAtRevision :execrows
DELETE FROM users WHERE tenant_id = ? AND id = ? AND revision = ?;

-- name: SetUserLastLogin :execrows
UPDATE users SET last_login_ms = ? WHERE tenant_id = ? AND id = ?;

-- name: UpsertSigningKey :exec
-- The creation time and the public part of an existing key are kept.
INSERT INTO signing_keys (kid, alg, public_key, private_key_enc, created_ms, retired_ms)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT (kid) DO UPDATE SET
    private_key_enc = excluded.private_key_enc,
    retired_ms      = excluded.retired_ms;

-- name: ListSigningKeys :many
SELECT * FROM signing_keys ORDER BY created_ms, kid;

-- name: RevokeAllSigningKeys :exec
UPDATE signing_keys SET retired_ms = 1 WHERE retired_ms = 0 OR retired_ms > 1;

-- name: GetSession :one
SELECT * FROM refresh_sessions WHERE token_hash = ?;

-- name: IsSessionFamilyRevoked :one
SELECT COUNT(*) FROM refresh_sessions WHERE family_id = ? AND revoked_ms > 0;

-- name: InsertSession :exec
INSERT INTO refresh_sessions (token_hash, family_id, tenant_id, user_id, created_ms, expires_ms, used_ms, revoked_ms)
VALUES (?, ?, ?, ?, ?, ?, ?, ?);

-- name: MarkSessionUsed :execrows
-- The first use is kept: a second use is detected by used_ms <> 0.
UPDATE refresh_sessions SET used_ms = ? WHERE token_hash = ? AND used_ms = 0;

-- name: RevokeSessionFamily :exec
UPDATE refresh_sessions SET revoked_ms = ? WHERE family_id = ? AND revoked_ms = 0;

-- name: RevokeUserSessions :exec
UPDATE refresh_sessions SET revoked_ms = ? WHERE tenant_id = ? AND user_id = ? AND revoked_ms = 0;

-- name: RevokeTenantSessions :exec
UPDATE refresh_sessions SET revoked_ms = ? WHERE tenant_id = ? AND revoked_ms = 0;

-- name: ListUnrevokedSessionUsers :many
-- The users that still hold a refresh token that is not revoked (ADR 0032).
SELECT DISTINCT tenant_id, user_id FROM refresh_sessions
WHERE revoked_ms = 0
ORDER BY tenant_id, user_id;

-- name: PruneSessions :exec
DELETE FROM refresh_sessions WHERE expires_ms < ?;

-- name: StatusChangesSince :many
-- The changes at or after from_ms; the FSM counts flapping changes from them.
SELECT h.since_ms, h.status FROM monitor_status_history h
WHERE h.tenant_id = sqlc.arg(tenant_id) AND h.monitor_id = sqlc.arg(monitor_id)
  AND h.since_ms >= sqlc.arg(from_ms)
ORDER BY h.since_ms;

-- name: StatusHistoryBatch :many
-- StatusHistory of several monitors at once: per monitor, the changes in
-- [from_ms, to_ms) plus the last change before from_ms, as StatusHistory.
SELECT h.monitor_id, h.since_ms, h.status FROM monitor_status_history h
-- The slice comes last in the WHERE clause: sqlc numbers the named parameters
-- before the slice's placeholders only if it does.
WHERE h.tenant_id = sqlc.arg(tenant_id)
  AND h.since_ms < sqlc.arg(to_ms)
  AND h.since_ms >= COALESCE((
        SELECT MAX(p.since_ms) FROM monitor_status_history p
        WHERE p.tenant_id = h.tenant_id AND p.monitor_id = h.monitor_id
          AND p.since_ms <= sqlc.arg(from_ms)), sqlc.arg(from_ms))
  AND h.monitor_id IN (sqlc.slice(monitor_ids))
ORDER BY h.monitor_id, h.since_ms;

-- name: InsertClusterCA :exec
INSERT INTO cluster_ca (fingerprint, cluster_id, cert_der, key_enc, created_ms, state, activated_ms, emergency, manual)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: ListClusterCAs :many
-- The active CA comes first: it signs, and join tokens pin it (ADR 0039).
SELECT * FROM cluster_ca ORDER BY state <> 'active', created_ms, fingerprint;

-- name: SetClusterCAState :execrows
UPDATE cluster_ca SET state = ?, activated_ms = ? WHERE fingerprint = ?;

-- name: DeleteClusterCA :execrows
DELETE FROM cluster_ca WHERE fingerprint = ?;

-- name: PutIssuedCert :exec
INSERT INTO issued_certs (serial, node_id, ca_fingerprint, not_after_ms, issued_ms, cert_fingerprint)
VALUES (?, ?, ?, ?, ?, ?);

-- name: GetIssuedCert :one
SELECT * FROM issued_certs WHERE serial = ?;

-- name: ListIssuedCerts :many
SELECT * FROM issued_certs ORDER BY issued_ms, serial;

-- name: MaxIssuedCertNotAfter :one
SELECT CAST(COALESCE(MAX(not_after_ms), 0) AS INTEGER) FROM issued_certs WHERE node_id = ?;

-- name: PruneIssuedCerts :exec
DELETE FROM issued_certs WHERE not_after_ms < ?;

-- name: DeleteIssuedCertsByCA :exec
DELETE FROM issued_certs WHERE ca_fingerprint = ?;

-- name: PruneIssuedCertsByCAExcept :exec
DELETE FROM issued_certs
WHERE ca_fingerprint = sqlc.arg(ca_fingerprint)
  AND serial NOT IN (sqlc.slice(keep_serials));

-- name: DeleteUnusedJoinTokens :exec
DELETE FROM join_tokens WHERE used_ms IS NULL;

-- name: InsertJoinToken :exec
INSERT INTO join_tokens (id, secret_hash, role, tenant_id, expires_ms, created_ms, created_by_user_id)
VALUES (?, ?, ?, ?, ?, ?, ?);

-- name: GetJoinToken :one
SELECT id, secret_hash, role, tenant_id, expires_ms, created_ms,
       CAST(COALESCE(used_ms, 0) AS INTEGER) AS used_ms, used_by, created_by_user_id
FROM join_tokens WHERE id = ?;

-- name: ListJoinTokens :many
SELECT id, secret_hash, role, tenant_id, expires_ms, created_ms,
       CAST(COALESCE(used_ms, 0) AS INTEGER) AS used_ms, used_by, created_by_user_id
FROM join_tokens ORDER BY created_ms, id;

-- name: DeleteOpenJoinTokensByCreator :exec
DELETE FROM join_tokens WHERE used_ms IS NULL AND created_by_user_id = ?;

-- name: MarkJoinTokenUsed :execrows
-- The first redemption is kept: a token with used_ms set matches no row.
UPDATE join_tokens SET used_ms = ?, used_by = ? WHERE id = ? AND used_ms IS NULL;

-- name: DeleteJoinToken :execrows
DELETE FROM join_tokens WHERE id = ?;

-- name: PruneJoinTokens :exec
DELETE FROM join_tokens WHERE expires_ms < ?;

-- name: PutRevokedCert :exec
-- A repeated revocation of the same serial changes nothing.
INSERT INTO revoked_certs (serial, node_id, revoked_ms, not_after_ms)
VALUES (?, ?, ?, ?)
ON CONFLICT (serial) DO NOTHING;

-- name: ListRevokedCerts :many
SELECT * FROM revoked_certs ORDER BY serial;

-- name: PruneRevokedCerts :exec
DELETE FROM revoked_certs WHERE not_after_ms < ?;

-- name: PutRevokedNode :exec
-- A repeated revocation keeps the later time and expiry: a node revoked again
-- stays revoked for everything issued before the newer revocation.
INSERT INTO revoked_nodes (node_id, revoked_ms, not_after_ms, role)
VALUES (?, ?, ?, ?)
ON CONFLICT (node_id) DO UPDATE SET
    revoked_ms   = MAX(revoked_nodes.revoked_ms, excluded.revoked_ms),
    not_after_ms = MAX(revoked_nodes.not_after_ms, excluded.not_after_ms),
    role         = CASE WHEN excluded.role != '' THEN excluded.role ELSE revoked_nodes.role END;

-- name: ListRevokedNodes :many
SELECT * FROM revoked_nodes ORDER BY node_id;

-- name: GetRevokedNode :one
SELECT * FROM revoked_nodes WHERE node_id = ?;

-- name: PruneRevokedNodes :exec
DELETE FROM revoked_nodes WHERE role = 'probe' AND not_after_ms > 0 AND not_after_ms <= ?;

-- name: GetNode :one
SELECT * FROM nodes WHERE id = ?;

-- name: ListNodes :many
SELECT * FROM nodes ORDER BY id;

-- name: PutNode :exec
INSERT INTO nodes (id, name, role, capabilities_json, labels_json, region, version,
                   max_command_version, healthy, health_changed_ms, registered_ms, updated_ms,
                   connectivity_impaired, connectivity_reason, connectivity_changed_ms,
                   owner_tenant_id, incarnation, public_url)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (id) DO UPDATE SET
    name = excluded.name,
    role = excluded.role,
    capabilities_json = excluded.capabilities_json,
    labels_json = excluded.labels_json,
    region = excluded.region,
    version = excluded.version,
    max_command_version = excluded.max_command_version,
    healthy = excluded.healthy,
    health_changed_ms = excluded.health_changed_ms,
    registered_ms = excluded.registered_ms,
    updated_ms = excluded.updated_ms,
    connectivity_impaired = excluded.connectivity_impaired,
    connectivity_reason = excluded.connectivity_reason,
    connectivity_changed_ms = excluded.connectivity_changed_ms,
    owner_tenant_id = excluded.owner_tenant_id,
    incarnation = excluded.incarnation,
    public_url = excluded.public_url;

-- name: SetNodeConnectivity :execrows
UPDATE nodes SET connectivity_impaired = ?, connectivity_reason = ?,
                 connectivity_changed_ms = ?, updated_ms = ?
WHERE id = ?;

-- name: DeleteNode :execrows
DELETE FROM nodes WHERE id = ?;

-- name: InsertUnconfirmedAlert :exec
-- A report of an already stored alert changes nothing: the first copy wins.
INSERT INTO unconfirmed_alerts (node_id, local_id, tenant_id, monitor_id, channel_id, status, since_ms, sent_ms,
                                outcome, reachable, total, reporters, reported_ms)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (node_id, local_id) DO NOTHING;

-- name: GetUnconfirmedAlert :one
SELECT * FROM unconfirmed_alerts WHERE node_id = ? AND local_id = ?;

-- name: ResolveUnconfirmedAlert :execrows
UPDATE unconfirmed_alerts SET verdict = sqlc.arg(verdict), resolved_ms = sqlc.arg(resolved_ms)
WHERE node_id = sqlc.arg(node_id) AND local_id = sqlc.arg(local_id) AND verdict = '';

-- name: ListOpenUnconfirmedAlerts :many
SELECT * FROM unconfirmed_alerts WHERE verdict = ''
ORDER BY since_ms, node_id, local_id
LIMIT sqlc.arg(row_limit);

-- name: GetSystemAlert :one
SELECT * FROM system_alerts WHERE kind = ? AND subject = ?;

-- name: UpsertSystemAlert :exec
INSERT INTO system_alerts (kind, subject, active, level, since_ms, updated_ms, details_json)
VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (kind, subject) DO UPDATE SET
    active = excluded.active,
    level = excluded.level,
    since_ms = excluded.since_ms,
    updated_ms = excluded.updated_ms,
    details_json = excluded.details_json;

-- name: ListSystemAlerts :many
SELECT * FROM system_alerts ORDER BY kind, subject;

-- name: ListActiveSystemAlerts :many
SELECT * FROM system_alerts WHERE active = 1 ORDER BY kind, subject;

-- name: UpsertNodeIncarnation :exec
INSERT INTO node_incarnations (node_id, incarnation, seen_ms) VALUES (?, ?, ?)
ON CONFLICT (node_id) DO UPDATE SET incarnation = excluded.incarnation, seen_ms = excluded.seen_ms;

-- name: ListNodeIncarnations :many
SELECT * FROM node_incarnations ORDER BY node_id;

-- name: GetAPITokenBySecretHash :one
SELECT * FROM api_tokens WHERE secret_hash = ?;

-- name: GetAPIToken :one
SELECT * FROM api_tokens WHERE tenant_id = ? AND id = ?;

-- name: ListAPITokens :many
SELECT * FROM api_tokens WHERE tenant_id = ? ORDER BY created_ms DESC, id;

-- name: InsertAPIToken :exec
INSERT INTO api_tokens (id, tenant_id, scope, name, role, secret_hash, created_ms, expires_ms,
                        created_by_kind, created_by_id, created_by_name)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: CountAPITokens :one
SELECT CAST(COUNT(*) AS INTEGER) FROM api_tokens WHERE tenant_id = ?;

-- name: DeleteAPIToken :execrows
DELETE FROM api_tokens WHERE tenant_id = ? AND id = ?;

-- name: PruneAPITokens :exec
DELETE FROM api_tokens WHERE expires_ms < ?;

-- name: InsertAuditEntry :exec
INSERT INTO audit_log (raft_index, sub, at_ms, tenant_id, actor_kind, actor_id, actor_name,
                       action, object_kind, object_id, request_id)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: PruneAudit :exec
DELETE FROM audit_log WHERE at_ms < ?;

-- name: GetProbeAlert :one
SELECT * FROM probe_alerts WHERE tenant_id = ? AND probe_id = ?;

-- name: UpsertProbeAlert :exec
INSERT INTO probe_alerts (tenant_id, probe_id, active, since_ms, updated_ms)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT (tenant_id, probe_id) DO UPDATE SET
    active     = excluded.active,
    since_ms   = excluded.since_ms,
    updated_ms = excluded.updated_ms;

-- name: ListTenantProbeAlerts :many
SELECT * FROM probe_alerts WHERE tenant_id = ? ORDER BY probe_id;

-- name: ListActiveTenantProbeAlerts :many
SELECT * FROM probe_alerts WHERE tenant_id = ? AND active = 1 ORDER BY probe_id;

-- name: ListAllProbeAlerts :many
SELECT * FROM probe_alerts ORDER BY tenant_id, probe_id;

-- name: ListAllActiveProbeAlerts :many
SELECT * FROM probe_alerts WHERE active = 1 ORDER BY tenant_id, probe_id;

-- name: DeleteProbeAlertsByProbe :exec
DELETE FROM probe_alerts WHERE probe_id = ?;

-- name: CountTenantPrivateProbes :one
SELECT CAST(COUNT(*) AS INTEGER) FROM nodes WHERE role = 'probe' AND owner_tenant_id = ?;

-- name: CountOpenTenantJoinTokens :one
SELECT CAST(COUNT(*) AS INTEGER) FROM join_tokens WHERE tenant_id = ? AND role = 'probe' AND used_ms IS NULL AND expires_ms > ?;

-- name: CountUnregisteredRedeemedTenantJoinTokens :one
SELECT CAST(COUNT(*) AS INTEGER) FROM join_tokens jt
WHERE jt.tenant_id = ? AND jt.role = 'probe' AND jt.used_ms IS NOT NULL AND jt.expires_ms > ?
  AND NOT EXISTS (SELECT 1 FROM nodes n WHERE n.id = jt.used_by);

-- name: SetPushToken :exec
-- A new token keeps the last push, so replacing it does not raise an alert.
INSERT INTO push_monitors (tenant_id, monitor_id, token_hash, token_ms)
VALUES (?, ?, ?, ?)
ON CONFLICT (tenant_id, monitor_id) DO UPDATE SET token_hash = excluded.token_hash, token_ms = excluded.token_ms;

-- name: RecordPush :execrows
-- Only a newer push replaces the stored one; pushes may arrive out of order
-- because every voter collects its own (ADR 0045, section 5). When token_hash
-- is set (Command Level 17), stale pushes queued before token rotation are skipped.
UPDATE push_monitors
SET last_ms = @last_ms, last_down = @last_down, last_message = @last_message
WHERE tenant_id = @tenant_id AND monitor_id = @monitor_id
  AND (@token_hash = '' OR token_hash = @token_hash)
  AND (last_ms IS NULL OR last_ms < @last_ms);

-- name: GetPushMonitor :one
SELECT * FROM push_monitors WHERE tenant_id = ? AND monitor_id = ?;

-- name: GetPushMonitorByToken :one
SELECT * FROM push_monitors WHERE token_hash = ?;
