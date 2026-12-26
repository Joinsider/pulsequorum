// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/joinsider/pulsequorum/internal/api/gen"
	"github.com/joinsider/pulsequorum/internal/auth"
	"github.com/joinsider/pulsequorum/internal/cluster"
	"github.com/joinsider/pulsequorum/internal/statuspage"
	"github.com/joinsider/pulsequorum/internal/store"
)

const (
	statusPagesPath = "/api/v1/status-pages"
	publicPagePath  = "/status/"
	publicAPIPath   = "/api/v1/public/status/"
)

// tokenAuth is headerAuth, and a request with X-Test-Token is an API token call.
type tokenAuth struct{ headerAuth }

func (a tokenAuth) Authenticate(r *http.Request) (auth.Principal, error) {
	p, err := a.headerAuth.Authenticate(r)
	if err == nil && r.Header.Get("X-Test-Token") != "" {
		p.ViaToken = true
	}
	return p, err
}

// statusEnv returns an env with the command level of the status pages.
func statusEnv(t *testing.T) *env {
	t.Helper()
	e := newEnv(t)
	raiseCommandLevel(t, e, cluster.StatusPageCommandLevel)
	return e
}

// pageBody is a valid page input with one group that holds the monitor.
func pageBody(slug, monitorID string) map[string]any {
	group := map[string]any{"name": "Core", "entries": []map[string]any{{"monitorId": monitorID, "name": "Website"}}}
	return map[string]any{"slug": slug, "title": "Status " + slug, "language": "en", "timezone": "Europe/Berlin",
		"description": "Public", "groups": []map[string]any{group}}
}

// createPage creates a page as principal and fails on any status but 201.
func createPage(t *testing.T, e *env, principal string, body map[string]any) gen.StatusPage {
	t.Helper()
	res := e.do("POST", statusPagesPath, principal, body)
	if res.code != http.StatusCreated {
		t.Fatalf("create page = %d %s", res.code, res.body)
	}
	return decode[gen.StatusPage](t, res)
}

// publish sets the published flag as principal and returns the response.
func publish(e *env, principal, id string, published bool) response {
	return e.do("PUT", statusPagesPath+"/"+id+"/published", principal, map[string]any{"published": published})
}

// suspendTenant marks a tenant as suspended in the store.
func suspendTenant(t *testing.T, e *env, id string) {
	t.Helper()
	ctx := context.Background()
	if err := e.state.Update(ctx, func(tx store.StateTx) error {
		tn, err := tx.GetTenant(ctx, id)
		if err != nil {
			return err
		}
		tn.Suspended = true
		return tx.PutTenant(ctx, tn)
	}); err != nil {
		t.Fatal(err)
	}
}

// TestStatusPageCRUD: a page is created unpublished, read, changed, and deleted.
func TestStatusPageCRUD(t *testing.T) {
	t.Parallel()
	e := statusEnv(t)
	monitorID := createMonitorAs(t, e, editor, "api")

	created := createPage(t, e, editor, pageBody("crud-page", monitorID))
	if created.Published {
		t.Error("a new page is published")
	}
	if created.Slug != "crud-page" || created.Title != "Status crud-page" || created.Language != gen.StatusPageLanguageEn ||
		created.Timezone != "Europe/Berlin" || created.Description == nil || *created.Description != "Public" {
		t.Errorf("created = %+v", created)
	}
	if len(created.Groups) != 1 || len(created.Groups[0].Entries) != 1 ||
		created.Groups[0].Entries[0].MonitorId.String() != monitorID || created.Groups[0].Entries[0].Name != "Website" {
		t.Errorf("groups = %+v", created.Groups)
	}
	id := created.Id.String()

	if res := e.do("GET", statusPagesPath+"/"+id, viewer, nil); res.code != http.StatusOK {
		t.Errorf("viewer get = %d %s", res.code, res.body)
	} else if got := decode[gen.StatusPage](t, res); got.Id != created.Id || got.Slug != "crud-page" {
		t.Errorf("get = %+v", got)
	}

	body := pageBody("crud-page", monitorID)
	body["title"] = "Renamed"
	res := e.do("PUT", statusPagesPath+"/"+id, editor, body)
	if res.code != http.StatusOK {
		t.Fatalf("update = %d %s", res.code, res.body)
	}
	if got := decode[gen.StatusPage](t, res); got.Title != "Renamed" || got.Published {
		t.Errorf("updated = %+v", got)
	}

	list := decode[[]gen.StatusPage](t, e.do("GET", statusPagesPath, viewer, nil))
	if len(list) != 1 || list[0].Id != created.Id || list[0].Title != "Renamed" {
		t.Errorf("list = %+v", list)
	}

	if res := e.do("DELETE", statusPagesPath+"/"+id, editor, nil); res.code != http.StatusNoContent {
		t.Fatalf("delete = %d %s", res.code, res.body)
	}
	if res := e.do("GET", statusPagesPath+"/"+id, editor, nil); res.code != http.StatusNotFound {
		t.Errorf("get after delete = %d, want 404", res.code)
	}
}

