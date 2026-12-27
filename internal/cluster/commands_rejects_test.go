// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package cluster

import (
	"testing"

	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/store"
	"github.com/joinsider/pulsequorum/internal/tenant"
)

// rawPutEntity builds a PutEntity command with a document that is not JSON.
func rawPutEntity(kind pb.EntityKind, tenantID, id string) *pb.Command {
	return stamp(&pb.Command{
		RequestId: "raw-" + id,
		TenantId:  tenantID,
		Payload: &pb.Command_PutEntity{PutEntity: &pb.PutEntity{
			Kind: kind, Id: id, DocumentJson: []byte("{"),
		}},
	})
}

// TestCommandRejections: commands that break a rule of their kind are refused
// with the code of the rule, and the state stays as it was.
func TestCommandRejections(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		cmd      func(t *testing.T, h *alertFSM) *pb.Command
		wantCode string
	}{
		{"system tenant cannot take an organization", func(*testing.T, *alertFSM) *pb.Command {
			return NewBindTenantOrg(store.SystemTenantID, "org-system")
		}, CodeInvalid},
		{"tenant on the system plan", func(*testing.T, *alertFSM) *pb.Command {
			return adminCommand("rej-system-plan", actorSystem, &pb.CreateTenant{
				TenantId: "t5", Name: "Five", PlanId: tenant.SystemPlanID, Source: tenant.SourceAdmin,
			})
		}, CodeInvalid},
		{"signing key without ID", func(*testing.T, *alertFSM) *pb.Command {
			return must(NewPutSigningKey("rej-kid", "", SigningKeyDocument{Alg: "EdDSA", PublicKey: make([]byte, 32), PrivateKeyEnc: encURL}))
		}, CodeInvalid},
		{"system alert details are not JSON", func(*testing.T, *alertFSM) *pb.Command {
			return NewSetSystemAlert("voter_offline", "n1", true, 0, []byte("not json"))
		}, CodeInvalid},
		{"join token document is not JSON", func(*testing.T, *alertFSM) *pb.Command {
			return rawPutEntity(pb.EntityKind_ENTITY_KIND_JOIN_TOKEN, "", "jt-bad")
		}, CodeInvalid},
		{"user document is not JSON", func(*testing.T, *alertFSM) *pb.Command {
			return rawPutEntity(pb.EntityKind_ENTITY_KIND_USER, "t1", "u-bad")
		}, CodeInvalid},
		{"signing key document is not JSON", func(*testing.T, *alertFSM) *pb.Command {
			return rawPutEntity(pb.EntityKind_ENTITY_KIND_SIGNING_KEY, "", "kid-bad")
		}, CodeInvalid},
		{"cluster CA document is not JSON", func(*testing.T, *alertFSM) *pb.Command {
			return rawPutEntity(pb.EntityKind_ENTITY_KIND_CLUSTER_CA, "", "ca-bad")
		}, CodeInvalid},
		{"probe owned by a deleted tenant", func(_ *testing.T, h *alertFSM) *pb.Command {
			h.suspendTenant(1000, "t2", true)
			h.do(adminCommand("rej-del-t2", actorSystem, &pb.DeleteTenant{TenantId: "t2"}), 1000, nil)
			return NewRegisterProbe("rej-probe", store.Node{ID: "p7", Role: store.NodeRoleProbe, OwnerTenantID: "t2", Healthy: true})
		}, CodeInvalid},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := storeFailureFixture(t)
			cmd := tt.cmd(t, h)
			cmd.IssuedAtMs = 2000
			checkCode(t, h.apply(cmd, 2000).Err, tt.wantCode)
		})
	}
}
