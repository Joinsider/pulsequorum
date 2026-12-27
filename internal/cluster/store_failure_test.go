// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package cluster

import (
	"errors"
	"fmt"
	"sort"
	"testing"

	"google.golang.org/protobuf/proto"

	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/store"
	"github.com/joinsider/pulsequorum/internal/tenant"
)

// storeFailureFixture is a store with plans, tenants, a user with a session,
// an API token, a monitor, a channel, a status page and nodes, at the highest
// command level.
func storeFailureFixture(t *testing.T) *alertFSM {
	t.Helper()
	h := setupProbeAlertFSM(t, StatusPageCommandLevel)
	h.putPlan(1000, "pro", "{}")
	h.putPlan(1000, "spare", "{}")
	h.createTenant(1000, "t3", "pro")
	h.putChannelAt(1000, "sf-chan-1", "t1", "c1", []string{store.EventProbeOffline}, 0, "")
	h.putMonitorAt(1000, "sf-mon-1", "t1", "m1", 60, 0, "")
	h.userWithSession(1000, "t1", "u1")
	h.putMonitorAt(1000, "sf-mon-3", "t1", "m3", 60, 0, "")
	flapMonitor(t, h, "t1", "m3")
	h.suspendTenant(1000, "t2", true)
	h.putPushMonitor(1000, "t1", "push1")
	h.do(must(NewPutStatusPage("sf-sp-setup", "t1", "sp1", StatusPageDocument{Slug: "status-one", Title: "One", Language: "en", Timezone: "UTC"}, 0)), 1000, nil)
	h.do(must(NewPutSecretKey("sf-sk-setup", "k1", SecretKeyDocument{WrappedDEK: []byte("wrapped"), KEKFingerprint: "fp"})), 1000, nil)
	h.do(NewCreateAPIToken("sf-tok-1", "t1", &pb.Actor{Kind: actorUser, Id: "u1"}, &pb.CreateAPIToken{
		Id: "tok_abcdefghijklmnop", Scope: "tenant", Name: "ci", Role: "tenant-viewer", SecretHash: sha256Hex("tok_abcdefghijklmnop"), ExpiresAtMs: 172800000,
	}), 1000, nil)
	h.do(NewRegisterNode("sf-reg-1", store.Node{ID: "n1", Role: store.NodeRoleVoter, Healthy: true}), 1000, nil)
	h.do(NewReportDegradedAlerts("n2", []store.DegradedAlert{
		{ID: 1, TenantID: "t1", MonitorID: "m1", ChannelID: "c1", Status: "DOWN", SinceMs: 1000, Outcome: "sent", Reachable: 1, Total: 3},
	}), 1000, nil)
	h.do(NewRegisterProbe("sf-probe-1", store.Node{ID: "p1", Role: store.NodeRoleProbe, OwnerTenantID: "t1", Healthy: true}), 1000, nil)
	return h
}

// flapMonitor drives a monitor through six status changes within the flapping
// window, so that it flaps since command time 1500.
func flapMonitor(t *testing.T, h *alertFSM, tenantID, monitorID string) {
	t.Helper()
	prev := store.StatusPending
	for i, to := range []store.MonitorStatus{store.StatusUp, store.StatusDown, store.StatusUp, store.StatusDown, store.StatusUp, store.StatusDown} {
		since := int64(1000 + 100*i)
		var incident *store.Incident
		if to == store.StatusDown {
			incident = &store.Incident{ID: fmt.Sprintf("inc-flap-%d", i), Cause: "timeout", ErrorClass: "timeout"}
		}
		cmd := NewSetMonitorState(StateChange{
			TenantID: tenantID, MonitorID: monitorID, From: prev, To: to, SinceMs: since,
			Incident: incident, Reporters: []string{"n1"}, SenderNodeID: "n1",
		})
		h.do(cmd, since, nil)
		prev = to
	}
}

// asUser makes cmd a command of a signed-in user.
func asUser(cmd *pb.Command) *pb.Command {
	cmd.Actor = &pb.Actor{Kind: actorUser, Id: "u1"}
	return cmd
}

