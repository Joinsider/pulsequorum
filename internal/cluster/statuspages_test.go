// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package cluster

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/store"
	"github.com/joinsider/pulsequorum/internal/tenant"
)

const statusIssuedMs = 5000

// statusFSM returns an FSM at StatusPageCommandLevel with tenants t1 and t2.
// t1 owns monitors m1 and m2, t2 owns x1.
func statusFSM(t *testing.T) *alertFSM {
	t.Helper()
	h := newAlertFSM(t, t.TempDir())
	h.setLevel(StatusPageCommandLevel)
	h.putSystemTenant(1000)
	h.putTenant(1000, "t1")
	h.putTenant(1000, "t2")
	h.putMonitor(1000, "t1", "m1")
	h.putMonitor(1000, "t1", "m2")
	h.putMonitor(1000, "t2", "x1")
	return h
}

// validStatusDoc is a page that passes every rule; tests change one field.
func validStatusDoc(slug string) StatusPageDocument {
	return docOn(slug, "m1")
}

// docOn is validStatusDoc with its one entry on the monitor. Monitor IDs are
// unique across tenants, so a page of t2 names a monitor of t2.
func docOn(slug, monitorID string) StatusPageDocument {
	return StatusPageDocument{
		Slug: slug, Title: "Status", Description: "All systems", Language: "en", Timezone: "Europe/Berlin",
		Groups: []store.StatusPageGroup{{Name: "Web", Entries: []store.StatusPageEntry{{MonitorID: monitorID, Name: "Shop"}}}},
	}
}

// putStatusPage applies a put and checks the outcome; code "" means success.
func (h *alertFSM) putStatusPage(issuedAt int64, req, tenantID, id string, doc StatusPageDocument, rev uint64, code string) ApplyResult {
	h.t.Helper()
	cmd, err := NewPutStatusPage(req, tenantID, id, doc, rev)
	if err != nil {
		h.t.Fatal(err)
	}
	res := h.apply(cmd, issuedAt)
	checkCode(h.t, res.Err, code)
	return res
}

// publishStatusPage applies a publish or unpublish and checks the outcome.
func (h *alertFSM) publishStatusPage(issuedAt int64, req, tenantID, id string, published bool, rev uint64, code string) ApplyResult {
	h.t.Helper()
	res := h.apply(NewSetStatusPagePublished(req, tenantID, id, published, rev), issuedAt)
	checkCode(h.t, res.Err, code)
	return res
}

// deleteStatusPage applies a delete and checks the outcome.
func (h *alertFSM) deleteStatusPage(issuedAt int64, req, tenantID, id string, code string) ApplyResult {
	h.t.Helper()
	res := h.apply(NewDeleteStatusPage(req, tenantID, id), issuedAt)
	checkCode(h.t, res.Err, code)
	return res
}

// storedStatusPage reads a page of the tenant from the store.
func (h *alertFSM) storedStatusPage(tenantID, id string) store.StatusPage {
	h.t.Helper()
	p, err := h.st.GetStatusPage(h.ctx, tenantID, id)
	if err != nil {
		h.t.Fatalf("status page %s of %s: %v", id, tenantID, err)
	}
	return p
}

// rawPutStatusPage builds a put with arbitrary document bytes, to show that the
// FSM checks documents the constructor would refuse.
func rawPutStatusPage(req, tenantID, id string, doc []byte, rev uint64) *pb.Command {
	return stamp(&pb.Command{
		RequestId: req,
		TenantId:  tenantID,
		Payload: &pb.Command_PutStatusPage{PutStatusPage: &pb.PutStatusPage{
			Id: id, ExpectedRevision: rev, DocumentJson: doc,
		}},
	})
}

// repeatRunes returns n copies of r.
func repeatRunes(r rune, n int) string {
	return strings.Repeat(string(r), n)
}

