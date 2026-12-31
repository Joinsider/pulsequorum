// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package cluster

import (
	"context"
	"errors"
	"testing"

	"google.golang.org/protobuf/proto"

	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/secrets"
	"github.com/joinsider/pulsequorum/internal/store"
)

type hardeningFailTx struct {
	failTx
}

func (f hardeningFailTx) ListSecretKeys(ctx context.Context) ([]store.SecretKey, error) {
	if f.fail == "ListSecretKeys" {
		return nil, errInjected
	}
	return f.StateTx.ListSecretKeys(ctx)
}

func (f hardeningFailTx) PutSecretKey(ctx context.Context, k store.SecretKey) error {
	if f.fail == "PutSecretKey" {
		return errInjected
	}
	return f.StateTx.PutSecretKey(ctx, k)
}

func (f hardeningFailTx) PutStatusPageSlugTombstone(ctx context.Context, tb store.StatusPageSlugTombstone) error {
	if f.fail == "PutStatusPageSlugTombstone" {
		return errInjected
	}
	return f.StateTx.PutStatusPageSlugTombstone(ctx, tb)
}

func (f hardeningFailTx) TrimStatusPageSlugTombstones(ctx context.Context, tenantID string, maxKeep int) error {
	if f.fail == "TrimStatusPageSlugTombstones" {
		return errInjected
	}
	return f.StateTx.TrimStatusPageSlugTombstones(ctx, tenantID, maxKeep)
}

func (f hardeningFailTx) PruneStatusPageSlugTombstones(ctx context.Context, nowMs int64) error {
	if f.fail == "PruneStatusPageSlugTombstones" {
		return errInjected
	}
	return f.StateTx.PruneStatusPageSlugTombstones(ctx, nowMs)
}

func (f hardeningFailTx) GetStatusPageSlugTombstone(ctx context.Context, slug string) (store.StatusPageSlugTombstone, error) {
	if f.fail == "GetStatusPageSlugTombstone" {
		return store.StatusPageSlugTombstone{}, errInjected
	}
	return f.StateTx.GetStatusPageSlugTombstone(ctx, slug)
}

func (f hardeningFailTx) ListStatusPages(ctx context.Context, tenantID string) ([]store.StatusPage, error) {
	if f.fail == "ListStatusPages" {
		return nil, errInjected
	}
	return f.StateTx.ListStatusPages(ctx, tenantID)
}

func (f hardeningFailTx) DeleteTenantAPITokens(ctx context.Context, tenantID string) error {
	if f.fail == "DeleteTenantAPITokens" {
		return errInjected
	}
	return f.StateTx.DeleteTenantAPITokens(ctx, tenantID)
}

func (f hardeningFailTx) CountUnregisteredRedeemedTenantJoinTokens(ctx context.Context, tenantID string, nowMs int64) (int, error) {
	if f.fail == "CountUnregisteredRedeemedTenantJoinTokens" {
		return 0, errInjected
	}
	return f.StateTx.CountUnregisteredRedeemedTenantJoinTokens(ctx, tenantID, nowMs)
}

func (f hardeningFailTx) MaxIssuedCertNotAfter(ctx context.Context, nodeID string) (int64, error) {
	if f.fail == "MaxIssuedCertNotAfter" {
		return 0, errInjected
	}
	return f.StateTx.MaxIssuedCertNotAfter(ctx, nodeID)
}

func (f hardeningFailTx) RevokeAllSigningKeys(ctx context.Context) error {
	if f.fail == "RevokeAllSigningKeys" {
		return errInjected
	}
	return f.StateTx.RevokeAllSigningKeys(ctx)
}

func (f hardeningFailTx) PruneRevokedNodes(ctx context.Context, nowMs int64) error {
	if f.fail == "PruneRevokedNodes" {
		return errInjected
	}
	return f.StateTx.PruneRevokedNodes(ctx, nowMs)
}

func (f hardeningFailTx) DeleteUserAtRevision(ctx context.Context, tenantID, id string, rev uint64) error {
	if f.fail == "DeleteUserAtRevision" {
		return errInjected
	}
	return f.StateTx.DeleteUserAtRevision(ctx, tenantID, id, rev)
}