// storeFailureCases are commands of the apply helpers that use the store. Each
// is valid on the fixture, so a failing store call is the only reason for an error.
func storeFailureCases() map[string]*pb.Command {
	user := &pb.Actor{Kind: actorUser, Id: "u1"}
	cases := map[string]*pb.Command{
		"create tenant": adminCommand("sf-create", actorSystem, &pb.CreateTenant{
			TenantId: "t9", Name: "Nine", PlanId: "pro", Source: tenant.SourceAdmin,
		}),
		"create tenant with org": adminCommand("sf-create-org", actorSystem, &pb.CreateTenant{
			TenantId: "t8", Name: "Eight", PlanId: "pro", OrgId: "org-eight", Source: tenant.SourceAdmin,
		}),
		"update tenant":     adminCommand("sf-update", actorSystem, &pb.UpdateTenant{TenantId: "t1", Name: proto.String("One"), PlanId: proto.String("pro")}),
		"suspend tenant":    adminCommand("sf-suspend", actorSystem, &pb.SetTenantSuspended{TenantId: "t1", Suspended: true}),
		"delete tenant":     adminCommand("sf-delete", actorSystem, &pb.DeleteTenant{TenantId: "t2"}),
		"put plan":          adminCommand("sf-plan", actorSystem, &pb.PutPlan{PlanId: "basic", Name: "Basic", LimitsJson: "{}"}),
		"delete plan":       adminCommand("sf-plan-del", actorSystem, &pb.DeletePlan{PlanId: "spare"}),
		"put tenant entity": must(NewPutTenant("sf-put-tenant", "t1", TenantDocument{Name: "One", Plan: "pro"})),
		"put monitor":       must(NewPutMonitor("sf-put-mon", "t1", "m2", monitorDoc("Two"), 0)),
		"delete monitor":    NewDeleteMonitor("sf-del-mon", "t1", "m1"),
		"put channel":       must(NewPutChannel("sf-put-chan", "t1", "c2", channel(store.EventProbeOffline), 0)),
		"delete channel":    NewDeleteChannel("sf-del-chan", "t1", "c1"),
		"set monitor state": NewSetMonitorState(StateChange{
			TenantID: "t1", MonitorID: "m1", From: store.StatusPending, To: store.StatusDown, SinceMs: 1500,
			Incident: &store.Incident{ID: "inc-sf", Cause: "timeout", ErrorClass: "timeout"}, Reporters: []string{"n1"}, SenderNodeID: "n1",
		}),
		"create api token": NewCreateAPIToken("sf-tok-2", "t1", user, &pb.CreateAPIToken{
			Id: "tok_qrstuvwxyz234567", Scope: "tenant", Name: "ci2", Role: "tenant-viewer", SecretHash: sha256Hex("tok2"), ExpiresAtMs: 172800000,
		}),
		"revoke api token":      NewRevokeAPIToken("sf-tok-rev", "t1", user, "tok_abcdefghijklmnop"),
		"put user":              must(NewPutUser("sf-user-put", "t1", "u2", userDoc("u2", "tenant-viewer"), 0)),
		"delete user":           NewDeleteUser("sf-user-del", "t1", "u1"),
		"create session":        NewCreateSession("sf-sess-create", "t1", "u1", sha256Hex("s2"), "fam2", 1<<40),
		"revoke family":         NewRevokeFamily("sf-fam", "family-t1-u1"),
		"revoke user sessions":  NewRevokeUserSessions("sf-revoke-user", "t1", "u1"),
		"put signing key":       must(NewPutSigningKey("sf-kid", "kid1", SigningKeyDocument{Alg: "EdDSA", PublicKey: make([]byte, 32), PrivateKeyEnc: encURL})),
		"put secret key":        must(NewPutSecretKey("sf-sk", "k2", SecretKeyDocument{WrappedDEK: []byte("wrapped"), KEKFingerprint: "fp"})),
		"set node health":       NewSetNodeHealth("sf-health", "n1", false),
		"set node connectivity": NewSetNodeConnectivity("n1", true, "reference"),
		"register node":         NewRegisterNode("sf-reg-2", store.Node{ID: "n9", Role: store.NodeRoleVoter, Healthy: true}),
		"register probe":        NewRegisterProbe("sf-probe-2", store.Node{ID: "p9", Role: store.NodeRoleProbe, Healthy: true}),
		"record incarnation":    NewRecordIncarnation("n1", "inc-1"),
		"set system alert":      NewSetSystemAlert("voter_offline", "n1", true, 0, []byte("{}")),
		"checkpoint":            NewCheckpoint(),
		"record monitor history": NewRecordMonitorHistory("t1", "m1", store.StatusPending, 1000, 2000, []HistoryChange{
			{SinceMs: 1500, Status: store.StatusDown, IncidentID: "inc-h", Cause: "timeout", ErrorClass: "timeout"},
		}),
		"set probe alert":     NewSetProbeAlert("t1", "p1", true, "n1"),
		"revoke tenant probe": asUser(NewRevokeTenantProbe("sf-revoke-probe", "t1", "p1")),
		"set push token":      NewSetPushToken("sf-push-token", "t1", "push1", sha256Hex("push")),
		"put status page":     must(NewPutStatusPage("sf-sp-put", "t1", "sp2", StatusPageDocument{Slug: "status-two", Title: "Two", Language: "en", Timezone: "UTC"}, 0)),
		"publish status page": NewSetStatusPagePublished("sf-sp-pub", "t1", "sp1", true, 1),
		"delete status page":  NewDeleteStatusPage("sf-sp-del", "t1", "sp1"),
		"bind tenant org":     NewBindTenantOrg("t1", "org-bind"),
		"provision tenant":    NewProvisionTenant("t7", "Seven", "pro", "org-seven", 5),
		"prune audit":         NewPruneAudit(1, 1),
		"join token":          must(NewPutJoinToken("sf-jt", "jt1", JoinTokenDocument{SecretHash: sha256Hex("jt1"), Role: "voter", ExpiresMs: 43200000})),
		"revoke node":         NewRevokeNode("sf-revoke-node", "n1"),
		"revoke certificate":  NewRevokeCertificate("sf-revoke-cert", "abc123", "n1", 1<<40),
		"report degraded alerts": NewReportDegradedAlerts("n2", []store.DegradedAlert{
			{ID: 1, TenantID: "t1", MonitorID: "m1", ChannelID: "c1", Status: "DOWN", SinceMs: 1000, Outcome: "sent", Reachable: 1, Total: 3},
		}),
		"set feature level":          NewSetFeatureLevel("sf-level", StatusPageCommandLevel),
		"clear flapping":             NewClearMonitorFlapping("t1", "m3", 1500),
		"resolve unconfirmed alerts": NewResolveUnconfirmedAlerts([]AlertVerdict{{NodeID: "n2", LocalID: 1, Verdict: store.VerdictConfirmed, Notify: true}}),
		"rotate session":             NewRotateSession(sha256Hex("token-t1-u1"), sha256Hex("token-t1-u1-next"), 1<<40),
		"put system tenant":          must(NewPutSystemTenant("sf-system-tenant")),
	}
	for name, cmd := range cases {
		cmd.IssuedAtMs = 2000
		if cmd.Actor == nil {
			cmd.Actor = &pb.Actor{Kind: actorSystem}
		}
		cases[name] = cmd
	}
	return cases
}

