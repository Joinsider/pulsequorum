// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package cluster

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/pki"
	"github.com/joinsider/pulsequorum/internal/store"
)

// Tests of the FSM rules of command level 17 (ADR 0049). Each rule is checked
// at the level and just below it, because a voter of the previous version does
// not know the rule and both have to end in the same state.

const belowHardening = HardeningCommandLevel - 1

// TestMaintenanceWindowCap covers audit #34 and #113: the FSM caps the windows
// of a tenant, but an existing window can still be changed.
func TestMaintenanceWindowCap(t *testing.T) {
	t.Parallel()
	doc := MaintenanceDocument{Name: "w", Active: true, Schedule: store.MaintenanceSchedule{
		Kind: store.ScheduleOnce, StartsMs: 1000, EndsMs: 2000,
	}}
	for _, tt := range []struct {
		level uint32
		code  string
	}{{belowHardening, ""}, {HardeningCommandLevel, CodeLimitExceeded}} {
		t.Run(fmt.Sprint(tt.level), func(t *testing.T) {
			t.Parallel()
			h := setupProbeAlertFSM(t, tt.level)
			put := func(tenantID, id string, rev uint64, code string) {
				t.Helper()
				req := fmt.Sprintf("%s-%s-%d", tenantID, id, rev)
				checkCode(t, h.apply(must(NewPutMaintenanceWindow(req, tenantID, id, doc, rev)), 5000).Err, code)
			}
			for i := range MaxMaintenanceWindowsPerTenant {
				put("t1", fmt.Sprint("w", i), 0, "")
			}
			put("t1", "one-more", 0, tt.code)
			put("t1", "w0", 1, "")
			put("t2", "other", 0, "")
		})
	}
}

// TestCreateSessionPinsTheVerifiedUser covers audit #46 and #104: a login that
// races a change of the user does not leave a live session.
func TestCreateSessionPinsTheVerifiedUser(t *testing.T) {
	t.Parallel()
	r := newReplica(t)
	setReplicaLevel(t, r, HardeningCommandLevel)
	u := r.createUser("u1", userDoc("ada", "tenant-admin"))
	const expires = int64(10_000_000)
	tests := []struct {
		name string
		rev  uint64
		hash string
		code string
	}{
		{"verified user", u.Revision, u.PasswordHash, ""},
		{"older revision", u.Revision + 1, u.PasswordHash, CodeConflict},
		{"changed password", u.Revision, u.PasswordHash + "x", CodeConflict},
	}
	for i, tt := range tests {
		cmd := NewCreateSessionChecked(fmt.Sprint("s", i), u.TenantID, u.ID, sha256Hex(tt.name), fmt.Sprint("fam", i), expires, SessionCheck{ExpectedUserRevision: tt.rev, ExpectedPasswordHash: tt.hash})
		if cmd.GetVersion() != HardeningCommandLevel {
			t.Errorf("%s: version = %d", tt.name, cmd.GetVersion())
		}
		checkCode(t, r.apply(cmd, 2000).Err, tt.code)
	}
}

func setReplicaLevel(t *testing.T, r *replica, level uint32) {
	t.Helper()
	if res := r.apply(NewSetFeatureLevel("level", level), 1000); res.Err != nil {
		t.Fatal(res.Err)
	}
}

// TestDeleteUserAtRevision covers audit #119: a delete does not hit a user that
// changed after the permission check.
func TestDeleteUserAtRevision(t *testing.T) {
	t.Parallel()
	r := newReplica(t)
	setReplicaLevel(t, r, HardeningCommandLevel)
	r.createUser("admin", userDoc("root", platformAdmin))
	u := r.createUser("u1", userDoc("ada", "tenant-editor"))
	promoted := must(NewPutUser("promote", u.TenantID, u.ID, userDoc("ada", platformAdmin), u.Revision))
	if res := r.apply(promoted, 2000); res.Err != nil {
		t.Fatal(res.Err)
	}
	checkCode(t, r.apply(NewDeleteUserAtRevision("del-1", u.TenantID, u.ID, u.Revision), 2000).Err, CodeConflict)
	checkCode(t, r.apply(NewDeleteUserAtRevision("del-2", u.TenantID, u.ID, u.Revision+1), 2000).Err, "")
}

// TestTenantRebindDeletesAPITokens covers audit #47: the previous organization
// keeps no access, also not through a token created during the change.
func TestTenantRebindDeletesAPITokens(t *testing.T) {
	t.Parallel()
	for _, level := range []uint32{belowHardening, HardeningCommandLevel} {
		t.Run(fmt.Sprint(level), func(t *testing.T) {
			t.Parallel()
			h := tokenFSMAt(t, level)
			rebind := func(req, org string) {
				t.Helper()
				h.adminDo(tokenIssuedMs, req, actorSystem, &pb.UpdateTenant{TenantId: "t1", OrgId: &org}, "")
			}
			rebind("bind", "org-a")
			checkCode(t, h.apply(createTokenCmd("c1", "t1", validTokenPayload(1)), tokenIssuedMs).Err, "")
			checkCode(t, h.apply(createTokenCmd("c2", "t2", validTokenPayload(2)), tokenIssuedMs).Err, "")
			rebind("rebind", "org-b")

			wantLeft := 0
			if level < HardeningCommandLevel {
				wantLeft = 1
			}
			if got := len(h.tokens("t1")); got != wantLeft {
				t.Errorf("tokens of the rebound tenant = %d, want %d", got, wantLeft)
			}
			if got := len(h.tokens("t2")); got != 1 {
				t.Errorf("tokens of the other tenant = %d, want 1", got)
			}
			if level < HardeningCommandLevel {
				return
			}
			late := validTokenPayload(3)
			late.ExpectedOrgId = "org-a"
			checkCode(t, h.apply(createTokenCmd("c3", "t1", late), tokenIssuedMs).Err, CodeConflict)
			current := validTokenPayload(4)
			current.ExpectedOrgId = "org-b"
			checkCode(t, h.apply(createTokenCmd("c4", "t1", current), tokenIssuedMs).Err, "")
			rebind("unbind", "")
			if got := len(h.tokens("t1")); got != 0 {
				t.Errorf("tokens after the tenant was unbound = %d, want 0", got)
			}
		})
	}
}