func (f hardeningFailTx) DeleteOpenJoinTokensByCreator(ctx context.Context, userID string) error {
	if f.fail == "DeleteOpenJoinTokensByCreator" {
		return errInjected
	}
	return f.StateTx.DeleteOpenJoinTokensByCreator(ctx, userID)
}

func (f hardeningFailTx) PruneIssuedCertsByCAExcept(ctx context.Context, caFP string, keep []string) error {
	if f.fail == "PruneIssuedCertsByCAExcept" {
		return errInjected
	}
	return f.StateTx.PruneIssuedCertsByCAExcept(ctx, caFP, keep)
}

func (f hardeningFailTx) CountTenantMaintenanceWindows(ctx context.Context, tenantID string) (int, error) {
	if f.fail == "CountTenantMaintenanceWindows" {
		return 0, errInjected
	}
	return f.StateTx.CountTenantMaintenanceWindows(ctx, tenantID)
}

func (f hardeningFailTx) TrimMonitorIncidents(ctx context.Context, tenantID, monitorID string, keep int) error {
	if f.fail == "TrimMonitorIncidents" {
		return errInjected
	}
	return f.StateTx.TrimMonitorIncidents(ctx, tenantID, monitorID, keep)
}

func (f hardeningFailTx) PruneIncidents(ctx context.Context, beforeMs int64) error {
	if f.fail == "PruneIncidents" {
		return errInjected
	}
	return f.StateTx.PruneIncidents(ctx, beforeMs)
}

func (f hardeningFailTx) ListSigningKeys(ctx context.Context) ([]store.SigningKey, error) {
	if f.fail == "ListSigningKeys" {
		return nil, errInjected
	}
	return f.StateTx.ListSigningKeys(ctx)
}

func applyHardeningFault(t *testing.T, h *alertFSM, cmd *pb.Command, fail string) error {
	t.Helper()
	var applyErr error
	errRollback := errors.New("rollback")
	c := proto.Clone(cmd).(*pb.Command)
	c.IssuedAtMs = 5000
	if c.Actor == nil {
		c.Actor = &pb.Actor{Kind: actorSystem}
	}
	err := h.st.Update(h.ctx, func(tx store.StateTx) error {
		_, applyErr = applyPayload(h.ctx, hardeningFailTx{failTx: failTx{StateTx: tx, fail: fail}}, c)
		return errRollback
	})
	if !errors.Is(err, errRollback) {
		t.Fatalf("tx err: %v", err)
	}
	return applyErr
}

