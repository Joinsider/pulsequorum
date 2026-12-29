// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package configsecret

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/joinsider/pulsequorum/internal/checker"
	"github.com/joinsider/pulsequorum/internal/cluster"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/store"
)

const migrateSchema = `{"type":"object","properties":{"url":{"type":"string"},
	"auth":{"type":"object","properties":{"password":{"type":"string","writeOnly":true}}}}}`

// authConfig returns a monitor configuration with only the given password. A
// literal with the value inside would trip the secret scanners.
func authConfig(password string) json.RawMessage {
	return json.RawMessage(`{"auth":{"password":"` + password + `"}}`)
}

// fakeChecker is a minimal checker whose only purpose is its schema.
type fakeChecker struct {
	typ    string
	schema json.RawMessage
}

func (c fakeChecker) Type() string                   { return c.typ }
func (c fakeChecker) Name() string                   { return c.typ }
func (c fakeChecker) ConfigSchema() json.RawMessage  { return c.schema }
func (c fakeChecker) Validate(json.RawMessage) error { return nil }
func (c fakeChecker) Check(context.Context, *checker.Env, json.RawMessage) checker.Result {
	return checker.Result{}
}

// newSchemas registers the given checkers and returns the schema cache.
func newSchemas(t *testing.T, checkers ...fakeChecker) *Schemas {
	t.Helper()
	reg := checker.NewRegistry()
	for _, c := range checkers {
		reg.Register(c)
	}
	return &Schemas{Registry: reg}
}

// fakeState implements the two store reads Migrate uses; the embedded nil
// interface panics on any other call, which keeps the fake honest.
type fakeState struct {
	store.State
	tenants     []store.Tenant
	tenantsErr  error
	monitors    map[string][]store.Monitor // by tenant ID
	monitorsErr error
	pageSize    int
	listCalls   int
}

func (f *fakeState) ListTenants(context.Context) ([]store.Tenant, error) {
	return f.tenants, f.tenantsErr
}

func (f *fakeState) GetMonitor(_ context.Context, tenantID, id string) (store.Monitor, error) {
	for _, m := range f.monitors[tenantID] {
		if m.ID == id {
			return m, nil
		}
	}
	return store.Monitor{}, store.ErrNotFound
}

func (f *fakeState) ListMonitors(_ context.Context, tenantID string, q store.MonitorQuery) (store.MonitorPage, error) {
	f.listCalls++
	if f.monitorsErr != nil {
		return store.MonitorPage{}, f.monitorsErr
	}
	var rest []store.Monitor
	for _, m := range f.monitors[tenantID] {
		if m.ID > q.AfterID {
			rest = append(rest, m)
		}
	}
	size := f.pageSize
	if size <= 0 {
		size = len(rest)
	}
	if len(rest) <= size {
		return store.MonitorPage{Items: rest}, nil
	}
	page := rest[:size]
	return store.MonitorPage{Items: page, NextAfterID: page[len(page)-1].ID}, nil
}

// fakeApplier records proposed commands and answers with scripted results.
type fakeApplier struct {
	mu      sync.Mutex
	cmds    []*pb.Command
	results []cluster.ApplyResult // used in order; the zero value when exhausted
	errs    []error               // used in order alongside results
}

func (a *fakeApplier) Apply(_ context.Context, cmd *pb.Command) (cluster.ApplyResult, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.cmds = append(a.cmds, cmd)
	i := len(a.cmds) - 1
	var res cluster.ApplyResult
	if i < len(a.results) {
		res = a.results[i]
	}
	var err error
	if i < len(a.errs) {
		err = a.errs[i]
	}
	return res, err
}

func (a *fakeApplier) count() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.cmds)
}

// wireBytes returns the serialized command, the form in which it reaches Raft.
func wireBytes(t *testing.T, cmd *pb.Command) []byte {
	t.Helper()
	b, err := proto.Marshal(cmd)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func plainMonitor(id, tenant, password string) store.Monitor {
	return store.Monitor{
		TenantID: tenant, ID: id, Name: id, Type: "fake", Revision: 3,
		Config: json.RawMessage(`{"url":"https://example.com","auth":{"password":"` + password + `"}}`),
	}
}

func migrateOpts(t *testing.T, st *fakeState, ap *fakeApplier) MigrationOptions {
	t.Helper()
	return MigrationOptions{
		State:    st,
		Cluster:  ap,
		Keyring:  testKeyring(t),
		Schemas:  newSchemas(t, fakeChecker{typ: "fake", schema: json.RawMessage(migrateSchema)}),
		IsLeader: func() bool { return true },
		Logger:   slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)),
	}
}

