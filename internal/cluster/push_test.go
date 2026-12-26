// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package cluster

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/joinsider/pulsequorum/internal/store"
)

// pushIssuedMs is the command time of the push tests.
const pushIssuedMs = int64(1_000_000)

// pushFSM returns an FSM at the push command level with the tenants t1 and t2.
// Each has a push monitor (push-1 in t1, push-2 in t2) and t1 has an HTTP
// monitor (http-1).
func pushFSM(t *testing.T) *alertFSM {
	t.Helper()
	h := tokenFSMAt(t, PushCommandLevel)
	h.putPushMonitor(pushIssuedMs, "t1", "push-1")
	h.putPushMonitor(pushIssuedMs, "t2", "push-2")
	h.putMonitor(pushIssuedMs, "t1", "http-1")
	return h
}

// putPushMonitor creates a push monitor of tenantID.
func (h *alertFSM) putPushMonitor(issuedAt int64, tenantID, id string) {
	h.t.Helper()
	doc := monitorDoc("Push " + id)
	doc.Type = PushMonitorType
	doc.Config = json.RawMessage(`{"periodSeconds":60}`)
	cmd, err := NewPutMonitor("monitor-"+tenantID+"-"+id, tenantID, id, doc, 0)
	if err != nil {
		h.t.Fatal(err)
	}
	h.do(cmd, issuedAt, nil)
}

// pushOf returns a push of monitorID in tenantID received at receivedMs.
func pushOf(tenantID, monitorID string, receivedMs int64, down bool, message string) store.Push {
	return store.Push{TenantID: tenantID, MonitorID: monitorID, ReceivedMs: receivedMs, Down: down, Message: message}
}

// TestSetPushToken covers ADR 0045, section 2: the validation of the command
// and the monitors it may name. A monitor of another tenant is not found.
func TestSetPushToken(t *testing.T) {
	t.Parallel()
	hash := sha256Hex("push-token-1")
	tests := []struct {
		name      string
		tenantID  string
		monitorID string
		hash      string
		code      string
	}{
		{"valid", "t1", "push-1", hash, ""},
		{"missing tenant", "", "push-1", hash, CodeInvalid},
		{"unknown tenant", "t9", "push-1", hash, CodeNotFound},
		{"hash in upper-case hex", "t1", "push-1", strings.ToUpper(hash), CodeInvalid},
		{"hash of 63 characters", "t1", "push-1", hash[:63], CodeInvalid},
		{"hash that is not hex", "t1", "push-1", strings.Repeat("g", 64), CodeInvalid},
		{"monitor of another tenant", "t1", "push-2", hash, CodeNotFound},
		{"unknown monitor", "t1", "push-9", hash, CodeNotFound},
		{"monitor of another type", "t1", "http-1", hash, CodeInvalid},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := pushFSM(t)
			cmd := NewSetPushToken("set-"+tt.name, tt.tenantID, tt.monitorID, tt.hash)
			cmd.Actor = userActor()
			res := h.apply(cmd, pushIssuedMs)
			checkCode(t, res.Err, tt.code)

			got, err := h.st.GetPushMonitor(h.ctx, "t1", "push-1")
			if tt.code == "" && tt.monitorID == "push-1" && tt.tenantID == "t1" {
				if err != nil || got.TokenHash != tt.hash || got.TokenMs != pushIssuedMs {
					t.Fatalf("push state = %+v, %v; want the token", got, err)
				}
			} else if !errors.Is(err, store.ErrNotFound) {
				t.Errorf("push state of push-1 after a rejected command = %+v, %v; want ErrNotFound", got, err)
			}
		})
	}
}

// TestSetPushTokenAudit covers the audit entry of a token (ADR 0045, section
// 7): the action names the monitor and the signed-in actor is recorded.
func TestSetPushTokenAudit(t *testing.T) {
	t.Parallel()
	h := pushFSM(t)
	cmd := NewSetPushToken("set-audit", "t1", "push-1", sha256Hex("push-token-1"))
	cmd.Actor = userActor()
	checkCode(t, h.apply(cmd, pushIssuedMs).Err, "")

	for _, e := range auditEntries(t, h) {
		if e.Action == "monitor.push_token" {
			if e.TenantID != "t1" || e.ObjectKind != "monitor" || e.ObjectID != "push-1" || e.ActorKind != "user" || e.ActorID != "u-admin" {
				t.Errorf("audit entry = %+v", e)
			}
			return
		}
	}
	t.Fatal("no audit entry monitor.push_token")
}

// TestPushCommandsNeedLevel14 checks that a cluster below the push level refuses
// both push commands, so that older voters never see them.
func TestPushCommandsNeedLevel14(t *testing.T) {
	t.Parallel()
	h := tokenFSMAt(t, PushCommandLevel-1)
	h.putPushMonitor(pushIssuedMs, "t1", "push-1")

	set := NewSetPushToken("set-level", "t1", "push-1", sha256Hex("push-token-1"))
	set.Actor = userActor()
	checkCode(t, h.apply(set, pushIssuedMs).Err, CodeUnsupported)

	record := NewRecordPushes([]store.Push{pushOf("t1", "push-1", 2000, false, "")})
	checkCode(t, h.apply(record, pushIssuedMs).Err, CodeUnsupported)
}