// TestStatusPageRoles: viewers only read, editors create and edit, and only
// tenant admins publish. Anonymous callers are refused.
func TestStatusPageRoles(t *testing.T) {
	t.Parallel()
	e := statusEnv(t)
	monitorID := createMonitorAs(t, e, editor, "api")
	id := createPage(t, e, editor, pageBody("roles-page", monitorID)).Id.String()

	tests := []struct {
		name      string
		principal string
		method    string
		path      string
		body      any
		code      int
	}{
		{"viewer may not create", viewer, "POST", statusPagesPath, pageBody("viewer-page", monitorID), http.StatusForbidden},
		{"viewer may not update", viewer, "PUT", statusPagesPath + "/" + id, pageBody("roles-page", monitorID), http.StatusForbidden},
		{"viewer may not delete", viewer, "DELETE", statusPagesPath + "/" + id, nil, http.StatusForbidden},
		{"viewer may not publish", viewer, "PUT", statusPagesPath + "/" + id + "/published", map[string]any{"published": true}, http.StatusForbidden},
		{"editor may not publish", editor, "PUT", statusPagesPath + "/" + id + "/published", map[string]any{"published": true}, http.StatusForbidden},
		{"anonymous may not create", "", "POST", statusPagesPath, pageBody("anon-page", monitorID), http.StatusUnauthorized},
		{"anonymous may not list", "", "GET", statusPagesPath, nil, http.StatusUnauthorized},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := e.do(tt.method, tt.path, tt.principal, tt.body)
			if res.code != tt.code {
				t.Errorf("status = %d %s, want %d", res.code, res.body, tt.code)
			}
		})
	}
	if res := e.do("GET", statusPagesPath, viewer, nil); res.code != http.StatusOK {
		t.Errorf("viewer lists = %d %s", res.code, res.body)
	}
	if res := e.do("PUT", statusPagesPath+"/"+id, editor, pageBody("roles-page", monitorID)); res.code != http.StatusOK {
		t.Errorf("editor updates = %d %s", res.code, res.body)
	}
}

// TestStatusPagePublishing: a tenant admin publishes and unpublishes; the
// public address follows at once. A new page is not public.
func TestStatusPagePublishing(t *testing.T) {
	t.Parallel()
	e := statusEnv(t)
	monitorID := createMonitorAs(t, e, editor, "api")
	id := createPage(t, e, editor, pageBody("publish-me", monitorID)).Id.String()

	if res := e.do("GET", publicPagePath+"publish-me", "", nil); res.code != http.StatusNotFound {
		t.Errorf("unpublished page = %d, want 404", res.code)
	}
	res := publish(e, admin, id, true)
	if res.code != http.StatusOK || !decode[gen.StatusPage](t, res).Published {
		t.Fatalf("publish = %d %s", res.code, res.body)
	}
	if res := e.do("GET", publicPagePath+"publish-me", "", nil); res.code != http.StatusOK {
		t.Errorf("published page = %d, want 200", res.code)
	}
	res = publish(e, admin, id, false)
	if res.code != http.StatusOK || decode[gen.StatusPage](t, res).Published {
		t.Fatalf("unpublish = %d %s", res.code, res.body)
	}
	if res := e.do("GET", publicPagePath+"publish-me", "", nil); res.code != http.StatusNotFound {
		t.Errorf("unpublished again = %d, want 404", res.code)
	}
}