// joinToken applies a join token created by creator and checks the outcome.
func joinToken(t *testing.T, r *replica, id, creator, caFingerprint, code string) {
	t.Helper()
	cmd := must(NewPutJoinToken("put-"+id, id, JoinTokenDocument{
		SecretHash: pki.HashSecret(id), Role: "voter", ExpiresMs: 5_000 + time.Hour.Milliseconds(),
		CAFingerprint: caFingerprint, CreatedByUserID: creator,
	}))
	checkCode(t, r.apply(cmd, 5_000).Err, code)
}

func tokenExists(t *testing.T, r *replica, id string) bool {
	t.Helper()
	_, err := r.st.GetJoinToken(t.Context(), id)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		t.Fatal(err)
	}
	return err == nil
}

// TestJoinTokenPinsTheActiveCA covers audit #114.
func TestJoinTokenPinsTheActiveCA(t *testing.T) {
	t.Parallel()
	r := newReplica(t)
	setReplicaLevel(t, r, HardeningCommandLevel)
	ca, keyEnc := testCA(t, "cluster-1")
	fp := pki.Fingerprint(ca.Cert)
	if res := r.apply(must(NewPutClusterCA("ca", fp, caDoc(ca, keyEnc))), 1000); res.Err != nil {
		t.Fatal(res.Err)
	}
	joinToken(t, r, "active", "u1", fp, "")
	joinToken(t, r, "stale", "u1", strings.Repeat("a", 64), CodeConflict)
}

// TestJoinTokensEndWithTheirCreator covers audit #44 and #45: open tokens of a
// user go when the user is deleted, disabled or demoted. Used ones stay, since
// they document an enrollment.
func TestJoinTokensEndWithTheirCreator(t *testing.T) {
	t.Parallel()
	disabled := userDoc("ada", platformAdmin)
	disabled.Disabled = true
	renamed := userDoc("ada", platformAdmin)
	renamed.DisplayName = "Ada L."
	tests := []struct {
		name  string
		level uint32
		cmd   func(u store.User) *pb.Command
		gone  bool
	}{
		{"deleted", HardeningCommandLevel, func(u store.User) *pb.Command { return NewDeleteUser("x", u.TenantID, u.ID) }, true},
		{"disabled", HardeningCommandLevel, func(u store.User) *pb.Command {
			return must(NewPutUser("x", u.TenantID, u.ID, disabled, u.Revision))
		}, true},
		{"demoted", HardeningCommandLevel, func(u store.User) *pb.Command {
			return must(NewPutUser("x", u.TenantID, u.ID, userDoc("ada", "tenant-admin"), u.Revision))
		}, true},
		{"renamed", HardeningCommandLevel, func(u store.User) *pb.Command {
			return must(NewPutUser("x", u.TenantID, u.ID, renamed, u.Revision))
		}, false},
		{"deleted below the level", belowHardening, func(u store.User) *pb.Command { return NewDeleteUser("x", u.TenantID, u.ID) }, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := newReplica(t)
			setReplicaLevel(t, r, tt.level)
			r.createUser("root", userDoc("root", platformAdmin))
			u := r.createUser("u1", userDoc("ada", platformAdmin))
			joinToken(t, r, "open", u.ID, "", "")
			joinToken(t, r, "used", u.ID, "", "")
			joinToken(t, r, "foreign", "root", "", "")
			checkCode(t, r.apply(NewRedeemJoinToken("redeem", "used", pki.HashSecret("used"), "node-9"), 6_000).Err, "")
			checkCode(t, r.apply(tt.cmd(u), 7_000).Err, "")
			if got := tokenExists(t, r, "open"); got == tt.gone {
				t.Errorf("open token exists = %v, want %v", got, !tt.gone)
			}
			if !tokenExists(t, r, "used") || !tokenExists(t, r, "foreign") {
				t.Error("a used token or a token of another user was deleted")
			}
		})
	}
}

// TestJoinTokenCreatorIsNotStoredBelowTheLevel keeps voters equal during a
// rolling update: the previous version ignores the creator.
func TestJoinTokenCreatorIsNotStoredBelowTheLevel(t *testing.T) {
	t.Parallel()
	for level, want := range map[uint32]string{belowHardening: "", HardeningCommandLevel: "u1"} {
		r := newReplica(t)
		setReplicaLevel(t, r, level)
		joinToken(t, r, "tok", "u1", "", "")
		got, err := r.st.GetJoinToken(t.Context(), "tok")
		if err != nil || got.CreatedByUserID != want {
			t.Errorf("level %d: creator = %q, %v; want %q", level, got.CreatedByUserID, err, want)
		}
	}
}