func TestValidStatusPageSlug(t *testing.T) {
	t.Parallel()
	tests := []struct {
		slug string
		want bool
	}{
		{"abc", true},
		{"status-page-2", true},
		{"a1b", true},
		{repeatRunes('a', 63), true},
		{"ab", false},
		{"", false},
		{repeatRunes('a', 64), false},
		{"-abc", false},
		{"abc-", false},
		{"Abc", false},
		{"ab_c", false},
		{"ab c", false},
		{"äbc", false},
		{"ab.c", false},
	}
	for _, tc := range tests {
		if got := ValidStatusPageSlug(tc.slug); got != tc.want {
			t.Errorf("ValidStatusPageSlug(%q) = %v, want %v", tc.slug, got, tc.want)
		}
	}
}

// TestStatusPageDocumentRules covers each validation rule of ADR 0046. The
// constructor and the FSM must agree: every rejected document is refused by
// both, and the valid ones are accepted by both.
func TestStatusPageDocumentRules(t *testing.T) {
	t.Parallel()
	entries := func(n int) []store.StatusPageEntry {
		out := make([]store.StatusPageEntry, n)
		for i := range out {
			out[i] = store.StatusPageEntry{MonitorID: "m1", Name: fmt.Sprintf("e%d", i)}
		}
		return out
	}
	groups := func(n, perGroup int) []store.StatusPageGroup {
		out := make([]store.StatusPageGroup, n)
		for i := range out {
			out[i] = store.StatusPageGroup{Name: fmt.Sprintf("g%d", i), Entries: entries(perGroup)}
		}
		return out
	}
	withDoc := func(change func(*StatusPageDocument)) StatusPageDocument {
		d := validStatusDoc("status-ok")
		change(&d)
		return d
	}
	tests := []struct {
		name string
		doc  StatusPageDocument
		ok   bool
	}{
		{"valid", validStatusDoc("status-ok"), true},
		{"slug at the minimum length", withDoc(func(d *StatusPageDocument) { d.Slug = "abc" }), true},
		{"slug too short", withDoc(func(d *StatusPageDocument) { d.Slug = "ab" }), false},
		{"slug with upper case", withDoc(func(d *StatusPageDocument) { d.Slug = "Status" }), false},
		{"slug with trailing dash", withDoc(func(d *StatusPageDocument) { d.Slug = "status-" }), false},
		{"title with surrounding spaces is trimmed", withDoc(func(d *StatusPageDocument) { d.Title = "  Status  " }), true},
		{"title empty", withDoc(func(d *StatusPageDocument) { d.Title = " \t " }), false},
		{"title of 100 runes", withDoc(func(d *StatusPageDocument) { d.Title = repeatRunes('ö', 100) }), true},
		{"title of 101 runes", withDoc(func(d *StatusPageDocument) { d.Title = repeatRunes('ö', 101) }), false},
		{"title with tab", withDoc(func(d *StatusPageDocument) { d.Title = "a\tb" }), false},
		{"description empty", withDoc(func(d *StatusPageDocument) { d.Description = "" }), true},
		{"description with newlines", withDoc(func(d *StatusPageDocument) { d.Description = "one\ntwo" }), true},
		{"description of 1000 runes", withDoc(func(d *StatusPageDocument) { d.Description = repeatRunes('x', 1000) }), true},
		{"description of 1001 runes", withDoc(func(d *StatusPageDocument) { d.Description = repeatRunes('x', 1001) }), false},
		{"description with carriage return", withDoc(func(d *StatusPageDocument) { d.Description = "one\rtwo" }), false},
		{"language de", withDoc(func(d *StatusPageDocument) { d.Language = "de" }), true},
		{"language fr", withDoc(func(d *StatusPageDocument) { d.Language = "fr" }), false},
		{"timezone empty", withDoc(func(d *StatusPageDocument) { d.Timezone = "" }), false},
		{"timezone of 64 bytes", withDoc(func(d *StatusPageDocument) { d.Timezone = repeatRunes('z', 64) }), true},
		{"timezone of 65 bytes", withDoc(func(d *StatusPageDocument) { d.Timezone = repeatRunes('z', 65) }), false},
		{"no groups", withDoc(func(d *StatusPageDocument) { d.Groups = nil }), true},
		{"20 groups", withDoc(func(d *StatusPageDocument) { d.Groups = groups(20, 0) }), true},
		{"21 groups", withDoc(func(d *StatusPageDocument) { d.Groups = groups(21, 0) }), false},
		{"100 entries in total", withDoc(func(d *StatusPageDocument) { d.Groups = groups(2, 50) }), true},
		{"101 entries in total", withDoc(func(d *StatusPageDocument) { d.Groups = groups(3, 34) }), false},
		{"group without name", withDoc(func(d *StatusPageDocument) { d.Groups[0].Name = "" }), false},
		{"entry without name", withDoc(func(d *StatusPageDocument) { d.Groups[0].Entries[0].Name = "  " }), false},
		{"entry name of 101 runes", withDoc(func(d *StatusPageDocument) { d.Groups[0].Entries[0].Name = repeatRunes('e', 101) }), false},
		{"entry without monitor", withDoc(func(d *StatusPageDocument) { d.Groups[0].Entries[0].MonitorID = "" }), false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, ctorErr := NewPutStatusPage("doc-rule", "t1", "sp", tc.doc, 0)
			if (ctorErr == nil) != tc.ok {
				t.Fatalf("constructor error = %v, want ok=%v", ctorErr, tc.ok)
			}
			if !tc.ok && !errors.Is(ctorErr, ErrInvalidCommand) {
				t.Fatalf("constructor error = %v, want ErrInvalidCommand", ctorErr)
			}
			raw, err := json.Marshal(tc.doc)
			if err != nil {
				t.Fatal(err)
			}
			h := statusFSM(t)
			res := h.apply(rawPutStatusPage("doc-rule-fsm", "t1", "sp", raw, 0), statusIssuedMs)
			if tc.ok {
				checkCode(t, res.Err, "")
			} else {
				checkCode(t, res.Err, CodeInvalid)
			}
		})
	}
}

