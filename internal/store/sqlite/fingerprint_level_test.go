// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package sqlite

import (
	"context"
	"fmt"
	"testing"

	"github.com/joinsider/pulsequorum/internal/store"
)

// TestFingerprintLevelGates covers ADR 0029, ADR 0031, ADR 0034, ADR 0035,
// ADR 0036, ADR 0038, ADR 0039, ADR 0045 and ADR 0018: the plans, the
// tombstones and the column tenants.source enter the fingerprint from command
// level 8 on, the API tokens and the audit log from level 9 on, the probe
// columns from level 10 on, nodes.public_url from level 11 on, the CA rotation
// columns and the issued certificates (ADR 0039) from level 13 on, and the
// push monitors (ADR 0045) and incidents.restored (ADR 0038) from level 14 on,
// so that a rolling update does not look like divergence. incidents.restored
// has no command level of its own; it is gated together with level 14.
// Rows are changed directly in SQL, bypassing the command level on purpose.
func TestFingerprintLevelGates(t *testing.T) {
	t.Parallel()
	changes := []struct {
		name string
		sql  string
		// from is the lowest command level at which the change enters the fingerprint.
		from uint32
	}{
		{"plan limits", `UPDATE plans SET limits_json = '{"maxMonitors":5}' WHERE id = 'default'`, 8},
		{"plan name", `UPDATE plans SET name = 'Renamed' WHERE id = 'default'`, 8},
		{"tenant source", `UPDATE tenants SET source = 'auto' WHERE id = 't1'`, 8},
		{"tombstone", `INSERT INTO deleted_tenants (id, deleted_ms) VALUES ('gone', 5)`, 8},
		{"api token", `INSERT INTO api_tokens (id, tenant_id, scope, name, role, secret_hash, created_ms, expires_ms,
			created_by_kind, created_by_id) VALUES ('tok_1', 't1', 'tenant', 'ci', 'tenant-editor', 'hash', 1, 9000000000000,
			'user', 'usr-1')`, 9},
		{"audit entry", `INSERT INTO audit_log (raft_index, sub, at_ms, tenant_id, actor_kind, action)
			VALUES (7, 0, 1, 't1', 'user', 'monitor.create')`, 9},
		{"node owner_tenant_id", `UPDATE nodes SET owner_tenant_id = 't1' WHERE id = 'p1'`, 10},
		{"node incarnation", `UPDATE nodes SET incarnation = 'inc-1' WHERE id = 'p1'`, 10},
		{"node public_url", `UPDATE nodes SET public_url = 'https://n1.example.com' WHERE id = 'p1'`, 11},
		{"probe alert", `INSERT INTO probe_alerts (tenant_id, probe_id, active, since_ms, updated_ms) VALUES ('t1', 'p1', 1, 10, 20)`, 10},
		{"incident restored flag", `UPDATE incidents SET restored = 1 WHERE id = 'inc-1'`, 14},
		{"push monitor last message", `UPDATE push_monitors SET last_message = 'late' WHERE monitor_id = 'pm1'`, 14},
		{"CA state", `UPDATE cluster_ca SET state = 'next' WHERE fingerprint = 'fp-1'`, 13},
		{"CA activation time", `UPDATE cluster_ca SET activated_ms = 500 WHERE fingerprint = 'fp-1'`, 13},
		{"CA emergency flag", `UPDATE cluster_ca SET emergency = 1 WHERE fingerprint = 'fp-1'`, 13},
		{"CA manual flag", `UPDATE cluster_ca SET manual = 1 WHERE fingerprint = 'fp-1'`, 13},
		{"issued certificate", `INSERT INTO issued_certs (serial, node_id, ca_fingerprint, not_after_ms, issued_ms)
			VALUES ('1a2b', 'p1', 'fp-1', 9000, 10)`, 13},
		{"join token creator (level 17)", `UPDATE join_tokens SET created_by_user_id = 'u-1' WHERE id = 'jt-seed'`, 17},
		{"revoked node metadata (level 17)", `UPDATE revoked_nodes SET not_after_ms = 9000, role = 'probe' WHERE node_id = 'rv-1'`, 17},
		{"issued cert fingerprint (level 17)", `UPDATE issued_certs SET cert_fingerprint = 'abcd' WHERE serial = 'seed-cert'`, 17},
		{"channel webhook secrets (level 17)", `UPDATE notification_channels SET webhook_secrets_json = '{"K":"enc:v1:k:AA"}' WHERE id = 'ch-1'`, 17},
		{"status page slug tombstone (level 17)", `INSERT INTO status_page_slug_tombstones (slug, owner_tenant_id, deleted_ms, expires_ms)
			VALUES ('gone-slug', 't1', 10, 20)`, 17},
		{"tenant name (control, always hashed)", `UPDATE tenants SET name = 'Other' WHERE id = 't1'`, 0},
		{"CA creation time (control, always hashed)", `UPDATE cluster_ca SET created_ms = 2 WHERE fingerprint = 'fp-1'`, 0},
	}
	for _, level := range []uint32{7, 8, 9, 10, 11, 12, 13, 14, 16, 17} {
		for _, c := range changes {
			t.Run(fmt.Sprintf("level %d: %s", level, c.name), func(t *testing.T) {
				t.Parallel()
				ctx := context.Background()
				s := openState(t, t.TempDir())
				err := s.Update(ctx, func(tx store.StateTx) error {
					if err := tx.SetCommandLevel(ctx, level); err != nil {
						return err
					}
					if err := tx.PutTenant(ctx, store.Tenant{ID: "t1", Name: "T1", Plan: "default", Source: "admin", CreatedMs: 1, UpdatedMs: 1}); err != nil {
						return err
					}
					if err := tx.PutClusterCA(ctx, store.ClusterCA{Fingerprint: "fp-1", ClusterID: "c1", CertDER: []byte("der"),
						KeyEnc: "enc:v1:key-1:AAAA", CreatedMs: 1, State: store.CAStateActive}); err != nil {
						return err
					}
					if err := tx.PutNode(ctx, store.Node{ID: "p1", Name: "probe1", Role: store.NodeRoleProbe, Healthy: true, HealthChangedMs: 1, RegisteredMs: 1, UpdatedMs: 1}); err != nil {
						return err
					}
					if err := tx.PutMonitor(ctx, store.Monitor{TenantID: "t1", ID: "m1", Name: "m1", Type: "http",
						IntervalSeconds: 60, TimeoutSeconds: 48, Retries: 1, RecoveryThreshold: 1, Assignment: store.Assignment{Mode: "all"},
						ConsensusPolicy: "majority", CreatedMs: 1, UpdatedMs: 1}, 0); err != nil {
						return err
					}
					if err := tx.OpenIncident(ctx, store.Incident{TenantID: "t1", ID: "inc-1", MonitorID: "m1", StartedMs: 10, Cause: "timeout", Confirmed: true}); err != nil {
						return err
					}
					if err := tx.PutMonitor(ctx, store.Monitor{TenantID: "t1", ID: "pm1", Name: "pm1", Type: "push",
						IntervalSeconds: 60, TimeoutSeconds: 48, Retries: 1, RecoveryThreshold: 1, Assignment: store.Assignment{Mode: "all"},
						ConsensusPolicy: "majority", CreatedMs: 1, UpdatedMs: 1}, 0); err != nil {
						return err
					}
					if err := tx.InsertJoinToken(ctx, store.JoinToken{ID: "jt-seed", SecretHash: "h", Role: "voter", ExpiresMs: 9000, CreatedMs: 1}); err != nil {
						return err
					}
					if err := tx.PutRevokedNode(ctx, store.RevokedNode{NodeID: "rv-1", RevokedMs: 1}); err != nil {
						return err
					}
					if err := tx.PutIssuedCert(ctx, store.IssuedCert{Serial: "seed-cert", NodeID: "p1", CAFingerprint: "fp-1", NotAfterMs: 9000, IssuedMs: 1}); err != nil {
						return err
					}
					if err := tx.PutChannel(ctx, store.NotificationChannel{TenantID: "t1", ID: "ch-1", Name: "ch-1", Kind: store.ChannelWebhook,
						URLEnc: "enc:v1:k:AA", Events: []string{store.EventDown}, CreatedMs: 1, UpdatedMs: 1}, 0); err != nil {
						return err
					}
					return tx.SetPushToken(ctx, "t1", "pm1", fmt.Sprintf("%064x", 1), 1)
				})
				if err != nil {
					t.Fatal(err)
				}
				before, err := s.Fingerprint(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.db.writer.ExecContext(ctx, c.sql); err != nil {
					t.Fatalf("%s: %v", c.sql, err)
				}
				after, err := s.Fingerprint(ctx)
				if err != nil {
					t.Fatal(err)
				}
				changed := before != after
				want := level >= c.from
				if changed != want {
					t.Errorf("fingerprint changed = %v at level %d, want %v", changed, level, want)
				}
			})
		}
	}
}