// TestPrivateProbeQuotaCountsRedeemedTokens covers audit #116 and #117: a
// redeemed token whose probe has not registered yet still uses the quota.
func TestPrivateProbeQuotaCountsRedeemedTokens(t *testing.T) {
	t.Parallel()
	for level, code := range map[uint32]string{belowHardening: "", HardeningCommandLevel: CodeLimitExceeded} {
		h := setupProbeAlertFSM(t, level)
		h.putPlan(1100, "quota", `{"maxPrivateProbes":1}`)
		h.createTenant(1100, "tq", "quota")
		first := probeTokenCommand(t, "r1", "tok-1", "tq")
		checkCode(t, h.apply(withActor(first, userActor()), 10_000).Err, "")
		stored, err := h.st.GetJoinToken(h.ctx, "tok-1")
		if err != nil {
			t.Fatal(err)
		}
		checkCode(t, h.apply(NewRedeemJoinToken("r2", "tok-1", stored.SecretHash, "probe-1"), 10_001).Err, "")
		second := probeTokenCommand(t, "r3", "tok-2", "tq")
		checkCode(t, h.apply(withActor(second, userActor()), 10_002).Err, code)

		register := func(req, id, code string) {
			t.Helper()
			checkCode(t, h.apply(NewRegisterProbe(req, store.Node{ID: id, Name: id, OwnerTenantID: "tq"}), 10_003).Err, code)
		}
		register("r4", "probe-1", "")
		register("r5", "probe-2", code)
		register("r6", "probe-1", "") // a restart of the registered probe
	}
}

// TestRecordPushIgnoresReplacedToken covers audit #118.
func TestRecordPushIgnoresReplacedToken(t *testing.T) {
	t.Parallel()
	h := newAlertFSM(t, t.TempDir())
	h.setLevel(HardeningCommandLevel)
	h.putSystemTenant(1000)
	h.putTenant(1000, "t1")
	h.putPushMonitor(1000, "t1", "push-1")
	oldHash, newHash := sha256Hex("old"), sha256Hex("new")
	for i, hash := range []string{oldHash, newHash} {
		cmd := NewSetPushToken(fmt.Sprint("set", i), "t1", "push-1", hash)
		cmd.Actor = userActor()
		checkCode(t, h.apply(cmd, 2000).Err, "")
	}
	record := func(hash string, at int64) int64 {
		t.Helper()
		p := pushOf("t1", "push-1", at, false, "")
		p.TokenHash = hash
		cmd := NewRecordPushes([]store.Push{p})
		if cmd.GetVersion() != HardeningCommandLevel {
			t.Errorf("version = %d", cmd.GetVersion())
		}
		checkCode(t, h.apply(cmd, at).Err, "")
		got, err := h.st.GetPushMonitor(h.ctx, "t1", "push-1")
		if err != nil {
			t.Fatal(err)
		}
		return got.LastMs
	}
	if last := record(oldHash, 3000); last != 0 {
		t.Errorf("a push with the replaced token was stored at %d", last)
	}
	if last := record(newHash, 3001); last != 3001 {
		t.Errorf("last push = %d, want 3001", last)
	}
}

// TestStatusPageSlugReservation covers audit #120: a slug that was public stays
// with its tenant for the TTL, whichever way the page went away.
func TestStatusPageSlugReservation(t *testing.T) {
	t.Parallel()
	ttl := StatusPageSlugTombstoneTTL.Milliseconds()
	tests := []struct {
		name  string
		level uint32
		// leave gives up the slug "shop" of page p1 of t1 (revision 2, public).
		leave    func(h *alertFSM)
		reserved bool
	}{
		{"deleted", HardeningCommandLevel, func(h *alertFSM) {
			h.deleteStatusPage(6000, "del", "t1", "p1", "")
		}, true},
		{"withdrawn, then deleted", HardeningCommandLevel, func(h *alertFSM) {
			h.publishStatusPage(6000, "un", "t1", "p1", false, 2, "")
			h.deleteStatusPage(6000, "del", "t1", "p1", "")
		}, true},
		{"withdrawn, edited, then deleted", HardeningCommandLevel, func(h *alertFSM) {
			h.publishStatusPage(6000, "un", "t1", "p1", false, 2, "")
			h.putStatusPage(6000, "edit", "t1", "p1", docOn("shop", "m2"), 3, "")
			h.deleteStatusPage(6000, "del", "t1", "p1", "")
		}, true},
		{"renamed", HardeningCommandLevel, func(h *alertFSM) {
			h.putStatusPage(6000, "ren", "t1", "p1", validStatusDoc("shop-2"), 2, "")
		}, true},
		{"tenant deleted", HardeningCommandLevel, func(h *alertFSM) {
			h.suspendTenant(6000, "t1", true)
			h.adminDo(6000, "deltenant", actorSystem, &pb.DeleteTenant{TenantId: "t1"}, "")
		}, true},
		{"deleted below the level", belowHardening, func(h *alertFSM) {
			h.deleteStatusPage(6000, "del", "t1", "p1", "")
		}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := statusFSM(t)
			if tt.level > StatusPageCommandLevel {
				h.setLevel(tt.level)
			}
			h.putStatusPage(5000, "create", "t1", "p1", validStatusDoc("shop"), 0, "")
			h.publishStatusPage(5000, "pub", "t1", "p1", true, 1, "")
			tt.leave(h)

			code := ""
			if tt.reserved {
				code = CodeConflict
			}
			h.putStatusPage(6000+ttl-1, "take", "t2", "p2", docOn("shop", "x1"), 0, code)
			if tt.reserved {
				h.putStatusPage(6000+ttl, "take-later", "t2", "p2", docOn("shop", "x1"), 0, "")
			}
		})
	}
}

