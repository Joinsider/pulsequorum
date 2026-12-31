// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package cluster

import (
	"context"
	"encoding/json"
	"testing"

	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/secrets"
	"github.com/joinsider/pulsequorum/internal/store"
)

func TestKeysCoverageBranches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := setupProbeAlertFSM(t, HardeningCommandLevel)

	kek1, err := secrets.LoadKEK("", "AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE=", "")
	if err != nil {
		t.Fatal(err)
	}
	kek2, err := secrets.LoadKEK("", "AgICAgICAgICAgICAgICAgICAgICAgICAgICAgICAgI=", "")
	if err != nil {
		t.Fatal(err)
	}
	// NewSecretKey with mismatched KEK fails cleanly.
	wrapped1, err := kek1.Wrap("k1", make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	stored := []store.SecretKey{{KeyID: "k1", WrappedDEK: wrapped1, KEKFingerprint: kek1.Fingerprint, CreatedMs: 1000}}
	if _, _, err := NewSecretKey("req-bad", kek2, stored); err == nil {
		t.Fatal("expected NewSecretKey mismatch error")
	}
	// RewrapSecretKeys error when previous KEK is missing.
	if _, err := RewrapSecretKeys(kek2, stored); err == nil {
		t.Fatal("expected RewrapSecretKeys error without previous KEK")
	}
	// RewrapSecretKeys success with same KEK.
	entries, err := RewrapSecretKeys(kek1, stored)
	if err != nil || len(entries) != 1 {
		t.Fatalf("RewrapSecretKeys = %d %v", len(entries), err)
	}

	// Put k1 in state so applyRotateSecretKeys and checkMasterKey exercise all paths.
	putK1, err := NewPutSecretKey("put-k1", "k1", SecretKeyDocument{WrappedDEK: wrapped1, KEKFingerprint: kek1.Fingerprint})
	if err != nil {
		t.Fatal(err)
	}
	checkCode(t, h.apply(putK1, 1000).Err, "")

	// Non-system actor rejected.
	badActor := NewRotateSecretKeys("rot-actor", entries)
	badActor.Actor = &pb.Actor{Kind: pb.Actor_KIND_USER, Id: "u1"}
	checkCode(t, h.apply(badActor, 1100).Err, CodeInvalid)

	// Empty entries rejected.
	checkCode(t, h.apply(NewRotateSecretKeys("rot-empty", nil), 1100).Err, CodeInvalid)

	// Wrong count rejected with Conflict.
	checkCode(t, h.apply(NewRotateSecretKeys("rot-cnt", []*pb.RotateSecretKeys_Entry{
		{KeyId: "k1", WrappedDek: wrapped1, KekFingerprint: kek1.Fingerprint},
		{KeyId: "k2", WrappedDek: wrapped1, KekFingerprint: kek1.Fingerprint},
	}), 1100).Err, CodeConflict)

	// Empty fingerprint rejected.
	checkCode(t, h.apply(NewRotateSecretKeys("rot-nofp", []*pb.RotateSecretKeys_Entry{
		{KeyId: "k1", WrappedDek: wrapped1},
	}), 1100).Err, CodeInvalid)

	// Mismatched fingerprint / missing ID rejected.
	checkCode(t, h.apply(NewRotateSecretKeys("rot-badentry", []*pb.RotateSecretKeys_Entry{
		{KeyId: "", WrappedDek: wrapped1, KekFingerprint: kek1.Fingerprint},
	}), 1100).Err, CodeInvalid)

	// Unknown key ID rejected with Conflict.
	checkCode(t, h.apply(NewRotateSecretKeys("rot-unknown", []*pb.RotateSecretKeys_Entry{
		{KeyId: "other", WrappedDek: wrapped1, KekFingerprint: kek1.Fingerprint},
	}), 1100).Err, CodeConflict)

	// Retiring the only active key is invalid.
	checkCode(t, h.apply(NewRotateSecretKeys("rot-noactive", []*pb.RotateSecretKeys_Entry{
		{KeyId: "k1", WrappedDek: wrapped1, KekFingerprint: kek1.Fingerprint, RetiredMs: 1100},
	}), 1100).Err, CodeInvalid)

	// Below hardening level rejected.
	hLow := setupProbeAlertFSM(t, belowHardening)
	checkCode(t, hLow.apply(NewRotateSecretKeys("rot-low", entries), 1100).Err, CodeUnsupported)

	// checkMasterKey rejects a key wrapped with another master key.
	putWrong, err := NewPutSecretKey("put-k2", "k2", SecretKeyDocument{WrappedDEK: wrapped1, KEKFingerprint: kek2.Fingerprint})
	if err != nil {
		t.Fatal(err)
	}
	checkCode(t, h.apply(putWrong, 1200).Err, CodeConflict)

	// applyReencryptSecrets validation branches.
	checkCode(t, hLow.apply(NewReencryptSecrets("re-low", ReencryptTarget{Kind: pb.ReencryptSecrets_KIND_MONITOR, TenantID: "t1", ID: "m1"}, map[string]string{"a": "b"}), 1300).Err, CodeUnsupported)

	reActor := NewReencryptSecrets("re-actor", ReencryptTarget{Kind: pb.ReencryptSecrets_KIND_MONITOR, TenantID: "t1", ID: "m1"}, map[string]string{"a": "b"})
	reActor.Actor = &pb.Actor{Kind: pb.Actor_KIND_USER, Id: "u1"}
	checkCode(t, h.apply(reActor, 1300).Err, CodeInvalid)

	checkCode(t, h.apply(NewReencryptSecrets("re-empty", ReencryptTarget{Kind: pb.ReencryptSecrets_KIND_MONITOR, TenantID: "t1"}, map[string]string{"a": "b"}), 1300).Err, CodeInvalid)
	checkCode(t, h.apply(NewReencryptSecrets("re-badval", ReencryptTarget{Kind: pb.ReencryptSecrets_KIND_MONITOR, TenantID: "t1", ID: "m1"}, map[string]string{"a": "not-encrypted"}), 1300).Err, CodeInvalid)

	// Encrypt with active key k1 and test missing target / unknown kind / mismatch.
	ring := secrets.NewKeyring(kek1, h.st.ListSecretKeys)
	if err := ring.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	encNew, err := ring.Encrypt([]byte("v"), "aad")
	if err != nil {
		t.Fatal(err)
	}
	checkCode(t, h.apply(NewReencryptSecrets("re-unknown-kind", ReencryptTarget{Kind: pb.ReencryptSecrets_Kind(99), TenantID: "t1", ID: "m1"}, map[string]string{"old": encNew}), 1300).Err, CodeInvalid)
	checkCode(t, h.apply(NewReencryptSecrets("re-missing-mon", ReencryptTarget{Kind: pb.ReencryptSecrets_KIND_MONITOR, TenantID: "t1", ID: "missing"}, map[string]string{"old": encNew}), 1300).Err, CodeNotFound)
	checkCode(t, h.apply(NewReencryptSecrets("re-missing-ch", ReencryptTarget{Kind: pb.ReencryptSecrets_KIND_CHANNEL, TenantID: "t1", ID: "missing"}, map[string]string{"old": encNew}), 1300).Err, CodeNotFound)
	checkCode(t, h.apply(NewReencryptSecrets("re-missing-sk", ReencryptTarget{Kind: pb.ReencryptSecrets_KIND_SIGNING_KEY, ID: "missing"}, map[string]string{"old": encNew}), 1300).Err, CodeNotFound)

	// Channel & signing key reencrypt mismatch returns Conflict.
	chDoc := ChannelDocument{Name: "ch", Kind: "webhook", URLEnc: encNew, Events: []string{"down"}}
	checkCode(t, h.apply(must(NewPutChannel("ch-1", "t1", "ch1", chDoc, 0)), 1350).Err, "")
	checkCode(t, h.apply(NewReencryptSecrets("re-ch-stale", ReencryptTarget{Kind: pb.ReencryptSecrets_KIND_CHANNEL, TenantID: "t1", ID: "ch1"}, map[string]string{"old-missing": encNew}), 1400).Err, CodeConflict)
	checkCode(t, h.apply(NewReencryptSecrets("re-ch-ok", ReencryptTarget{Kind: pb.ReencryptSecrets_KIND_CHANNEL, TenantID: "t1", ID: "ch1"}, map[string]string{encNew: encNew}), 1450).Err, "")
}

