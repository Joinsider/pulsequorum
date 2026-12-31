// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package push

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/joinsider/pulsequorum/internal/cluster"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/store"
)

// fakeCluster records every RecordPushes command. hook decides the outcome of
// call n (0-based); nil stores everything.
type fakeCluster struct {
	mu     sync.Mutex
	leader bool
	calls  [][]store.Push
	hook   func(ctx context.Context, call int) (cluster.ApplyResult, error)
}

func (f *fakeCluster) Apply(ctx context.Context, cmd *pb.Command) (cluster.ApplyResult, error) {
	var pushes []store.Push
	for _, p := range cmd.GetRecordPushes().GetPushes() {
		pushes = append(pushes, store.Push{TenantID: p.GetTenantId(), MonitorID: p.GetMonitorId(),
			ReceivedMs: p.GetReceivedMs(), Down: p.GetDown(), Message: p.GetMessage(), TokenHash: p.GetTokenHash()})
	}
	f.mu.Lock()
	call := len(f.calls)
	f.calls = append(f.calls, pushes)
	hook := f.hook
	f.mu.Unlock()
	if hook != nil {
		return hook(ctx, call)
	}
	return cluster.ApplyResult{}, nil
}

func (f *fakeCluster) Leader() (address, id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.leader {
		return "10.0.0.2:9443", "node-2"
	}
	return "", ""
}

// batches returns the pushes of every command so far.
func (f *fakeCluster) batches() [][]store.Push {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([][]store.Push(nil), f.calls...)
}

// fakeState answers GetPushMonitor only; PushState needs no other read.
type fakeState struct {
	store.State
	pm  store.PushMonitor
	err error
}

func (f fakeState) GetPushMonitor(context.Context, string, string) (store.PushMonitor, error) {
	return f.pm, f.err
}

// levelState answers CommandLevel; failures is the number of failed reads first.
type levelState struct {
	store.State
	level    uint32
	failures atomic.Int32
}

func (l *levelState) CommandLevel(context.Context) (uint32, error) {
	if l.failures.Add(-1) >= 0 {
		return 0, errors.New("state read failed")
	}
	return l.level, nil
}

// startCollector runs a collector that flushes every few milliseconds. The
// returned stop ends Run and waits for it.
func startCollector(cl *fakeCluster) (*Collector, func()) {
	return startCollectorWith(cl, &levelState{level: cluster.HardeningCommandLevel})
}

func startCollectorWith(cl *fakeCluster, state store.State) (*Collector, func()) {
	c := New(Options{Cluster: cl, State: state, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), FlushInterval: 2 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		c.Run(ctx)
		close(done)
	}()
	return c, func() {
		cancel()
		<-done
	}
}

// acceptAsync calls Accept in its own goroutine and returns its result.
func acceptAsync(c *Collector, p store.Push) <-chan bool {
	out := make(chan bool, 1)
	go func() { out <- c.Accept(context.Background(), p) }()
	return out
}

// pending returns the number of monitors waiting for the cluster.
func pending(c *Collector) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.pending)
}

func pushAt(monitorID string, receivedMs int64) store.Push {
	return store.Push{TenantID: "t1", MonitorID: monitorID, ReceivedMs: receivedMs}
}

// TestAcceptReturnsTrueAfterFlush covers the success path: the push is stored
// in one command and Accept reports it.
func TestAcceptReturnsTrueAfterFlush(t *testing.T) {
	t.Parallel()
	cl := &fakeCluster{}
	c, stop := startCollector(cl)
	defer stop()

	if !c.Accept(context.Background(), pushAt("m1", 1000)) {
		t.Fatal("Accept = false after a successful flush")
	}
	batches := cl.batches()
	if len(batches) != 1 || len(batches[0]) != 1 || batches[0][0] != pushAt("m1", 1000) {
		t.Errorf("commands = %+v, want one command with the push", batches)
	}
}

// TestConcurrentPushesOfOneMonitorCoalesce holds the first command open, so
// that four pushes of one monitor queue up behind it. They become one entry
// with the newest time, and all four callers return once it is stored.
func TestConcurrentPushesOfOneMonitorCoalesce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		cl := &fakeCluster{hook: func(_ context.Context, call int) (cluster.ApplyResult, error) {
			if call == 0 {
				<-release
			}
			return cluster.ApplyResult{}, nil
		}}
		c, stop := startCollector(cl)
		defer stop()

		first := acceptAsync(c, pushAt("m1", 1000))
		synctest.Wait() // the first command is in flight
		var rest []<-chan bool
		for _, ts := range []int64{5000, 3000, 4000} {
			rest = append(rest, acceptAsync(c, pushAt("m1", ts)))
		}
		synctest.Wait() // all three are queued and blocked

		c.mu.Lock()
		e := c.pending[key{"t1", "m1"}]
		c.mu.Unlock()
		if n := pending(c); n != 1 || e == nil || e.push.ReceivedMs != 5000 {
			t.Fatalf("pending = %d entries, newest %v; want one entry at 5000", n, e)
		}

		close(release)
		if !<-first {
			t.Error("first Accept = false")
		}
		for i, ch := range rest {
			if !<-ch {
				t.Errorf("concurrent Accept %d = false", i)
			}
		}
		batches := cl.batches()
		if len(batches) != 2 || len(batches[1]) != 1 || batches[1][0].ReceivedMs != 5000 {
			t.Errorf("commands = %+v, want the second one with the single push at 5000", batches)
		}
	})
}