// TestStatusPageOtherTenant: another tenant gets 404 for every operation on
// the page and does not see it in its list.
func TestStatusPageOtherTenant(t *testing.T) {
	t.Parallel()
	e := statusEnv(t)
	monitorID := createMonitorAs(t, e, editor, "api")
	id := createPage(t, e, editor, pageBody("mine-only", monitorID)).Id.String()

	tests := []struct {
		name, method, path string
		body               any
	}{
		{"get", "GET", statusPagesPath + "/" + id, nil},
		{"update", "PUT", statusPagesPath + "/" + id, pageBody("mine-only", monitorID)},
		{"publish", "PUT", statusPagesPath + "/" + id + "/published", map[string]any{"published": true}},
		{"delete", "DELETE", statusPagesPath + "/" + id, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if res := e.do(tt.method, tt.path, other, tt.body); res.code != http.StatusNotFound {
				t.Errorf("status = %d %s, want 404", res.code, res.body)
			}
		})
	}
	if list := decode[[]gen.StatusPage](t, e.do("GET", statusPagesPath, other, nil)); len(list) != 0 {
		t.Errorf("other tenant lists %d pages", len(list))
	}
	if res := e.do("GET", statusPagesPath+"/"+id, editor, nil); res.code != http.StatusOK {
		t.Errorf("owner get after the attempts = %d %s", res.code, res.body)
	}
}

// TestStatusPageTokensRefused: API tokens get 403 on every status page
// operation, whatever their role.
func TestStatusPageTokensRefused(t *testing.T) {
	t.Parallel()
	e := newEnvTweaked(t, false, func(d *Deps) { d.Authenticator = tokenAuth{} })
	raiseCommandLevel(t, e, cluster.StatusPageCommandLevel)
	monitorID := createMonitorAs(t, e, editor, "api")
	id := createPage(t, e, editor, pageBody("token-page", monitorID)).Id.String()

	tokenHeader := []string{"X-Test-Token", "1"}
	tests := []struct {
		name, method, path string
		body               any
	}{
		{"list", "GET", statusPagesPath, nil},
		{"get", "GET", statusPagesPath + "/" + id, nil},
		{"create", "POST", statusPagesPath, pageBody("token-new", monitorID)},
		{"update", "PUT", statusPagesPath + "/" + id, pageBody("token-page", monitorID)},
		{"publish", "PUT", statusPagesPath + "/" + id + "/published", map[string]any{"published": true}},
		{"delete", "DELETE", statusPagesPath + "/" + id, nil},
	}
	for _, principal := range []string{admin, editor} {
		for _, tt := range tests {
			t.Run(tt.name+" "+principal, func(t *testing.T) {
				res := e.do(tt.method, tt.path, principal, tt.body, tokenHeader...)
				if res.code != http.StatusForbidden {
					t.Errorf("status = %d %s, want 403", res.code, res.body)
				}
			})
		}
	}
	if res := e.do("GET", statusPagesPath+"/"+id, admin, nil); res.code != http.StatusOK {
		t.Errorf("the same principal without a token = %d %s", res.code, res.body)
	}
}

