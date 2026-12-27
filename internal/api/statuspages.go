// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/joinsider/pulsequorum/internal/api/gen"
	"github.com/joinsider/pulsequorum/internal/auth"
	"github.com/joinsider/pulsequorum/internal/checker"
	"github.com/joinsider/pulsequorum/internal/cluster"
	"github.com/joinsider/pulsequorum/internal/statuspage"
	"github.com/joinsider/pulsequorum/internal/store"
)

// StatusPagePathPrefix is the path below which the public status pages are
// served as HTML (ADR 0046). /status itself belongs to the web interface.
const StatusPagePathPrefix = "/status/"

// statusPageCacheControl lets browsers and reverse proxies share one answer.
var statusPageCacheControl = "public, max-age=" + strconv.Itoa(int(statuspage.CacheFor/time.Second))

// serveStatusPage serves a public status page as HTML without scripts. It is
// not part of the REST contract.
func (h *Handlers) serveStatusPage(w http.ResponseWriter, r *http.Request) {
	hd := w.Header()
	hd.Set("Content-Security-Policy", statuspage.CSP)
	hd.Set("Content-Type", "text/html; charset=utf-8")
	out, err := h.statusPages.Get(r.Context(), r.PathValue("slug"))
	switch {
	case errors.Is(err, store.ErrNotFound):
		hd.Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(statuspage.NotFoundHTML))
		return
	case err != nil:
		h.log.Error("building a public status page failed", "err", err)
		WriteProblem(w, http.StatusInternalServerError, "Internal Server Error", "")
		return
	}
	hd.Set("Cache-Control", statusPageCacheControl)
	hd.Add("Vary", "Accept-Encoding")
	body := out.HTML
	if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		hd.Set("Content-Encoding", "gzip")
		body = out.GzipHTML
	}
	hd.Set("Content-Length", strconv.Itoa(len(body)))
	_, _ = bytes.NewReader(body).WriteTo(w)
}

// GetPublicStatusPage returns the same content as JSON.
func (h *Handlers) GetPublicStatusPage(ctx context.Context, req gen.GetPublicStatusPageRequestObject) (gen.GetPublicStatusPageResponseObject, error) {
	out, err := h.statusPages.Get(ctx, req.Slug)
	if errors.Is(err, store.ErrNotFound) {
		return nil, notFound("status page")
	}
	if err != nil {
		return nil, err
	}
	return gen.GetPublicStatusPage200JSONResponse{
		Body:    out.Page,
		Headers: gen.GetPublicStatusPage200ResponseHeaders{CacheControl: &statusPageCacheControl},
	}, nil
}

// statusPagePrincipal is principal for the management of status pages, which
// API tokens may not use: a page puts tenant data on the internet.
func statusPagePrincipal(ctx context.Context, need access) (auth.Principal, error) {
	p, err := principal(ctx, need)
	if err != nil {
		return auth.Principal{}, err
	}
	if p.ViaToken {
		return auth.Principal{}, &Problem{Status: http.StatusForbidden, Title: "Forbidden", Detail: "status pages need an interactive login"}
	}
	return p, nil
}

// ListStatusPages returns the status pages of the caller's tenant.
func (h *Handlers) ListStatusPages(ctx context.Context, _ gen.ListStatusPagesRequestObject) (gen.ListStatusPagesResponseObject, error) {
	p, err := statusPagePrincipal(ctx, readAccess)
	if err != nil {
		return nil, err
	}
	pages, err := h.deps.State.ListStatusPages(ctx, p.TenantID)
	if err != nil {
		return nil, err
	}
	out := make(gen.ListStatusPages200JSONResponse, 0, len(pages))
	for _, sp := range pages {
		api, err := h.apiStatusPage(ctx, sp)
		if err != nil {
			return nil, err
		}
		out = append(out, api)
	}
	return out, nil
}

