// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package cluster

import (
	"context"

	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
)

// Coordinator is the consensus-neutral view of the cluster (ADR 0037,
// section 2). Jobs, the API, alerting and the self-monitoring depend on it,
// never on Raft directly, so that the PostgreSQL backend (internal/pgcoord)
// can replace the Raft node without changing them.
//
// Raft-only operations (membership changes, snapshots, fingerprint
// checkpoints, peer heartbeats) are not part of it; they stay on *Node and
// run only with STORAGE_BACKEND=embedded.
type Coordinator interface {
	// ID returns the node ID of this node.
	ID() string
	// IsLeader reports whether this node currently leads the cluster.
	IsLeader() bool
	// WaitLeader blocks until the cluster has a leader or ctx ends.
	WaitLeader(ctx context.Context) error
	// Leader returns the address and ID of the current leader, or empty
	// strings if there is none.
	Leader() (address, id string)

	// Apply commits cmd from any node; a follower forwards it to the
	// leader. It returns only after this node applied the result.
	Apply(ctx context.Context, cmd *pb.Command) (ApplyResult, error)
	// ApplyAsLeader commits cmd only if this node is the leader and never
	// forwards. Leader jobs use it, so that a node that lost leadership
	// stops writing (Raft: ApplyLocal; PostgreSQL: epoch fencing).
	ApplyAsLeader(ctx context.Context, cmd *pb.Command) (ApplyResult, error)

	// Changes is signalled after every applied, non-duplicate command.
	Changes() <-chan struct{}
	// OnStateChange registers the observer for committed status changes
	// (see FSM.OnStateChange); nil removes it.
	OnStateChange(fn func(StateEvent))
	// AppliedIndex returns the index of the last command applied locally.
	AppliedIndex() uint64
	// CommandLevel returns the effective command level of the cluster
	// (ADR 0018).
	CommandLevel(ctx context.Context) (uint32, error)
	// MaxCommandVersion returns the newest command version this binary
	// can apply.
	MaxCommandVersion() uint32

	// Status reports the coordination state of this node.
	Status() Status
	// Members returns the voting members and a configuration index.
	Members() ([]Member, uint64, error)

	// Shutdown stops the coordinator; a leader hands over leadership.
	Shutdown() error
}

var _ Coordinator = (*Node)(nil)