// TestStatusPageValidation: every invalid input is 422 with the field that
// is wrong, and nothing is stored.
func TestStatusPageValidation(t *testing.T) {
	t.Parallel()
	e := statusEnv(t)
	monitorID := createMonitorAs(t, e, editor, "api")

	withGroups := func(n int) []map[string]any {
		out := make([]map[string]any, n)
		for i := range out {
			out[i] = map[string]any{"name": "G", "entries": []map[string]any{}}
		}
		return out
	}
	entries := func(n int) []map[string]any {
		var es []map[string]any
		for range n {
			es = append(es, map[string]any{"monitorId": monitorID, "name": "E"})
		}
		return []map[string]any{{"name": "Many", "entries": es}}
	}
	tests := []struct {
		name  string
		field string
		edit  func(body map[string]any)
	}{
		{"slug too short", "/slug", func(b map[string]any) { b["slug"] = "ab" }},
		{"slug leading dash", "/slug", func(b map[string]any) { b["slug"] = "-abc" }},
		{"slug trailing dash", "/slug", func(b map[string]any) { b["slug"] = "abc-" }},
		{"slug upper case", "/slug", func(b map[string]any) { b["slug"] = "ABC" }},
		{"slug too long", "/slug", func(b map[string]any) { b["slug"] = strings.Repeat("a", 64) }},
		{"title empty", "/title", func(b map[string]any) { b["title"] = "" }},
		{"title too long", "/title", func(b map[string]any) { b["title"] = strings.Repeat("t", 101) }},
		{"title control character", "/title", func(b map[string]any) { b["title"] = "a\x01b" }},
		{"language unknown", "/language", func(b map[string]any) { b["language"] = "fr" }},
		{"timezone empty", "/timezone", func(b map[string]any) { b["timezone"] = "" }},
		{"timezone Local", "/timezone", func(b map[string]any) { b["timezone"] = "Local" }},
		{"timezone unknown", "/timezone", func(b map[string]any) { b["timezone"] = "Nowhere/City" }},
		{"description too long", "/description", func(b map[string]any) { b["description"] = strings.Repeat("d", 1001) }},
		{"too many groups", "/groups", func(b map[string]any) { b["groups"] = withGroups(21) }},
		{"too many entries", "/groups", func(b map[string]any) { b["groups"] = entries(101) }},
		{"empty group name", "/groups/0/name", func(b map[string]any) {
			b["groups"] = []map[string]any{{"name": "", "entries": []map[string]any{}}}
		}},
		{"empty entry name", "/groups/0/entries/0/name", func(b map[string]any) {
			b["groups"] = []map[string]any{{"name": "G", "entries": []map[string]any{{"monitorId": monitorID, "name": ""}}}}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := pageBody("valid-slug", monitorID)
			tt.edit(body)
			res := e.do("POST", statusPagesPath, editor, body)
			if res.code != http.StatusUnprocessableEntity {
				t.Fatalf("status = %d %s, want 422", res.code, res.body)
			}
			if _, ok := problemFields(t, res)[tt.field]; !ok {
				t.Errorf("fields = %v, want an error for %s", problemFields(t, res), tt.field)
			}
		})
	}
	if list := decode[[]gen.StatusPage](t, e.do("GET", statusPagesPath, editor, nil)); len(list) != 0 {
		t.Errorf("invalid pages were stored: %d", len(list))
	}
}

// TestStatusPageMonitorOfOtherTenant: an entry must name a monitor of the
// tenant; the monitor of another tenant is a field error on the entry.
func TestStatusPageMonitorOfOtherTenant(t *testing.T) {
	t.Parallel()
	e := statusEnv(t)
	foreign := createMonitorAs(t, e, other, "foreign")
	res := e.do("POST", statusPagesPath, editor, pageBody("foreign-entry", foreign))
	if res.code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d %s, want 422", res.code, res.body)
	}
	if _, ok := problemFields(t, res)["/groups/0/entries/0/monitorId"]; !ok {
		t.Errorf("fields = %v, want /groups/0/entries/0/monitorId", problemFields(t, res))
	}
}

