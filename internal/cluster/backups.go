// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package cluster

import (
	"context"
	"encoding/json"
	"strings"

	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/store"
)

// cliActorPrefix marks the system actor of the local CLI, "cli:<node>" (admincli).
const cliActorPrefix = "cli:"

// applyRecordBackup validates a backup export or restore and writes nothing but
// its audit entry (ADR 0038, section 3). The audit entry is written by writeAudit
// from auditRecords. The command needs command level 12, a signed-in platform
// admin or the local CLI as actor, and no tenant, because backups are platform
// operations. It is deterministic: it reads no clock.
func applyRecordBackup(ctx context.Context, tx store.StateTx, cmd *pb.Command, rb *pb.RecordBackup) (json.RawMessage, error) {
	if err := requireCommandLevel(ctx, tx, "backup records", BackupCommandLevel); err != nil {
		return nil, err
	}
	if err := requirePlatformActor(cmd); err != nil {
		return nil, err
	}
	if cmd.GetTenantId() != "" {
		return nil, invalid("backup records have no tenant")
	}
	if err := validateRecordBackup(rb); err != nil {
		return nil, err
	}
	return json.RawMessage("{}"), nil
}

// requirePlatformActor admits a signed-in user and the local CLI. The FSM cannot
// see the role of a user; the API checks platform-admin before it proposes
// (ADR 0029, ADR 0038). API tokens and unknown actors are rejected.
func requirePlatformActor(cmd *pb.Command) error {
	actor := cmd.GetActor()
	switch actor.GetKind() {
	case pb.Actor_KIND_USER:
		if actor.GetId() != "" {
			return nil
		}
	case pb.Actor_KIND_SYSTEM:
		if rest, ok := strings.CutPrefix(actor.GetId(), cliActorPrefix); ok && rest != "" {
			return nil
		}
	}
	return invalid("backup records are only allowed for platform admins and the local CLI")
}

// backupRecords describes the audit entry of a RecordBackup. The backup_id is
// the object; the other details are not stored, because audit_log has no column
// for them (see the report of AP-5.5a).
func backupRecords(rb *pb.RecordBackup) []auditRecord {
	switch rb.GetKind() {
	case pb.RecordBackup_KIND_EXPORT:
		return []auditRecord{systemRecord("backup.export", "backup", rb.GetBackupId())}
	case pb.RecordBackup_KIND_RESTORE:
		return []auditRecord{systemRecord("backup.restore", "backup", rb.GetBackupId())}
	}
	return nil
}