func TestStatusPagesAndTenantCoverageBranches(t *testing.T) {
	t.Parallel()
	h := setupProbeAlertFSM(t, HardeningCommandLevel)

	// Status page bad JSON, API token actor, missing monitor.
	badJSON := stamp(&pb.Command{
		RequestId: "sp-badjson", TenantId: "t1",
		Payload: &pb.Command_PutStatusPage{PutStatusPage: &pb.PutStatusPage{Id: "sp1", DocumentJson: []byte("{bad")}},
	})
	checkCode(t, h.apply(badJSON, 2000).Err, CodeInvalid)

	tokenActor := must(NewPutStatusPage("sp-tok", "t1", "sp1", StatusPageDocument{
		Slug: "status-one", Title: "One", Language: "en", Timezone: "UTC",
	}, 0))
	tokenActor.Actor = &pb.Actor{Kind: pb.Actor_KIND_API_TOKEN, Id: "tok1"}
	checkCode(t, h.apply(tokenActor, 2000).Err, CodeInvalid)

	badMon := must(NewPutStatusPage("sp-mon", "t1", "sp1", StatusPageDocument{
		Slug: "status-one", Title: "One", Language: "en", Timezone: "UTC",
		Groups: []store.StatusPageGroup{{Name: "g", Entries: []store.StatusPageEntry{{MonitorID: "missing", Name: "m"}}}},
	}, 0))
	checkCode(t, h.apply(badMon, 2000).Err, CodeInvalid)

	// Create, publish, rename (reserves old slug), withdraw, delete.
	checkCode(t, h.apply(must(NewPutStatusPage("sp-create", "t1", "sp1", StatusPageDocument{
		Slug: "slug-old", Title: "One", Language: "en", Timezone: "UTC",
	}, 0)), 2000).Err, "")
	checkCode(t, h.apply(NewSetStatusPagePublished("sp-empty-id", "t1", "", true, 1), 2050).Err, CodeInvalid)
	checkCode(t, h.apply(NewSetStatusPagePublished("sp-pub", "t1", "sp1", true, 1), 2100).Err, "")
	checkCode(t, h.apply(must(NewPutStatusPage("sp-rename", "t1", "sp1", StatusPageDocument{
		Slug: "slug-new", Title: "One", Language: "en", Timezone: "UTC",
	}, 2)), 2200).Err, "")
	// Another tenant cannot claim slug-old during tombstone TTL.
	checkCode(t, h.apply(must(NewPutStatusPage("sp-steal", "t2", "sp2", StatusPageDocument{
		Slug: "slug-old", Title: "Two", Language: "en", Timezone: "UTC",
	}, 0)), 2300).Err, CodeConflict)
	// Withdraw non-existent page returns NotFound.
	checkCode(t, h.apply(NewSetStatusPagePublished("sp-unpub-miss", "t1", "missing", false, 1), 2350).Err, CodeNotFound)
	// Withdraw and delete reserves slug-new too.
	checkCode(t, h.apply(NewSetStatusPagePublished("sp-unpub", "t1", "sp1", false, 3), 2400).Err, "")
	checkCode(t, h.apply(NewDeleteStatusPage("sp-del", "t1", "sp1"), 2500).Err, "")
	checkCode(t, h.apply(must(NewPutStatusPage("sp-steal2", "t2", "sp2", StatusPageDocument{
		Slug: "slug-new", Title: "Two", Language: "en", Timezone: "UTC",
	}, 0)), 2600).Err, CodeConflict)

	// Alerts / commands hardening branches.
	hLow := setupProbeAlertFSM(t, belowHardening)
	lowCh := must(NewPutChannel("ch-low", "t1", "ch-low", ChannelDocument{
		Name: "c", Kind: "webhook", URLEnc: "enc:v1:k:x", Events: []string{"down"},
		WebhookTemplateSecrets: map[string]string{"s": "enc:v1:k:y"},
	}, 0))
	if lowCh.Version != HardeningCommandLevel {
		t.Fatalf("expected Version %d, got %d", HardeningCommandLevel, lowCh.Version)
	}
	checkCode(t, hLow.apply(lowCh, 2700).Err, CodeNotEnabled)

	plainSec := must(NewPutChannel("ch-plain", "t1", "ch-plain", ChannelDocument{
		Name: "c", Kind: "webhook", URLEnc: "enc:v1:k:x", Events: []string{"down"},
		WebhookTemplateSecrets: map[string]string{"s": "plaintext"},
	}, 0))
	checkCode(t, h.apply(plainSec, 2700).Err, CodeInvalid)

	// Audit pruning validation and incident retention branches.
	checkCode(t, h.apply(NewPruneAuditWithIncidents(1000, 1000, 5000), 3000).Err, CodeInvalid)
	checkCode(t, hLow.apply(NewPruneAuditWithIncidents(1001, 1001, 500), 3000).Err, CodeUnsupported)
	checkCode(t, h.apply(NewPruneAuditWithIncidents(1002, 1002, 500), 3000).Err, "")

	// Tenant admin branches: org rebind & delete tenant with published status page.
	upd := adminCommand("upd-bad-name", actorSystem, &pb.UpdateTenant{TenantId: "t1", Name: ptrStr("")})
	checkCode(t, h.apply(upd, 3100).Err, CodeInvalid)
	updOrg := adminCommand("upd-org-1", actorSystem, &pb.UpdateTenant{TenantId: "t1", OrgId: ptrStr("123456")})
	checkCode(t, h.apply(updOrg, 3150).Err, "")
	updOrg2 := adminCommand("upd-org-2", actorSystem, &pb.UpdateTenant{TenantId: "t1", OrgId: ptrStr("654321")})
	checkCode(t, h.apply(updOrg2, 3200).Err, "")
	// Delete requires suspension first.
	checkCode(t, h.apply(adminCommand("del-nosusp", actorSystem, &pb.DeleteTenant{TenantId: "t1"}), 3250).Err, CodeConflict)
	checkCode(t, h.apply(must(NewPutStatusPage("sp-t1-del", "t1", "sp-del-1", StatusPageDocument{
		Slug: "tenant-gone", Title: "Gone", Language: "en", Timezone: "UTC",
	}, 0)), 3260).Err, "")
	checkCode(t, h.apply(NewSetStatusPagePublished("sp-t1-pub", "t1", "sp-del-1", true, 1), 3270).Err, "")
	checkCode(t, h.apply(adminCommand("susp-t1", actorSystem, &pb.SetTenantSuspended{TenantId: "t1", Suspended: true}), 3300).Err, "")
	checkCode(t, h.apply(adminCommand("del-t1", actorSystem, &pb.DeleteTenant{TenantId: "t1"}), 3350).Err, "")

	// Provision tenant limit exceeded.
	checkCode(t, h.apply(NewProvisionTenant("auto-over", "Auto", "default", "999999", 0), 3400).Err, CodeLimitExceeded)

	// Carotation keep_issued_serials validation.
	badKeep := stamp(&pb.Command{
		RequestId: "ca-bad-keep",
		Actor:     &pb.Actor{Kind: pb.Actor_KIND_SYSTEM},
		Payload: &pb.Command_AddClusterCa{AddClusterCa: &pb.AddClusterCA{
			Fingerprint: "fp", CertDer: []byte{1}, KeyEnc: "enc:k", KeepIssuedSerials: []string{"NOT-HEX"}, Emergency: true,
		}},
	})
	_ = json.RawMessage(nil)
	checkCode(t, h.apply(badKeep, 3500).Err, CodeInvalid)
	nonEmergKeep := stamp(&pb.Command{
		RequestId: "ca-nonemerg-keep",
		Actor:     &pb.Actor{Kind: pb.Actor_KIND_SYSTEM},
		Payload: &pb.Command_AddClusterCa{AddClusterCa: &pb.AddClusterCA{
			Fingerprint: "fp", CertDer: []byte{1}, KeyEnc: "enc:k", KeepIssuedSerials: []string{"0a"}, Emergency: false,
		}},
	})
	checkCode(t, h.apply(nonEmergKeep, 3500).Err, CodeInvalid)
}

func ptrStr(s string) *string { return &s }
