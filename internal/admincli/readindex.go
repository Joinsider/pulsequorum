// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package admincli

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/joinsider/pulsequorum/internal/clusternet"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/store/sqlite"
)

// readIndexTimeout bounds the wait until this node has applied the commit
// index of the leader (ADR 0038, 3B step 2).
const readIndexTimeout = 30 * time.Second

// readIndexPoll is the interval in which the applied index is read while
// waiting.
const readIndexPoll = 50 * time.Millisecond

// errNoLeader is the error of a command that needs a leader. Its text is shared
// by all online commands.
func errNoLeader() error {
	return errors.New("the cluster has no leader: without quorum, see \"pulsequorum admin recover\" in docs/operations/recovery.md")
}

// statusOf dials addr as a voter and returns the status of that node.
func statusOf(ctx context.Context, addr string, sec clusternet.Security) (*pb.GetStatusResponse, error) {
	conn, err := clusternet.DialVoter(addr, sec)
	if err != nil {
		return nil, fmt.Errorf("connect to %s: %w", addr, err)
	}
	defer func() { _ = conn.Close() }()
	st, err := pb.NewClusterServiceClient(conn).GetStatus(ctx, &pb.GetStatusRequest{})
	if err != nil {
		return nil, fmt.Errorf("get status of %s: %w", addr, err)
	}
	return st, nil
}

// leaderCommitIndex returns the commit index of the leader, asked through the
// local node. A local leader answers for itself.
func leaderCommitIndex(ctx context.Context, localAddr string, sec clusternet.Security) (uint64, error) {
	local, err := statusOf(ctx, localAddr, sec)
	if err != nil {
		return 0, err
	}
	leaderAddr := local.GetLeaderAddress()
	if leaderAddr == "" {
		return 0, errNoLeader()
	}
	if leaderAddr == localAddr {
		return local.GetCommitIndex(), nil
	}
	leader, err := statusOf(ctx, leaderAddr, sec)
	if err != nil {
		return 0, fmt.Errorf("leader: %w", err)
	}
	return leader.GetCommitIndex(), nil
}

// readIndexSource supplies the values a read index waits on. The production
// values come from the cluster (see newReadIndexSource); tests inject fakes.
type readIndexSource struct {
	// Commit returns the commit index of the leader.
	Commit func(ctx context.Context) (uint64, error)
	// NodeApplied returns the applied index of this node as GetStatus reports
	// it. It is the larger of the state machine index and the Raft applied
	// index, so it also moves past no-op and config entries.
	NodeApplied func(ctx context.Context) (uint64, error)
	// FSMApplied returns the applied index of the local state store.
	FSMApplied func(ctx context.Context) (uint64, error)
}

// newReadIndexSource dials the local voter once and returns the sources that
// read through that connection. The returned func closes it.
func newReadIndexSource(localAddr string, sec clusternet.Security, state *sqlite.StateStore) (readIndexSource, func(), error) {
	conn, err := clusternet.DialVoter(localAddr, sec)
	if err != nil {
		return readIndexSource{}, nil, fmt.Errorf("connect to %s: %w", localAddr, err)
	}
	client := pb.NewClusterServiceClient(conn)
	src := readIndexSource{
		Commit: func(ctx context.Context) (uint64, error) {
			return leaderCommitIndex(ctx, localAddr, sec)
		},
		NodeApplied: func(ctx context.Context) (uint64, error) {
			st, err := client.GetStatus(ctx, &pb.GetStatusRequest{})
			if err != nil {
				return 0, fmt.Errorf("get status of %s: %w", localAddr, err)
			}
			return st.GetAppliedIndex(), nil
		},
		FSMApplied: state.AppliedIndex,
	}
	return src, func() { _ = conn.Close() }, nil
}

// waitReadIndex is the read index of an export on a voter (ADR 0038, 3B steps
// 1-2). It takes the leader's commit index and waits until this node reports
// it as applied. Then it waits until the state store stops changing, so an FSM
// batch in progress has finished. Entries that never reach the FSM (no-op,
// config) therefore do not stall it. It returns the commit index.
func waitReadIndex(ctx context.Context, src readIndexSource, timeout time.Duration) (uint64, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	commit, err := src.Commit(ctx)
	if err != nil {
		return 0, err
	}
	nodeApplied := func() (uint64, error) { return src.NodeApplied(ctx) }
	if err := waitApplied(ctx, commit, timeout, readIndexPoll, nodeApplied); err != nil {
		return 0, err
	}
	fsmApplied := func() (uint64, error) { return src.FSMApplied(ctx) }
	if err := waitStable(ctx, timeout, readIndexPoll, fsmApplied); err != nil {
		return 0, err
	}
	return commit, nil
}

// waitStable polls applied every poll until it reports the same value on two
// consecutive polls. It fails when timeout passes, when ctx ends, or when
// applied fails.
func waitStable(ctx context.Context, timeout, poll time.Duration, applied func() (uint64, error)) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	var prev uint64
	seen := false
	for {
		now, err := applied()
		if err != nil {
			return fmt.Errorf("read applied index: %w", err)
		}
		if seen && now == prev {
			return nil
		}
		prev, seen = now, true
		select {
		case <-ctx.Done():
			return fmt.Errorf("the state store does not settle (applied %d): %w", now, ctx.Err())
		case <-ticker.C:
		}
	}
}

// waitApplied polls applied every poll until it reports at least want. It
// fails when timeout passes, when ctx ends, or when applied fails.
func waitApplied(ctx context.Context, want uint64, timeout, poll time.Duration, applied func() (uint64, error)) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	for {
		now, err := applied()
		if err != nil {
			return fmt.Errorf("read applied index: %w", err)
		}
		if now >= want {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("this node has not caught up with the leader (applied %d < commit %d): %w", now, want, ctx.Err())
		case <-ticker.C:
		}
	}
}
