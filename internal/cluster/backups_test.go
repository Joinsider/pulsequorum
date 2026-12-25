// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package cluster

import (
	"errors"
	"strings"
	"testing"

	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/store"
)

const testFingerprint = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// backupRecord returns a valid export record with one recipient.
func backupRecord(kind pb.RecordBackup_Kind) *pb.RecordBackup {
	var fps []string
	if kind != pb.RecordBackup_KIND_RESTORE {
		fps = []string{testFingerprint}
	}
	return &pb.RecordBackup{
		BackupId:              "0190f3a2-7c4e-7d1a-9b3f-2e8a5c6d7e8f",
		Kind:                  kind,
		RecipientFingerprints: fps,
		Metrics:               true,
		MetricsFromMs:         1_700_000_000_000,
		SourceAppliedIndex:    42,
		SourceNode:            "node-1",
	}
}

// cliActor is the system actor the local CLI sends (admincli).
var cliActor = &pb.Actor{Kind: pb.Actor_KIND_SYSTEM, Id: "cli:node-1"}

// TestNewRecordBackupValidation covers the checks of the constructor, which the
// FSM repeats (ADR 0038, section 3).
func TestNewRecordBackupValidation(t *testing.T) {
	t.Parallel()
	tooMany := make([]string, MaxBackupRecipients+1)
	for i := range tooMany {
		tooMany[i] = testFingerprint
	}
	tests := []struct {
		name    string
		mutate  func(rb *pb.RecordBackup)
		wantErr bool
	}{
		{"valid export with recipients", func(*pb.RecordBackup) {}, false},
		{"valid restore", func(rb *pb.RecordBackup) {
			rb.Kind = pb.RecordBackup_KIND_RESTORE
			rb.RecipientFingerprints = nil
		}, false},
		{"restore with recipients", func(rb *pb.RecordBackup) { rb.Kind = pb.RecordBackup_KIND_RESTORE }, true},
		{"valid passphrase", func(rb *pb.RecordBackup) {
			rb.RecipientFingerprints = nil
			rb.Passphrase = true
		}, false},
		{"empty backup ID", func(rb *pb.RecordBackup) { rb.BackupId = "" }, true},
		{"unspecified kind", func(rb *pb.RecordBackup) { rb.Kind = pb.RecordBackup_KIND_UNSPECIFIED }, true},
		{"unknown kind", func(rb *pb.RecordBackup) { rb.Kind = pb.RecordBackup_Kind(7) }, true},
		{"uppercase fingerprint", func(rb *pb.RecordBackup) {
			rb.RecipientFingerprints = []string{strings.ToUpper(testFingerprint)}
		}, true},
		{"fingerprint with non-hex character", func(rb *pb.RecordBackup) {
			rb.RecipientFingerprints = []string{"zz" + testFingerprint[2:]}
		}, true},
		{"empty fingerprint entry", func(rb *pb.RecordBackup) { rb.RecipientFingerprints = []string{""} }, true},
		{"17 recipients", func(rb *pb.RecordBackup) { rb.RecipientFingerprints = tooMany }, true},
		{"16 recipients", func(rb *pb.RecordBackup) {
			rb.RecipientFingerprints = tooMany[:MaxBackupRecipients]
		}, false},
		{"recipients and passphrase", func(rb *pb.RecordBackup) { rb.Passphrase = true }, true},
		{"neither recipients nor passphrase", func(rb *pb.RecordBackup) { rb.RecipientFingerprints = nil }, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rb := backupRecord(pb.RecordBackup_KIND_EXPORT)
			tt.mutate(rb)
			cmd, err := NewRecordBackup("rb-"+tt.name, rb)
			if tt.wantErr {
				if !errors.Is(err, ErrInvalidCommand) {
					t.Fatalf("err = %v, want ErrInvalidCommand", err)
				}
				if cmd != nil {
					t.Error("command returned with error")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if cmd.GetVersion() != BackupCommandLevel {
				t.Errorf("version = %d, want %d", cmd.GetVersion(), BackupCommandLevel)
			}
			if cmd.GetRecordBackup() == nil {
				t.Error("payload is not RecordBackup")
			}
		})
	}
}

// TestRecordBackupLevelGate covers the level: below 12 the command is rejected
// and writes no audit entry; from 12 on it writes exactly one.
func TestRecordBackupLevelGate(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		level uint32
		code  string
	}{
		{"level 11 rejects", BackupCommandLevel - 1, CodeUnsupported},
		{"level 12 accepts", BackupCommandLevel, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newAlertFSM(t, t.TempDir())
			h.setLevel(tt.level)
			cmd, err := NewRecordBackup("gate-1", backupRecord(pb.RecordBackup_KIND_EXPORT))
			if err != nil {
				t.Fatal(err)
			}
			cmd.Actor = cliActor
			res := h.apply(cmd, 5000)
			checkCode(t, res.Err, tt.code)
			entries := auditEntries(t, h)
			if tt.code != "" {
				if len(entries) != 0 {
					t.Errorf("audit entries = %d, want 0 below level %d", len(entries), BackupCommandLevel)
				}
				return
			}
			var got []store.AuditEntry
			for _, e := range entries {
				if e.Index == res.Index {
					got = append(got, e)
				}
			}
			if len(got) != 1 {
				t.Fatalf("audit entries at index %d = %d, want 1", res.Index, len(got))
			}
		})
	}
}

