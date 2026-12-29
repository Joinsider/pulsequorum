// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package sqlite

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/joinsider/pulsequorum/internal/store"
	"github.com/joinsider/pulsequorum/internal/store/sqlite/statedb"
)

// statusPageDocument is the part of a status page that lives in document_json.
// Slug, published and the revision are columns of their own.
type statusPageDocument struct {
	Title       string                  `json:"title"`
	Description string                  `json:"description"`
	Language    string                  `json:"language"`
	Timezone    string                  `json:"timezone"`
	Groups      []store.StatusPageGroup `json:"groups"`
}

// GetStatusPage returns a status page of the tenant.
func (s *StateStore) GetStatusPage(ctx context.Context, tenantID, id string) (store.StatusPage, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return getStatusPage(ctx, s.q, tenantID, id)
}

// GetStatusPageBySlug returns the page with the slug, whichever tenant owns it.
func (s *StateStore) GetStatusPageBySlug(ctx context.Context, slug string) (store.StatusPage, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return getStatusPageBySlug(ctx, s.q, slug)
}

// ListStatusPages returns the tenant's pages ordered by title and ID. The title
// lives in the document, so the order is applied after decoding.
func (s *StateStore) ListStatusPages(ctx context.Context, tenantID string) ([]store.StatusPage, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.q.ListStatusPages(ctx, tenantID)
	if err != nil {
		return nil, mapErr(err)
	}
	out := make([]store.StatusPage, 0, len(rows))
	for _, r := range rows {
		p, err := statusPageFromRow(r)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b store.StatusPage) int {
		return cmp.Or(cmp.Compare(a.Title, b.Title), cmp.Compare(a.ID, b.ID))
	})
	return out, nil
}

// GetStatusPage returns a status page of the tenant within the transaction.
func (t *stateTx) GetStatusPage(ctx context.Context, tenantID, id string) (store.StatusPage, error) {
	return getStatusPage(ctx, t.q, tenantID, id)
}

// GetStatusPageBySlug returns the page with the slug within the transaction.
func (t *stateTx) GetStatusPageBySlug(ctx context.Context, slug string) (store.StatusPage, error) {
	return getStatusPageBySlug(ctx, t.q, slug)
}

// ListStatusPages returns the tenant's pages ordered by title and ID within the transaction.
func (t *stateTx) ListStatusPages(ctx context.Context, tenantID string) ([]store.StatusPage, error) {
	rows, err := t.q.ListStatusPages(ctx, tenantID)
	if err != nil {
		return nil, mapErr(err)
	}
	out := make([]store.StatusPage, 0, len(rows))
	for _, r := range rows {
		p, err := statusPageFromRow(r)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b store.StatusPage) int {
		return cmp.Or(cmp.Compare(a.Title, b.Title), cmp.Compare(a.ID, b.ID))
	})
	return out, nil
}

// PutStatusPage creates the page (expectedRevision 0) or replaces its document
// at expectedRevision. The published flag is never written here.
func (t *stateTx) PutStatusPage(ctx context.Context, p store.StatusPage, expectedRevision uint64) error {
	if p.TenantID == "" || p.ID == "" {
		return errors.New("put status page: empty tenant or page ID")
	}
	docJSON, err := encodeStatusPageDocument(p)
	if err != nil {
		return err
	}
	revision, err := toInt64(expectedRevision + 1)
	if err != nil {
		return err
	}
	if expectedRevision == 0 {
		return mapErr(t.q.InsertStatusPage(ctx, statedb.InsertStatusPageParams{
			TenantID: p.TenantID, ID: p.ID, Slug: p.Slug, DocumentJson: docJSON,
			Revision: revision, CreatedMs: p.CreatedMs, UpdatedMs: p.UpdatedMs,
		}))
	}
	expected, err := toInt64(expectedRevision)
	if err != nil {
		return err
	}
	n, err := t.q.UpdateStatusPage(ctx, statedb.UpdateStatusPageParams{
		Slug: p.Slug, DocumentJson: docJSON, Revision: revision, UpdatedMs: p.UpdatedMs,
		TenantID: p.TenantID, ID: p.ID, ExpectedRevision: expected,
	})
	if err != nil {
		return mapErr(err)
	}
	if n == 0 {
		if _, err := t.q.StatusPageRevision(ctx, statedb.StatusPageRevisionParams{TenantID: p.TenantID, ID: p.ID}); err != nil {
			return mapErr(err)
		}
		return fmt.Errorf("status page %s: revision is not %d: %w", p.ID, expectedRevision, store.ErrConflict)
	}
	return nil
}

