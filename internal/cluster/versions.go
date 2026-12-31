// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package cluster

import (
	"encoding/json"
	"errors"

	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
)

// MinCommandLevel is the oldest cluster command level whose log entries this
// binary can still apply (ADR 0018). A cluster below it must first be updated
// through the previous minor version.
const MinCommandLevel = 2

// ErrIncompatibleVersion means this binary cannot run the cluster state: its
// command version is older than the cluster's command level, or the level is
// older than MinCommandLevel (ADR 0018).
var ErrIncompatibleVersion = errors.New("incompatible command version")

// minVersion returns the minimum Command.version at which this binary applies
// the payload of cmd the way it is applied now (ADR 0018). Every payload has
// an entry, and a test enforces it. A nil or unknown payload returns 0.
func minVersion(cmd *pb.Command) uint32 {
	if isHMACSigningKey(cmd.GetPutEntity()) {
		return SymmetricTokenCommandLevel
	}
	if v, ok := hardeningMinVersion(cmd); ok {
		return v
	}
	return baseMinVersion(cmd)
}

// isHMACSigningKey reports whether put stores an HS256 signing key, which
// older voters reject (ADR 0050).
func isHMACSigningKey(put *pb.PutEntity) bool {
	if put.GetKind() != pb.EntityKind_ENTITY_KIND_SIGNING_KEY {
		return false
	}
	var doc SigningKeyDocument
	return json.Unmarshal(put.GetDocumentJson(), &doc) == nil && doc.Alg == SigningAlgHS256
}

func hardeningMinVersion(cmd *pb.Command) (uint32, bool) {
	switch cmd.GetPayload().(type) {
	case *pb.Command_DeleteEntity:
		return levelIf(cmd.GetDeleteEntity().GetExpectedRevision() > 0, HardeningCommandLevel, 1), true
	case *pb.Command_CreateSession:
		cs := cmd.GetCreateSession()
		return levelIf(cs.GetExpectedUserRevision() > 0 || cs.GetExpectedPasswordHash() != "", HardeningCommandLevel, 1), true
	case *pb.Command_RevokeNode:
		rn := cmd.GetRevokeNode()
		return levelIf(rn.GetRole() != "" || rn.GetNotAfterMs() > 0, HardeningCommandLevel, 1), true
	case *pb.Command_CreateApiToken:
		return levelIf(cmd.GetCreateApiToken().GetExpectedOrgId() != "", HardeningCommandLevel, AuditCommandLevel), true
	case *pb.Command_PruneAudit:
		return levelIf(cmd.GetPruneAudit().GetIncidentsResolvedBeforeMs() > 0, HardeningCommandLevel, AuditCommandLevel), true
	case *pb.Command_RecordIssuedCertificate:
		return levelIf(cmd.GetRecordIssuedCertificate().GetCertFingerprint() != "", HardeningCommandLevel, CARotationCommandLevel), true
	case *pb.Command_RecordPushes:
		return recordPushesMinVersion(cmd.GetRecordPushes()), true
	case *pb.Command_RotateSecretKeys, *pb.Command_ReencryptSecrets:
		return HardeningCommandLevel, true
	}
	return 0, false
}

func levelIf(cond bool, whenTrue, whenFalse uint32) uint32 {
	if cond {
		return whenTrue
	}
	return whenFalse
}

func recordPushesMinVersion(rp *pb.RecordPushes) uint32 {
	for _, p := range rp.GetPushes() {
		if p.GetTokenHash() != "" {
			return HardeningCommandLevel
		}
	}
	return PushCommandLevel
}

func baseMinVersion(cmd *pb.Command) uint32 {
	switch cmd.GetPayload().(type) {
	case *pb.Command_PutEntity,
		*pb.Command_SetMonitorState,
		*pb.Command_EnqueueAlert,
		*pb.Command_AckAlertDelivery,
		*pb.Command_RotateSession,
		*pb.Command_RevokeSessions,
		*pb.Command_RedeemJoinToken,
		*pb.Command_RevokeCertificate:
		return 1
	case *pb.Command_RegisterNode,
		*pb.Command_SetNodeHealth,
		*pb.Command_SetFeatureLevel:
		return 2
	case *pb.Command_SetNodeConnectivity:
		return 3
	case *pb.Command_ClearMonitorFlapping:
		return 4
	case *pb.Command_ReportDegradedAlerts,
		*pb.Command_ResolveUnconfirmedAlerts,
		*pb.Command_RecordMonitorHistory:
		return 5
	case *pb.Command_SetSystemAlert,
		*pb.Command_RecordIncarnation,
		*pb.Command_Checkpoint:
		return SystemAlertCommandLevel
	case *pb.Command_BindTenantOrg:
		return OIDCCommandLevel
	case *pb.Command_CreateTenant,
		*pb.Command_UpdateTenant,
		*pb.Command_SetTenantSuspended,
		*pb.Command_DeleteTenant,
		*pb.Command_PutPlan,
		*pb.Command_DeletePlan:
		return TenantAdminCommandLevel
	case *pb.Command_RevokeApiToken,
		*pb.Command_Batch:
		return AuditCommandLevel
	case *pb.Command_RegisterProbe,
		*pb.Command_SetProbeAlert:
		return ProbeCommandLevel
	case *pb.Command_RecordBackup:
		return BackupCommandLevel
	case *pb.Command_AddClusterCa:
		return addClusterCALevel(cmd.GetAddClusterCa())
	case *pb.Command_ActivateClusterCa,
		*pb.Command_RemoveClusterCa:
		return CARotationCommandLevel
	case *pb.Command_SetPushToken:
		return PushCommandLevel
	case *pb.Command_PutStatusPage,
		*pb.Command_SetStatusPagePublished,
		*pb.Command_DeleteStatusPage:
		return StatusPageCommandLevel
	}
	return 0
}

// stamp sets the version of cmd from its payload and returns cmd. Constructors
// use it instead of a fixed CommandVersion, so that an old binary keeps
// accepting commands that do not need the new version (ADR 0018).
func stamp(cmd *pb.Command) *pb.Command {
	cmd.Version = minVersion(cmd)
	return cmd
}