func TestMigrateRewritesOnlyPlaintextMonitors(t *testing.T) {
	st := &fakeState{
		tenants: []store.Tenant{{ID: "t1"}, {ID: "t2"}},
		monitors: map[string][]store.Monitor{
			"t1": {
				plainMonitor("m1", "t1", "pw-one"),
				{TenantID: "t1", ID: "m2", Type: "fake", Config: json.RawMessage(`{"url":"https://x"}`)},
				{TenantID: "t1", ID: "m3", Type: "unknown", Config: authConfig("keep-me")},
				{TenantID: "t1", ID: "m4", Type: "fake", Config: json.RawMessage(`{"auth":{"password":"***"}}`),
					Secrets: map[string]string{"/auth/password": "ct"}},
			},
			"t2": {plainMonitor("m5", "t2", "pw-two")},
		},
		pageSize: 2,
	}
	ap := &fakeApplier{}
	n, err := Migrate(context.Background(), migrateOpts(t, st, ap))
	if err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if n != 2 || ap.count() != 2 {
		t.Fatalf("rewritten = %d, proposals = %d; want 2 and 2", n, ap.count())
	}
	for _, cmd := range ap.cmds {
		raw := wireBytes(t, cmd)
		if bytes.Contains(raw, []byte("pw-one")) || bytes.Contains(raw, []byte("pw-two")) {
			t.Fatal("migration proposal contains a plaintext secret")
		}
	}
	// t1 needs two pages of two, t2 one page: three reads in total.
	if st.listCalls != 3 {
		t.Errorf("list calls = %d, want 3 (paged)", st.listCalls)
	}
}

func TestMigrateCountsOnlyWhatApplied(t *testing.T) {
	tests := []struct {
		name      string
		results   []cluster.ApplyResult
		errs      []error
		wantN     int
		wantErr   bool
		wantInErr string
	}{
		{
			name: "conflict is retried and succeeds on refreshed revision",
			results: []cluster.ApplyResult{
				{Err: &cluster.CommandError{Code: cluster.CodeConflict, Message: "revision"}},
				{},
			},
			wantN: 1,
		},
		{
			name: "persistent conflict returns error so migration retries later",
			results: []cluster.ApplyResult{
				{Err: &cluster.CommandError{Code: cluster.CodeConflict, Message: "revision"}},
				{Err: &cluster.CommandError{Code: cluster.CodeConflict, Message: "revision"}},
				{Err: &cluster.CommandError{Code: cluster.CodeConflict, Message: "revision"}},
				{Err: &cluster.CommandError{Code: cluster.CodeConflict, Message: "revision"}},
			},
			wantN:     0,
			wantErr:   true,
			wantInErr: "concurrent modification",
		},
		{
			name:      "apply error is aggregated with the monitor ID",
			errs:      []error{errors.New("raft unavailable")},
			wantN:     0,
			wantErr:   true,
			wantInErr: "monitor m1",
		},
		{
			name:      "command rejection is reported",
			results:   []cluster.ApplyResult{{Err: &cluster.CommandError{Code: "invalid", Message: "bad"}}},
			wantN:     0,
			wantErr:   true,
			wantInErr: "invalid: bad",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			st := &fakeState{
				tenants:  []store.Tenant{{ID: "t1"}},
				monitors: map[string][]store.Monitor{"t1": {plainMonitor("m1", "t1", "pw")}},
			}
			ap := &fakeApplier{results: tc.results, errs: tc.errs}
			n, err := Migrate(context.Background(), migrateOpts(t, st, ap))
			if n != tc.wantN {
				t.Errorf("count = %d, want %d", n, tc.wantN)
			}
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if err != nil && (!strings.Contains(err.Error(), tc.wantInErr) || strings.Contains(err.Error(), "pw")) {
				t.Errorf("err = %q, want it to contain %q and no secret", err, tc.wantInErr)
			}
		})
	}
}

func TestMigrateStoreErrors(t *testing.T) {
	boom := errors.New("db down")
	t.Run("list tenants", func(t *testing.T) {
		st := &fakeState{tenantsErr: boom}
		ap := &fakeApplier{}
		if n, err := Migrate(context.Background(), migrateOpts(t, st, ap)); !errors.Is(err, boom) || n != 0 {
			t.Fatalf("n=%d err=%v", n, err)
		}
	})
	t.Run("list monitors", func(t *testing.T) {
		st := &fakeState{tenants: []store.Tenant{{ID: "t1"}}, monitorsErr: boom}
		ap := &fakeApplier{}
		if _, err := Migrate(context.Background(), migrateOpts(t, st, ap)); !errors.Is(err, boom) {
			t.Fatalf("err = %v", err)
		}
		if ap.count() != 0 {
			t.Fatal("proposals made despite a failed read")
		}
	})
}