// TestStatusPageRejectsInvalidUTF8 covers the one rule the JSON encoder cannot
// express: json.Marshal replaces invalid bytes, so the constructor is the check.
func TestStatusPageRejectsInvalidUTF8(t *testing.T) {
	t.Parallel()
	doc := validStatusDoc("status-utf")
	doc.Title = "a\xffb"
	_, err := NewPutStatusPage("utf-1", "t1", "sp1", doc, 0)
	if !errors.Is(err, ErrInvalidCommand) {
		t.Fatalf("err = %v, want ErrInvalidCommand", err)
	}
}

// TestStatusPageGroupOrder checks that the stored page keeps the order of
// groups and entries; the list order is by title and ID.
func TestStatusPageGroupOrder(t *testing.T) {
	t.Parallel()
	h := statusFSM(t)
	doc := validStatusDoc("status-order")
	doc.Groups = []store.StatusPageGroup{
		{Name: "Zeta", Entries: []store.StatusPageEntry{{MonitorID: "m2", Name: "B"}, {MonitorID: "m1", Name: "A"}}},
		{Name: "Alpha", Entries: []store.StatusPageEntry{{MonitorID: "m1", Name: "C"}}},
	}
	h.putStatusPage(statusIssuedMs, "order-1", "t1", "sp1", doc, 0, "")
	got := h.storedStatusPage("t1", "sp1")
	if got.Groups[0].Name != "Zeta" || got.Groups[1].Name != "Alpha" ||
		got.Groups[0].Entries[0].Name != "B" || got.Groups[0].Entries[1].Name != "A" {
		t.Fatalf("groups = %+v, want the document order", got.Groups)
	}
	if got.Groups[0].Entries[0].MonitorID != "m2" {
		t.Fatalf("first entry monitor = %+v, want m2", got.Groups[0].Entries[0])
	}
}