// SetStatusPagePublished publishes or unpublishes the page at expectedRevision.
func (t *stateTx) SetStatusPagePublished(ctx context.Context, tenantID, id string, published bool, updatedMs int64, expectedRevision uint64) error {
	revision, err := toInt64(expectedRevision + 1)
	if err != nil {
		return err
	}
	expected, err := toInt64(expectedRevision)
	if err != nil {
		return err
	}
	n, err := t.q.SetStatusPagePublished(ctx, statedb.SetStatusPagePublishedParams{
		Published: boolToInt(published), Revision: revision, UpdatedMs: updatedMs,
		TenantID: tenantID, ID: id, ExpectedRevision: expected,
	})
	if err != nil {
		return mapErr(err)
	}
	if n == 0 {
		if _, err := t.q.StatusPageRevision(ctx, statedb.StatusPageRevisionParams{TenantID: tenantID, ID: id}); err != nil {
			return mapErr(err)
		}
		return fmt.Errorf("status page %s: revision is not %d: %w", id, expectedRevision, store.ErrConflict)
	}
	return nil
}

// DeleteStatusPage deletes the page or returns ErrNotFound.
func (t *stateTx) DeleteStatusPage(ctx context.Context, tenantID, id string) error {
	n, err := t.q.DeleteStatusPage(ctx, statedb.DeleteStatusPageParams{TenantID: tenantID, ID: id})
	if err != nil {
		return mapErr(err)
	}
	if n == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (t *stateTx) GetStatusPageSlugTombstone(ctx context.Context, slug string) (store.StatusPageSlugTombstone, error) {
	r, err := t.q.GetStatusPageSlugTombstone(ctx, slug)
	if err != nil {
		return store.StatusPageSlugTombstone{}, mapErr(err)
	}
	return store.StatusPageSlugTombstone{
		Slug: r.Slug, OwnerTenantID: r.OwnerTenantID, DeletedMs: r.DeletedMs, ExpiresMs: r.ExpiresMs,
	}, nil
}

func (t *stateTx) PutStatusPageSlugTombstone(ctx context.Context, tb store.StatusPageSlugTombstone) error {
	if tb.Slug == "" || tb.OwnerTenantID == "" {
		return errors.New("put status page slug tombstone: slug and owner tenant ID are required")
	}
	return mapErr(t.q.PutStatusPageSlugTombstone(ctx, statedb.PutStatusPageSlugTombstoneParams{
		Slug: tb.Slug, OwnerTenantID: tb.OwnerTenantID, DeletedMs: tb.DeletedMs, ExpiresMs: tb.ExpiresMs,
	}))
}

func (t *stateTx) DeleteStatusPageSlugTombstone(ctx context.Context, slug string) error {
	return mapErr(t.q.DeleteStatusPageSlugTombstone(ctx, slug))
}

func (t *stateTx) TrimStatusPageSlugTombstones(ctx context.Context, ownerTenantID string, keep int) error {
	return mapErr(t.q.TrimStatusPageSlugTombstones(ctx, statedb.TrimStatusPageSlugTombstonesParams{
		OwnerTenantID: ownerTenantID, Keep: int64(keep),
	}))
}

func (t *stateTx) PruneStatusPageSlugTombstones(ctx context.Context, nowMs int64) error {
	return mapErr(t.q.PruneStatusPageSlugTombstones(ctx, nowMs))
}

func getStatusPage(ctx context.Context, q *statedb.Queries, tenantID, id string) (store.StatusPage, error) {
	r, err := q.GetStatusPage(ctx, statedb.GetStatusPageParams{TenantID: tenantID, ID: id})
	if err != nil {
		return store.StatusPage{}, mapErr(err)
	}
	return statusPageFromRow(r)
}

func getStatusPageBySlug(ctx context.Context, q *statedb.Queries, slug string) (store.StatusPage, error) {
	r, err := q.GetStatusPageBySlug(ctx, slug)
	if err != nil {
		return store.StatusPage{}, mapErr(err)
	}
	return statusPageFromRow(r)
}

// encodeStatusPageDocument stores groups as an empty list rather than null, so
// that the document has one shape.
func encodeStatusPageDocument(p store.StatusPage) (string, error) {
	groups := p.Groups
	if groups == nil {
		groups = []store.StatusPageGroup{}
	}
	raw, err := json.Marshal(statusPageDocument{
		Title: p.Title, Description: p.Description, Language: p.Language, Timezone: p.Timezone, Groups: groups,
	})
	if err != nil {
		return "", fmt.Errorf("encode status page %s: %w", p.ID, err)
	}
	return string(raw), nil
}

func statusPageFromRow(r statedb.StatusPage) (store.StatusPage, error) {
	var doc statusPageDocument
	if err := json.Unmarshal([]byte(r.DocumentJson), &doc); err != nil {
		return store.StatusPage{}, fmt.Errorf("status page %s: document: %w", r.ID, err)
	}
	return store.StatusPage{
		TenantID: r.TenantID, ID: r.ID, Slug: r.Slug, Title: doc.Title, Description: doc.Description,
		Language: doc.Language, Timezone: doc.Timezone, Published: r.Published != 0, Groups: doc.Groups,
		Revision: uint64(max(r.Revision, 0)), CreatedMs: r.CreatedMs, UpdatedMs: r.UpdatedMs,
	}, nil
}
