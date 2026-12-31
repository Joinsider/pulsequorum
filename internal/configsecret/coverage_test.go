// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package configsecret

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/joinsider/pulsequorum/internal/checker"
	"github.com/joinsider/pulsequorum/internal/cluster"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/store"
)

type fakeMigState struct {
	store.State
	mon store.Monitor
	err error
}

func (f fakeMigState) GetMonitor(context.Context, string, string) (store.Monitor, error) {
	if f.err != nil {
		return store.Monitor{}, f.err
	}
	return f.mon, nil
}

type fakeMigCluster struct {
	cluster.Coordinator
	res cluster.ApplyResult
	err error
}

func (f fakeMigCluster) Apply(context.Context, *pb.Command) (cluster.ApplyResult, error) {
	return f.res, f.err
}

type noopKeyring struct{}

func (noopKeyring) Encrypt(plaintext []byte, _ string) (string, error) {
	return "enc:" + string(plaintext), nil
}

func (noopKeyring) Decrypt(_ context.Context, ciphertext, _ string) ([]byte, error) {
	return []byte(ciphertext), nil
}

func testMigSchemas() *Schemas {
	reg := checker.NewRegistry()
	reg.Register(fakeChecker{
		typ:    "http",
		schema: json.RawMessage(`{"type":"object","properties":{"url":{"type":"string"},"token":{"type":"string","writeOnly":true}}}`),
	})
	return &Schemas{Registry: reg}
}

func TestMigrateMonitorEdgeCoverage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	schemas := testMigSchemas()
	base := store.Monitor{
		TenantID: "t1", ID: "m1", Type: "http", Name: "n",
		IntervalSeconds: 60, TimeoutSeconds: 10, ConsensusPolicy: "majority",
		Assignment: store.Assignment{Mode: "all"},
		Config:     json.RawMessage(`{"url":"https://example.com","token":"plain"}`),
	}
	conflict := cluster.ApplyResult{Err: &cluster.CommandError{Code: cluster.CodeConflict, Message: "stale"}}

	// Reload returns ErrNotFound after conflict -> nil, false.
	migrated, err := migrateMonitor(ctx, MigrationOptions{
		State:   fakeMigState{err: store.ErrNotFound},
		Cluster: fakeMigCluster{res: conflict},
		Schemas: schemas,
		Keyring: noopKeyring{},
	}, base)
	if err != nil || migrated {
		t.Fatalf("deleted on reload = %v %v", migrated, err)
	}

	// Reload returns unexpected error.
	reloadBoom := errors.New("reload boom")
	if _, err := migrateMonitor(ctx, MigrationOptions{
		State:   fakeMigState{err: reloadBoom},
		Cluster: fakeMigCluster{res: conflict},
		Schemas: schemas,
		Keyring: noopKeyring{},
	}, base); !errors.Is(err, reloadBoom) {
		t.Fatalf("reload error = %v", err)
	}

	// Exhausts conflict retries.
	if _, err := migrateMonitor(ctx, MigrationOptions{
		State:   fakeMigState{mon: base},
		Cluster: fakeMigCluster{res: conflict},
		Schemas: schemas,
		Keyring: noopKeyring{},
	}, base); !errors.Is(err, errMigrationConflict) {
		t.Fatalf("conflict exhaustion = %v", err)
	}

	// Split error when config is invalid JSON.
	badMon := base
	badMon.Config = json.RawMessage(`{invalid`)
	if _, _, err := attemptMigrateMonitor(ctx, MigrationOptions{
		Schemas: schemas,
		Keyring: noopKeyring{},
	}, badMon); err == nil {
		t.Fatal("expected Split error on invalid JSON")
	}
}