// TestStatusPageMonitorsStayInTenant is the tenant boundary: a page may name
// only monitors of its own tenant, and a page of another tenant is invisible.
func TestStatusPageMonitorsStayInTenant(t *testing.T) {
	t.Parallel()
	h := statusFSM(t)

	foreign := validStatusDoc("status-foreign")
	foreign.Groups[0].Entries[0].MonitorID = "x1" // monitor of t2
	h.putStatusPage(statusIssuedMs, "foreign-1", "t1", "sp-foreign", foreign, 0, CodeInvalid)

	unknown := validStatusDoc("status-unknown")
	unknown.Groups[0].Entries[0].MonitorID = "nope"
	h.putStatusPage(statusIssuedMs, "unknown-1", "t1", "sp-unknown", unknown, 0, CodeInvalid)

	h.putStatusPage(statusIssuedMs, "own-1", "t1", "sp1", validStatusDoc("status-own"), 0, "")
	// t2 neither reads nor changes the page of t1, even with its ID. The
	// document names a monitor of t2, so the monitor check passes and the
	// page itself is what is not found.
	steal := validStatusDoc("status-steal")
	steal.Groups[0].Entries[0].MonitorID = "x1"
	h.putStatusPage(statusIssuedMs, "steal-1", "t2", "sp1", steal, 1, CodeNotFound)
	h.publishStatusPage(statusIssuedMs, "steal-2", "t2", "sp1", true, 1, CodeNotFound)
	h.deleteStatusPage(statusIssuedMs, "steal-3", "t2", "sp1", CodeNotFound)
	if got := h.storedStatusPage("t1", "sp1"); got.Published || got.Revision != 1 || got.Title != "Status" {
		t.Fatalf("page of t1 changed by t2: %+v", got)
	}
	// The same ID under another tenant is a different page.
	other := validStatusDoc("status-t2")
	other.Groups[0].Entries[0].MonitorID = "x1"
	h.putStatusPage(statusIssuedMs, "own-2", "t2", "sp1", other, 0, "")
	if got := h.storedStatusPage("t2", "sp1"); got.Slug != "status-t2" {
		t.Fatalf("page of t2 = %+v", got)
	}
}

// TestStatusPageSlugIsClusterWide checks that the slug is taken once for all
// tenants, and that the error does not name the other tenant.
func TestStatusPageSlugIsClusterWide(t *testing.T) {
	t.Parallel()
	h := statusFSM(t)
	h.putStatusPage(statusIssuedMs, "slug-1", "t1", "sp1", validStatusDoc("shared-status"), 0, "")

	res := h.putStatusPage(statusIssuedMs, "slug-2", "t2", "sp2", docOn("shared-status", "x1"), 0, CodeConflict)
	var ce *CommandError
	if !errors.As(res.Err, &ce) || !strings.Contains(ce.Message, "slug") || strings.Contains(ce.Message, "t1") {
		t.Fatalf("conflict error = %v, want a slug message without the other tenant", res.Err)
	}
	if _, err := h.st.GetStatusPage(h.ctx, "t2", "sp2"); err == nil {
		t.Fatal("page with a taken slug was stored")
	}

	// A page keeps its own slug on a replacement.
	h.putStatusPage(statusIssuedMs, "slug-3", "t1", "sp1", validStatusDoc("shared-status"), 1, "")
	// Another page of t2 takes a free slug; t1 may not take that one on replacement.
	h.putStatusPage(statusIssuedMs, "slug-4", "t2", "sp3", docOn("other-status", "x1"), 0, "")
	h.putStatusPage(statusIssuedMs, "slug-5", "t1", "sp1", validStatusDoc("other-status"), 2, CodeConflict)
	// A new page of t2 cannot take the slug of t1 either.
	h.putStatusPage(statusIssuedMs, "slug-6", "t2", "sp2", docOn("shared-status", "x1"), 0, CodeConflict)
}

