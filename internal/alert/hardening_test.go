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
	"github.com/joinsider/pulsequorum/internal/store"
)

func TestRenderTypedPlaceholderObjectKeyDoesNotPanic(t *testing.T) {
	t.Parallel()
	out, err := Render(`{"{{sinceMs}}":"ok","{{flapping}}":1}`, cluster.AlertPayload{SinceMs: 12345, Flapping: true})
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

func (s *slowTenantSender) Send(ctx context.Context, t Target, p cluster.AlertPayload) error {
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

func (s *slowTenantSender) count(tenant string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, x := range s.sent {
		if x == tenant {
			n++
		}
	}
	return n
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