// TestStatusPageSlugOfDraftIsFree: a page that was never public reserves nothing,
// and the owner can use its own reserved slug at once.
func TestStatusPageSlugOfDraftIsFree(t *testing.T) {
	t.Parallel()
	h := statusFSM(t)
	h.setLevel(HardeningCommandLevel)
	h.putStatusPage(5000, "draft", "t1", "p1", validStatusDoc("draft"), 0, "")
	h.deleteStatusPage(5000, "del-draft", "t1", "p1", "")
	h.putStatusPage(5001, "free", "t2", "p2", docOn("draft", "x1"), 0, "")

	h.putStatusPage(5000, "c", "t1", "p3", validStatusDoc("own"), 0, "")
	h.publishStatusPage(5000, "p", "t1", "p3", true, 1, "")
	h.deleteStatusPage(5000, "d", "t1", "p3", "")
	h.putStatusPage(5001, "again", "t1", "p4", validStatusDoc("own"), 0, "")
}

// TestRevokedProbesArePruned covers audit #115: the entry of a probe goes once
// its certificates have expired; the entry of a voter stays.
func TestRevokedProbesArePruned(t *testing.T) {
	t.Parallel()
	h := setupProbeAlertFSM(t, HardeningCommandLevel)
	h.do(NewRegisterProbe("reg", store.Node{ID: "probe-1", Name: "p"}), 2000, nil)
	h.do(NewRegisterNode("reg-v", store.Node{ID: "voter-1", Name: "v", Role: store.NodeRoleVoter}), 2000, nil)
	h.do(NewRevokeNode("rev-p", "probe-1"), 3000, nil)
	h.do(NewRevokeNode("rev-v", "voter-1"), 3000, nil)
	ids := func() string {
		t.Helper()
		list, err := h.st.ListRevokedNodes(h.ctx)
		if err != nil {
			t.Fatal(err)
		}
		out := ""
		for _, n := range list {
			out += n.NodeID + ":" + n.Role + " "
		}
		return out
	}
	if got := ids(); got != "probe-1:probe voter-1:voter " {
		t.Fatalf("revoked = %q", got)
	}
	expired := 3000 + revokedProbeFallbackTTLMs
	h.do(NewPruneAudit(1, 1), expired-1, nil)
	if got := ids(); !strings.Contains(got, "probe-1") {
		t.Errorf("revoked before the expiry = %q", got)
	}
	h.do(NewPruneAudit(2, 2), expired, nil)
	if got := ids(); got != "voter-1:voter " {
		t.Errorf("revoked after the expiry = %q", got)
	}
}

// TestRotateSecretKeysApply covers the FSM part of the master key rotation: all
// data keys change together or none does.
func TestRotateSecretKeysApply(t *testing.T) {
	t.Parallel()
	entry := func(id, fp string) *pb.RotateSecretKeys_Entry {
		return &pb.RotateSecretKeys_Entry{KeyId: id, WrappedDek: []byte("new-" + id), KekFingerprint: fp}
	}
	retired := func(e *pb.RotateSecretKeys_Entry) *pb.RotateSecretKeys_Entry { e.RetiredMs = 2500; return e }
	tests := []struct {
		name  string
		level uint32
		keys  []*pb.RotateSecretKeys_Entry
		actor pb.Actor_Kind
		code  string
	}{
		{"all keys", HardeningCommandLevel, []*pb.RotateSecretKeys_Entry{entry("k1", "new"), entry("k2", "new")}, pb.Actor_KIND_SYSTEM, ""},
		{"below the level", belowHardening, []*pb.RotateSecretKeys_Entry{entry("k1", "new"), entry("k2", "new")}, pb.Actor_KIND_SYSTEM, CodeUnsupported},
		{"by a user", HardeningCommandLevel, []*pb.RotateSecretKeys_Entry{entry("k1", "new"), entry("k2", "new")}, pb.Actor_KIND_USER, CodeInvalid},
		{"none", HardeningCommandLevel, nil, pb.Actor_KIND_SYSTEM, CodeInvalid},
		{"one key missing", HardeningCommandLevel, []*pb.RotateSecretKeys_Entry{entry("k1", "new")}, pb.Actor_KIND_SYSTEM, CodeConflict},
		{"duplicate", HardeningCommandLevel, []*pb.RotateSecretKeys_Entry{entry("k1", "new"), entry("k1", "new")}, pb.Actor_KIND_SYSTEM, CodeConflict},
		{"unknown key", HardeningCommandLevel, []*pb.RotateSecretKeys_Entry{entry("k1", "new"), entry("k9", "new")}, pb.Actor_KIND_SYSTEM, CodeConflict},
		{"all retired", HardeningCommandLevel, []*pb.RotateSecretKeys_Entry{retired(entry("k1", "new")), retired(entry("k2", "new"))}, pb.Actor_KIND_SYSTEM, CodeInvalid},
		{"two master keys", HardeningCommandLevel, []*pb.RotateSecretKeys_Entry{entry("k1", "new"), entry("k2", "other")}, pb.Actor_KIND_SYSTEM, CodeInvalid},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := setupProbeAlertFSM(t, tt.level)
			for i, id := range []string{"k1", "k2"} {
				h.do(must(NewPutSecretKey("put-"+id, id, SecretKeyDocument{WrappedDEK: []byte("old-" + id), KEKFingerprint: "old"})), int64(2000+i), nil)
			}
			cmd := NewRotateSecretKeys("rotate", tt.keys)
			cmd.Actor.Kind = tt.actor
			checkCode(t, h.apply(cmd, 3000).Err, tt.code)
			got, err := h.st.ListSecretKeys(h.ctx)
			if err != nil {
				t.Fatal(err)
			}
			want := "old"
			if tt.code == "" {
				want = "new"
			}
			for i, k := range got {
				if k.KEKFingerprint != want || string(k.WrappedDEK) != want+"-"+k.KeyID || k.CreatedMs != int64(2000+i) {
					t.Errorf("key %s = %+v, want master key %q", k.KeyID, k, want)
				}
			}
		})
	}
}