// TestPutStatusPageRevisions covers the optimistic concurrency of a page.
func TestPutStatusPageRevisions(t *testing.T) {
	t.Parallel()
	h := statusFSM(t)
	res := h.putStatusPage(statusIssuedMs, "rev-1", "t1", "sp1", validStatusDoc("status-rev"), 0, "")
	var put PutResult
	if err := json.Unmarshal(res.Result, &put); err != nil || put.ID != "sp1" || put.Revision != 1 {
		t.Fatalf("create result = %s, %v, want ID sp1 at revision 1", res.Result, err)
	}
	// Creating the same ID again conflicts, whatever the revision says.
	h.putStatusPage(statusIssuedMs, "rev-2", "t1", "sp1", validStatusDoc("status-rev"), 0, CodeConflict)
	// A replacement at a stale revision conflicts; a missing page is not found.
	h.putStatusPage(statusIssuedMs, "rev-3", "t1", "sp1", validStatusDoc("status-rev"), 7, CodeConflict)
	h.putStatusPage(statusIssuedMs, "rev-4", "t1", "sp-missing", validStatusDoc("status-missing"), 3, CodeNotFound)

	res = h.putStatusPage(statusIssuedMs, "rev-5", "t1", "sp1", validStatusDoc("status-rev"), 1, "")
	if err := json.Unmarshal(res.Result, &put); err != nil || put.Revision != 2 {
		t.Fatalf("replace result = %s, %v, want revision 2", res.Result, err)
	}
	if got := h.storedStatusPage("t1", "sp1"); got.Revision != 2 {
		t.Fatalf("stored revision = %d, want 2", got.Revision)
	}
}

// TestPutStatusPageKeepsPublished checks that a replacement never changes the
// published flag, and that publishing keeps the document.
func TestPutStatusPageKeepsPublished(t *testing.T) {
	t.Parallel()
	h := statusFSM(t)
	h.putStatusPage(statusIssuedMs, "pub-1", "t1", "sp1", validStatusDoc("status-pub"), 0, "")
	if got := h.storedStatusPage("t1", "sp1"); got.Published {
		t.Fatal("a new page is published")
	}

	h.publishStatusPage(statusIssuedMs, "pub-2", "t1", "sp1", true, 1, "")
	edited := validStatusDoc("status-pub")
	edited.Title = "Renamed"
	h.putStatusPage(statusIssuedMs, "pub-3", "t1", "sp1", edited, 2, "")
	got := h.storedStatusPage("t1", "sp1")
	if !got.Published || got.Title != "Renamed" || got.Revision != 3 {
		t.Fatalf("after replace = %+v, want published, renamed, revision 3", got)
	}

	h.publishStatusPage(statusIssuedMs, "pub-4", "t1", "sp1", false, 3, "")
	got = h.storedStatusPage("t1", "sp1")
	if got.Published || got.Title != "Renamed" || got.Revision != 4 || len(got.Groups) != 1 || got.Slug != "status-pub" {
		t.Fatalf("after unpublish = %+v, want the document kept at revision 4", got)
	}
	h.publishStatusPage(statusIssuedMs, "pub-5", "t1", "sp1", true, 3, CodeConflict)
	h.publishStatusPage(statusIssuedMs, "pub-6", "t1", "sp-missing", true, 0, CodeNotFound)
}

// TestDeleteStatusPage checks that a deleted page is gone and a second delete
// is not found.
func TestDeleteStatusPage(t *testing.T) {
	t.Parallel()
	h := statusFSM(t)
	h.putStatusPage(statusIssuedMs, "del-1", "t1", "sp1", validStatusDoc("status-del"), 0, "")
	h.deleteStatusPage(statusIssuedMs, "del-2", "t1", "sp1", "")
	if _, err := h.st.GetStatusPage(h.ctx, "t1", "sp1"); err == nil {
		t.Fatal("deleted page is still stored")
	}
	h.deleteStatusPage(statusIssuedMs, "del-3", "t1", "sp1", CodeNotFound)
}

