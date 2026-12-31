// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package sqlite

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/joinsider/pulsequorum/internal/store"
	"github.com/joinsider/pulsequorum/internal/store/sqlite/metricsdb"
)

// errRetentionDel is the failure that the retention callback returns.
var errRetentionDel = errors.New("injected delete failure")

// TestSeriesResolverRejectsEmptyIDs covers the guard against series without a
// tenant or monitor, which never reaches the database.
func TestSeriesResolverRejectsEmptyIDs(t *testing.T) {
	t.Parallel()
	m := openMetrics(t, t.TempDir())
	err := m.writeSeries(context.Background(), "test series", func(_ *metricsdb.Queries, series *seriesResolver) error {
		if _, err := series.id(context.Background(), "", "m1", ""); err == nil {
			t.Error("empty tenant: want an error")
		}
		if _, err := series.id(context.Background(), "t1", "", ""); err == nil {
			t.Error("empty monitor: want an error")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("writeSeries: %v", err)
	}
}

// TestSeriesResolverReportsLookupFailure covers a series lookup that fails for a
// reason other than a missing series.
func TestSeriesResolverReportsLookupFailure(t *testing.T) {
	t.Parallel()
	m := openMetrics(t, t.TempDir())
	err := m.writeSeries(context.Background(), "test series", func(_ *metricsdb.Queries, series *seriesResolver) error {
		// Only the lookup gets the cancelled context; the transaction stays usable.
		lookupCtx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := series.id(lookupCtx, "t1", "m-cancelled", "")
		if err == nil {
			t.Error("lookup on a cancelled context: want an error")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("writeSeries: %v", err)
	}
}

// TestRetainPerSeriesReportsCallbackFailure checks that a failing delete ends the
// batch with its error and no rows counted.
func TestRetainPerSeriesReportsCallbackFailure(t *testing.T) {
	t.Parallel()
	m := openMetrics(t, t.TempDir())
	ctx := context.Background()
	if err := m.writeSeries(ctx, "seed series", func(_ *metricsdb.Queries, series *seriesResolver) error {
		_, err := series.id(ctx, "t1", "m1", "")
		return err
	}); err != nil {
		t.Fatalf("seed series: %v", err)
	}
	n, err := m.retainPerSeries(ctx, "test retention", 10,
		func(context.Context, *metricsdb.Queries, int64, int64) (int64, error) {
			return 0, errRetentionDel
		})
	if !errors.Is(err, errRetentionDel) || n != 0 {
		t.Fatalf("retainPerSeries = (%d, %v), want (0, injected failure)", n, err)
	}
}

// TestRetainPerSeriesStopsOnCancelledListing checks that a listing of the series
// that fails in a later page ends the batch with the listing error.
func TestRetainPerSeriesStopsOnCancelledListing(t *testing.T) {
	t.Parallel()
	m := openMetrics(t, t.TempDir())
	setup := context.Background()
	if err := m.writeSeries(setup, "seed series", func(_ *metricsdb.Queries, series *seriesResolver) error {
		_, err := series.id(setup, "t1", "m1", "")
		return err
	}); err != nil {
		t.Fatalf("seed series: %v", err)
	}
	ctx, cancel := context.WithCancel(setup)
	n, err := m.retainPerSeries(ctx, "test retention", 10,
		func(context.Context, *metricsdb.Queries, int64, int64) (int64, error) {
			cancel()
			return 0, nil
		})
	if err == nil || n != 0 {
		t.Fatalf("retainPerSeries = (%d, %v), want (0, a listing error)", n, err)
	}
}

// TestRetainPerSeriesRejectsNonPositiveBatch covers the guard of the batch size.
func TestRetainPerSeriesRejectsNonPositiveBatch(t *testing.T) {
	t.Parallel()
	m := openMetrics(t, t.TempDir())
	if _, err := m.retainPerSeries(context.Background(), "test retention", 0,
		func(context.Context, *metricsdb.Queries, int64, int64) (int64, error) { return 0, nil }); err == nil {
		t.Fatal("batch size 0: want an error")
	}
}

// TestPutMonitorRejectsInvalidRevision covers the store's rejection of a
// revision that does not fit an int64, and of a monitor without IDs.
func TestPutMonitorRejectsInvalidRevision(t *testing.T) {
	t.Parallel()
	s := openState(t, t.TempDir())
	ctx := context.Background()
	err := s.Update(ctx, func(tx store.StateTx) error {
		if err := tx.PutMonitor(ctx, store.Monitor{}, 0); err == nil {
			t.Error("empty IDs: want an error")
		}
		if err := tx.PutMonitor(ctx, store.Monitor{TenantID: "t1", ID: "m1"}, ^uint64(0)>>1); err == nil {
			t.Error("revision overflow: want an error")
		}
		return errors.New("rollback")
	})
	if err == nil {
		t.Fatal("transaction unexpectedly committed")
	}
}

// TestPutMonitorReportsStatementFailure runs the insert and the update of a
// monitor on a cancelled transaction context, so that the first statement fails.
func TestPutMonitorReportsStatementFailure(t *testing.T) {
	t.Parallel()
	for _, expected := range []uint64{0, 1} {
		t.Run(fmt.Sprintf("expected revision %d", expected), func(t *testing.T) {
			t.Parallel()
			s := openState(t, t.TempDir())
			ctx, cancel := context.WithCancel(context.Background())
			err := s.Update(ctx, func(tx store.StateTx) error {
				cancel()
				if err := tx.PutMonitor(ctx, store.Monitor{TenantID: "t1", ID: "m1"}, expected); err == nil {
					t.Error("cancelled statement: want an error")
				}
				return errors.New("rollback")
			})
			if err == nil {
				t.Fatal("transaction unexpectedly committed")
			}
		})
	}
}

func TestSeriesResolverReverifiesCachedIDAfterDeletion(t *testing.T) {
	t.Parallel()
	m := openMetrics(t, t.TempDir())
	ctx := context.Background()

	var oldID int64
	if err := m.writeSeries(ctx, "seed", func(_ *metricsdb.Queries, series *seriesResolver) error {
		var err error
		oldID, err = series.id(ctx, "t-old", "m1", "")
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Simulate an out-of-band delete leaving the cache stale, then reuse the
	// freed ID for another tenant.
	if _, err := m.db.writer.ExecContext(ctx, "DELETE FROM series WHERE id = ?", oldID); err != nil {
		t.Fatal(err)
	}
	var otherID int64
	if err := m.writeSeries(ctx, "other", func(_ *metricsdb.Queries, series *seriesResolver) error {
		var err error
		otherID, err = series.id(ctx, "t-new", "m2", "")
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Stale cache entry for t-old must be re-verified and must NOT return t-new's ID.
	var resolvedOld int64
	if err := m.writeSeries(ctx, "re-resolve", func(_ *metricsdb.Queries, series *seriesResolver) error {
		var err error
		resolvedOld, err = series.id(ctx, "t-old", "m1", "")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if resolvedOld == otherID {
		t.Fatalf("stale cache reused another tenant's series ID %d", otherID)
	}
}
