// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package auth

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/cluster"
)

func authRequest(token string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/api/v1/monitors", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	return r
}

// TestRotateSigningKeysImmediately verifies audit #10: rotating after voter
// removal revokes both the active key and any key still inside the normal
// retirement overlap, issues a fresh working key, and evicts revoked keys from
// followers promptly via ReloadKeys and RunKeyMaintenance change signals.
func TestRotateSigningKeysImmediately(t *testing.T) {
	f := newLocalFixture(t)
	admin := f.createUser("alice", string(RolePlatformAdmin), false)

	// Mint token with initial key K0.
	tok0, err := f.local.Login(f.ctx, admin.Username, testPassword, testIP)
	if err != nil {
		t.Fatal(err)
	}
	stored0, err := f.state.ListSigningKeys(f.ctx)
	if err != nil || len(stored0) != 1 {
		t.Fatalf("stored keys = %d, err = %v", len(stored0), err)
	}
	k0 := stored0[0]

	// Normally retire K0 inside the 24h15m overlap (using the exact "retire:<kid>"
	// request ID that EnsureSigningKey uses) and create active key K1.
	f.now = f.now.Add(time.Minute)
	var followerNowMs atomic.Int64
	followerNowMs.Store(f.now.UnixMilli())
	retireCmd, err := cluster.NewPutSigningKey("retire:"+k0.KID, k0.KID, cluster.SigningKeyDocument{
		Alg: k0.Alg, PublicKey: k0.PublicKey, PrivateKeyEnc: k0.PrivateKeyEnc, RetiredMs: f.now.UnixMilli(),
	})
	if err != nil {
		t.Fatal(err)
	}
	f.apply(retireCmd)
	if err := f.local.EnsureSigningKey(f.ctx); err != nil {
		t.Fatal(err)
	}
	tok1, err := f.local.Login(f.ctx, admin.Username, testPassword, testIP)
	if err != nil {
		t.Fatal(err)
	}
	// Both K0 (overlap) and K1 (active) are currently valid and non-expired.
	if _, err := f.local.Authenticate(authRequest(tok0.AccessToken)); err != nil {
		t.Fatalf("tok0 rejected before immediate rotation: %v", err)
	}
	if _, err := f.local.Authenticate(authRequest(tok1.AccessToken)); err != nil {
		t.Fatalf("tok1 rejected before immediate rotation: %v", err)
	}

	// Simulate a follower voter that has cached K0 and K1 and listens on FSM change signals.
	changes := make(chan struct{}, 1)
	follower := NewLocal(LocalOptions{
		State: f.state, Cluster: f.node, Keyring: f.local.opts.Keyring,
		Logger: slog.New(slog.DiscardHandler), Now: func() time.Time { return time.UnixMilli(followerNowMs.Load()) },
	})
	follower.SetChangeSource(func() (<-chan struct{}, func()) { return changes, func() {} })
	if err := follower.ReloadKeys(f.ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := follower.Authenticate(authRequest(tok1.AccessToken)); err != nil {
		t.Fatalf("follower rejected tok1 before rotation: %v", err)
	}
	maintCtx, cancelMaint := context.WithCancel(f.ctx)
	defer cancelMaint()
	go follower.RunKeyMaintenance(maintCtx, func() bool { return false }, time.Hour)

	// Immediately rotate keys (simulating voter removal).
	if err := f.local.RotateSigningKeysImmediately(f.ctx); err != nil {
		t.Fatalf("RotateSigningKeysImmediately: %v", err)
	}

	// Both K0 (previously retired with "retire:<kid>") and K1 (active) must now be rejected.
	if _, err := f.local.Authenticate(authRequest(tok0.AccessToken)); err == nil {
		t.Fatal("tok0 (overlap-window key) was still accepted after immediate rotation")
	}
	if _, err := f.local.Authenticate(authRequest(tok1.AccessToken)); err == nil {
		t.Fatal("tok1 (former active key) was still accepted after immediate rotation")
	}

	// Fresh token signed with K2 works.
	tok2, err := f.local.Login(f.ctx, admin.Username, testPassword, testIP)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.local.Authenticate(authRequest(tok2.AccessToken)); err != nil {
		t.Fatalf("tok2 rejected after immediate rotation: %v", err)
	}

	// Signal follower and verify cached K1/K0 are evicted automatically by RunKeyMaintenance.
	changes <- struct{}{}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		_, err0 := follower.Authenticate(authRequest(tok0.AccessToken))
		_, err1 := follower.Authenticate(authRequest(tok1.AccessToken))
		_, err2 := follower.Authenticate(authRequest(tok2.AccessToken))
		if err0 != nil && err1 != nil && err2 == nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("follower did not evict revoked signing keys and load K2 after change signal")
}