// TestStatusPageCommandsNeedLevel16 checks that a cluster below level 16 rejects
// the status page commands and stores nothing.
func TestStatusPageCommandsNeedLevel16(t *testing.T) {
	t.Parallel()
	h := newAlertFSM(t, t.TempDir())
	h.setLevel(StatusPageCommandLevel - 1)
	h.putSystemTenant(1000)
	h.putTenant(1000, "t1")
	h.putMonitor(1000, "t1", "m1")

	h.putStatusPage(statusIssuedMs, "old-1", "t1", "sp1", validStatusDoc("status-old"), 0, CodeUnsupported)
	h.publishStatusPage(statusIssuedMs, "old-2", "t1", "sp1", true, 0, CodeUnsupported)
	h.deleteStatusPage(statusIssuedMs, "old-3", "t1", "sp1", CodeUnsupported)
	if _, err := h.st.GetStatusPage(h.ctx, "t1", "sp1"); err == nil {
		t.Fatal("status page stored below level 16")
	}
}

// TestStatusPageCommandVersion checks that the commands carry version 16, so an
// older binary refuses them instead of applying them differently.
func TestStatusPageCommandVersion(t *testing.T) {
	t.Parallel()
	put, err := NewPutStatusPage("v-1", "t1", "sp1", validStatusDoc("status-v"), 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []*pb.Command{put, NewSetStatusPagePublished("v-2", "t1", "sp1", true, 1), NewDeleteStatusPage("v-3", "t1", "sp1")} {
		if cmd.GetVersion() != StatusPageCommandLevel {
			t.Errorf("%T version = %d, want %d", cmd.GetPayload(), cmd.GetVersion(), StatusPageCommandLevel)
		}
	}
}

func TestStatusPageLimitViolation(t *testing.T) {
	t.Parallel()
	ptr := func(v int) *int { return &v }
	tests := []struct {
		name      string
		lim       tenant.Limits
		pages     int
		violation bool
	}{
		{"below the maximum", tenant.Limits{MaxStatusPages: ptr(2)}, 1, false},
		{"at the maximum", tenant.Limits{MaxStatusPages: ptr(2)}, 2, true},
		{"no maximum", tenant.Limits{}, 1000, false},
		{"maximum of zero", tenant.Limits{MaxStatusPages: ptr(0)}, 0, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := StatusPageLimitViolation(tc.lim, "starter", store.TenantUsage{StatusPages: tc.pages})
			if (err != nil) != tc.violation {
				t.Fatalf("err = %v, want violation %v", err, tc.violation)
			}
			if err != nil {
				var ce *CommandError
				if !errors.As(err, &ce) || ce.Code != CodeLimitExceeded || !strings.Contains(ce.Message, "status page limit") {
					t.Fatalf("err = %v, want a limit_exceeded status page message", err)
				}
			}
		})
	}
}

// TestStatusPageLimitOnCreate checks that the plan limit counts pages on create
// only: updates, publishing and deleting stay possible at the limit.
func TestStatusPageLimitOnCreate(t *testing.T) {
	t.Parallel()
	h := statusFSM(t)
	h.putPlan(1000, "small", `{"maxStatusPages":1}`)
	h.createTenant(1000, "t3", "small")
	h.putMonitor(1000, "t3", "y1")
	doc := func(slug string) StatusPageDocument { return docOn(slug, "y1") }

	h.putStatusPage(statusIssuedMs, "lim-1", "t3", "sp1", doc("status-lim-1"), 0, "")
	h.putStatusPage(statusIssuedMs, "lim-2", "t3", "sp2", doc("status-lim-2"), 0, CodeLimitExceeded)
	h.putStatusPage(statusIssuedMs, "lim-3", "t3", "sp1", doc("status-lim-1"), 1, "")
	h.publishStatusPage(statusIssuedMs, "lim-4", "t3", "sp1", true, 2, "")

	// Deleting frees the slot again.
	h.deleteStatusPage(statusIssuedMs, "lim-5", "t3", "sp1", "")
	h.putStatusPage(statusIssuedMs, "lim-6", "t3", "sp2", doc("status-lim-2"), 0, "")
}

