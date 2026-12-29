// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

// Package push collects the pushes a voter receives and writes them to the
// replicated state in batches (ADR 0045).
package push

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/joinsider/pulsequorum/internal/checker"
	"github.com/joinsider/pulsequorum/internal/cluster"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/store"
)

const (
	// defaultFlushInterval bounds the Raft load: one command per interval,
	// regardless of the number of pushes.
	defaultFlushInterval = time.Second
	// applyTimeout covers a leader election, so that a short one does not
	// delay the answer to the sender beyond its usual timeout.
	applyTimeout = 5 * time.Second
	syncInterval = time.Second
)

// Cluster is the part of cluster.Coordinator the collector needs.
type Cluster interface {
	Apply(ctx context.Context, cmd *pb.Command) (cluster.ApplyResult, error)
	Leader() (address, id string)
}

// Options configure a Collector. Cluster and State are required.
type Options struct {
	Cluster Cluster
	State   store.State
	// Stale reports that this voter lags too far behind the leader; nil means never.
	Stale  func() bool
	Logger *slog.Logger
	// Now is the clock of the node; nil means time.Now.
	Now func() time.Time
	// FlushInterval is the minimum time between two commands; tests shrink it.
	FlushInterval time.Duration
}

type key struct{ tenantID, monitorID string }

// entry is the newest push of a monitor that is not stored yet. done is closed
// once the outcome of the flush it was part of is known; stored is set before.
type entry struct {
	push   store.Push
	done   chan struct{}
	stored bool
}

// Collector keeps the newest push of every monitor in memory until the cluster
// has stored it. Without quorum the pushes wait here, so an election or a short
// outage loses none; a restart of the node does.
type Collector struct {
	opts Options
	wake chan struct{}

	mu      sync.Mutex
	pending map[key]*entry
	// syncedSince is when this voter last regained contact with a leader, zero
	// while it has none.
	syncedSince time.Time
}

var _ checker.PushSource = (*Collector)(nil)

// New creates a collector; call Run to start it.
func New(opts Options) *Collector {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.FlushInterval <= 0 {
		opts.FlushInterval = defaultFlushInterval
	}
	return &Collector{opts: opts, wake: make(chan struct{}, 1), pending: map[key]*entry{}}
}

// Accept queues p and waits until the cluster has stored it or the attempt
// failed. It returns true if p, or a newer push of the same monitor, is stored;
// otherwise p stays queued and is retried until this node stops. Only a push
// the FSM rejects is dropped; the API validates pushes so that this does not
// happen.
func (c *Collector) Accept(ctx context.Context, p store.Push) (stored bool) {
	e := c.enqueue(p)
	select {
	case c.wake <- struct{}{}:
	default:
	}
	select {
	case <-e.done:
		return e.stored
	case <-ctx.Done():
		return false
	}
}

func (c *Collector) enqueue(p store.Push) *entry {
	c.mu.Lock()
	defer c.mu.Unlock()
	k := key{p.TenantID, p.MonitorID}
	e, ok := c.pending[k]
	if !ok {
		e = &entry{push: p, done: make(chan struct{})}
		c.pending[k] = e
		return e
	}
	if p.ReceivedMs >= e.push.ReceivedMs {
		e.push = p
	}
	return e
}

// Run flushes the queue and tracks the contact with the leader until ctx ends.
func (c *Collector) Run(ctx context.Context) {
	var wg sync.WaitGroup
	wg.Go(func() { c.trackSync(ctx) })
	defer wg.Wait()
	for {
		select {
		case <-ctx.Done():
			return
		case <-c.wake:
		}
		for c.flush(ctx) {
			if !sleep(ctx, c.opts.FlushInterval) {
				return
			}
		}
	}
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// flush writes one batch and reports whether there was one.
func (c *Collector) flush(ctx context.Context) bool {
	batch := c.take()
	if len(batch) == 0 {
		return false
	}
	level, err := c.opts.State.CommandLevel(ctx)
	if err != nil {
		// Without the level it is unknown whether the push has to name its token,
		// so the batch waits instead of being stored without that check.
		if ctx.Err() == nil {
			c.opts.Logger.Warn("reading the command level failed, will retry received pushes", "count", len(batch), "err", err)
		}
		c.requeue(batch)
		finish(batch, false)
		return true
	}
	pinToken := cluster.EffectiveCommandLevel(level) >= cluster.HardeningCommandLevel
	pushes := make([]store.Push, 0, len(batch))
	for _, e := range batch {
		p := e.push
		if !pinToken {
			p.TokenHash = ""
		}
		pushes = append(pushes, p)
	}
	applyCtx, cancel := context.WithTimeout(ctx, applyTimeout)
	defer cancel()
	res, err := c.opts.Cluster.Apply(applyCtx, cluster.NewRecordPushes(pushes))
	if err == nil {
		err = res.Err
	}
	var rejected *cluster.CommandError
	switch {
	case err == nil:
		finish(batch, true)
	case errors.As(err, &rejected):
		// The FSM rejects the command on every attempt.
		c.opts.Logger.Error("the cluster rejected received pushes", "count", len(batch), "err", err)
		finish(batch, false)
	default:
		if ctx.Err() == nil {
			c.opts.Logger.Warn("storing received pushes failed, will retry", "count", len(batch), "err", err)
		}
		c.requeue(batch)
		finish(batch, false)
	}
	return true
}

func finish(batch []*entry, stored bool) {
	for _, e := range batch {
		e.stored = stored
		close(e.done)
	}
}

func (c *Collector) take() []*entry {
	c.mu.Lock()
	defer c.mu.Unlock()
	batch := make([]*entry, 0, min(len(c.pending), cluster.MaxPushesPerCommand))
	for k, e := range c.pending {
		if len(batch) == cluster.MaxPushesPerCommand {
			break
		}
		batch = append(batch, e)
		delete(c.pending, k)
	}
	return batch
}

// requeue puts the pushes of a failed batch back unless a newer one arrived.
func (c *Collector) requeue(batch []*entry) {
	for _, e := range batch {
		c.enqueue(e.push)
	}
}

func (c *Collector) trackSync(ctx context.Context) {
	for {
		c.updateSync()
		if !sleep(ctx, syncInterval) {
			return
		}
	}
}

func (c *Collector) updateSync() {
	_, leader := c.opts.Cluster.Leader()
	synced := leader != "" && (c.opts.Stale == nil || !c.opts.Stale())
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case !synced:
		c.syncedSince = time.Time{}
	case c.syncedSince.IsZero():
		c.syncedSince = time.Now() // monotonic, only used for a duration
	}
}

// PushState implements checker.PushSource from the replicated state.
func (c *Collector) PushState(ctx context.Context, tenantID, monitorID string) (checker.PushState, error) {
	c.mu.Lock()
	since := c.syncedSince
	c.mu.Unlock()
	var out checker.PushState
	if !since.IsZero() {
		out.SyncedFor = time.Since(since)
	}
	pm, err := c.opts.State.GetPushMonitor(ctx, tenantID, monitorID)
	if errors.Is(err, store.ErrNotFound) {
		return out, nil
	}
	if err != nil {
		return checker.PushState{}, err
	}
	if pm.LastMs > 0 {
		out.Last = time.UnixMilli(pm.LastMs)
	}
	out.Down, out.Message = pm.LastDown, pm.LastMessage
	return out, nil
}
