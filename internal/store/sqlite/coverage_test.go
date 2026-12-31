// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package sqlite

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/joinsider/pulsequorum/internal/store"
	"github.com/joinsider/pulsequorum/internal/store/sqlite/metricsdb"
	"github.com/joinsider/pulsequorum/internal/store/sqlite/statedb"
)

func TestStateStoreCoverageBranches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := OpenState(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("OpenState: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	err = s.Update(ctx, func(tx store.StateTx) error {
		if err := tx.PutTenant(ctx, store.Tenant{ID: "t1", Name: "one"}); err != nil {
			return err
		}
		if err := tx.PutUser(ctx, store.User{ //nolint:gosec // G101: synthetic test placeholder
			TenantID: "t1", ID: "u1", Username: "alice", Role: "tenant-admin",
			PasswordHash: "$argon2id$v=19$m=1,t=1,p=1$aa$bb", CreatedMs: 1, UpdatedMs: 1,
		}, 0); err != nil {
			return err
		}
		// DeleteUserAtRevision: conflict, not-found, success.
		if err := tx.DeleteUserAtRevision(ctx, "t1", "u1", 99); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("expected conflict, got %v", err)
		}
		if err := tx.DeleteUserAtRevision(ctx, "t1", "missing", 1); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("expected not found, got %v", err)
		}
		if err := tx.DeleteUserAtRevision(ctx, "t1", "u1", 1); err != nil {
			return err
		}

		// Signing keys in tx + RevokeAllSigningKeys.
		if err := tx.PutSigningKey(ctx, store.SigningKey{
			KID: "k1", Alg: "EdDSA", PublicKey: make([]byte, 32), PrivateKeyEnc: "enc:k1", CreatedMs: 1,
		}); err != nil {
			return err
		}
		keys, err := tx.ListSigningKeys(ctx)
		if err != nil || len(keys) != 1 {
			t.Fatalf("ListSigningKeys tx = %d %v", len(keys), err)
		}
		if err := tx.RevokeAllSigningKeys(ctx); err != nil {
			return err
		}

		// API token tx GetAPIToken, not found, and DeleteTenantAPITokens.
		if err := tx.InsertAPIToken(ctx, store.APIToken{
			ID: "tok1", TenantID: "t1", Name: "n", Role: "tenant-viewer", SecretHash: "hash1", CreatedMs: 1,
		}); err != nil {
			return err
		}
		if _, err := tx.GetAPIToken(ctx, "t1", "tok1"); err != nil {
			return err
		}
		if _, err := tx.GetAPIToken(ctx, "t1", "missing"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("expected not found token, got %v", err)
		}
		if err := tx.DeleteTenantAPITokens(ctx, "t1"); err != nil {
			return err
		}

		// PKI helpers: issued certs, join tokens, revoked nodes.
		if err := tx.PutClusterCA(ctx, store.ClusterCA{
			Fingerprint: "ca1", ClusterID: "c1", CertDER: []byte{1}, KeyEnc: "enc:ca", CreatedMs: 1, State: store.CAStateActive,
		}); err != nil {
			return err
		}
		if err := tx.PutIssuedCert(ctx, store.IssuedCert{
			Serial: "s1", NodeID: "n1", CAFingerprint: "ca1", NotAfterMs: 5000, IssuedMs: 1, CertFingerprint: "fp1",
		}); err != nil {
			return err
		}
		if err := tx.PutIssuedCert(ctx, store.IssuedCert{
			Serial: "s2", NodeID: "n1", CAFingerprint: "ca1", NotAfterMs: 9000, IssuedMs: 2, CertFingerprint: "fp2",
		}); err != nil {
			return err
		}
		if maxNA, err := tx.MaxIssuedCertNotAfter(ctx, "n1"); err != nil || maxNA != 9000 {
			t.Fatalf("MaxIssuedCertNotAfter = %d %v", maxNA, err)
		}
		if err := tx.PruneIssuedCertsByCAExcept(ctx, "ca1", []string{"s2"}); err != nil {
			return err
		}
		if err := tx.PruneIssuedCertsByCAExcept(ctx, "ca1", nil); err != nil {
			return err
		}

		// Join tokens: unused, redeemed unregistered, open by creator.
		if err := tx.InsertJoinToken(ctx, store.JoinToken{
			ID: "jt-open", SecretHash: "h1", Role: store.NodeRoleProbe, TenantID: "t1",
			ExpiresMs: 10000, CreatedMs: 1, CreatedByUserID: "creator-1",
		}); err != nil {
			return err
		}
		if err := tx.InsertJoinToken(ctx, store.JoinToken{
			ID: "jt-redeemed", SecretHash: "h2", Role: store.NodeRoleProbe, TenantID: "t1",
			ExpiresMs: 10000, CreatedMs: 1,
		}); err != nil {
			return err
		}
		if err := tx.MarkJoinTokenUsed(ctx, "jt-redeemed", 2, "probe-pending"); err != nil {
			return err
		}
		if n, err := tx.CountUnregisteredRedeemedTenantJoinTokens(ctx, "t1", 500); err != nil || n != 1 {
			t.Fatalf("CountUnregisteredRedeemedTenantJoinTokens = %d %v", n, err)
		}
		if err := tx.DeleteOpenJoinTokensByCreator(ctx, "creator-1"); err != nil {
			return err
		}
		if err := tx.DeleteUnusedJoinTokens(ctx); err != nil {
			return err
		}

		// Revoked nodes get & prune.
		if err := tx.PutRevokedNode(ctx, store.RevokedNode{
			NodeID: "old-probe", RevokedMs: 1, NotAfterMs: 100, Role: store.NodeRoleProbe,
		}); err != nil {
			return err
		}
		if rn, err := tx.GetRevokedNode(ctx, "old-probe"); err != nil || rn.Role != store.NodeRoleProbe {
			t.Fatalf("GetRevokedNode = %+v %v", rn, err)
		}
		if err := tx.PruneRevokedNodes(ctx, 200); err != nil {
			return err
		}

		// Maintenance count, incidents prune & trim.
		if n, err := tx.CountTenantMaintenanceWindows(ctx, "t1"); err != nil || n != 0 {
			t.Fatalf("CountTenantMaintenanceWindows = %d %v", n, err)
		}
		if err := tx.PruneIncidents(ctx, 1000); err != nil {
			return err
		}
		if err := tx.TrimMonitorIncidents(ctx, "t1", "m1", 5); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}

	// StateStore read GetAPIToken (not found).
	if _, err := s.GetAPIToken(ctx, "t1", "missing"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
	// Corrupt webhook_secrets_json returns error in channelFromRow.
	if _, err := channelFromRow(statedb.NotificationChannel{
		ID: "ch1", WebhookHeadersJson: "{}", WebhookSecretsJson: "{bad", EventsJson: "[]",
	}); err == nil {
		t.Fatal("expected corrupt template secrets error")
	}
}

