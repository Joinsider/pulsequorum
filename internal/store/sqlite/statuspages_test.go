// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package sqlite

import (
	"context"
	"errors"
	"testing"

	"github.com/joinsider/pulsequorum/internal/store"
)

func TestStatusPagesTxAndSlugTombstones(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := OpenState(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("OpenState: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	if err := s.Update(ctx, func(tx store.StateTx) error {
		for _, ten := range []store.Tenant{{ID: "t1", Name: "one"}, {ID: "t2", Name: "two"}} {
			if err := tx.PutTenant(ctx, ten); err != nil {
				return err
			}
		}

		// Empty tenant or page ID must be rejected.
		if err := tx.PutStatusPage(ctx, store.StatusPage{ID: "sp-bad"}, 0); err == nil {
			return errors.New("expected error for empty tenant ID")
		}

		pages := []store.StatusPage{
			{TenantID: "t1", ID: "sp-b", Slug: "beta", Title: "Beta", CreatedMs: 1, UpdatedMs: 1},
			{TenantID: "t1", ID: "sp-a2", Slug: "alpha-2", Title: "Alpha", CreatedMs: 2, UpdatedMs: 2},
			{TenantID: "t1", ID: "sp-a", Slug: "alpha-1", Title: "Alpha", CreatedMs: 3, UpdatedMs: 3},
		}
		for _, p := range pages {
			if err := tx.PutStatusPage(ctx, p, 0); err != nil {
				return err
			}
		}

		got, err := tx.GetStatusPage(ctx, "t1", "sp-b")
		if err != nil || got.Slug != "beta" || got.Revision != 1 {
			t.Fatalf("tx.GetStatusPage = %+v, %v", got, err)
		}
		bySlug, err := tx.GetStatusPageBySlug(ctx, "alpha-1")
		if err != nil || bySlug.ID != "sp-a" {
			t.Fatalf("tx.GetStatusPageBySlug = %+v, %v", bySlug, err)
		}
		listed, err := tx.ListStatusPages(ctx, "t1")
		if err != nil || len(listed) != 3 || listed[0].ID != "sp-a" || listed[1].ID != "sp-a2" || listed[2].ID != "sp-b" {
			t.Fatalf("tx.ListStatusPages = %+v, %v", listed, err)
		}

		// Update, stale revision conflict, and missing page.
		got.Title = "Beta Updated"
		got.UpdatedMs = 10
		if err := tx.PutStatusPage(ctx, got, 1); err != nil {
			return err
		}
		if err := tx.PutStatusPage(ctx, got, 1); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("stale PutStatusPage err = %v, want ErrConflict", err)
		}
		missing := store.StatusPage{TenantID: "t1", ID: "sp-missing", Slug: "missing", Title: "Missing"}
		if err := tx.PutStatusPage(ctx, missing, 1); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("missing PutStatusPage err = %v, want ErrNotFound", err)
		}

		// Publish toggle, stale revision conflict, and missing page.
		if err := tx.SetStatusPagePublished(ctx, "t1", "sp-b", true, 20, 2); err != nil {
			return err
		}
		if err := tx.SetStatusPagePublished(ctx, "t1", "sp-b", false, 21, 2); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("stale SetStatusPagePublished err = %v, want ErrConflict", err)
		}
		if err := tx.SetStatusPagePublished(ctx, "t1", "sp-missing", true, 22, 1); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("missing SetStatusPagePublished err = %v, want ErrNotFound", err)
		}
		pub, err := tx.GetStatusPage(ctx, "t1", "sp-b")
		if err != nil || !pub.Published || pub.Revision != 3 {
			t.Fatalf("published page = %+v, %v", pub, err)
		}

		// Delete succeeds once and returns ErrNotFound on repeat.
		if err := tx.DeleteStatusPage(ctx, "t1", "sp-a2"); err != nil {
			return err
		}
		if err := tx.DeleteStatusPage(ctx, "t1", "sp-a2"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("second DeleteStatusPage err = %v, want ErrNotFound", err)
		}

		// Slug tombstone validation and lifecycle.
		if _, err := tx.GetStatusPageSlugTombstone(ctx, "missing-slug"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("missing tombstone err = %v, want ErrNotFound", err)
		}
		if err := tx.PutStatusPageSlugTombstone(ctx, store.StatusPageSlugTombstone{Slug: "bad"}); err == nil {
			return errors.New("expected error for empty owner tenant ID")
		}
		for i, slug := range []string{"slug-1", "slug-2", "slug-3", "slug-4"} {
			tb := store.StatusPageSlugTombstone{
				Slug:          slug,
				OwnerTenantID: "t1",
				DeletedMs:     int64((i + 1) * 100),
				ExpiresMs:     int64((i + 1) * 1000),
			}
			if err := tx.PutStatusPageSlugTombstone(ctx, tb); err != nil {
				return err
			}
		}
		if err := tx.PutStatusPageSlugTombstone(ctx, store.StatusPageSlugTombstone{
			Slug: "other-slug", OwnerTenantID: "t2", DeletedMs: 50, ExpiresMs: 5000,
		}); err != nil {
			return err
		}

		tb, err := tx.GetStatusPageSlugTombstone(ctx, "slug-3")
		if err != nil || tb.OwnerTenantID != "t1" || tb.DeletedMs != 300 || tb.ExpiresMs != 3000 {
			t.Fatalf("GetStatusPageSlugTombstone(slug-3) = %+v, %v", tb, err)
		}

		// Trim keeps only the 2 newest for t1 and leaves t2 untouched.
		if err := tx.TrimStatusPageSlugTombstones(ctx, "t1", 2); err != nil {
			return err
		}
		for _, gone := range []string{"slug-1", "slug-2"} {
			if _, err := tx.GetStatusPageSlugTombstone(ctx, gone); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("trimmed %s err = %v, want ErrNotFound", gone, err)
			}
		}
		for _, kept := range []string{"slug-3", "slug-4", "other-slug"} {
			if _, err := tx.GetStatusPageSlugTombstone(ctx, kept); err != nil {
				t.Fatalf("expected %s to remain: %v", kept, err)
			}
		}

		// Prune removes expired tombstones only.
		if err := tx.PruneStatusPageSlugTombstones(ctx, 3500); err != nil {
			return err
		}
		if _, err := tx.GetStatusPageSlugTombstone(ctx, "slug-3"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("pruned slug-3 err = %v, want ErrNotFound", err)
		}
		for _, kept := range []string{"slug-4", "other-slug"} {
			if _, err := tx.GetStatusPageSlugTombstone(ctx, kept); err != nil {
				t.Fatalf("expected %s after prune: %v", kept, err)
			}
		}

		// Explicit delete removes the tombstone cleanly.
		if err := tx.DeleteStatusPageSlugTombstone(ctx, "slug-4"); err != nil {
			return err
		}
		if _, err := tx.GetStatusPageSlugTombstone(ctx, "slug-4"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("deleted slug-4 err = %v, want ErrNotFound", err)
		}
		return nil
	}); err != nil {
		t.Fatalf("Update: %v", err)
	}
}
