// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package alert

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/cluster"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/store"
)

func TestRenderTypedPlaceholderObjectKeyDoesNotPanic(t *testing.T) {
	t.Parallel()
	out, err := Render(`{"{{sinceMs}}":"ok","{{flapping}}":1}`, cluster.AlertPayload{SinceMs: 12345, Flapping: true}, nil)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("unmarshal %s: %v", out, err)
	}
	if got["12345"] != "ok" || got["true"] != float64(1) {
		t.Fatalf("rendered = %+v", got)
	}
}

type panicSender struct{}

func (panicSender) Send(context.Context, Target, cluster.AlertPayload) error {
	panic("boom")
}

func TestDispatcherAndLocalRecoverFromSenderPanic(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	clk, key := downAlert(t, f, store.ChannelWebhook, 0)
	d := f.dispatcher(panicSender{}, clk, true, 10)
	if err := d.DeliverDue(f.ctx); err != nil {
		t.Fatalf("DeliverDue: %v", err)
	}
	a, err := f.state.GetAlert(f.ctx, key, testChannelID)
	if err != nil {
		t.Fatalf("GetAlert: %v", err)
	}
	if a.State != store.AlertFailed || a.LastError != "alert delivery panicked" {
		t.Fatalf("alert = %+v, want permanent failure after panic", a)
	}

	var outcome string
	var gotErr error
	ld := NewLocalDispatcher(LocalDispatcherOptions{
		Sender: panicSender{}, Logger: slog.New(slog.DiscardHandler), Now: clk.now,
	})
	ld.Enqueue(LocalDelivery{
		TenantID: "default", ChannelID: "c1", Target: Target{Kind: store.ChannelWebhook},
		Done: func(o string, err error) { outcome, gotErr = o, err },
	})
	ld.deliverDue(context.Background(), clk.now())
	if outcome != LocalOutcomeFailed || gotErr == nil || gotErr.Error() != "alert delivery panicked" {
		t.Fatalf("local panic outcome=(%q, %v)", outcome, gotErr)
	}
}

type slowTenantSender struct {
	blockTenant string
	release     chan struct{}
	mu          sync.Mutex
	sent        []string
}

func (s *slowTenantSender) Send(ctx context.Context, _ Target, p cluster.AlertPayload) error {
	if p.TenantID == s.blockTenant {
		select {
		case <-s.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	s.mu.Lock()
	s.sent = append(s.sent, p.TenantID)
	s.mu.Unlock()
	return nil
}

func TestSlowChannelDoesNotBlockOtherTenants(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	defer close(release)
	sender := &slowTenantSender{blockTenant: "slow", release: release}

	// LocalDispatcher: slow channel runs concurrently without blocking fast tenant on next round.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ld := NewLocalDispatcher(LocalDispatcherOptions{
		Sender: sender, Logger: slog.New(slog.DiscardHandler), Interval: 20 * time.Millisecond,
	})
	go ld.Run(ctx)

	ld.Enqueue(LocalDelivery{TenantID: "slow", ChannelID: "c1", Target: Target{Kind: store.ChannelWebhook}, Payload: cluster.AlertPayload{TenantID: "slow"}})
	time.Sleep(10 * time.Millisecond)
	var fastDone atomic.Bool
	ld.Enqueue(LocalDelivery{
		TenantID: "fast", ChannelID: "c2", Target: Target{Kind: store.ChannelWebhook}, Payload: cluster.AlertPayload{TenantID: "fast"},
		Done: func(string, error) { fastDone.Store(true) },
	})
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !fastDone.Load() {
		time.Sleep(10 * time.Millisecond)
	}
	if !fastDone.Load() {
		t.Fatal("slow channel blocked fast tenant in LocalDispatcher")
	}
	cancel()
}