// TestStatusPageSlugTaken: a slug of another tenant is a conflict that does
// not name that tenant.
func TestStatusPageSlugTaken(t *testing.T) {
	t.Parallel()
	e := statusEnv(t)
	otherMonitor := createMonitorAs(t, e, other, "foreign")
	createPage(t, e, other, pageBody("taken-slug", otherMonitor))

	res := e.do("POST", statusPagesPath, editor, pageBody("taken-slug", createMonitorAs(t, e, editor, "own")))
	if res.code != http.StatusConflict {
		t.Fatalf("status = %d %s, want 409", res.code, res.body)
	}
	p := decode[gen.Problem](t, res)
	if p.Detail == nil {
		t.Fatal("no detail")
	}
	for _, name := range []string{"tenant-b", "tenant", "other"} {
		if strings.Contains(strings.ToLower(*p.Detail), name) {
			t.Errorf("detail %q names the other tenant (%q)", *p.Detail, name)
		}
	}
}

// TestStatusPageIdempotentCreate: a retry with the same key returns the page of the first attempt.
func TestStatusPageIdempotentCreate(t *testing.T) {
	t.Parallel()
	e := statusEnv(t)
	monitorID := createMonitorAs(t, e, editor, "api")
	key := uuid.NewString()
	first := e.do("POST", statusPagesPath, editor, pageBody("retry-page", monitorID), "Idempotency-Key", key)
	second := e.do("POST", statusPagesPath, editor, pageBody("retry-page", monitorID), "Idempotency-Key", key)
	if first.code != http.StatusCreated || second.code != http.StatusCreated {
		t.Fatalf("statuses = %d and %d, want 201 twice: %s", first.code, second.code, second.body)
	}
	if a, b := decode[gen.StatusPage](t, first).Id, decode[gen.StatusPage](t, second).Id; a != b {
		t.Errorf("retry created %s, first attempt %s", b, a)
	}
	if list := decode[[]gen.StatusPage](t, e.do("GET", statusPagesPath, editor, nil)); len(list) != 1 {
		t.Errorf("pages = %d, want 1", len(list))
	}
}

// TestStatusPageLeavesOutDeletedMonitors: entries of a deleted monitor are
// left out on read, and the page can be saved again as it was read.
func TestStatusPageLeavesOutDeletedMonitors(t *testing.T) {
	t.Parallel()
	e := statusEnv(t)
	kept := createMonitorAs(t, e, editor, "kept")
	gone := createMonitorAs(t, e, editor, "gone")
	body := pageBody("after-delete", kept)
	body["groups"] = []map[string]any{{"name": "Core", "entries": []map[string]any{
		{"monitorId": kept, "name": "Kept"}, {"monitorId": gone, "name": "Gone"}}}}
	id := createPage(t, e, editor, body).Id.String()

	if res := e.do("DELETE", "/api/v1/monitors/"+gone, editor, nil); res.code != http.StatusNoContent {
		t.Fatalf("delete monitor = %d %s", res.code, res.body)
	}
	res := e.do("GET", statusPagesPath+"/"+id, editor, nil)
	page := decode[gen.StatusPage](t, res)
	if res.code != http.StatusOK || len(page.Groups) != 1 || len(page.Groups[0].Entries) != 1 || page.Groups[0].Entries[0].Name != "Kept" {
		t.Fatalf("read = %d %+v, want only the kept entry", res.code, page.Groups)
	}
	// Saving what was read keeps the page valid.
	saved := e.do("PUT", statusPagesPath+"/"+id, editor, map[string]any{"slug": page.Slug, "title": page.Title,
		"language": string(page.Language), "timezone": page.Timezone, "groups": page.Groups})
	if saved.code != http.StatusOK {
		t.Errorf("save after read = %d %s", saved.code, saved.body)
	}
}

// TestStatusPageAudit: every change is in the audit log with its action.
func TestStatusPageAudit(t *testing.T) {
	t.Parallel()
	e := statusEnv(t)
	monitorID := createMonitorAs(t, e, editor, "api")
	id := createPage(t, e, editor, pageBody("audited-page", monitorID)).Id.String()
	if res := e.do("PUT", statusPagesPath+"/"+id, editor, pageBody("audited-page", monitorID)); res.code != http.StatusOK {
		t.Fatalf("update = %d %s", res.code, res.body)
	}
	publish(e, admin, id, true)
	publish(e, admin, id, false)
	if res := e.do("DELETE", statusPagesPath+"/"+id, editor, nil); res.code != http.StatusNoContent {
		t.Fatalf("delete = %d %s", res.code, res.body)
	}

	page := auditItems(t, e, admin, "?limit=200")
	var got []string
	for _, entry := range entriesOf(page, id) {
		if entry.ObjectKind != "status_page" {
			t.Errorf("entry %s has kind %q", entry.Action, entry.ObjectKind)
		}
		got = append(got, entry.Action)
	}
	// The log lists the newest entry first.
	want := []string{"status_page.delete", "status_page.unpublish", "status_page.publish", "status_page.update", "status_page.create"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("audit actions = %v, want %v", got, want)
	}
}