// TestTemplateSecretsNeedTheLevel covers audit #90: older voters would drop the
// field silently, so the command itself needs the level.
func TestTemplateSecretsNeedTheLevel(t *testing.T) {
	t.Parallel()
	doc := channel(store.EventDown)
	if v := must(NewPutChannel("r", "t1", "c1", doc, 0)).GetVersion(); v >= HardeningCommandLevel {
		t.Errorf("version without secrets = %d", v)
	}
	doc.WebhookTemplateSecrets = map[string]string{"Key": "enc:v1:k:AA"}
	cmd := must(NewPutChannel("r1", "t1", "c1", doc, 0))
	if cmd.GetVersion() != HardeningCommandLevel {
		t.Errorf("version with secrets = %d", cmd.GetVersion())
	}
	h := setupProbeAlertFSM(t, HardeningCommandLevel)
	checkCode(t, h.apply(cmd, 2000).Err, "")
	if got := h.channelOf("t1", "c1").WebhookTemplateSecrets["Key"]; got != "enc:v1:k:AA" {
		t.Errorf("stored secret = %q", got)
	}
	doc.WebhookTemplateSecrets = map[string]string{"Key": "plain"}
	checkCode(t, h.apply(must(NewPutChannel("r2", "t1", "c2", doc, 0)), 2000).Err, CodeInvalid)
}

// TestDataKeyUnderAnotherMasterKey: a voter that missed the master key rotation
// must not store a data key the others cannot read (ADR 0049).
func TestDataKeyUnderAnotherMasterKey(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		level uint32
		code  string
	}{{belowHardening, ""}, {HardeningCommandLevel, CodeConflict}} {
		h := setupProbeAlertFSM(t, tt.level)
		h.do(must(NewPutSecretKey("a", "k1", SecretKeyDocument{WrappedDEK: []byte("w"), KEKFingerprint: "new"})), 2000, nil)
		checkCode(t, h.apply(must(NewPutSecretKey("b", "k2", SecretKeyDocument{WrappedDEK: []byte("w"), KEKFingerprint: "old"})), 2001).Err, tt.code)
		checkCode(t, h.apply(must(NewPutSecretKey("c", "k3", SecretKeyDocument{WrappedDEK: []byte("w"), KEKFingerprint: "new"})), 2002).Err, "")
	}
}