// TestFailedFlushRetriesOnNextFlush checks that a failed command returns false
// to its caller, and that the push is stored by the next command.
func TestFailedFlushRetriesOnNextFlush(t *testing.T) {
	t.Parallel()
	retried := make(chan struct{}, 1)
	cl := &fakeCluster{hook: func(_ context.Context, call int) (cluster.ApplyResult, error) {
		if call == 0 {
			return cluster.ApplyResult{}, errors.New("no quorum")
		}
		retried <- struct{}{}
		return cluster.ApplyResult{}, nil
	}}
	c, stop := startCollector(cl)
	defer stop()

	if c.Accept(context.Background(), pushAt("m1", 1000)) {
		t.Fatal("Accept = true after a failed command")
	}
	<-retried
	batches := cl.batches()
	if len(batches) != 2 || len(batches[1]) != 1 || batches[1][0] != pushAt("m1", 1000) {
		t.Errorf("commands = %+v, want the push again in the second one", batches)
	}
	if n := pending(c); n != 0 {
		t.Errorf("pending = %d after the retry, want 0", n)
	}
}

// TestNewerPushDuringFailedFlushWins checks that a push which arrives while a
// command is failing is not replaced by the older requeued push.
func TestNewerPushDuringFailedFlushWins(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		cl := &fakeCluster{hook: func(_ context.Context, call int) (cluster.ApplyResult, error) {
			if call == 0 {
				<-release
				return cluster.ApplyResult{}, errors.New("no quorum")
			}
			return cluster.ApplyResult{}, nil
		}}
		c, stop := startCollector(cl)
		defer stop()

		older := acceptAsync(c, pushAt("m1", 1000))
		synctest.Wait()
		newer := acceptAsync(c, pushAt("m1", 3000))
		synctest.Wait()

		close(release)
		if <-older {
			t.Error("older Accept = true although its command failed")
		}
		if !<-newer {
			t.Error("newer Accept = false")
		}
		batches := cl.batches()
		if len(batches) != 2 || len(batches[1]) != 1 || batches[1][0].ReceivedMs != 3000 {
			t.Errorf("commands = %+v, want the second one with the push at 3000", batches)
		}
	})
}

// TestCommandErrorDropsPush checks that a command the FSM rejects is not
// retried, whether the rejection comes as the error or in the result.
func TestCommandErrorDropsPush(t *testing.T) {
	t.Parallel()
	rejected := &cluster.CommandError{Code: cluster.CodeInvalid, Message: "bad push"}
	tests := []struct {
		name string
		hook func(ctx context.Context, call int) (cluster.ApplyResult, error)
	}{
		{"returned as error", func(context.Context, int) (cluster.ApplyResult, error) {
			return cluster.ApplyResult{}, rejected
		}},
		{"in the result", func(context.Context, int) (cluster.ApplyResult, error) {
			return cluster.ApplyResult{Err: rejected}, nil
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				cl := &fakeCluster{hook: tt.hook}
				c, stop := startCollector(cl)
				defer stop()

				if c.Accept(context.Background(), pushAt("m1", 1000)) {
					t.Fatal("Accept = true after a rejected command")
				}
				// Virtual time: a retry, if there was one, would fire within this.
				time.Sleep(time.Minute)
				if n := len(cl.batches()); n != 1 {
					t.Errorf("commands = %d, want 1: a rejected push is not retried", n)
				}
				if n := pending(c); n != 0 {
					t.Errorf("pending = %d, want 0", n)
				}
			})
		})
	}
}

// TestLargeQueueIsSplitIntoCommands checks the bound of one command: 1200
// monitors need at least three commands and none has more than 500 pushes.
func TestLargeQueueIsSplitIntoCommands(t *testing.T) {
	t.Parallel()
	const monitors = 1200
	cl := &fakeCluster{}
	c, stop := startCollector(cl)
	defer stop()

	var wg sync.WaitGroup
	results := make(chan bool, monitors)
	for i := range monitors {
		wg.Go(func() {
			results <- c.Accept(context.Background(), pushAt(fmt.Sprintf("m%04d", i), 1000))
		})
	}
	wg.Wait()
	close(results)
	for ok := range results {
		if !ok {
			t.Fatal("Accept = false")
		}
	}

	seen := map[string]bool{}
	batches := cl.batches()
	if len(batches) < 3 {
		t.Errorf("commands = %d, want at least 3", len(batches))
	}
	for i, b := range batches {
		if len(b) > cluster.MaxPushesPerCommand {
			t.Errorf("command %d has %d pushes, more than %d", i, len(b), cluster.MaxPushesPerCommand)
		}
		for _, p := range b {
			seen[p.MonitorID] = true
		}
	}
	if len(seen) != monitors {
		t.Errorf("monitors stored = %d, want %d", len(seen), monitors)
	}
}