// GetStatusPage returns one status page of the caller's tenant.
func (h *Handlers) GetStatusPage(ctx context.Context, req gen.GetStatusPageRequestObject) (gen.GetStatusPageResponseObject, error) {
	p, err := statusPagePrincipal(ctx, readAccess)
	if err != nil {
		return nil, err
	}
	out, err := h.readStatusPage(ctx, p.TenantID, req.StatusPageId.String())
	return gen.GetStatusPage200JSONResponse(out), err
}

// CreateStatusPage creates an unpublished page.
func (h *Handlers) CreateStatusPage(ctx context.Context, req gen.CreateStatusPageRequestObject) (gen.CreateStatusPageResponseObject, error) {
	p, err := statusPagePrincipal(ctx, editAccess)
	if err != nil {
		return nil, err
	}
	doc, err := h.statusPageDocument(ctx, p.TenantID, req.Body)
	if err != nil {
		return nil, err
	}
	id, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}
	cmd, err := cluster.NewPutStatusPage(requestID(p.TenantID, req.Params.IdempotencyKey), p.TenantID, id.String(), doc, 0)
	if err != nil {
		return nil, statusPageProblem(err)
	}
	res, err := h.apply(ctx, cmd)
	if err != nil {
		return nil, err
	}
	// A deduplicated retry returns the ID of the first attempt.
	var put cluster.PutResult
	if err := json.Unmarshal(res.Result, &put); err != nil {
		return nil, fmt.Errorf("decode put result: %w", err)
	}
	out, err := h.readStatusPage(ctx, p.TenantID, put.ID)
	return gen.CreateStatusPage201JSONResponse(out), err
}

// UpdateStatusPage replaces the content of a page. The write is conditional on
// the revision that was read just before (ErrConflict otherwise).
func (h *Handlers) UpdateStatusPage(ctx context.Context, req gen.UpdateStatusPageRequestObject) (gen.UpdateStatusPageResponseObject, error) {
	p, err := statusPagePrincipal(ctx, editAccess)
	if err != nil {
		return nil, err
	}
	current, err := h.statusPage(ctx, p.TenantID, req.StatusPageId.String())
	if err != nil {
		return nil, err
	}
	doc, err := h.statusPageDocument(ctx, p.TenantID, req.Body)
	if err != nil {
		return nil, err
	}
	cmd, err := cluster.NewPutStatusPage(uuid.NewString(), p.TenantID, current.ID, doc, current.Revision)
	if err != nil {
		return nil, statusPageProblem(err)
	}
	if _, err := h.apply(ctx, cmd); err != nil {
		return nil, err
	}
	out, err := h.readStatusPage(ctx, p.TenantID, current.ID)
	return gen.UpdateStatusPage200JSONResponse(out), err
}

// SetStatusPagePublished publishes or unpublishes a page. Only tenant admins
// decide that tenant data becomes public (ADR 0046, point 7).
func (h *Handlers) SetStatusPagePublished(ctx context.Context, req gen.SetStatusPagePublishedRequestObject) (gen.SetStatusPagePublishedResponseObject, error) {
	p, err := statusPagePrincipal(ctx, adminAccess)
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, &Problem{Status: http.StatusBadRequest, Title: problemTitleBadRequest, Detail: "request body is required"}
	}
	current, err := h.statusPage(ctx, p.TenantID, req.StatusPageId.String())
	if err != nil {
		return nil, err
	}
	if current.Published != req.Body.Published {
		cmd := cluster.NewSetStatusPagePublished(uuid.NewString(), p.TenantID, current.ID, req.Body.Published, current.Revision)
		if _, err := h.apply(ctx, cmd); err != nil {
			return nil, err
		}
	}
	out, err := h.readStatusPage(ctx, p.TenantID, current.ID)
	return gen.SetStatusPagePublished200JSONResponse(out), err
}

// DeleteStatusPage removes a page; its address answers 404 from then on.
func (h *Handlers) DeleteStatusPage(ctx context.Context, req gen.DeleteStatusPageRequestObject) (gen.DeleteStatusPageResponseObject, error) {
	p, err := statusPagePrincipal(ctx, editAccess)
	if err != nil {
		return nil, err
	}
	current, err := h.statusPage(ctx, p.TenantID, req.StatusPageId.String())
	if err != nil {
		return nil, err
	}
	if _, err := h.apply(ctx, cluster.NewDeleteStatusPage(uuid.NewString(), p.TenantID, current.ID)); err != nil {
		return nil, err
	}
	return gen.DeleteStatusPage204Response{}, nil
}

