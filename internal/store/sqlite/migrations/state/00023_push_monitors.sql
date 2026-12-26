-- SPDX-License-Identifier: AGPL-3.0-only
-- Copyright (C) 2026 The Pulsequorum Authors
--
-- Push monitors (ADR 0045). The FSM writes the table from command level 14 on.

-- +goose Up
CREATE TABLE push_monitors (
    tenant_id    TEXT    NOT NULL,
    monitor_id   TEXT    NOT NULL,
    -- SHA-256 of the push token; the token itself is never stored.
    token_hash   TEXT    NOT NULL,
    token_ms     INTEGER NOT NULL,
    -- The newest push; NULL until the first one.
    last_ms      INTEGER,
    last_down    INTEGER NOT NULL DEFAULT 0,
    last_message TEXT    NOT NULL DEFAULT '',
    PRIMARY KEY (tenant_id, monitor_id),
    FOREIGN KEY (tenant_id, monitor_id) REFERENCES monitors (tenant_id, id) ON DELETE CASCADE
);

CREATE UNIQUE INDEX push_monitors_token ON push_monitors (token_hash);

-- +goose Down
DROP TABLE push_monitors;