// TestStatusPagePlanLimit: a plan without room for another page refuses it with 403.
func TestStatusPagePlanLimit(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	enableTenantAdmin(t, e)
	raiseCommandLevel(t, e, cluster.StatusPageCommandLevel)
	putPlan(t, e, "small", map[string]any{"name": "Small", "limits": map[string]any{"maxStatusPages": 1}})
	tn := createTenant(t, e, map[string]any{"name": "Small Co", "plan": "small"})
	tenantEditor := principalFor(tn.Id, "tenant-editor")
	monitorID := createMonitorAs(t, e, tenantEditor, "api")

	createPage(t, e, tenantEditor, pageBody("first-page", monitorID))
	res := e.do("POST", statusPagesPath, tenantEditor, pageBody("second-page", monitorID))
	if res.code != http.StatusForbidden || !strings.Contains(string(res.body), "status page limit reached") {
		t.Errorf("second page = %d %s, want 403 with the limit", res.code, res.body)
	}
}

// TestStatusPageUsageAndExceeded: the usage counts the pages, and a smaller
// plan lists the status page limit as exceeded, the stock stays.
func TestStatusPageUsageAndExceeded(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	enableTenantAdmin(t, e)
	raiseCommandLevel(t, e, cluster.StatusPageCommandLevel)
	putPlan(t, e, "roomy", map[string]any{"name": "Roomy", "limits": map[string]any{"maxStatusPages": 2}})
	tn := createTenant(t, e, map[string]any{"name": "Growing Co", "plan": "roomy"})
	admin := principalFor(tn.Id, "tenant-admin")
	tenantEditor := principalFor(tn.Id, "tenant-editor")
	monitorID := createMonitorAs(t, e, tenantEditor, "api")
	createPage(t, e, tenantEditor, pageBody("usage-one", monitorID))
	createPage(t, e, tenantEditor, pageBody("usage-two", monitorID))

	own := decode[gen.OwnTenant](t, e.do("GET", ownTenantPath, admin, nil))
	if own.Usage.StatusPages == nil || *own.Usage.StatusPages != 2 {
		t.Errorf("usage.statusPages = %v, want 2", own.Usage.StatusPages)
	}
	if len(own.Exceeded) != 0 {
		t.Errorf("exceeded = %+v before lowering the plan", own.Exceeded)
	}

	putPlan(t, e, "roomy", map[string]any{"name": "Roomy", "limits": map[string]any{"maxStatusPages": 1}})
	own = decode[gen.OwnTenant](t, e.do("GET", ownTenantPath, admin, nil))
	if len(own.Exceeded) != 1 || own.Exceeded[0].Limit != gen.MaxStatusPages ||
		own.Exceeded[0].Allowed != 1 || own.Exceeded[0].Actual != 2 {
		t.Errorf("exceeded = %+v, want maxStatusPages 2 of 1", own.Exceeded)
	}
	if res := e.do("POST", statusPagesPath, tenantEditor, pageBody("usage-three", monitorID)); res.code != http.StatusForbidden {
		t.Errorf("new page over the lowered limit = %d, want 403", res.code)
	}
}

// publicPage fetches an address without credentials.
func publicPage(e *env, path string, headers ...string) response {
	return e.do("GET", path, "", nil, headers...)
}