// statusPage loads a page of the tenant; other tenants' pages are reported as
// not found (FA-TEN-02).
func (h *Handlers) statusPage(ctx context.Context, tenantID, id string) (store.StatusPage, error) {
	sp, err := h.deps.State.GetStatusPage(ctx, tenantID, id)
	if errors.Is(err, store.ErrNotFound) {
		return store.StatusPage{}, notFound("status page")
	}
	return sp, err
}

func (h *Handlers) readStatusPage(ctx context.Context, tenantID, id string) (gen.StatusPage, error) {
	sp, err := h.statusPage(ctx, tenantID, id)
	if err != nil {
		return gen.StatusPage{}, err
	}
	return h.apiStatusPage(ctx, sp)
}

// apiStatusPage converts a page and leaves out entries whose monitor was
// deleted, so that the page can be saved again as it was read.
func (h *Handlers) apiStatusPage(ctx context.Context, sp store.StatusPage) (gen.StatusPage, error) {
	id, err := uuid.Parse(sp.ID)
	if err != nil {
		return gen.StatusPage{}, fmt.Errorf("status page ID: %w", err)
	}
	out := gen.StatusPage{
		Id: id, Slug: sp.Slug, Title: sp.Title, Language: gen.StatusPageLanguage(sp.Language), Timezone: sp.Timezone,
		Published: sp.Published, Groups: make([]gen.StatusPageGroup, 0, len(sp.Groups)),
		CreatedAt: time.UnixMilli(sp.CreatedMs).UTC(), UpdatedAt: time.UnixMilli(sp.UpdatedMs).UTC(),
	}
	if sp.Description != "" {
		out.Description = &sp.Description
	}
	for _, g := range sp.Groups {
		group := gen.StatusPageGroup{Name: g.Name, Entries: make([]gen.StatusPageEntry, 0, len(g.Entries))}
		for _, e := range g.Entries {
			_, err := h.deps.State.GetMonitor(ctx, sp.TenantID, e.MonitorID)
			if errors.Is(err, store.ErrNotFound) {
				continue
			}
			if err != nil {
				return gen.StatusPage{}, err
			}
			monitorID, err := uuid.Parse(e.MonitorID)
			if err != nil {
				return gen.StatusPage{}, fmt.Errorf("monitor ID of status page %s: %w", sp.ID, err)
			}
			group.Entries = append(group.Entries, gen.StatusPageEntry{MonitorId: monitorID, Name: e.Name})
		}
		out.Groups = append(out.Groups, group)
	}
	return out, nil
}

// statusPageDocument validates the input and reports all field errors
// together. The FSM repeats every rule except the time zone, which it cannot
// check: replicas may have different zone data.
func (h *Handlers) statusPageDocument(ctx context.Context, tenantID string, in *gen.StatusPageInput) (cluster.StatusPageDocument, error) {
	if in == nil {
		return cluster.StatusPageDocument{}, &Problem{Status: http.StatusBadRequest, Title: problemTitleBadRequest, Detail: "request body is required"}
	}
	var fields statusPageFields
	doc := cluster.StatusPageDocument{
		Slug: in.Slug, Title: fields.name("/title", in.Title), Language: string(in.Language), Timezone: in.Timezone,
	}
	if !cluster.ValidStatusPageSlug(in.Slug) {
		fields.add("/slug", "must be 3 to 63 characters of a-z, 0-9 and -, without - at the start or end")
	}
	if in.Description != nil {
		doc.Description = strings.TrimSpace(strings.ReplaceAll(*in.Description, "\r\n", "\n"))
		if utf8.RuneCountInString(doc.Description) > cluster.MaxStatusPageDescriptionRunes {
			fields.add("/description", fmt.Sprintf("must be at most %d characters", cluster.MaxStatusPageDescriptionRunes))
		}
	}
	if !in.Language.Valid() {
		fields.add("/language", "must be de or en")
	}
	// "Local" would be the zone of whichever node answers.
	if _, err := time.LoadLocation(in.Timezone); err != nil || in.Timezone == "" || in.Timezone == "Local" {
		fields.add("/timezone", "unknown time zone")
	}
	groups, err := h.statusPageGroups(ctx, tenantID, in.Groups, &fields)
	if err != nil {
		return cluster.StatusPageDocument{}, err
	}
	doc.Groups = groups
	if len(fields) > 0 {
		return cluster.StatusPageDocument{}, &Problem{Status: http.StatusUnprocessableEntity, Title: problemTitleValidationFailed,
			Detail: "the status page is invalid", Fields: fields}
	}
	return doc, nil
}