// TestReencryptSecrets covers the compare-and-swap of a data key rotation.
func TestReencryptSecrets(t *testing.T) {
	t.Parallel()
	const oldURL, oldHeader, fresh = "enc:v1:k1:AA", "enc:v1:k1:BB", "enc:v1:k2:CC"
	target := ReencryptTarget{Kind: pb.ReencryptSecrets_KIND_CHANNEL, TenantID: "t1", ID: "c1"}
	tests := []struct {
		name   string
		level  uint32
		target ReencryptTarget
		values map[string]string
		actor  pb.Actor_Kind
		code   string
	}{
		{"replaced", HardeningCommandLevel, target, map[string]string{oldURL: fresh}, pb.Actor_KIND_SYSTEM, ""},
		{"below the level", belowHardening, target, map[string]string{oldURL: fresh}, pb.Actor_KIND_SYSTEM, CodeUnsupported},
		{"by a user", HardeningCommandLevel, target, map[string]string{oldURL: fresh}, pb.Actor_KIND_USER, CodeInvalid},
		{"changed meanwhile", HardeningCommandLevel, target, map[string]string{oldURL: fresh, "enc:v1:k1:ZZ": fresh}, pb.Actor_KIND_SYSTEM, CodeConflict},
		{"plaintext", HardeningCommandLevel, target, map[string]string{oldURL: "https://x"}, pb.Actor_KIND_SYSTEM, CodeInvalid},
		{"retired key", HardeningCommandLevel, target, map[string]string{oldURL: "enc:v1:k1:DD"}, pb.Actor_KIND_SYSTEM, CodeInvalid},
		{"unknown key", HardeningCommandLevel, target, map[string]string{oldURL: "enc:v1:k9:DD"}, pb.Actor_KIND_SYSTEM, CodeInvalid},
		{"nothing", HardeningCommandLevel, target, nil, pb.Actor_KIND_SYSTEM, CodeInvalid},
		{"other tenant", HardeningCommandLevel, ReencryptTarget{Kind: target.Kind, TenantID: "t2", ID: "c1"}, map[string]string{oldURL: fresh}, pb.Actor_KIND_SYSTEM, CodeNotFound},
		{"no kind", HardeningCommandLevel, ReencryptTarget{TenantID: "t1", ID: "c1"}, map[string]string{oldURL: fresh}, pb.Actor_KIND_SYSTEM, CodeInvalid},
		{"unknown signing key", HardeningCommandLevel, ReencryptTarget{Kind: pb.ReencryptSecrets_KIND_SIGNING_KEY, ID: "x"}, map[string]string{oldURL: fresh}, pb.Actor_KIND_SYSTEM, CodeNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := setupProbeAlertFSM(t, tt.level)
			h.do(must(NewPutSecretKey("k1", "k1", SecretKeyDocument{WrappedDEK: []byte("w"), KEKFingerprint: "f", RetiredMs: 1999})), 2000, nil)
			h.do(must(NewPutSecretKey("k2", "k2", SecretKeyDocument{WrappedDEK: []byte("w"), KEKFingerprint: "f"})), 2001, nil)
			doc := channel(store.EventDown)
			doc.URLEnc, doc.WebhookHeaders = oldURL, map[string]string{"X-Key": oldHeader}
			h.putChannel(2002, "t1", "c1", doc, nil)
			cmd := NewReencryptSecrets("re", tt.target, tt.values)
			cmd.Actor.Kind = tt.actor
			checkCode(t, h.apply(cmd, 3000).Err, tt.code)
			want := oldURL
			if tt.code == "" {
				want = fresh
			}
			if got := h.channelOf("t1", "c1"); got.URLEnc != want || got.WebhookHeaders["X-Key"] != oldHeader {
				t.Errorf("channel = %q %q, want URL %q and the header unchanged", got.URLEnc, got.WebhookHeaders["X-Key"], want)
			}
		})
	}
}

// TestRevokeJoinToken: a revocation must not hide that the token was already
// used, and must stay within the tenant of the command (ADR 0049).
func TestRevokeJoinToken(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, tenantID string
		level          uint32
		used           bool
		code           string
	}{
		{"open", "t1", HardeningCommandLevel, false, ""},
		{"used", "t1", HardeningCommandLevel, true, CodeConflict},
		{"other tenant", "t2", HardeningCommandLevel, false, CodeNotFound},
		{"platform command for a tenant token", "", HardeningCommandLevel, false, CodeNotFound},
		{"below the level", "t2", belowHardening, true, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := setupProbeAlertFSM(t, tt.level)
			if err := h.st.Update(h.ctx, func(tx store.StateTx) error {
				if err := tx.InsertJoinToken(h.ctx, store.JoinToken{ID: "j", SecretHash: "h", Role: "probe", TenantID: "t1", CreatedMs: 1000, ExpiresMs: 9000}); err != nil || !tt.used {
					return err
				}
				return tx.MarkJoinTokenUsed(h.ctx, "j", 1500, "n")
			}); err != nil {
				t.Fatal(err)
			}
			checkCode(t, h.apply(NewDeleteJoinToken("d", tt.tenantID, "j"), 2000).Err, tt.code)
		})
	}
}

