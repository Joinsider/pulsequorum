-- SPDX-License-Identifier: AGPL-3.0-only
-- Copyright (C) 2026 The Pulsequorum Authors
--
-- CA rotation (ADR 0039, FA-PKI-05). The FSM writes the new columns and the
-- table from command level 13 on; below that level they hold the defaults on
-- every node.

-- +goose Up
-- 'active' signs, 'next' is trusted before it signs, 'previous' is trusted
-- until every node has a certificate of the active CA.
ALTER TABLE cluster_ca ADD COLUMN state TEXT NOT NULL DEFAULT 'active';
ALTER TABLE cluster_ca ADD COLUMN activated_ms INTEGER;
-- The mode of the rotation that introduced this CA.
ALTER TABLE cluster_ca ADD COLUMN emergency INTEGER NOT NULL DEFAULT 0;
ALTER TABLE cluster_ca ADD COLUMN manual INTEGER NOT NULL DEFAULT 0;

-- Node certificates the cluster has issued, recorded before they are handed
-- out. In an emergency rotation only these are still accepted from the old CA.
-- Entries are pruned after not_after_ms.
CREATE TABLE issued_certs (
    serial         TEXT    NOT NULL PRIMARY KEY,
    node_id        TEXT    NOT NULL,
    ca_fingerprint TEXT    NOT NULL,
    not_after_ms   INTEGER NOT NULL,
    issued_ms      INTEGER NOT NULL
);

CREATE INDEX issued_certs_not_after ON issued_certs (not_after_ms);

-- +goose Down
DROP TABLE issued_certs;
ALTER TABLE cluster_ca DROP COLUMN manual;
ALTER TABLE cluster_ca DROP COLUMN emergency;
ALTER TABLE cluster_ca DROP COLUMN activated_ms;
ALTER TABLE cluster_ca DROP COLUMN state;