// statusPageFields collects the field errors of one status page.
type statusPageFields []checker.FieldError

func (f *statusPageFields) add(field, msg string) {
	*f = append(*f, checker.FieldError{Field: field, Message: msg})
}

// name returns the trimmed public name and reports an invalid one at field.
func (f *statusPageFields) name(field, s string) string {
	s = strings.TrimSpace(s)
	if n := utf8.RuneCountInString(s); n < 1 || n > cluster.MaxStatusPageTitleRunes || strings.ContainsFunc(s, unicode.IsControl) {
		f.add(field, fmt.Sprintf("must be 1 to %d characters without control characters", cluster.MaxStatusPageTitleRunes))
	}
	return s
}

// statusPageGroups validates the groups. It looks up monitors only when the
// size limits hold, because they bound the number of lookups.
func (h *Handlers) statusPageGroups(ctx context.Context, tenantID string, in []gen.StatusPageGroup, fields *statusPageFields) ([]store.StatusPageGroup, error) {
	total := 0
	for _, g := range in {
		total += len(g.Entries)
	}
	if len(in) > cluster.MaxStatusPageGroups {
		fields.add("/groups", fmt.Sprintf("at most %d groups are allowed", cluster.MaxStatusPageGroups))
	}
	if total > cluster.MaxStatusPageEntries {
		fields.add("/groups", fmt.Sprintf("at most %d entries are allowed in all groups", cluster.MaxStatusPageEntries))
	}
	groups := make([]store.StatusPageGroup, 0, len(in))
	if len(in) > cluster.MaxStatusPageGroups || total > cluster.MaxStatusPageEntries {
		return groups, nil
	}
	for i, g := range in {
		at := fmt.Sprintf("/groups/%d", i)
		group := store.StatusPageGroup{Name: fields.name(at+"/name", g.Name), Entries: make([]store.StatusPageEntry, 0, len(g.Entries))}
		for j, e := range g.Entries {
			entry, err := h.statusPageEntry(ctx, tenantID, e, fmt.Sprintf("%s/entries/%d", at, j), fields)
			if err != nil {
				return nil, err
			}
			group.Entries = append(group.Entries, entry)
		}
		groups = append(groups, group)
	}
	return groups, nil
}

// statusPageEntry reports a monitor of another tenant like an unknown one.
func (h *Handlers) statusPageEntry(ctx context.Context, tenantID string, e gen.StatusPageEntry, at string, fields *statusPageFields) (store.StatusPageEntry, error) {
	entry := store.StatusPageEntry{MonitorID: e.MonitorId.String(), Name: fields.name(at+"/name", e.Name)}
	_, err := h.deps.State.GetMonitor(ctx, tenantID, entry.MonitorID)
	if errors.Is(err, store.ErrNotFound) {
		fields.add(at+"/monitorId", "monitor not found")
		return entry, nil
	}
	return entry, err
}

// statusPageProblem turns a document the command constructor refuses into 422.
func statusPageProblem(err error) error {
	var ce *cluster.CommandError
	if errors.As(err, &ce) || errors.Is(err, cluster.ErrInvalidCommand) {
		return &Problem{Status: http.StatusUnprocessableEntity, Title: problemTitleValidationFailed, Detail: err.Error()}
	}
	return err
}
