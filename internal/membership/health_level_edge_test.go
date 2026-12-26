// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package membership

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/cluster"
	"github.com/joinsider/pulsequorum/internal/store"
)

// listNodesFails is a state whose node registry cannot be read.
type listNodesFails struct {
	store.State
}

func (listNodesFails) ListNodes(context.Context) ([]store.Node, error) {
	return nil, errors.New("registry unreadable")
}

func TestHealthWatcherObserveAndClock(t *testing.T) {
	fixed := time.Unix(1_700_000_000, 0)
	w := &HealthWatcher{Now: func() time.Time { return fixed }}
	if got := w.now(); !got.Equal(fixed) {
		t.Fatalf("now() = %v, want the injected clock", got)
	}
	if got := (&HealthWatcher{}).now(); time.Since(got) > time.Minute {
		t.Fatalf("default clock = %v", got)
	}
	// A successful heartbeat resumes the peer, a failed one starts its failure clock.
	w.Threshold = time.Second
	w.Observe("p1", true, fixed)
	w.Observe("p1", false, fixed)
	if got := w.tracker.Decide(fixed.Add(2*time.Second), []string{"p1"}, map[string]bool{"p1": true}); got["p1"] != false {
		t.Fatalf("Decide after sustained failure = %v, want p1 unhealthy", got)
	}
}

// A healthy leader whose own registry entry says unhealthy corrects it.
func TestHealthWatcherCorrectsOwnEntry(t *testing.T) {
	e := newProbeJoinEnv(t)
	self := e.node.ID()
	if _, err := e.node.Apply(e.ctx, cluster.NewRegisterProbe("reg-self", store.Node{ID: self, Role: store.NodeRoleProbe, Name: "self"})); err != nil {
		t.Fatal(err)
	}
	if _, err := e.node.Apply(e.ctx, cluster.NewSetNodeHealth("unhealthy-self", self, false)); err != nil {
		t.Fatal(err)
	}
	w := &HealthWatcher{Node: e.node, State: e.state, Log: quietLog(), Threshold: time.Millisecond}

	w.tick(e.ctx, time.Now())

	nodes, err := e.state.ListNodes(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range nodes {
		if n.ID == self && !n.Healthy {
			t.Fatal("leader did not correct its own unhealthy registry entry")
		}
	}
}

// Run makes its first decision before it looks at the context; with the
// context already cancelled it returns right after that decision.
func TestHealthWatcherRunReturnsOnCancel(t *testing.T) {
	e := newProbeJoinEnv(t)
	w := &HealthWatcher{Node: e.node, State: listNodesFails{State: e.state}, Log: quietLog()}
	ctx, cancel := context.WithCancel(e.ctx)
	cancel()
	w.Run(ctx)
}

func TestHealthWatcherRegistryFailure(t *testing.T) {
	e := newProbeJoinEnv(t)
	w := &HealthWatcher{Node: e.node, State: listNodesFails{State: e.state}, Log: quietLog()}
	w.tick(e.ctx, time.Now()) // logs and returns; nothing is proposed
}

func TestLevelWatcherRunAndFailures(t *testing.T) {
	t.Run("run ticks once and returns on cancel", func(t *testing.T) {
		node := &fakeLevelNode{leader: true, members: []cluster.Member{{ID: "a", Voter: true}}, level: 1}
		w := &LevelWatcher{Node: node, State: fakeLevelState{nodes: []store.Node{{ID: "a", MaxCommandVersion: 1}}}, Log: quietLog()}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		w.Run(ctx)
		if len(node.applied) != 0 {
			t.Fatal("proposed a level no voter supports")
		}
	})

	t.Run("raised when every voter supports the next level", func(t *testing.T) {
		node := &fakeLevelNode{leader: true, members: []cluster.Member{{ID: "a", Voter: true}}, level: 1}
		w := &LevelWatcher{Node: node, State: fakeLevelState{nodes: []store.Node{{ID: "a", MaxCommandVersion: 10}}}, Log: quietLog()}
		w.tick(t.Context())
		if len(node.applied) != 1 || node.applied[0].GetSetFeatureLevel() == nil {
			t.Fatalf("applied = %v", node.applied)
		}
	})

	t.Run("cluster configuration unreadable", func(t *testing.T) {
		node := &membersFails{fakeLevelNode: fakeLevelNode{leader: true, level: 1}}
		w := &LevelWatcher{Node: node, State: fakeLevelState{}, Log: quietLog()}
		w.tick(t.Context())
		if len(node.applied) != 0 {
			t.Fatal("proposed without configuration")
		}
	})

	t.Run("registry unreadable", func(t *testing.T) {
		node := &fakeLevelNode{leader: true, level: 1}
		w := &LevelWatcher{Node: node, State: listNodesFails{}, Log: quietLog()}
		w.tick(t.Context())
		if len(node.applied) != 0 {
			t.Fatal("proposed without the registry")
		}
	})

	t.Run("command level unreadable", func(t *testing.T) {
		node := &levelFails{fakeLevelNode: fakeLevelNode{leader: true, members: []cluster.Member{{ID: "a", Voter: true}}}}
		w := &LevelWatcher{Node: node, State: fakeLevelState{nodes: []store.Node{{ID: "a", MaxCommandVersion: 10}}}, Log: quietLog()}
		w.tick(t.Context())
		if len(node.applied) != 0 {
			t.Fatal("proposed without the current level")
		}
	})

	t.Run("a failed proposal is retried later, not counted", func(t *testing.T) {
		node := &fakeLevelNode{leader: true, members: []cluster.Member{{ID: "a", Voter: true}}, level: 1, err: errors.New("raft busy")}
		w := &LevelWatcher{Node: node, State: fakeLevelState{nodes: []store.Node{{ID: "a", MaxCommandVersion: 10}}}, Log: quietLog()}
		w.tick(t.Context())
		if len(node.applied) != 1 {
			t.Fatalf("proposal attempts = %d", len(node.applied))
		}
	})
}

// membersFails and levelFails wrap the level fake with one failing read.
type membersFails struct{ fakeLevelNode }

func (membersFails) Members() ([]cluster.Member, uint64, error) {
	return nil, 0, errors.New("config unreadable")
}

type levelFails struct{ fakeLevelNode }

func (levelFails) CommandLevel(context.Context) (uint32, error) {
	return 0, errors.New("level unreadable")
}