// applyWithStoreFault applies cmd in a transaction that is rolled back. The
// method named in fail returns errInjected; hits counts its calls.
func applyWithStoreFault(h *alertFSM, cmd *pb.Command, fail string) (hits int, applyErr error) {
	var n int
	errRollback := errors.New("rollback")
	err := h.st.Update(h.ctx, func(tx store.StateTx) error {
		_, applyErr = applyPayload(h.ctx, failTx{StateTx: tx, fail: fail, hits: &n}, proto.Clone(cmd).(*pb.Command))
		return errRollback
	})
	if !errors.Is(err, errRollback) {
		h.t.Fatalf("state transaction: %v", err)
	}
	return n, applyErr
}

// TestStoreFailuresAreReported: every command is valid on a healthy store, and
// when a store call it makes fails, the failure is returned, never swallowed.
func TestStoreFailuresAreReported(t *testing.T) {
	t.Parallel()
	h := storeFailureFixture(t)
	cases := storeFailureCases()
	names := make([]string, 0, len(cases))
	for name := range cases {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			cmd := cases[name]
			if _, err := applyWithStoreFault(h, cmd, ""); err != nil {
				t.Fatalf("healthy store: %v", err)
			}
			for _, method := range stateTxMethods {
				hits, err := applyWithStoreFault(h, cmd, method)
				if hits == 0 {
					continue
				}
				if err == nil {
					t.Errorf("%s was called and failed, but the command succeeded", method)
					continue
				}
				if !errors.Is(err, errInjected) {
					t.Errorf("%s failed with %v; the error does not wrap the store failure", method, err)
				}
			}
		})
	}
}
