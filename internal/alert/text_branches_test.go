// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package alert

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/joinsider/pulsequorum/internal/cluster"
	"github.com/joinsider/pulsequorum/internal/store"
	"github.com/joinsider/pulsequorum/internal/sysalert"
)

// TestTextOfEachEvent: the text of each kind of alert names its subject and its
// state in the words of the channel.
func TestTextOfEachEvent(t *testing.T) {
	t.Parallel()
	sender := &cluster.AlertSender{NodeID: "node-a", ReachableVoters: 2, TotalVoters: 3, Reporters: []string{"node-a", "node-b"}}
	quorum := func(active bool, details string) cluster.AlertPayload {
		p := cluster.AlertPayload{Event: store.EventSystem, System: &cluster.SystemAlertInfo{
			Kind: sysalert.KindQuorum, Subject: "cluster", Active: active, Details: json.RawMessage(details)}}
		return p
	}
	tests := []struct {
		name    string
		payload cluster.AlertPayload
		want    []string
	}{
		{"down", testPayload("web"), []string{"🔴 DOWN: web", "(still down, reminder 2)", "Since 2023-11-14 22:13:20 UTC"}},
		{"down without reminder", func() cluster.AlertPayload { p := testPayload("web"); p.Reminder = 0; return p }(),
			[]string{"🔴 DOWN: web"}},
		{"up", func() cluster.AlertPayload { p := testPayload("web"); p.Event, p.Status = "up", "UP"; return p }(),
			[]string{"🟢 UP: web"}},
		{"degraded", func() cluster.AlertPayload {
			p := testPayload("web")
			p.Event, p.Status = "degraded", "DEGRADED"
			return p
		}(),
			[]string{"🟡 DEGRADED: web"}},
		{"other event uses the status", func() cluster.AlertPayload {
			p := testPayload("web")
			p.Event, p.Status = "partial", "PARTIAL"
			return p
		}(),
			[]string{"PARTIAL: web"}},
		{"flapping", flappingPayload(true), []string{"⚠ web is flapping: 6 changes", "alerts suppressed"}},
		{"stable again", flappingPayload(false), []string{"🟢 web stable again, status UP, 7 changes"}},
		{"channel failed without error", func() cluster.AlertPayload {
			p := channelFailedPayload()
			p.ChannelError = ""
			return p
		}(), []string{"⚠ Notification channel ops mail failed"}},
		{"channel failed with error", channelFailedPayload(), []string{"⚠ Notification channel ops mail failed: webhook answered 401"}},
		{"system without info", cluster.AlertPayload{Event: store.EventSystem}, []string{"System alert"}},
		{"quorum lost", quorum(true, `{"reachable":1,"total":3}`), []string{"Quorum lost: no leader, 1 of 3 voters reachable"}},
		{"quorum restored", quorum(false, `{"gapSeconds":12}`), []string{"Quorum restored after 12 s"}},
		{"system alert with level", cluster.AlertPayload{Event: store.EventSystem, System: &cluster.SystemAlertInfo{
			Kind: "disk", Subject: "/data", Active: true, Level: 2}}, []string{"System alert disk (/data), level 2"}},
		{"system alert active", cluster.AlertPayload{Event: store.EventSystem, System: &cluster.SystemAlertInfo{
			Kind: "disk", Subject: "/data", Active: true}}, []string{"System alert disk (/data)"}},
		{"system alert cleared", cluster.AlertPayload{Event: store.EventSystem, System: &cluster.SystemAlertInfo{
			Kind: "disk", Subject: "/data"}}, []string{"System alert disk (/data) cleared"}},
		{"ca rotation stalled", cluster.AlertPayload{Event: store.EventSystem, System: &cluster.SystemAlertInfo{
			Kind: sysalert.KindCARotationStalled, Subject: sysalert.SubjectCA, Active: true,
			Details: json.RawMessage(`{"phase":"trust","blockers":["node-b","probe-1"]}`)}},
			[]string{"CA rotation stalled in the trust phase", "Blocked by: node-b; probe-1"}},
		{"ca rotation stalled without blockers", cluster.AlertPayload{Event: store.EventSystem, System: &cluster.SystemAlertInfo{
			Kind: sysalert.KindCARotationStalled, Subject: sysalert.SubjectCA, Active: true,
			Details: json.RawMessage(`{"phase":"issue"}`)}}, []string{"CA rotation stalled in the issue phase"}},
		{"probe offline", cluster.AlertPayload{Event: store.EventProbeOffline, SinceMs: 1_700_000_000_000,
			Probe: &cluster.ProbeAlertInfo{ID: "p1", Name: "Berlin", Active: true}},
			[]string{"🔴 Probe offline: Berlin"}},
		{"probe online by ID", cluster.AlertPayload{Event: store.EventProbeOffline, SinceMs: 1_700_000_000_000,
			Probe: &cluster.ProbeAlertInfo{ID: "p1"}}, []string{"🟢 Probe online: p1"}},
		{"probe without name or ID", cluster.AlertPayload{Event: store.EventProbeOffline, SinceMs: 1_700_000_000_000,
			Probe: &cluster.ProbeAlertInfo{Active: true}}, []string{"🔴 Probe offline: probe"}},
		{"probe offline with sender", cluster.AlertPayload{Event: store.EventProbeOffline, SinceMs: 1_700_000_000_000,
			Probe: &cluster.ProbeAlertInfo{Name: "Berlin", Active: true}, Sender: sender},
			[]string{"View: node-a · 2/3 voters · reported by node-a, node-b"}},
		{"false alarm", func() cluster.AlertPayload {
			p := testPayload("web")
			p.Verdict, p.Status = store.VerdictFalseAlarm, "DOWN"
			return p
		}(), []string{"False alarm: web was not DOWN", "Since 2023-11-14 22:13:20 UTC"}},
		{"false alarm with view", func() cluster.AlertPayload {
			p := testPayload("web")
			p.Verdict, p.Status, p.Sender = store.VerdictFalseAlarm, "DOWN", sender
			return p
		}(), []string{"False alarm: web was not DOWN (view of node-a, 2/3 voters)"}},
		{"confirmed", func() cluster.AlertPayload {
			p := testPayload("web")
			p.Verdict = store.VerdictConfirmed
			return p
		}(), []string{"Confirmed: web was DOWN since 2023-11-14 22:13:20 UTC"}},
		{"unconfirmed degraded", func() cluster.AlertPayload {
			p := testPayload("web")
			p.Sender = sender
			return p
		}(), []string{"View: node-a · 2/3 voters"}},
		{"unconfirmed without sender", testPayload("web"), []string{"⚠ unconfirmed – cluster degraded"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := Text(tt.payload)
			for _, want := range tt.want {
				if !strings.Contains(got, want) {
					t.Errorf("Text = %q, want it to contain %q", got, want)
				}
			}
		})
	}
}

