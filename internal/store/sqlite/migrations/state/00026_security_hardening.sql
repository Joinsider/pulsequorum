-- +goose Up
-- Security audit hardening (ADR 0049, Command Level 17):
-- - join_tokens.created_by_user_id tracks creator for open-token cleanup (#44, #45)
-- - revoked_nodes.not_after_ms and role allow pruning expired probes and filtering voters (#59, #115)
-- - issued_certs.cert_fingerprint pins leaf DER SHA-256 for emergency CA rotation (#50)
-- - notification_channels.webhook_secrets_json stores encrypted ${{Name}} template secrets (#90)
-- - status_page_slug_tombstones prevents cross-tenant slug takeover after unpublish/delete (#120)
--   Note: owner column is owner_tenant_id (not tenant_id) so tombstones survive DeleteTenant.
ALTER TABLE join_tokens ADD COLUMN created_by_user_id TEXT NOT NULL DEFAULT '';
CREATE INDEX join_tokens_creator ON join_tokens (created_by_user_id)
    WHERE used_ms IS NULL AND created_by_user_id != '';

ALTER TABLE revoked_nodes ADD COLUMN not_after_ms INTEGER NOT NULL DEFAULT 0;
ALTER TABLE revoked_nodes ADD COLUMN role TEXT NOT NULL DEFAULT '';

ALTER TABLE issued_certs ADD COLUMN cert_fingerprint TEXT NOT NULL DEFAULT '';

ALTER TABLE notification_channels ADD COLUMN webhook_secrets_json TEXT NOT NULL DEFAULT '{}';

CREATE TABLE status_page_slug_tombstones (
    slug            TEXT    NOT NULL PRIMARY KEY,
    owner_tenant_id TEXT    NOT NULL,
    deleted_ms      INTEGER NOT NULL,
    expires_ms      INTEGER NOT NULL
);
CREATE INDEX status_page_slug_tombstones_expires ON status_page_slug_tombstones (expires_ms);

-- +goose Down
DROP TABLE status_page_slug_tombstones;
ALTER TABLE notification_channels DROP COLUMN webhook_secrets_json;
ALTER TABLE issued_certs DROP COLUMN cert_fingerprint;
ALTER TABLE revoked_nodes DROP COLUMN role;
ALTER TABLE revoked_nodes DROP COLUMN not_after_ms;
DROP INDEX join_tokens_creator;
ALTER TABLE join_tokens DROP COLUMN created_by_user_id;
