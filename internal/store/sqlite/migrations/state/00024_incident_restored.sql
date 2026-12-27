-- SPDX-License-Identifier: AGPL-3.0-only
-- Copyright (C) 2026 The Pulsequorum Authors
--
-- Restored incidents (ADR 0038). An incident that was open in a backup is
-- closed at the backup time when the backup is restored; restored marks it, so
-- that its end is shown as unknown and not as an observed recovery.

-- +goose Up
ALTER TABLE incidents ADD COLUMN restored INTEGER NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE incidents DROP COLUMN restored;
