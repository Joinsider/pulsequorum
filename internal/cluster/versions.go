// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package cluster

import (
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
	case *pb.Command_DeleteEntity:
		if cmd.GetDeleteEntity().GetExpectedRevision() > 0 {
			return HardeningCommandLevel
		}
		return 1
	case *pb.Command_CreateSession:
		if cs := cmd.GetCreateSession(); cs.GetExpectedUserRevision() > 0 || cs.GetExpectedPasswordHash() != "" {
			return HardeningCommandLevel
		}
		return 1
	case *pb.Command_RevokeNode:
		if rn := cmd.GetRevokeNode(); rn.GetRole() != "" || rn.GetNotAfterMs() > 0 {
			return HardeningCommandLevel
		}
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
	case *pb.Command_CreateApiToken:
		if cmd.GetCreateApiToken().GetExpectedOrgId() != "" {
			return HardeningCommandLevel
		}
		return AuditCommandLevel
	case *pb.Command_PruneAudit:
		if cmd.GetPruneAudit().GetIncidentsResolvedBeforeMs() > 0 {
			return HardeningCommandLevel
		}
		return AuditCommandLevel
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
	case *pb.Command_RecordIssuedCertificate:
		if cmd.GetRecordIssuedCertificate().GetCertFingerprint() != "" {
			return HardeningCommandLevel
		}
		return CARotationCommandLevel
	case *pb.Command_SetPushToken:
		return PushCommandLevel
	case *pb.Command_RecordPushes:
		for _, p := range cmd.GetRecordPushes().GetPushes() {
			if p.GetTokenHash() != "" {
				return HardeningCommandLevel
			}
		}
		return PushCommandLevel
	case *pb.Command_PutStatusPage,
		*pb.Command_SetStatusPagePublished,
		*pb.Command_DeleteStatusPage:
		return StatusPageCommandLevel
	case *pb.Command_RotateSecretKeys, *pb.Command_ReencryptSecrets:
		return HardeningCommandLevel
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