// TestBundleTexts: a bundle of status changes has a count title; a bundle with
// other alerts counts them as alerts; each line names its alert.
func TestBundleTexts(t *testing.T) {
	t.Parallel()
	down := testPayload("web")
	flap := flappingPayload(true)
	stable := flappingPayload(false)
	failed := channelFailedPayload()
	probe := cluster.AlertPayload{Event: store.EventProbeOffline, SinceMs: 1_700_000_000_000,
		Probe: &cluster.ProbeAlertInfo{Name: "Berlin", Active: true}}
	probeBack := cluster.AlertPayload{Event: store.EventProbeOffline, SinceMs: 1_700_000_000_000,
		Probe: &cluster.ProbeAlertInfo{Name: "Berlin"}}
	system := cluster.AlertPayload{Event: store.EventSystem, System: &cluster.SystemAlertInfo{Kind: "disk", Subject: "/", Active: true}}
	reminded := testPayload("api")
	reminded.Reminder = 3
	verdict := testPayload("db")
	verdict.Verdict, verdict.Status = store.VerdictFalseAlarm, "DOWN"

	up := testPayload("web")
	up.Event, up.Status = "up", "UP"
	if got := BundleTitle([]cluster.AlertPayload{down, up}); got != "2 status changes" {
		t.Errorf("title of status changes = %q", got)
	}
	if got := BundleTitle([]cluster.AlertPayload{down, flap}); got != "2 alerts" {
		t.Errorf("title with a flapping alert = %q", got)
	}
	if got := BundleTitle([]cluster.AlertPayload{down, failed}); got != "2 alerts" {
		t.Errorf("title of mixed bundle = %q", got)
	}
	if got := BundleTitle([]cluster.AlertPayload{down, verdict}); got != "2 alerts" {
		t.Errorf("title with a verdict = %q", got)
	}

	text := BundleText([]cluster.AlertPayload{flap, stable, failed, probe, probeBack, system, reminded, verdict})
	for _, want := range []string{
		"web: flapping, 6 changes in",
		"web: stable again, status UP, 7 changes",
		"channel ops mail failed: webhook answered 401",
		"probe Berlin: offline",
		"probe Berlin: online",
		"System alert disk (/)",
		"api: DOWN (reminder 3)",
		"False alarm: db was not DOWN",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("bundle text lacks %q:\n%s", want, text)
		}
	}
}
