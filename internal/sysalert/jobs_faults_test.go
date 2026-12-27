// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package sysalert

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/cluster"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/store"
)

var errJobsFault = errors.New("injected fault")

// jobsState fails GetTenant while getErr is set.
type jobsState struct {
	*fakeState
	getErr error
}

func (s *jobsState) GetTenant(ctx context.Context, id string) (store.Tenant, error) {
	if s.getErr != nil {
		return store.Tenant{}, s.getErr
	}
	return s.fakeState.GetTenant(ctx, id)
}

// newJobsFixture returns jobs on a leader at command level 6 with a fake clock.
func newJobsFixture(now *time.Time, leader *bool, level *uint32) (*Jobs, *jobsState, *faultApplier, *fakeApplier) {
	st := &fakeState{alerts: map[key]store.SystemAlert{}, incs: map[string]string{}, tenants: map[string]bool{}}
	app := &fakeApplier{state: st}
	fa := &faultApplier{inner: app}
	js := &jobsState{fakeState: st}
	j := NewJobs(JobOptions{
		IsLeader:           func() bool { return *leader },
		CommandLevel:       func(context.Context) (uint32, error) { return *level, nil },
		State:              js,
		Cluster:            fa,
		CheckpointInterval: time.Hour,
		Now:                func() time.Time { return *now },
		Logger:             slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	return j, js, fa, app
}

func TestNewJobsAppliesDefaults(t *testing.T) {
	j := NewJobs(JobOptions{})
	if j.opts.CheckpointInterval != DefaultCheckpointInterval || j.opts.Now == nil || j.opts.Logger == nil {
		t.Errorf("defaults: checkpoint %v, clock nil %v, logger nil %v", j.opts.CheckpointInterval, j.opts.Now == nil, j.opts.Logger == nil)
	}
}

func TestJobsRunStopsWhenCancelled(t *testing.T) {
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	leader, level := true, uint32(cluster.SystemAlertCommandLevel)
	j, _, _, app := newJobsFixture(&now, &leader, &level)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	j.opts.IsLeader = func() bool {
		cancel()
		return true
	}
	j.Run(ctx)
	if tenantCommands(app) != 1 {
		t.Errorf("system tenant commands = %d, want the one the first tick creates", tenantCommands(app))
	}
}

// TestJobsCommandLevelReadFailureDoesNothing: without a readable command level
// the jobs wait, and they run once it is readable again.
func TestJobsCommandLevelReadFailureDoesNothing(t *testing.T) {
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	leader, level := true, uint32(cluster.SystemAlertCommandLevel)
	j, _, _, app := newJobsFixture(&now, &leader, &level)
	failing := true
	j.opts.CommandLevel = func(context.Context) (uint32, error) {
		if failing {
			return 0, errJobsFault
		}
		return level, nil
	}
	j.Tick(t.Context())
	if len(app.cmds) != 0 {
		t.Fatalf("%d commands while the command level is unreadable, want none", len(app.cmds))
	}
	failing = false
	j.Tick(t.Context())
	if tenantCommands(app) != 1 || checkpointCommands(app) != 1 {
		t.Errorf("after recovery: tenant %d, checkpoints %d; want 1 and 1", tenantCommands(app), checkpointCommands(app))
	}
}

// TestJobsTenantReadFailureRetries: a tenant that cannot be read is not
// created blindly; the jobs try again on the next tick.
func TestJobsTenantReadFailureRetries(t *testing.T) {
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	leader, level := true, uint32(cluster.SystemAlertCommandLevel)
	j, js, _, app := newJobsFixture(&now, &leader, &level)
	js.getErr = errJobsFault
	j.Tick(t.Context())
	if tenantCommands(app) != 0 {
		t.Fatalf("system tenant created although it could not be read")
	}

	js.getErr = nil
	j.Tick(t.Context())
	if tenantCommands(app) != 1 {
		t.Errorf("system tenant commands = %d after the read recovered, want 1", tenantCommands(app))
	}
}

// TestJobsTenantCreateFailureRetries: a rejected creation is proposed again on
// the next tick, until it succeeds once.
func TestJobsTenantCreateFailureRetries(t *testing.T) {
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	leader, level := true, uint32(cluster.SystemAlertCommandLevel)
	j, _, fa, app := newJobsFixture(&now, &leader, &level)
	failing := true
	fa.fail = func(cmd *pb.Command) error {
		if failing && cmd.GetPutEntity() != nil {
			return errJobsFault
		}
		return nil
	}
	j.Tick(t.Context())
	if tenantCommands(app) != 0 {
		t.Fatal("system tenant recorded although the creation was rejected")
	}
	failing = false
	j.Tick(t.Context())
	j.Tick(t.Context())
	if tenantCommands(app) != 1 {
		t.Errorf("system tenant commands = %d, want exactly one after the retry", tenantCommands(app))
	}
	// Tick 1: the rejected creation and the first checkpoint. Tick 2: the
	// accepted creation. Tick 3: nothing is due.
	if fa.attempts != 3 {
		t.Errorf("applier calls = %d, want 3", fa.attempts)
	}
}

// TestJobsCheckpointFailureWaitsForNextInterval: a checkpoint that is not
// recorded is not proposed again within the same interval.
func TestJobsCheckpointFailureWaitsForNextInterval(t *testing.T) {
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	leader, level := true, uint32(cluster.SystemAlertCommandLevel)
	j, _, fa, app := newJobsFixture(&now, &leader, &level)
	failing := true
	checkpoints := 0
	fa.fail = func(cmd *pb.Command) error {
		if cmd.GetCheckpoint() == nil {
			return nil
		}
		checkpoints++
		if failing {
			return errJobsFault
		}
		return nil
	}
	j.Tick(t.Context())
	if checkpoints != 1 || checkpointCommands(app) != 0 {
		t.Fatalf("checkpoint attempts %d, recorded %d; want 1 and 0", checkpoints, checkpointCommands(app))
	}

	failing = false
	now = now.Add(30 * time.Minute)
	j.Tick(t.Context())
	if checkpoints != 1 {
		t.Errorf("checkpoint re-proposed within the interval (%d attempts)", checkpoints)
	}

	now = now.Add(31 * time.Minute)
	j.Tick(t.Context())
	if checkpoints != 2 || checkpointCommands(app) != 1 {
		t.Errorf("after the interval: attempts %d, recorded %d; want 2 and 1", checkpoints, checkpointCommands(app))
	}
}