func TestMigrateSkipsOrFailsOnBrokenInput(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name     string
		schemas  func(t *testing.T) *Schemas
		monitor  store.Monitor
		wantN    int
		wantErr  bool
		wantText string
	}{
		{
			name:    "unparseable configuration",
			monitor: store.Monitor{ID: "bad", Type: "fake", Config: json.RawMessage(`{not json`)},
			wantErr: true, wantText: "monitor bad",
		},
		{
			name: "schema with unsupported construct",
			schemas: func(t *testing.T) *Schemas {
				return newSchemas(t, fakeChecker{typ: "fake", schema: json.RawMessage(`{"$defs":{"x":{"type":"string"}},
					"properties":{"a":{"$ref":"#/$defs/x"}}}`)})
			},
			monitor: store.Monitor{ID: "ref", Type: "fake", Config: json.RawMessage(`{"a":"v"}`)},
			wantErr: true, wantText: "monitor ref",
		},
		{
			name:    "monitor of a type without secrets",
			monitor: store.Monitor{ID: "plain", Type: "other", Config: json.RawMessage(`{"auth":{"password":"x"}}`)},
			wantN:   0,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			st := &fakeState{tenants: []store.Tenant{{ID: "t1"}}, monitors: map[string][]store.Monitor{"t1": {tc.monitor}}}
			ap := &fakeApplier{}
			opts := migrateOpts(t, st, ap)
			if tc.schemas != nil {
				opts.Schemas = tc.schemas(t)
			}
			n, err := Migrate(ctx, opts)
			if n != tc.wantN {
				t.Errorf("count = %d, want %d", n, tc.wantN)
			}
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if tc.wantText != "" && !strings.Contains(err.Error(), tc.wantText) {
				t.Errorf("err = %q, want %q", err, tc.wantText)
			}
			if ap.count() != 0 {
				t.Errorf("%d proposals for broken input", ap.count())
			}
		})
	}
}

func TestRunMigrationWaitsForLeaderAndRetries(t *testing.T) {
	st := &fakeState{
		tenants:  []store.Tenant{{ID: "t1"}},
		monitors: map[string][]store.Monitor{"t1": {plainMonitor("m1", "t1", "pw-retry")}},
	}
	// The first proposal fails, the second succeeds.
	ap := &fakeApplier{errs: []error{errors.New("transient")}}
	var logs bytes.Buffer
	opts := migrateOpts(t, st, ap)
	opts.Interval = time.Millisecond
	opts.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	done := make(chan struct{})
	go func() {
		RunMigration(t.Context(), opts)
		close(done)
	}()
	select {
	case <-done:
	case <-t.Context().Done():
		t.Fatal("RunMigration did not finish")
	}
	if ap.count() != 2 {
		t.Fatalf("proposals = %d, want 2 (one failure, one success)", ap.count())
	}
	out := logs.String()
	if !strings.Contains(out, "retrying") || !strings.Contains(out, "encrypted secrets of existing monitors") {
		t.Errorf("logs missing retry or completion message: %s", out)
	}
	if strings.Contains(out, "pw-retry") {
		t.Error("log contains a plaintext secret")
	}
}

func TestRunMigrationStopsOnCancel(t *testing.T) {
	st := &fakeState{tenants: []store.Tenant{{ID: "t1"}}}
	ap := &fakeApplier{}
	opts := migrateOpts(t, st, ap)
	opts.IsLeader = func() bool { return false }
	opts.Interval = 0 // default interval; the first tick is not awaited by the test
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		RunMigration(ctx, opts)
		close(done)
	}()
	cancel()
	<-done
	if ap.count() != 0 || st.listCalls != 0 {
		t.Fatalf("worked while not leader: proposals=%d reads=%d", ap.count(), st.listCalls)
	}
}

func TestRunMigrationReturnsWhenNothingToDo(t *testing.T) {
	st := &fakeState{tenants: []store.Tenant{{ID: "t1"}}}
	ap := &fakeApplier{}
	opts := migrateOpts(t, st, ap)
	opts.Interval = time.Millisecond
	var logs bytes.Buffer
	opts.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	done := make(chan struct{})
	go func() {
		RunMigration(t.Context(), opts)
		close(done)
	}()
	select {
	case <-done:
	case <-t.Context().Done():
		t.Fatal("RunMigration did not return after a clean pass")
	}
	if ap.count() != 0 || logs.Len() != 0 {
		t.Fatalf("proposals=%d logs=%q; a pass without rewrites logs nothing", ap.count(), logs.String())
	}
}