// gunzip returns the content of a gzip body or fails the test.
func gunzip(t *testing.T, b []byte) []byte {
	t.Helper()
	r, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestPublicStatusPageHTML: the page needs no credentials, carries the policy
// and the cache headers, and is compressed only when the client accepts it.
func TestPublicStatusPageHTML(t *testing.T) {
	t.Parallel()
	e := statusEnv(t)
	monitorID := createMonitorAs(t, e, editor, "api")
	id := createPage(t, e, editor, pageBody("public-html", monitorID)).Id.String()
	publish(e, admin, id, true)

	res := publicPage(e, publicPagePath+"public-html")
	if res.code != http.StatusOK {
		t.Fatalf("status = %d %s", res.code, res.body)
	}
	if got := res.hdr.Get("Content-Type"); got != "text/html; charset=utf-8" {
		t.Errorf("Content-Type = %q", got)
	}
	if got := res.hdr.Get("Content-Security-Policy"); got != statuspage.CSP {
		t.Errorf("Content-Security-Policy = %q", got)
	}
	if got := res.hdr.Get("Cache-Control"); got != "public, max-age=30" {
		t.Errorf("Cache-Control = %q", got)
	}
	if got := res.hdr.Get("Content-Encoding"); got != "" {
		t.Errorf("Content-Encoding = %q without Accept-Encoding", got)
	}
	if !strings.HasPrefix(string(res.body), "<!DOCTYPE html>") || !strings.Contains(string(res.body), "Status public-html") {
		t.Errorf("body = %.80s", res.body)
	}

	zipped := publicPage(e, publicPagePath+"public-html", "Accept-Encoding", "gzip")
	if zipped.hdr.Get("Content-Encoding") != "gzip" {
		t.Errorf("Content-Encoding = %q with gzip accepted", zipped.hdr.Get("Content-Encoding"))
	}
	if !bytes.Equal(gunzip(t, zipped.body), res.body) {
		t.Error("gzip body differs from the plain body")
	}

	head := e.do("HEAD", publicPagePath+"public-html", "", nil)
	if head.code != http.StatusOK || head.hdr.Get("Cache-Control") != "public, max-age=30" {
		t.Errorf("HEAD = %d, Cache-Control %q", head.code, head.hdr.Get("Cache-Control"))
	}
}

// TestPublicStatusPageNotFoundIsUniform: unknown, unpublished and suspended
// pages answer the same 404, byte for byte and with the same headers.
func TestPublicStatusPageNotFoundIsUniform(t *testing.T) {
	t.Parallel()
	e := statusEnv(t)
	monitorID := createMonitorAs(t, e, editor, "api")
	createPage(t, e, editor, pageBody("draft-page", monitorID))
	suspended := createPage(t, e, other, pageBody("suspended-page", createMonitorAs(t, e, other, "foreign")))
	publish(e, "tenant-b:tenant-admin", suspended.Id.String(), true)
	suspendTenant(t, e, "tenant-b")

	// The unknown slug is checked first, so the reference is the unknown one.
	unknown := publicPage(e, publicPagePath+"no-such-page")
	if unknown.code != http.StatusNotFound {
		t.Fatalf("unknown = %d", unknown.code)
	}
	for _, slug := range []string{"draft-page", "suspended-page"} {
		res := publicPage(e, publicPagePath+slug)
		if res.code != unknown.code || !bytes.Equal(res.body, unknown.body) {
			t.Errorf("%s: status %d body %q; unknown answers %d %q", slug, res.code, res.body, unknown.code, unknown.body)
		}
		if !reflect.DeepEqual(res.hdr, unknown.hdr) {
			t.Errorf("%s: headers %v differ from the unknown page %v", slug, res.hdr, unknown.hdr)
		}
	}
	if got := unknown.hdr.Get("Cache-Control"); got != "no-store" {
		t.Errorf("404 Cache-Control = %q, want no-store", got)
	}
	if strings.Contains(string(unknown.body), "suspended") || strings.Contains(string(unknown.body), "draft") {
		t.Error("the 404 names the page")
	}
}

// TestPublicStatusPageJSON: the JSON address has the same cache headers and
// answers 404 for an unpublished page.
func TestPublicStatusPageJSON(t *testing.T) {
	t.Parallel()
	e := statusEnv(t)
	monitorID := createMonitorAs(t, e, editor, "api")
	id := createPage(t, e, editor, pageBody("public-json", monitorID)).Id.String()

	if res := publicPage(e, publicAPIPath+"public-json"); res.code != http.StatusNotFound {
		t.Errorf("unpublished JSON = %d, want 404", res.code)
	}
	publish(e, admin, id, true)
	res := publicPage(e, publicAPIPath+"public-json")
	if res.code != http.StatusOK {
		t.Fatalf("JSON = %d %s", res.code, res.body)
	}
	if got := res.hdr.Get("Cache-Control"); got != "public, max-age=30" {
		t.Errorf("Cache-Control = %q", got)
	}
	page := decode[gen.PublicStatusPage](t, res)
	if page.Title != "Status public-json" || len(page.Groups) != 1 || page.Groups[0].Entries[0].Name != "Website" {
		t.Errorf("page = %+v", page)
	}
	if strings.Contains(string(res.body), monitorID) {
		t.Error("the JSON contains the monitor ID")
	}
}

// TestPublicStatusPageJSONSuspendedIsUniform: the JSON address of a published
// page answers until the tenant is suspended, then exactly like an unknown slug.
func TestPublicStatusPageJSONSuspendedIsUniform(t *testing.T) {
	t.Parallel()
	e := statusEnv(t)
	suspended := createPage(t, e, other, pageBody("suspended-json", createMonitorAs(t, e, other, "foreign")))
	publish(e, other, suspended.Id.String(), true)

	if res := publicPage(e, publicAPIPath+"suspended-json"); res.code != http.StatusOK {
		t.Fatalf("JSON before the suspension = %d %s", res.code, res.body)
	}
	suspendTenant(t, e, "tenant-b")

	unknown := publicPage(e, publicAPIPath+"no-such-page")
	if unknown.code != http.StatusNotFound {
		t.Fatalf("unknown JSON = %d", unknown.code)
	}
	res := publicPage(e, publicAPIPath+"suspended-json")
	if res.code != unknown.code || !bytes.Equal(res.body, unknown.body) {
		t.Errorf("suspended JSON: status %d body %q; unknown answers %d %q", res.code, res.body, unknown.code, unknown.body)
	}
	if !reflect.DeepEqual(res.hdr, unknown.hdr) {
		t.Errorf("suspended JSON headers %v differ from the unknown page %v", res.hdr, unknown.hdr)
	}
	if strings.Contains(string(res.body), "suspended") || strings.Contains(string(res.body), suspended.Id.String()) {
		t.Errorf("the 404 names the page: %s", res.body)
	}
}

// TestPublicStatusPageVary: the HTML answer says that its body depends on
// Accept-Encoding, both for the compressed and for the plain form, so that
// caches keep the two apart.
func TestPublicStatusPageVary(t *testing.T) {
	t.Parallel()
	e := statusEnv(t)
	monitorID := createMonitorAs(t, e, editor, "api")
	id := createPage(t, e, editor, pageBody("public-vary", monitorID)).Id.String()
	publish(e, admin, id, true)

	tests := []struct {
		name    string
		headers []string
		encoded bool
	}{
		{"plain", nil, false},
		{"gzip", []string{"Accept-Encoding", "gzip"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			res := publicPage(e, publicPagePath+"public-vary", tt.headers...)
			if res.code != http.StatusOK {
				t.Fatalf("status = %d %s", res.code, res.body)
			}
			if got := res.hdr.Values("Vary"); !reflect.DeepEqual(got, []string{"Accept-Encoding"}) {
				t.Errorf("Vary = %q, want exactly Accept-Encoding", got)
			}
			if got := res.hdr.Get("Content-Encoding") == "gzip"; got != tt.encoded {
				t.Errorf("gzip encoded = %v, want %v", got, tt.encoded)
			}
		})
	}
}