// TestRecordBackupAuditEntry checks the single audit entry of an export and a
// restore: action, tenant, object, actor and request ID (ADR 0038, section 3).
func TestRecordBackupAuditEntry(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		kind   pb.RecordBackup_Kind
		actor  *pb.Actor
		action string
		kindS  string
		actorK string
		actorI string
	}{
		{"export by cli", pb.RecordBackup_KIND_EXPORT, cliActor, "backup.export", "system", "system", "cli:node-1"},
		{"export by admin", pb.RecordBackup_KIND_EXPORT,
			&pb.Actor{Kind: pb.Actor_KIND_USER, Id: "u-admin", Name: "Ada"}, "backup.export", "user", "user", "u-admin"},
		{"restore by cli", pb.RecordBackup_KIND_RESTORE, cliActor, "backup.restore", "system", "system", "cli:node-1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newAlertFSM(t, t.TempDir())
			h.setLevel(BackupCommandLevel)
			rb := backupRecord(tt.kind)
			cmd, err := NewRecordBackup("audit-"+tt.name, rb)
			if err != nil {
				t.Fatal(err)
			}
			cmd.Actor = tt.actor
			res := h.apply(cmd, 7777)
			checkCode(t, res.Err, "")
			var found []store.AuditEntry
			for _, e := range auditEntries(t, h) {
				if e.Index == res.Index {
					found = append(found, e)
				}
			}
			if len(found) != 1 {
				t.Fatalf("audit entries = %d, want exactly 1", len(found))
			}
			want := store.AuditEntry{
				Index: res.Index, Sub: 0, AtMs: 7777, TenantID: store.SystemTenantID,
				ActorKind: tt.actorK, ActorID: tt.actorI, ActorName: tt.actor.GetName(),
				Action: tt.action, ObjectKind: "backup", ObjectID: rb.GetBackupId(),
				RequestID: "audit-" + tt.name,
			}
			if found[0] != want {
				t.Errorf("entry = %+v\nwant %+v", found[0], want)
			}
		})
	}
}