// TestReservedSlugsAreBounded: a tenant cannot block any number of slugs.
func TestReservedSlugsAreBounded(t *testing.T) {
	t.Parallel()
	h := setupProbeAlertFSM(t, HardeningCommandLevel)
	if err := h.st.Update(h.ctx, func(tx store.StateTx) error {
		if err := reserveSlug(h.ctx, tx, "other", "t2", 1); err != nil {
			return err
		}
		for i := range maxReservedSlugs + 2 {
			if err := reserveSlug(h.ctx, tx, fmt.Sprintf("s%d", i), "t1", int64(i+1)); err != nil {
				return err
			}
		}
		for slug, want := range map[string]bool{"s0": false, "s1": false, "s2": true, fmt.Sprintf("s%d", maxReservedSlugs+1): true, "other": true} {
			_, err := tx.GetStatusPageSlugTombstone(h.ctx, slug)
			if (err == nil) != want {
				t.Errorf("slug %s: %v, want reserved %v", slug, err, want)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// TestPruneAuditIncidents covers X-5060c9836a: resolved incidents older than
// incidents_resolved_before_ms are removed at Command Level 17 while open and
// newer resolved incidents are kept.
func TestPruneAuditIncidents(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name            string
		level           uint32
		incidentsBefore int64
		issuedAt        int64
		wantCode        string
		wantOldKept     bool
	}{
		{"prunes old resolved at level 17", HardeningCommandLevel, 5000, 10_000, "", false},
		{"rejects below level 17", belowHardening, 5000, 10_000, CodeUnsupported, true},
		{"rejects negative cutoff", HardeningCommandLevel, -1, 10_000, CodeInvalid, true},
		{"rejects future cutoff", HardeningCommandLevel, 20_000, 10_000, CodeInvalid, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := setupMonitorStateFSM(t, tt.level)
			if err := h.st.Update(h.ctx, func(tx store.StateTx) error {
				for _, inc := range []store.Incident{
					{TenantID: "t1", ID: "inc-old", MonitorID: "m1", StartedMs: 1000, ResolvedMs: 2000, Confirmed: true},
					{TenantID: "t1", ID: "inc-new", MonitorID: "m1", StartedMs: 4000, ResolvedMs: 6000, Confirmed: true},
					{TenantID: "t1", ID: "inc-open", MonitorID: "m1", StartedMs: 7000, ResolvedMs: 0, Confirmed: true},
				} {
					if err := tx.OpenIncident(h.ctx, inc); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			cmd := NewPruneAuditWithIncidents(1000, 1000, tt.incidentsBefore)
			checkCode(t, h.apply(cmd, tt.issuedAt).Err, tt.wantCode)

			_, oldErr := h.st.GetIncident(h.ctx, "t1", "inc-old")
			if (oldErr == nil) != tt.wantOldKept {
				t.Errorf("inc-old present=%v (err=%v), want %v", oldErr == nil, oldErr, tt.wantOldKept)
			}
			if _, err := h.st.GetIncident(h.ctx, "t1", "inc-new"); err != nil {
				t.Errorf("inc-new removed: %v", err)
			}
			if _, err := h.st.GetIncident(h.ctx, "t1", "inc-open"); err != nil {
				t.Errorf("inc-open removed: %v", err)
			}
		})
	}
}

// TestMonitorIncidentCap covers X-5060c9836a: resolving incidents past
// MaxResolvedIncidentsPerMonitor trims the oldest resolved rows at Command
// Level 17 while leaving open incidents and lower-level behavior intact.
func TestMonitorIncidentCap(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name     string
		level    uint32
		wantKept int
	}{
		{"level 17 trims resolved incidents", HardeningCommandLevel, MaxResolvedIncidentsPerMonitor},
		{"below level 17 keeps all", belowHardening, MaxResolvedIncidentsPerMonitor + 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := setupMonitorStateFSM(t, tt.level)
			if err := h.st.Update(h.ctx, func(tx store.StateTx) error {
				for i := range MaxResolvedIncidentsPerMonitor + 1 {
					id := fmt.Sprintf("inc-%04d", i)
					start := int64(2000 + i*10)
					if err := tx.OpenIncident(h.ctx, store.Incident{
						TenantID: "t1", ID: id, MonitorID: "m1",
						StartedMs: start, ResolvedMs: start + 5, Confirmed: true,
					}); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			base := int64(2000 + (MaxResolvedIncidentsPerMonitor+2)*10)
			h.changeState(base, "t1", "m1", store.StatusPending, store.StatusDown, base, "inc-last")
			h.changeState(base+10, "t1", "m1", store.StatusDown, store.StatusUp, base+10, "")
			h.changeState(base+20, "t1", "m1", store.StatusUp, store.StatusDown, base+20, "inc-open")

			resolved, open := 0, 0
			q := store.IncidentQuery{MonitorID: "m1", FromMs: 0, ToMs: base + 100, Limit: 500}
			for {
				page, err := h.st.ListIncidents(h.ctx, "t1", q)
				if err != nil {
					t.Fatal(err)
				}
				for _, inc := range page.Items {
					if inc.ResolvedMs == 0 {
						open++
					} else {
						resolved++
					}
				}
				if page.Next == nil {
					break
				}
				q.After = page.Next
			}
			if open != 1 || resolved != tt.wantKept {
				t.Errorf("got open=%d resolved=%d, want open=1 resolved=%d", open, resolved, tt.wantKept)
			}
			if tt.level >= HardeningCommandLevel {
				if _, err := h.st.GetIncident(h.ctx, "t1", "inc-0000"); !errors.Is(err, store.ErrNotFound) {
					t.Errorf("oldest incident inc-0000 = %v, want ErrNotFound", err)
				}
				if _, err := h.st.GetIncident(h.ctx, "t1", "inc-0001"); !errors.Is(err, store.ErrNotFound) {
					t.Errorf("second oldest incident inc-0001 = %v, want ErrNotFound", err)
				}
			}
		})
	}

	t.Run("record monitor history also trims resolved incidents", func(t *testing.T) {
		t.Parallel()
		h := setupMonitorStateFSM(t, HardeningCommandLevel)
		if err := h.st.Update(h.ctx, func(tx store.StateTx) error {
			for i := range MaxResolvedIncidentsPerMonitor + 2 {
				start := int64(1000 + i*10)
				if err := tx.OpenIncident(h.ctx, store.Incident{
					TenantID: "t1", ID: fmt.Sprintf("hist-%04d", i), MonitorID: "m1",
					StartedMs: start, ResolvedMs: start + 5, Confirmed: true,
				}); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		h.changeState(20_000, "t1", "m1", store.StatusPending, store.StatusUp, 20_000, "")
		cmd := NewRecordMonitorHistory("t1", "m1", store.StatusUp, 21_000, 25_000, []HistoryChange{
			{SinceMs: 22_000, Status: store.StatusDown, IncidentID: "hist-gap"},
			{SinceMs: 23_000, Status: store.StatusUp},
		})
		checkCode(t, h.apply(cmd, 26_000).Err, "")
		if _, err := h.st.GetIncident(h.ctx, "t1", "hist-0000"); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("oldest incident hist-0000 = %v, want ErrNotFound", err)
		}
		if _, err := h.st.GetIncident(h.ctx, "t1", "hist-gap"); err != nil {
			t.Errorf("new gap incident hist-gap = %v, want kept", err)
		}
	})
}

// TestRevokeVoterRevokesSigningKeys covers X-dca9be78e0: revoking a voter at
// Command Level 17 immediately sets retired_ms = 1 on all active and overlap
// signing keys in the same transaction; revoking a probe or running below
// Level 17 leaves them untouched.
func TestRevokeVoterRevokesSigningKeys(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name       string
		level      uint32
		role       string
		wantRevoke bool
	}{
		{"voter at level 17", HardeningCommandLevel, store.NodeRoleVoter, true},
		{"probe at level 17", HardeningCommandLevel, store.NodeRoleProbe, false},
		{"voter below level 17", belowHardening, store.NodeRoleVoter, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := setupProbeAlertFSM(t, tt.level)
			if err := h.st.Update(h.ctx, func(tx store.StateTx) error {
				if err := tx.PutNode(h.ctx, store.Node{ID: "n-target", Role: tt.role}); err != nil {
					return err
				}
				if err := tx.PutSigningKey(h.ctx, store.SigningKey{
					KID: "k-active", Alg: "EdDSA", PublicKey: make([]byte, 32), PrivateKeyEnc: "enc:1", CreatedMs: 1000, RetiredMs: 0,
				}); err != nil {
					return err
				}
				return tx.PutSigningKey(h.ctx, store.SigningKey{
					KID: "k-overlap", Alg: "EdDSA", PublicKey: make([]byte, 32), PrivateKeyEnc: "enc:2", CreatedMs: 900, RetiredMs: 2000,
				})
			}); err != nil {
				t.Fatal(err)
			}
			checkCode(t, h.apply(NewRevokeNode("rev-1", "n-target"), 3000).Err, "")
			keys, err := h.st.ListSigningKeys(h.ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, k := range keys {
				got := k.RetiredMs == 1
				if got != tt.wantRevoke {
					t.Errorf("key %s retired_ms=%d, want revoked=%v", k.KID, k.RetiredMs, tt.wantRevoke)
				}
			}
		})
	}
}

// TestEmergencyAddClusterCAPrunesIssuedCerts covers X-69fa1731b2: starting an
// emergency rotation at Command Level 17 with keep_issued_serials removes all
// other issued_certs rows of the compromised CA, rejects non-emergency use, and
// enforces Level 17.
func TestEmergencyAddClusterCAPrunesIssuedCerts(t *testing.T) {
	t.Parallel()
	f := newRotationFixture(t)
	fp1 := caFingerprint(f.ca1)
	fp2 := caFingerprint(f.ca2)

	t.Run("prunes extra serials on emergency rotation", func(t *testing.T) {
		t.Parallel()
		r := newCAReplica(t, HardeningCommandLevel, f.ca1, f.key1)
		expectErr(t, r.apply(NewRecordIssuedCertificate("r-keep", "aa01", "node-1", fp1, 100*caHour), recordAt), nil)
		expectErr(t, r.apply(NewRecordIssuedCertificate("r-drop", "bb02", "node-1", fp1, 100*caHour), recordAt), nil)

		cmd := NewAddClusterCA("add-emg", cliActor, AddClusterCADocument{
			Fingerprint: fp2, CertDER: f.ca2.Cert.Raw, KeyEnc: f.key2,
			Emergency: true, KeepIssuedSerials: []string{"aa01"},
		})
		if cmd.GetVersion() != HardeningCommandLevel {
			t.Fatalf("version = %d, want %d", cmd.GetVersion(), HardeningCommandLevel)
		}
		expectErr(t, r.apply(cmd, recordAt+100), nil)
		if _, err := r.st.GetIssuedCert(t.Context(), "aa01"); err != nil {
			t.Errorf("kept serial aa01 missing: %v", err)
		}
		if _, err := r.st.GetIssuedCert(t.Context(), "bb02"); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("extra serial bb02 = %v, want ErrNotFound", err)
		}
	})

	t.Run("rejects keep_issued_serials on non-emergency rotation", func(t *testing.T) {
		t.Parallel()
		r := newCAReplica(t, HardeningCommandLevel, f.ca1, f.key1)
		cmd := NewAddClusterCA("add-reg", cliActor, AddClusterCADocument{
			Fingerprint: fp2, CertDER: f.ca2.Cert.Raw, KeyEnc: f.key2,
			Emergency: false, KeepIssuedSerials: []string{"aa01"},
		})
		expectErr(t, r.apply(cmd, recordAt), ErrInvalidCommand)
	})

	t.Run("rejects keep_issued_serials below level 17", func(t *testing.T) {
		t.Parallel()
		r := newCAReplica(t, belowHardening, f.ca1, f.key1)
		cmd := NewAddClusterCA("add-old", cliActor, AddClusterCADocument{
			Fingerprint: fp2, CertDER: f.ca2.Cert.Raw, KeyEnc: f.key2,
			Emergency: true, KeepIssuedSerials: []string{"aa01"},
		})
		checkCode(t, r.apply(cmd, recordAt).Err, CodeUnsupported)
	})
}