func TestBlockedChannelDoesNotStarveOtherTenants(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	now := time.Now()
	clk := &clock{t: now}

	// Seed two channels: c-bad (60 pending entries) and c-good (1 pending entry).
	for _, id := range []string{"c-bad", "c-good"} {
		enc, _ := EncryptURL(f.kr, id, "https://hooks.example.com/"+id)
		ch, err := cluster.NewPutChannel("", "default", id, cluster.ChannelDocument{
			Name: id, Kind: store.ChannelWebhook, URLEnc: enc, Events: []string{store.EventDown},
		}, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.node.Apply(f.ctx, ch); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.state.Update(f.ctx, func(tx store.StateTx) error {
		for i := range 60 {
			if err := tx.EnqueueAlert(f.ctx, store.AlertDelivery{
				TenantID: "default", AlertKey: fmt.Sprintf("bad:%03d:DOWN", i), ChannelID: "c-bad",
				Payload: []byte(`{"event":"down"}`), NextAttemptMs: now.UnixMilli() - 1000,
			}); err != nil {
				return err
			}
		}
		return tx.EnqueueAlert(f.ctx, store.AlertDelivery{
			TenantID: "default", AlertKey: "good:001:DOWN", ChannelID: "c-good",
			Payload: []byte(`{"event":"down"}`), NextAttemptMs: now.UnixMilli(),
		})
	}); err != nil {
		t.Fatal(err)
	}

	s := &fakeSender{err: &DeliveryError{RetryAfter: time.Hour, Msg: "webhook answered 429 Too Many Requests"}}
	d := NewDispatcher(DispatcherOptions{
		State: f.state, Cluster: f.node, Keyring: f.kr, Sender: s,
		IsLeader: func() bool { return true }, MaxAttempts: 10, BatchSize: 5,
		Logger: slog.New(slog.DiscardHandler), Now: clk.now, Jitter: func() float64 { return 0.5 },
	})
	// Block c-bad first, then deliver; c-good must still be selected and attempted.
	d.chMu.Lock()
	d.channels[channelKey{tenant: "default", channel: "c-bad"}] = &channelState{tokens: rateBurst, last: now, blockedUntil: now.Add(time.Hour)}
	d.chMu.Unlock()
	if err := d.DeliverDue(f.ctx); err != nil {
		t.Fatalf("DeliverDue: %v", err)
	}
	a, err := f.state.GetAlert(f.ctx, "good:001:DOWN", "c-good")
	if err != nil {
		t.Fatalf("GetAlert c-good: %v", err)
	}
	if a.Attempts != 1 {
		t.Fatalf("c-good attempts = %d, want 1 (blocked c-bad starved c-good)", a.Attempts)
	}
}

type staleDueState struct {
	store.State
	onCall func(call int, due []store.AlertDelivery) []store.AlertDelivery
	calls  atomic.Int32
}

func (s *staleDueState) DueAlertsFair(ctx context.Context, nowMs int64, perChannel, limit int) ([]store.AlertDelivery, error) {
	due, err := s.State.DueAlertsFair(ctx, nowMs, perChannel, limit)
	if err != nil {
		return nil, err
	}
	n := int(s.calls.Add(1))
	if s.onCall != nil {
		return s.onCall(n, due), nil
	}
	return due, nil
}

type hookDeliverer struct {
	send func(ctx context.Context, t Target, p cluster.AlertPayload) error
}

func (h hookDeliverer) Send(ctx context.Context, t Target, p cluster.AlertPayload) error {
	return h.send(ctx, t, p)
}

func TestDispatcherDoesNotRedeliverStaleDueSnapshot(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	clk, key := downAlert(t, f, store.ChannelWebhook, 0)

	var sends atomic.Int32
	inSend := make(chan struct{}, 1)
	releaseSend := make(chan struct{})
	var snapshot []store.AlertDelivery
	secondInQuery := make(chan struct{}, 1)
	releaseSecondQuery := make(chan struct{})

	state := &staleDueState{
		State: f.state,
		onCall: func(call int, due []store.AlertDelivery) []store.AlertDelivery {
			if call == 1 {
				snapshot = append([]store.AlertDelivery(nil), due...)
				return due
			}
			if call == 2 {
				secondInQuery <- struct{}{}
				<-releaseSecondQuery
				return snapshot // stale pre-ack snapshot
			}
			return due
		},
	}

	d := NewDispatcher(DispatcherOptions{
		State: state, Cluster: f.node, Keyring: f.kr,
		Sender: hookDeliverer{send: func(_ context.Context, _ Target, _ cluster.AlertPayload) error {
			if sends.Add(1) == 1 {
				inSend <- struct{}{}
				<-releaseSend
			}
			return nil
		}},
		IsLeader: func() bool { return true }, MaxAttempts: 10,
		Logger: slog.New(slog.DiscardHandler), Now: clk.now, Jitter: func() float64 { return 0.5 },
	})

	// Round 1 starts the worker and blocks inside Send.
	wg1, err := d.dispatchDue(f.ctx)
	if err != nil {
		t.Fatalf("round 1 dispatchDue: %v", err)
	}
	<-inSend

	// Round 2 enters DueAlertsFair while round 1's channel is still busy.
	round2Done := make(chan error, 1)
	go func() {
		wg2, err := d.dispatchDue(f.ctx)
		if wg2 != nil {
			wg2.Wait()
		}
		round2Done <- err
	}()
	<-secondInQuery

	// Finish round 1 (acks entry and clears busy[k]) before round 2 returns its stale snapshot.
	close(releaseSend)
	wg1.Wait()
	a, err := f.state.GetAlert(f.ctx, key, testChannelID)
	if err != nil || a.State != store.AlertDelivered {
		t.Fatalf("alert after round 1 = %+v, %v; want delivered", a, err)
	}

	close(releaseSecondQuery)
	if err := <-round2Done; err != nil {
		t.Fatalf("round 2 dispatchDue: %v", err)
	}
	if got := sends.Load(); got != 1 {
		t.Fatalf("sends = %d, want 1 (stale DueAlertsFair snapshot redelivered alert)", got)
	}
}

func TestRateLimitedAndBundledChannelsDoNotStarveOtherTenants(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	now := time.Now()
	clk := &clock{t: now}

	for _, id := range []string{"c-rl", "c-bundle", "c-good"} {
		enc, _ := EncryptURL(f.kr, id, "https://hooks.example.com/"+id)
		ch, err := cluster.NewPutChannel("", "default", id, cluster.ChannelDocument{
			Name: id, Kind: store.ChannelWebhook, URLEnc: enc, Events: []string{store.EventDown},
		}, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.node.Apply(f.ctx, ch); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.state.Update(f.ctx, func(tx store.StateTx) error {
		for i := range 20 {
			if err := tx.EnqueueAlert(f.ctx, store.AlertDelivery{
				TenantID: "default", AlertKey: fmt.Sprintf("rl:%02d:DOWN", i), ChannelID: "c-rl",
				Payload: []byte(`{"event":"down"}`), NextAttemptMs: now.UnixMilli() - 2000,
			}); err != nil {
				return err
			}
			if err := tx.EnqueueAlert(f.ctx, store.AlertDelivery{
				TenantID: "default", AlertKey: fmt.Sprintf("bun:%02d:DOWN", i), ChannelID: "c-bundle",
				Payload: []byte(`{"event":"down"}`), NextAttemptMs: now.UnixMilli() - 1500,
			}); err != nil {
				return err
			}
		}
		return tx.EnqueueAlert(f.ctx, store.AlertDelivery{
			TenantID: "default", AlertKey: "good:held:DOWN", ChannelID: "c-good",
			Payload: []byte(`{"event":"down"}`), NextAttemptMs: now.UnixMilli(),
		})
	}); err != nil {
		t.Fatal(err)
	}

	d := NewDispatcher(DispatcherOptions{
		State: f.state, Cluster: f.node, Keyring: f.kr, Sender: &fakeSender{},
		IsLeader: func() bool { return true }, MaxAttempts: 10, BatchSize: 2,
		Logger: slog.New(slog.DiscardHandler), Now: clk.now, Jitter: func() float64 { return 0.5 },
	})
	d.isLeader() // mark leadership active before seeding in-memory channel state
	d.chMu.Lock()
	d.channels[channelKey{tenant: "default", channel: "c-rl"}] = &channelState{tokens: 0, last: now}
	d.channels[channelKey{tenant: "default", channel: "c-bundle"}] = &channelState{tokens: rateBurst, last: now, windowEnd: now.Add(time.Minute)}
	d.chMu.Unlock()
	if err := d.DeliverDue(f.ctx); err != nil {
		t.Fatalf("DeliverDue: %v", err)
	}
	a, err := f.state.GetAlert(f.ctx, "good:held:DOWN", "c-good")
	if err != nil || a.State != store.AlertDelivered {
		t.Fatalf("c-good alert = %+v, err=%v; want delivered despite rate-limited/bundled channels", a, err)
	}
}

func TestSingleTenantFourSlowChannelsReserveSlotForOtherTenant(t *testing.T) {
	t.Parallel()

	t.Run("LocalDispatcher", func(t *testing.T) {
		t.Parallel()
		release := make(chan struct{})
		released := false
		defer func() {
			if !released {
				close(release)
			}
		}()
		sender := &slowTenantSender{blockTenant: "slow", release: release}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		ld := NewLocalDispatcher(LocalDispatcherOptions{
			Sender: sender, Logger: slog.New(slog.DiscardHandler), Interval: 10 * time.Millisecond,
		})
		go ld.Run(ctx)
		for i := range 4 {
			ld.Enqueue(LocalDelivery{
				TenantID: "slow", ChannelID: fmt.Sprintf("s-%d", i),
				Target: Target{Kind: store.ChannelWebhook}, Payload: cluster.AlertPayload{TenantID: "slow"},
			})
		}
		time.Sleep(40 * time.Millisecond)
		var fastDone atomic.Bool
		ld.Enqueue(LocalDelivery{
			TenantID: "fast", ChannelID: "f-1",
			Target: Target{Kind: store.ChannelWebhook}, Payload: cluster.AlertPayload{TenantID: "fast"},
			Done: func(string, error) { fastDone.Store(true) },
		})
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) && !fastDone.Load() {
			time.Sleep(10 * time.Millisecond)
		}
		if !fastDone.Load() {
			t.Fatal("4 slow channels of one tenant starved arriving tenant in LocalDispatcher")
		}
	})

	t.Run("Dispatcher", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		now := time.Now()
		clk := &clock{t: now}
		// Seed tenant-fast and 4 channels on default plus 1 channel on tenant-fast.
		if _, err := f.node.Apply(f.ctx, mustPutTenantCmd(t, "tenant-fast")); err != nil {
			t.Fatal(err)
		}
		for i := range 4 {
			id := fmt.Sprintf("slow-%d", i)
			enc, _ := EncryptURL(f.kr, id, "https://hooks.example.com/"+id)
			cmd, err := cluster.NewPutChannel("", "default", id, cluster.ChannelDocument{
				Name: id, Kind: store.ChannelWebhook, URLEnc: enc, Events: []string{store.EventDown},
			}, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.node.Apply(f.ctx, cmd); err != nil {
				t.Fatal(err)
			}
		}
		encFast, _ := EncryptURL(f.kr, "fast-1", "https://hooks.example.com/fast-1")
		cmdFast, err := cluster.NewPutChannel("", "tenant-fast", "fast-1", cluster.ChannelDocument{
			Name: "fast-1", Kind: store.ChannelWebhook, URLEnc: encFast, Events: []string{store.EventDown},
		}, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.node.Apply(f.ctx, cmdFast); err != nil {
			t.Fatal(err)
		}
		if err := f.state.Update(f.ctx, func(tx store.StateTx) error {
			for i := range 4 {
				if err := tx.EnqueueAlert(f.ctx, store.AlertDelivery{
					TenantID: "default", AlertKey: fmt.Sprintf("slow:%d:DOWN", i), ChannelID: fmt.Sprintf("slow-%d", i),
					Payload: []byte(`{"event":"down"}`), NextAttemptMs: now.UnixMilli(),
				}); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		release := make(chan struct{})
		released := false
		defer func() {
			if !released {
				close(release)
			}
		}()
		d := NewDispatcher(DispatcherOptions{
			State: f.state, Cluster: f.node, Keyring: f.kr,
			Sender:   &slowTenantSender{blockTenant: "default", release: release},
			IsLeader: func() bool { return true }, MaxAttempts: 10, Concurrency: 4,
			Logger: slog.New(slog.DiscardHandler), Now: clk.now, Jitter: func() float64 { return 0.5 },
		})
		wgSlow, err := d.dispatchDue(f.ctx)
		if err != nil {
			t.Fatalf("round 1 dispatchDue: %v", err)
		}
		if err := f.state.Update(f.ctx, func(tx store.StateTx) error {
			return tx.EnqueueAlert(f.ctx, store.AlertDelivery{
				TenantID: "tenant-fast", AlertKey: "fast:1:DOWN", ChannelID: "fast-1",
				Payload: []byte(`{"event":"down"}`), NextAttemptMs: now.UnixMilli(),
			})
		}); err != nil {
			t.Fatal(err)
		}
		wgFast, err := d.dispatchDue(f.ctx)
		if err != nil {
			t.Fatalf("round 2 dispatchDue: %v", err)
		}
		wgFast.Wait()
		a, err := f.state.GetAlert(f.ctx, "fast:1:DOWN", "fast-1")
		if err != nil || a.State != store.AlertDelivered {
			t.Fatalf("tenant-fast alert = %+v, err=%v; want delivered while default holds slow slots", a, err)
		}
		released = true
		close(release)
		wgSlow.Wait()
	})
}

func mustPutTenantCmd(t *testing.T, id string) *pb.Command {
	t.Helper()
	cmd, err := cluster.NewPutTenant("", id, cluster.TenantDocument{Name: id})
	if err != nil {
		t.Fatal(err)
	}
	return cmd
}