// TestRecordBackupActors rejects every actor other than a signed-in user or the
// local CLI, and writes nothing for them (ADR 0031, ADR 0038).
func TestRecordBackupActors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		actor *pb.Actor
	}{
		{"no actor", nil},
		{"unspecified actor", &pb.Actor{Kind: pb.Actor_KIND_UNSPECIFIED}},
		{"API token", &pb.Actor{Kind: pb.Actor_KIND_API_TOKEN, Id: "tok_abcdefghijklmnop"}},
		{"user without ID", &pb.Actor{Kind: pb.Actor_KIND_USER}},
		{"system without CLI prefix", &pb.Actor{Kind: pb.Actor_KIND_SYSTEM, Id: "node-1"}},
		{"system without ID", &pb.Actor{Kind: pb.Actor_KIND_SYSTEM}},
		{"CLI prefix without node", &pb.Actor{Kind: pb.Actor_KIND_SYSTEM, Id: "cli:"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newAlertFSM(t, t.TempDir())
			h.setLevel(BackupCommandLevel)
			cmd, err := NewRecordBackup("actor-"+strings.ReplaceAll(tt.name, " ", "-"), backupRecord(pb.RecordBackup_KIND_EXPORT))
			if err != nil {
				t.Fatal(err)
			}
			cmd.Actor = tt.actor
			checkCode(t, h.apply(cmd, 1000).Err, CodeInvalid)
			if n := len(auditEntries(t, h)); n != 0 {
				t.Errorf("audit entries = %d, want 0 for a rejected actor", n)
			}
		})
	}
}

// TestRecordBackupApplyRejects covers the checks the FSM makes on its own,
// for records that bypass the constructor: a tenant, and an invalid record.
func TestRecordBackupApplyRejects(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		tenant string
		mutate func(rb *pb.RecordBackup)
	}{
		{"tenant set", "t1", func(*pb.RecordBackup) {}},
		{"empty backup ID", "", func(rb *pb.RecordBackup) { rb.BackupId = "" }},
		{"no kind", "", func(rb *pb.RecordBackup) { rb.Kind = pb.RecordBackup_KIND_UNSPECIFIED }},
		{"bad fingerprint", "", func(rb *pb.RecordBackup) { rb.RecipientFingerprints = []string{"XYZ"} }},
		{"both recipients and passphrase", "", func(rb *pb.RecordBackup) { rb.Passphrase = true }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newAlertFSM(t, t.TempDir())
			h.setLevel(BackupCommandLevel)
			rb := backupRecord(pb.RecordBackup_KIND_EXPORT)
			tt.mutate(rb)
			cmd := &pb.Command{
				RequestId: "raw-" + strings.ReplaceAll(tt.name, " ", "-"),
				TenantId:  tt.tenant,
				Actor:     cliActor,
				Payload:   &pb.Command_RecordBackup{RecordBackup: rb},
			}
			checkCode(t, h.apply(cmd, 1000).Err, CodeInvalid)
			if n := len(auditEntries(t, h)); n != 0 {
				t.Errorf("audit entries = %d, want 0 for a rejected record", n)
			}
		})
	}
}

// TestRecordBackupDeterministic applies the same command to two independent
// FSMs and compares the result and the audit entries. Apply reads no clock and
// no randomness, so the outcome depends on the command only.
func TestRecordBackupDeterministic(t *testing.T) {
	t.Parallel()
	run := func() (ApplyResult, []store.AuditEntry) {
		h := newAlertFSM(t, t.TempDir())
		h.setLevel(BackupCommandLevel)
		cmd, err := NewRecordBackup("det-1", backupRecord(pb.RecordBackup_KIND_EXPORT))
		if err != nil {
			t.Fatal(err)
		}
		cmd.Actor = cliActor
		res := h.apply(cmd, 9000)
		checkCode(t, res.Err, "")
		return res, auditEntries(t, h)
	}
	r1, e1 := run()
	r2, e2 := run()
	if string(r1.Result) != string(r2.Result) {
		t.Errorf("results differ: %s vs %s", r1.Result, r2.Result)
	}
	if len(e1) != 1 || len(e2) != 1 || e1[0] != e2[0] {
		t.Errorf("audit entries differ: %+v vs %+v", e1, e2)
	}
}