func TestMetricsStoreCoverageBranches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	m, err := OpenMetrics(ctx, dir, MetricsOptions{})
	if err != nil {
		t.Fatalf("OpenMetrics: %v", err)
	}
	// Seed an oversized stream incarnation and reopen to exercise pruneOversizedStreamPositions.
	longInc := strings.Repeat("i", maxStreamIncarnationBytes+5)
	if err := m.AdvanceStreamPosition(ctx, store.StreamPosition{NodeID: "n-bad", Incarnation: longInc, Seq: 1}); err != nil {
		t.Fatal(err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	m, err = OpenMetrics(ctx, dir, MetricsOptions{})
	if err != nil {
		t.Fatalf("reopen Metrics: %v", err)
	}
	t.Cleanup(func() { _ = m.Close() })

	// StreamSeqsAfter overflow and valid upper bound.
	if _, _, err := m.StreamSeqsAfter(ctx, "n1", "i1", math.MaxUint64, 0, 10); err == nil {
		t.Fatal("expected afterSeq overflow error")
	}
	if _, _, err := m.StreamSeqsAfter(ctx, "n1", "i1", 0, math.MaxUint64, 10); err == nil {
		t.Fatal("expected untilSeq overflow error")
	}
	if _, err := m.InsertHeartbeats(ctx, []store.Heartbeat{
		{NodeID: "n1", Incarnation: "i1", Seq: 1, TenantID: "t1", MonitorID: "m1", TsMs: 1000, Status: store.CheckUp},
		{NodeID: "n1", Incarnation: "i1", Seq: 2, TenantID: "t1", MonitorID: "m1", TsMs: 2000, Status: store.CheckUp},
	}); err != nil {
		t.Fatal(err)
	}
	seqs, more, err := m.StreamSeqsAfter(ctx, "n1", "i1", 0, 1, 10)
	if err != nil || more || len(seqs) != 1 || seqs[0] != 1 {
		t.Fatalf("StreamSeqsAfter = %v %v %v", seqs, more, err)
	}

	// summarizeUnackedDeleted clamping branch.
	unacked, maxUnacked := summarizeUnackedDeleted([]int64{1, 2, 5}, 1, 4)
	if unacked != 2 || maxUnacked != 3 {
		t.Fatalf("summarizeUnackedDeleted = %d %d, want 2 3", unacked, maxUnacked)
	}

	// DeleteOldestStreamHeartbeats empty stream returns 0.
	if del, _, _, err := m.DeleteOldestStreamHeartbeats(ctx, "none", "none", 0, 10); err != nil || del != 0 {
		t.Fatalf("empty delete = %d %v", del, err)
	}

	// verifyCached when row was deleted and when row ID changed.
	k := seriesKey{tenant: "t1", monitor: "m1", node: "n1"}
	missing := seriesKey{tenant: "t1", monitor: "missing", node: "n1"}
	if err := m.writeSeries(ctx, "seed-series", func(_ *metricsdb.Queries, sr *seriesResolver) error {
		_, err := sr.id(ctx, k.tenant, k.monitor, k.node)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	m.series.forget("t1")
	m.series.add(map[seriesKey]int64{k: 99999, missing: 88888})
	if err := m.writeSeries(ctx, "verify", func(_ *metricsdb.Queries, sr *seriesResolver) error {
		id, ok, err := sr.verifyCached(ctx, k)
		if err != nil || !ok || id == 99999 {
			t.Fatalf("verifyCached reassigned = %d %v %v", id, ok, err)
		}
		if _, ok := sr.created[k]; !ok {
			t.Fatal("expected reassigned series recorded in created map")
		}
		if _, ok, err := sr.verifyCached(ctx, missing); err != nil || ok {
			t.Fatalf("verifyCached missing = %v %v", ok, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
