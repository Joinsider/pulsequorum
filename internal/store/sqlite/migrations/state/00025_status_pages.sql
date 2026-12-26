-- SPDX-License-Identifier: AGPL-3.0-only
-- Copyright (C) 2026 The Pulsequorum Authors
--
-- Public status pages (ADR 0046). The FSM writes the table from command level
-- 16 on. document_json holds title, description, language, timezone and the
-- groups; slug is a column because it must be unique across all tenants.

-- +goose Up
CREATE TABLE status_pages (
    tenant_id     TEXT    NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    id            TEXT    NOT NULL,
    slug          TEXT    NOT NULL,
    published     INTEGER NOT NULL DEFAULT 0,
    document_json TEXT    NOT NULL,
    revision      INTEGER NOT NULL,
    created_ms    INTEGER NOT NULL,
    updated_ms    INTEGER NOT NULL,
    PRIMARY KEY (tenant_id, id)
);

CREATE UNIQUE INDEX status_pages_slug ON status_pages (slug);

-- +goose Down
DROP TABLE status_pages;