// TestRecordPushes covers ADR 0045, section 5: only the system stores pushes,
// a command holds 1 to MaxPushesPerCommand valid entries, and nothing is
// audited.
func TestRecordPushes(t *testing.T) {
	t.Parallel()
	many := func(n int) []store.Push {
		out := make([]store.Push, 0, n)
		for i := range n {
			out = append(out, pushOf("t1", "push-1", int64(2000+i), false, ""))
		}
		return out
	}
	tests := []struct {
		name   string
		pushes []store.Push
		user   bool
		code   string
	}{
		{"one push", []store.Push{pushOf("t1", "push-1", 2000, false, "ok")}, false, ""},
		{"500 pushes", many(MaxPushesPerCommand), false, ""},
		{"no push", nil, false, CodeInvalid},
		{"501 pushes", many(MaxPushesPerCommand + 1), false, CodeInvalid},
		{"signed-in user instead of the system", []store.Push{pushOf("t1", "push-1", 2000, false, "")}, true, CodeInvalid},
		{"push without monitor", []store.Push{pushOf("t1", "", 2000, false, "")}, false, CodeInvalid},
		{"push without tenant", []store.Push{pushOf("", "push-1", 2000, false, "")}, false, CodeInvalid},
		{"push without time", []store.Push{pushOf("t1", "push-1", 0, false, "")}, false, CodeInvalid},
		{"message with a control character", []store.Push{pushOf("t1", "push-1", 2000, false, "a\nb")}, false, CodeInvalid},
		{"message of 251 runes", []store.Push{pushOf("t1", "push-1", 2000, false, strings.Repeat("x", MaxPushMessageRunes+1))}, false, CodeInvalid},
		// Invalid UTF-8 cannot reach the FSM: protobuf refuses to encode it, and
		// TestValidPushMessage covers the rule itself.
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := pushFSM(t)
			cmd := NewRecordPushes(tt.pushes)
			if tt.user {
				cmd.Actor = userActor()
			}
			before := len(auditEntries(t, h))
			checkCode(t, h.apply(cmd, pushIssuedMs).Err, tt.code)
			if n := len(auditEntries(t, h)); n != before {
				t.Errorf("audit entries = %d, want %d: pushes are not audited", n, before)
			}
		})
	}
}

// TestRecordPushesSkipsUnknownAndOlder checks that a monitor deleted in the
// meantime does not fail the pushes of the others, and that an older push
// does not replace a newer one.
func TestRecordPushesSkipsUnknownAndOlder(t *testing.T) {
	t.Parallel()
	h := pushFSM(t)
	checkCode(t, h.apply(NewSetPushToken("token-1", "t1", "push-1", sha256Hex("t1")), pushIssuedMs).Err, "")
	cmd := NewSetPushToken("token-2", "t2", "push-2", sha256Hex("t2"))
	cmd.Actor = userActor()
	checkCode(t, h.apply(cmd, pushIssuedMs).Err, "")

	first := NewRecordPushes([]store.Push{
		pushOf("t1", "push-1", 2000, false, "new"),
		pushOf("t1", "deleted", 2000, false, "unknown"),
		pushOf("t2", "push-2", 2000, true, "down"),
	})
	checkCode(t, h.apply(first, pushIssuedMs).Err, "")

	p1, err := h.st.GetPushMonitor(h.ctx, "t1", "push-1")
	if err != nil || p1.LastMs != 2000 || p1.LastMessage != "new" {
		t.Errorf("push-1 = %+v, %v; want the push at 2000", p1, err)
	}
	p2, err := h.st.GetPushMonitor(h.ctx, "t2", "push-2")
	if err != nil || p2.LastMs != 2000 || !p2.LastDown {
		t.Errorf("push-2 = %+v, %v; want the down push at 2000", p2, err)
	}

	older := NewRecordPushes([]store.Push{pushOf("t1", "push-1", 1000, true, "old")})
	checkCode(t, h.apply(older, pushIssuedMs).Err, "")
	p1, err = h.st.GetPushMonitor(h.ctx, "t1", "push-1")
	if err != nil || p1.LastMs != 2000 || p1.LastDown || p1.LastMessage != "new" {
		t.Errorf("push-1 after an older push = %+v, %v; want unchanged", p1, err)
	}
}

// TestValidPushMessage covers the rules of a push message: valid UTF-8, at
// most MaxPushMessageRunes runes and no control characters.
func TestValidPushMessage(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		msg  string
		want bool
	}{
		{"empty", "", true},
		{"ASCII", "backup finished", true},
		{"multi-byte runes", "Sicherung fertig ✓", true},
		{"250 runes", strings.Repeat("x", MaxPushMessageRunes), true},
		{"250 multi-byte runes", strings.Repeat("ä", MaxPushMessageRunes), true},
		{"251 runes", strings.Repeat("x", MaxPushMessageRunes+1), false},
		{"251 multi-byte runes", strings.Repeat("ä", MaxPushMessageRunes+1), false},
		{"tab", "a\tb", false},
		{"newline", "a\nb", false},
		{"NUL", "a\x00b", false},
		{"DEL", "a\x7fb", false},
		{"invalid UTF-8", "a\xffb", false},
		{"truncated multi-byte rune", "\xc3", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := ValidPushMessage(tt.msg); got != tt.want {
				t.Errorf("ValidPushMessage(%q) = %v, want %v", tt.msg, got, tt.want)
			}
		})
	}
}