func TestHardeningStoreFailuresCoverage(t *testing.T) {
	t.Parallel()
	h := setupProbeAlertFSM(t, HardeningCommandLevel)

	// Seed secret key, status page, user, monitor, maintenance window, join token, voter node.
	kek, err := secrets.LoadKEK("", "AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE=", "")
	if err != nil {
		t.Fatal(err)
	}
	wrapped, err := kek.Wrap("k1", make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	checkCode(t, h.apply(must(NewPutSecretKey("fk1", "k1", SecretKeyDocument{WrappedDEK: wrapped, KEKFingerprint: kek.Fingerprint})), 1000).Err, "")
	ring := secrets.NewKeyring(kek, h.st.ListSecretKeys)
	if err := ring.Reload(h.ctx); err != nil {
		t.Fatal(err)
	}
	enc, err := ring.Encrypt([]byte("v"), "aad")
	if err != nil {
		t.Fatal(err)
	}
	rotCmd := NewRotateSecretKeys("frot", []*pb.RotateSecretKeys_Entry{{KeyId: "k1", WrappedDek: wrapped, KekFingerprint: kek.Fingerprint}})
	for _, f := range []string{"CommandLevel", "ListSecretKeys", "PutSecretKey"} {
		if err := applyHardeningFault(t, h, rotCmd, f); err == nil {
			t.Fatalf("rotate %s: expected error", f)
		}
	}
	reCmd := NewReencryptSecrets("fre", ReencryptTarget{Kind: pb.ReencryptSecrets_KIND_SIGNING_KEY, ID: "sk1"}, map[string]string{enc: enc})
	for _, f := range []string{"ListSecretKeys", "ListSigningKeys"} {
		if err := applyHardeningFault(t, h, reCmd, f); err == nil {
			t.Fatalf("reencrypt %s: expected error", f)
		}
	}

	// Status page tombstone & slug failures.
	spDoc := StatusPageDocument{Slug: "fault-slug", Title: "Fault", Language: "en", Timezone: "UTC"}
	checkCode(t, h.apply(must(NewPutStatusPage("fsp1", "t1", "sp1", spDoc, 0)), 1100).Err, "")
	checkCode(t, h.apply(NewSetStatusPagePublished("fsp-pub", "t1", "sp1", true, 1), 1200).Err, "")
	spRename := must(NewPutStatusPage("fsp-ren", "t1", "sp1", StatusPageDocument{Slug: "fault-slug-2", Title: "Fault", Language: "en", Timezone: "UTC"}, 2))
	for _, f := range []string{"PruneStatusPageSlugTombstones", "GetStatusPageSlugTombstone", "PutStatusPageSlugTombstone", "TrimStatusPageSlugTombstones"} {
		if err := applyHardeningFault(t, h, spRename, f); err == nil {
			t.Fatalf("status page %s: expected error", f)
		}
	}
	spUnpub := NewSetStatusPagePublished("fsp-unpub", "t1", "sp1", false, 3)
	if err := applyHardeningFault(t, h, spUnpub, "PutStatusPageSlugTombstone"); err == nil {
		t.Fatal("expected unpub tombstone error")
	}
	spDel := NewDeleteStatusPage("fsp-del", "t1", "sp1")
	if err := applyHardeningFault(t, h, spDel, "PutStatusPageSlugTombstone"); err == nil {
		t.Fatal("expected del tombstone error")
	}

	// Tenant org rebind & delete tenant failures.
	updOrg := adminCommand("fupd-org1", actorSystem, &pb.UpdateTenant{TenantId: "t1", OrgId: ptrStr("111222")})
	checkCode(t, h.apply(updOrg, 1300).Err, "")
	updOrg2 := adminCommand("fupd-org2", actorSystem, &pb.UpdateTenant{TenantId: "t1", OrgId: ptrStr("333444")})
	if err := applyHardeningFault(t, h, updOrg2, "DeleteTenantAPITokens"); err == nil {
		t.Fatal("expected DeleteTenantAPITokens error")
	}
	checkCode(t, h.apply(adminCommand("fsusp", actorSystem, &pb.SetTenantSuspended{TenantId: "t1", Suspended: true}), 1400).Err, "")
	delTen := adminCommand("fdel-ten", actorSystem, &pb.DeleteTenant{TenantId: "t1"})
	for _, f := range []string{"ListStatusPages", "PutStatusPageSlugTombstone"} {
		if err := applyHardeningFault(t, h, delTen, f); err == nil {
			t.Fatalf("delete tenant %s: expected error", f)
		}
	}

	// Audit pruning failures.
	pruneCmd := NewPruneAuditWithIncidents(1000, 1000, 500)
	for _, f := range []string{"PruneIncidents", "PruneRevokedNodes"} {
		if err := applyHardeningFault(t, h, pruneCmd, f); err == nil {
			t.Fatalf("prune %s: expected error", f)
		}
	}

	// Maintenance window cap failure.
	mwCmd := must(NewPutMaintenanceWindow("fmw", "t2", "mw1", MaintenanceDocument{
		Name: "w", Active: true, Schedule: store.MaintenanceSchedule{Kind: store.ScheduleOnce, StartsMs: 1000, EndsMs: 2000},
	}, 0))
	if err := applyHardeningFault(t, h, mwCmd, "CountTenantMaintenanceWindows"); err == nil {
		t.Fatal("expected CountTenantMaintenanceWindows error")
	}

	// Revoke voter node failures.
	revCmd := NewRevokeNode("frev", "voter-99")
	revCmd.GetRevokeNode().Role = store.NodeRoleVoter
	for _, f := range []string{"MaxIssuedCertNotAfter", "RevokeAllSigningKeys", "PruneRevokedNodes"} {
		if err := applyHardeningFault(t, h, revCmd, f); err == nil {
			t.Fatalf("revoke %s: expected error", f)
		}
	}

	// DeleteUserAtRevision & DeleteOpenJoinTokensByCreator failures.
	checkCode(t, h.apply(must(NewPutUser("fu1", "t2", "u1", UserDocument{ //nolint:gosec // G101: synthetic test placeholder
		Username: "bob", PasswordHash: "$argon2id$v=19$m=1,t=1,p=1$aa$bb", Role: "tenant-admin",
	}, 0)), 1500).Err, "")
	delUser := NewDeleteUserAtRevision("fdu1", "t2", "u1", 1)
	for _, f := range []string{"DeleteUserAtRevision", "DeleteOpenJoinTokensByCreator"} {
		if err := applyHardeningFault(t, h, delUser, f); err == nil {
			t.Fatalf("delete user %s: expected error", f)
		}
	}
	demoteUser := must(NewPutUser("fdu2", "t2", "u1", UserDocument{ //nolint:gosec // G101: synthetic test placeholder
		Username: "bob", PasswordHash: "$argon2id$v=19$m=1,t=1,p=1$aa$bb", Role: "tenant-viewer",
	}, 1))
	if err := applyHardeningFault(t, h, demoteUser, "DeleteOpenJoinTokensByCreator"); err == nil {
		t.Fatal("expected demote DeleteOpenJoinTokensByCreator error")
	}

	// Monitor resolve incident trim failure.
	checkCode(t, h.apply(must(NewPutMonitor("fm1", "t2", "m1", MonitorDocument{
		Name: "m", Type: "http", IntervalSeconds: 60, TimeoutSeconds: 10, ConsensusPolicy: "majority",
		Assignment: store.Assignment{Mode: "all"}, Config: []byte(`{"url":"https://example.com"}`),
	}, 0)), 1600).Err, "")
	checkCode(t, h.apply(NewSetMonitorState(StateChange{
		TenantID: "t2", MonitorID: "m1", From: store.StatusPending, To: store.StatusDown, SinceMs: 1700,
		Incident: &store.Incident{ID: "inc1", TenantID: "t2", MonitorID: "m1", StartedMs: 1700},
	}), 1700).Err, "")
	if err := applyHardeningFault(t, h, NewSetMonitorState(StateChange{
		TenantID: "t2", MonitorID: "m1", From: store.StatusDown, To: store.StatusUp, SinceMs: 1800,
	}), "TrimMonitorIncidents"); err == nil {
		t.Fatal("expected TrimMonitorIncidents error")
	}

	// Private probe registration quota failures.
	h.putPlan(1850, "p-plan", `{"maxPrivateProbes":5}`)
	checkCode(t, h.apply(adminCommand("t2-plan", actorSystem, &pb.UpdateTenant{TenantId: "t2", PlanId: ptrStr("p-plan")}), 1860).Err, "")
	regProbe := NewRegisterProbe("freg-p", store.Node{ID: "11111111-1111-4111-8111-111111111111", Role: store.NodeRoleProbe, OwnerTenantID: "t2"})
	for _, f := range []string{"GetTenant", "IsTenantDeleted", "CountTenantPrivateProbes"} {
		if err := applyHardeningFault(t, h, regProbe, f); err == nil {
			t.Fatalf("register probe %s: expected error", f)
		}
	}
	// Register a real private probe on t2, suspend t2, and delete t2 to cover
	// revokeTenantProbes and buildTenantProbeRevocation (including fallback TTL).
	checkCode(t, h.apply(regProbe, 1900).Err, "")
	checkCode(t, h.apply(adminCommand("susp-t2", actorSystem, &pb.SetTenantSuspended{TenantId: "t2", Suspended: true}), 1950).Err, "")
	delT2 := adminCommand("del-t2-probe", actorSystem, &pb.DeleteTenant{TenantId: "t2"})
	if err := applyHardeningFault(t, h, delT2, "MaxIssuedCertNotAfter"); err == nil {
		t.Fatal("expected MaxIssuedCertNotAfter error on delete tenant")
	}
	checkCode(t, h.apply(delT2, 2000).Err, "")
}
