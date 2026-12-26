// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package cluster

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/hashicorp/raft"
	"google.golang.org/protobuf/proto"

	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/store"
)

// goldenStep is one command of the golden sequence with its expected outcome.
type goldenStep struct {
	name string
	cmd  *pb.Command
	// duplicate is true if the request ID was applied by an earlier step; the
	// result is then the one of that step.
	duplicate bool
	// errCode is the CommandError code of a rejection, "" for success.
	errCode string
	// events is the number of StateEvents the command emits.
	events int
	// wantEvent, if set, is the only StateEvent of the command.
	wantEvent *StateEvent
}

// goldenSequence is a fixed command log that covers a create, a duplicate
// request, a deterministic rejection (also deduplicated), a status change
// with an incident, and a pause that emits a status change.
func goldenSequence(t *testing.T) []goldenStep {
	t.Helper()
	must := func(c *pb.Command, err error) *pb.Command {
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	issued := func(c *pb.Command, ms int64) *pb.Command {
		c.IssuedAtMs = ms
		return c
	}
	tenant := issued(must(NewPutTenant("g-tenant", "default", TenantDocument{Name: "Default", Plan: "default"})), 1000)
	create := issued(must(NewPutMonitor("g-m1", "default", "m1", monitorDoc("one"), 0)), 1001)
	pause := monitorDoc("one")
	pause.Paused = true

	openIncident := issued(stateChange(store.StatusPending, store.StatusDown, 2000, "i1"), 2100)
	conflict := issued(stateChange(store.StatusUp, store.StatusPending, 2200, ""), 2200)
	pauseCmd := issued(must(NewPutMonitor("g-m1-pause", "default", "m1", pause, 1)), 5000)

	return []goldenStep{
		{name: "create tenant", cmd: tenant},
		{name: "create monitor", cmd: create, events: 1,
			wantEvent: &StateEvent{TenantID: "default", MonitorID: "m1", Status: store.StatusPending, Confirmed: true, SinceMs: 1001}},
		{name: "duplicate request", cmd: issued(proto.Clone(create).(*pb.Command), 1002), duplicate: true},
		{name: "monitor goes down", cmd: openIncident, events: 1,
			wantEvent: &StateEvent{TenantID: "default", MonitorID: "m1", Status: store.StatusDown, Confirmed: true,
				SinceMs: 2000, IncidentOpened: "i1"}},
		{name: "rejected status change", cmd: conflict, errCode: CodeConflict},
		{name: "duplicate of rejection", cmd: issued(proto.Clone(conflict).(*pb.Command), 2300), duplicate: true, errCode: CodeConflict},
		{name: "pause ends incident", cmd: pauseCmd, events: 1,
			wantEvent: &StateEvent{TenantID: "default", MonitorID: "m1", Status: store.StatusPaused, Confirmed: true,
				SinceMs: 5000, IncidentResolved: true}},
	}
}

// goldenOutcome is what one backend produced for one step.
type goldenOutcome struct {
	result ApplyResult
	events []StateEvent
}

func codeOf(err error) string {
	var cmdErr *CommandError
	if errors.As(err, &cmdErr) {
		return cmdErr.Code
	}
	return ""
}

// runFSMGolden applies the sequence through FSM.Apply, as the Raft node does.
func runFSMGolden(t *testing.T, steps []goldenStep) ([]goldenOutcome, string) {
	t.Helper()
	ctx := context.Background()
	st := openStore(t, t.TempDir())
	fsm, err := NewFSM(ctx, st, slog.New(slog.DiscardHandler), func(err error) { t.Errorf("unexpected halt: %v", err) })
	if err != nil {
		t.Fatal(err)
	}
	var events []StateEvent
	fsm.OnStateChange(func(ev StateEvent) { events = append(events, ev) })

	out := make([]goldenOutcome, len(steps))
	for i, s := range steps {
		data, err := proto.Marshal(s.cmd)
		if err != nil {
			t.Fatal(err)
		}
		before := len(events)
		res := fsm.Apply(&raft.Log{Index: uint64(i + 1), Type: raft.LogCommand, Data: data}).(ApplyResult)
		out[i] = goldenOutcome{result: res, events: append([]StateEvent(nil), events[before:]...)}
	}
	return out, fingerprintOf(t, st)
}

// runCoreGolden applies the same sequence through ApplyCommand and, for a
// rejection, RecordRejection in a second transaction, as the PostgreSQL
// coordinator does (ADR 0037).
func runCoreGolden(t *testing.T, steps []goldenStep) ([]goldenOutcome, string) {
	t.Helper()
	ctx := context.Background()
	st := openStore(t, t.TempDir())
	out := make([]goldenOutcome, len(steps))
	for i, s := range steps {
		index := uint64(i + 1)
		cmd := proto.Clone(s.cmd).(*pb.Command)
		var outcome CommandOutcome
		err := st.Update(ctx, func(tx store.StateTx) error {
			o, err := ApplyCommand(ctx, tx, index, cmd)
			outcome = o
			return err
		})
		var cmdErr *CommandError
		switch {
		case err == nil:
			out[i] = goldenOutcome{result: outcome.Result, events: outcome.Events}
		case errors.As(err, &cmdErr):
			if err := st.Update(ctx, func(tx store.StateTx) error {
				return RecordRejection(ctx, tx, index, cmd, cmdErr)
			}); err != nil {
				t.Fatalf("step %q: record rejection: %v", s.name, err)
			}
			out[i] = goldenOutcome{result: ApplyResult{Index: index, Err: cmdErr}}
		default:
			t.Fatalf("step %q: apply: %v", s.name, err)
		}
	}
	return out, fingerprintOf(t, st)
}

func fingerprintOf(t *testing.T, st store.State) string {
	t.Helper()
	var fp string
	if err := st.Update(context.Background(), func(tx store.StateTx) error {
		var err error
		fp, err = tx.Fingerprint(context.Background())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return fp
}

// TestApplyCommandGolden checks that ApplyCommand and RecordRejection produce
// the results, the events and the fingerprint of FSM.Apply for the same log.
// The same table is meant to run against the PostgreSQL backend later.
func TestApplyCommandGolden(t *testing.T) {
	steps := goldenSequence(t)
	fsmOut, fsmPrint := runFSMGolden(t, steps)
	coreOut, corePrint := runCoreGolden(t, steps)

	for i, s := range steps {
		t.Run(s.name, func(t *testing.T) {
			got := coreOut[i]
			if got.result.Index != uint64(i+1) { //nolint:gosec // G115: i is the index of a short table
				t.Errorf("Index = %d, want %d", got.result.Index, i+1)
			}
			if got.result.Duplicate != s.duplicate {
				t.Errorf("Duplicate = %v, want %v", got.result.Duplicate, s.duplicate)
			}
			if code := codeOf(got.result.Err); code != s.errCode {
				t.Errorf("error code = %q (%v), want %q", code, got.result.Err, s.errCode)
			}
			if len(got.events) != s.events {
				t.Errorf("events = %+v, want %d", got.events, s.events)
			}
			if s.wantEvent != nil && (len(got.events) != 1 || got.events[0] != *s.wantEvent) {
				t.Errorf("event = %+v, want %+v", got.events, *s.wantEvent)
			}
			if s.duplicate && i > 0 && string(got.result.Result) != string(coreOut[i-1].result.Result) {
				t.Errorf("duplicate result = %s, want the result of the first application %s", got.result.Result, coreOut[i-1].result.Result)
			}

			want := fsmOut[i]
			if got.result.Index != want.result.Index || got.result.Duplicate != want.result.Duplicate ||
				string(got.result.Result) != string(want.result.Result) || codeOf(got.result.Err) != codeOf(want.result.Err) {
				t.Errorf("result = %+v, FSM.Apply gives %+v", got.result, want.result)
			}
			if len(got.events) != len(want.events) {
				t.Fatalf("events = %+v, FSM.Apply gives %+v", got.events, want.events)
			}
			for j := range got.events {
				if got.events[j] != want.events[j] {
					t.Errorf("event %d = %+v, FSM.Apply gives %+v", j, got.events[j], want.events[j])
				}
			}
		})
	}

	if corePrint != fsmPrint {
		t.Errorf("fingerprint = %s, FSM.Apply gives %s", corePrint, fsmPrint)
	}
}

// errApplyStorage is the storage failure that faultyApplyTx returns.
var errApplyStorage = errors.New("injected storage failure")

// faultyApplyTx returns errApplyStorage from every call of method and passes all other
// calls to the real transaction. It has no state, so repeated calls of the
// failing method behave the same.
type faultyApplyTx struct {
	store.StateTx
	method string
}

func (f faultyApplyTx) fails(method string) bool { return f.method == method }

func (f faultyApplyTx) GetDedup(ctx context.Context, id string) (store.DedupEntry, error) {
	if f.fails("GetDedup") {
		return store.DedupEntry{}, errApplyStorage
	}
	return f.StateTx.GetDedup(ctx, id)
}

func (f faultyApplyTx) CommandLevel(ctx context.Context) (uint32, error) {
	if f.fails("CommandLevel") {
		return 0, errApplyStorage
	}
	return f.StateTx.CommandLevel(ctx)
}

func (f faultyApplyTx) InsertAudit(ctx context.Context, entries []store.AuditEntry) error {
	if f.fails("InsertAudit") {
		return errApplyStorage
	}
	return f.StateTx.InsertAudit(ctx, entries)
}

func (f faultyApplyTx) SetLastIssuedAt(ctx context.Context, ms int64) error {
	if f.fails("SetLastIssuedAt") {
		return errApplyStorage
	}
	return f.StateTx.SetLastIssuedAt(ctx, ms)
}

func (f faultyApplyTx) PutDedup(ctx context.Context, e store.DedupEntry) error {
	if f.fails("PutDedup") {
		return errApplyStorage
	}
	return f.StateTx.PutDedup(ctx, e)
}

func (f faultyApplyTx) PruneDedup(ctx context.Context, beforeMs int64) error {
	if f.fails("PruneDedup") {
		return errApplyStorage
	}
	return f.StateTx.PruneDedup(ctx, beforeMs)
}

func (f faultyApplyTx) SetAppliedIndex(ctx context.Context, index uint64) error {
	if f.fails("SetAppliedIndex") {
		return errApplyStorage
	}
	return f.StateTx.SetAppliedIndex(ctx, index)
}

// TestApplyCommandInfrastructureErrors checks that a storage failure inside
// ApplyCommand is returned as such, never as a deterministic *CommandError
// (which would be stored as the outcome of the request), and that the
// transaction rolls back completely.
func TestApplyCommandInfrastructureErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		method string
	}{
		{name: "get dedup", method: "GetDedup"},
		{name: "command level read", method: "CommandLevel"},
		{name: "audit write", method: "InsertAudit"},
		{name: "issued-at write", method: "SetLastIssuedAt"},
		{name: "put dedup", method: "PutDedup"},
		{name: "prune dedup", method: "PruneDedup"},
		{name: "applied index", method: "SetAppliedIndex"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			st := openStore(t, t.TempDir())

			// Index 1 creates the tenant. The command level is raised to the
			// audit level, so that the audit and issued-at paths run as well.
			tenant, err := NewPutTenant("ie-tenant", "default", TenantDocument{Name: "Default", Plan: "default"})
			if err != nil {
				t.Fatal(err)
			}
			tenant.IssuedAtMs = 1000
			if err := st.Update(ctx, func(tx store.StateTx) error {
				if _, err := ApplyCommand(ctx, tx, 1, tenant); err != nil {
					return err
				}
				return tx.SetCommandLevel(ctx, AuditCommandLevel)
			}); err != nil {
				t.Fatal(err)
			}
			before := fingerprintOf(t, st)

			monitor, err := NewPutMonitor("ie-monitor", "default", "m1", monitorDoc("one"), 0)
			if err != nil {
				t.Fatal(err)
			}
			monitor.IssuedAtMs = 1001
			var outcome CommandOutcome
			err = st.Update(ctx, func(tx store.StateTx) error {
				o, err := ApplyCommand(ctx, faultyApplyTx{StateTx: tx, method: tc.method}, 2, monitor)
				outcome = o
				return err
			})

			if !errors.Is(err, errApplyStorage) {
				t.Fatalf("ApplyCommand error = %v, want %v", err, errApplyStorage)
			}
			var cmdErr *CommandError
			if errors.As(err, &cmdErr) {
				t.Errorf("storage failure recorded as deterministic rejection %q", cmdErr.Code)
			}
			if len(outcome.Events) != 0 {
				t.Errorf("events = %+v, want none", outcome.Events)
			}
			if after := fingerprintOf(t, st); after != before {
				t.Errorf("fingerprint changed after rollback: %s, was %s", after, before)
			}
			if idx, err := st.AppliedIndex(ctx); err != nil || idx != 1 {
				t.Errorf("applied index = %d (%v), want 1", idx, err)
			}
			if _, err := st.GetMonitor(ctx, "default", "m1"); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("GetMonitor() error = %v, want ErrNotFound after rollback", err)
			}
		})
	}
}