// TestStatusPageAudit checks the audit entries of every status page command.
func TestStatusPageAudit(t *testing.T) {
	t.Parallel()
	h := statusFSM(t)
	user := &pb.Actor{Kind: pb.Actor_KIND_USER, Id: "u-admin", Name: "Ada"}
	withUser := func(cmd *pb.Command) *pb.Command {
		cmd.Actor = user
		return cmd
	}
	put, err := NewPutStatusPage("aud-1", "t1", "sp1", validStatusDoc("status-aud"), 0)
	if err != nil {
		t.Fatal(err)
	}
	steps := []struct {
		name   string
		cmd    *pb.Command
		action string
	}{
		{"create", withUser(put), "status_page.create"},
		{"update", withUser(mustPutStatusPage(t, "aud-2", "t1", "sp1", validStatusDoc("status-aud"), 1)), "status_page.update"},
		{"publish", withUser(NewSetStatusPagePublished("aud-3", "t1", "sp1", true, 2)), "status_page.publish"},
		{"unpublish", withUser(NewSetStatusPagePublished("aud-4", "t1", "sp1", false, 3)), "status_page.unpublish"},
		{"delete", withUser(NewDeleteStatusPage("aud-5", "t1", "sp1")), "status_page.delete"},
	}
	for _, s := range steps {
		t.Run(s.name, func(t *testing.T) {
			res := h.apply(s.cmd, statusIssuedMs)
			checkCode(t, res.Err, "")
			entries := auditEntries(t, h)
			if len(entries) == 0 || entries[0].Index != res.Index {
				t.Fatalf("newest audit entry = %+v, want index %d", entries, res.Index)
			}
			e := entries[0]
			if e.TenantID != "t1" || e.Action != s.action || e.ObjectKind != "status_page" || e.ObjectID != "sp1" ||
				e.ActorKind != auditActorUser || e.ActorName != "Ada" {
				t.Fatalf("audit entry = %+v, want %s on sp1 of t1 by the user", e, s.action)
			}
		})
	}
}

// mustPutStatusPage builds a put and fails the test on a constructor error.
func mustPutStatusPage(t *testing.T, req, tenantID, id string, doc StatusPageDocument, rev uint64) *pb.Command {
	t.Helper()
	cmd, err := NewPutStatusPage(req, tenantID, id, doc, rev)
	if err != nil {
		t.Fatal(err)
	}
	return cmd
}

// TestStatusPageRefusesAPITokens: a token must not decide what a tenant puts on
// the internet, even if a handler missed the check (ADR 0046).
func TestStatusPageRefusesAPITokens(t *testing.T) {
	h := statusFSM(t)
	h.putStatusPage(statusIssuedMs, "create", "t1", "p1", validStatusDoc("page-one"), 0, "")
	put, err := NewPutStatusPage("put", "t1", "p1", validStatusDoc("page-two"), 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []*pb.Command{
		put,
		NewSetStatusPagePublished("publish", "t1", "p1", true, 1),
		NewDeleteStatusPage("delete", "t1", "p1"),
	} {
		cmd.Actor = &pb.Actor{Kind: pb.Actor_KIND_API_TOKEN, Id: "tok-1"}
		checkCode(t, h.apply(cmd, statusIssuedMs).Err, CodeInvalid)
	}
	if p := h.storedStatusPage("t1", "p1"); p.Published || p.Slug != "page-one" || p.Revision != 1 {
		t.Fatalf("page changed by an API token: %+v", p)
	}
}