// TestAcceptReturnsWhenContextEnds checks that a caller does not wait for a
// command that is still in flight once its own context is done.
func TestAcceptReturnsWhenContextEnds(t *testing.T) {
	t.Parallel()
	cl := &fakeCluster{hook: func(ctx context.Context, _ int) (cluster.ApplyResult, error) {
		<-ctx.Done() // the command hangs until the collector stops
		return cluster.ApplyResult{}, ctx.Err()
	}}
	c, stop := startCollector(cl)
	defer stop()

	ctx, cancel := context.WithCancel(context.Background())
	res := make(chan bool, 1)
	go func() { res <- c.Accept(ctx, pushAt("m1", 1000)) }()
	cancel()
	if <-res {
		t.Error("Accept = true although its context ended before the command")
	}
}

// TestPushState covers what a voter reports about the contact with the
// leader: SyncedFor is 0 without a leader and while Stale says so; otherwise it
// counts from the first contact.
func TestPushState(t *testing.T) {
	t.Parallel()
	pm := store.PushMonitor{LastMs: 5000, LastDown: true, LastMessage: "disk full"}
	tests := []struct {
		name   string
		leader bool
		stale  bool
		synced bool
	}{
		{"without a leader", false, false, false},
		{"with a leader but stale", true, true, false},
		{"with a leader and fresh", true, false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				cl := &fakeCluster{leader: tt.leader}
				c := New(Options{Cluster: cl, State: fakeState{pm: pm}, Stale: func() bool { return tt.stale }})
				c.updateSync()
				time.Sleep(time.Second) // virtual time: SyncedFor counts from the first contact
				c.updateSync()

				got, err := c.PushState(context.Background(), "t1", "m1")
				if err != nil {
					t.Fatal(err)
				}
				if tt.synced && got.SyncedFor < time.Second {
					t.Errorf("SyncedFor = %v, want at least 1s", got.SyncedFor)
				}
				if !tt.synced && got.SyncedFor != 0 {
					t.Errorf("SyncedFor = %v, want 0", got.SyncedFor)
				}
				if got.Last != time.UnixMilli(5000) || !got.Down || got.Message != "disk full" {
					t.Errorf("state = %+v, want the stored push", got)
				}
			})
		})
	}
}

// TestPushStateWithoutPushMonitor checks that a monitor without push state
// reads as no push yet, and that a failing read is an error.
func TestPushStateWithoutPushMonitor(t *testing.T) {
	t.Parallel()
	c := New(Options{Cluster: &fakeCluster{}, State: fakeState{err: store.ErrNotFound}})
	got, err := c.PushState(context.Background(), "t1", "m1")
	if err != nil || !got.Last.IsZero() {
		t.Errorf("PushState = %+v, %v; want no push and no error", got, err)
	}

	boom := errors.New("disk I/O")
	c = New(Options{Cluster: &fakeCluster{}, State: fakeState{err: boom}})
	if _, err := c.PushState(context.Background(), "t1", "m1"); !errors.Is(err, boom) {
		t.Errorf("PushState error = %v, want %v", err, boom)
	}
}

// TestFlushPinsTheTokenFromLevel17 covers audit #118: from the level on, a push
// names the token it arrived with. Below it, older voters would not know the field.
func TestFlushPinsTheTokenFromLevel17(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		level    uint32
		failures int32
		want     string
	}{
		{"below the level", cluster.HardeningCommandLevel - 1, 0, ""},
		{"at the level", cluster.HardeningCommandLevel, 0, "hash-1"},
		{"never without the pin after a failed level read", cluster.HardeningCommandLevel, 1, "hash-1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cl := &fakeCluster{leader: true}
			st := &levelState{level: tt.level}
			st.failures.Store(tt.failures)
			c, stop := startCollectorWith(cl, st)
			defer stop()
			p := pushAt("m1", 1000)
			p.TokenHash = "hash-1"
			if stored := <-acceptAsync(c, p); stored != (tt.failures == 0) {
				t.Errorf("Accept = %v with %d failed reads", stored, tt.failures)
			}
			deadline := time.Now().Add(5 * time.Second)
			for len(cl.batches()) == 0 && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
			got := cl.batches()
			if len(got) != 1 || len(got[0]) != 1 || got[0][0].TokenHash != tt.want {
				t.Fatalf("batches = %+v, want one push with token hash %q", got, tt.want)
			}
		})
	}
}
