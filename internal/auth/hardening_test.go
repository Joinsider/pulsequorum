// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package auth

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/cluster"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
)

func TestASCIILowerDoesNotFoldUnicodeLookalikes(t *testing.T) {
	if got := asciiLower("Admin"); got != "admin" {
		t.Errorf("asciiLower(Admin) = %q, want admin", got)
	}
	if got := asciiLower("adm\u0130n"); got == "admin" {
		t.Errorf("asciiLower folded Turkish dotted I into ASCII admin: %q", got)
	}
}

func TestLoginRejectsOverlongUsernameWithoutStoringInThrottle(t *testing.T) {
	f := newLocalFixture(t)
	longName := strings.Repeat("a", 200)
	if _, err := f.local.Login(f.ctx, longName, "wrong password", "198.51.100.1"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("overlong username = %v, want ErrInvalidCredentials", err)
	}
	f.local.accounts.mu.Lock()
	nAcc := len(f.local.accounts.entries)
	f.local.accounts.mu.Unlock()
	f.local.accountIPs.mu.Lock()
	nAccIP := len(f.local.accountIPs.entries)
	f.local.accountIPs.mu.Unlock()
	if nAcc != 0 || nAccIP != 0 {
		t.Fatalf("overlong username stored in throttle maps: accounts=%d accountIPs=%d", nAcc, nAccIP)
	}
}

func TestLoginAccountIPSplitLimitsGlobalLockout(t *testing.T) {
	f := newLocalFixture(t)
	f.createUser("alice", string(RolePlatformAdmin), false)
	// Record 9 failed attempts from IP 1 so accountIPs reaches a 16s wait
	// while the global account cap stays capped at 10s.
	for i := range 9 {
		_, err := f.local.Login(f.ctx, "alice", "wrong password", "198.51.100.1")
		if !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("attempt %d err = %v, want ErrInvalidCredentials", i+1, err)
		}
		if i < 8 {
			if wait := f.local.accountIPs.Wait("uip:alice|198.51.100.1", f.now); wait > 0 {
				f.now = f.now.Add(wait + 10*time.Millisecond)
			}
		}
	}
	// After 11s of quiet, the global account soft cap (max 10s) has expired,
	// so the owner on IP 2 can sign in while IP 1 remains locked out (16s wait).
	f.now = f.now.Add(11 * time.Second)
	if _, err := f.local.Login(f.ctx, "alice", "wrong password", "198.51.100.1"); err == nil {
		t.Fatal("IP 1 should still be locked out")
	} else {
		var te *ThrottledError
		if !errors.As(err, &te) {
			t.Fatalf("IP 1 err = %v, want ThrottledError", err)
		}
	}
	if _, err := f.local.Login(f.ctx, "alice", testPassword, "198.51.100.2"); err != nil {
		t.Fatalf("owner on IP 2 blocked by IP 1 failures: %v", err)
	}
}

func TestChangePasswordChecksPolicyFirstAndSetsAuditActor(t *testing.T) {
	f := newLocalFixture(t)
	u := f.createUser("bob", string(RolePlatformAdmin), false)
	p := Principal{UserID: u.ID, Username: u.Username, TenantID: u.TenantID, Roles: []Role{RolePlatformAdmin}}

	// Weak new password fails before checking current password or recording throttle failure.
	if _, err := f.local.ChangePassword(f.ctx, p, "wrong current password", "short"); !errors.Is(err, ErrWeakPassword) {
		t.Fatalf("weak next password = %v, want ErrWeakPassword", err)
	}
	f.local.accounts.mu.Lock()
	_, exists := f.local.accounts.entries["u:"+asciiLower(u.Username)]
	f.local.accounts.mu.Unlock()
	if exists {
		t.Fatal("weak new password touched the account throttle")
	}

	var captured *pb.Actor
	l := f.localWith(nil, hookCluster{next: f.node, hook: func(cmd *pb.Command) (cluster.ApplyResult, error, bool) {
		if cmd.GetPutEntity().GetKind() == pb.EntityKind_ENTITY_KIND_USER {
			captured = cmd.GetActor()
		}
		return cluster.ApplyResult{}, nil, false
	}}, nil)

	tokens, err := l.ChangePassword(f.ctx, p, testPassword, testPasswordNew)
	if err != nil {
		t.Fatalf("ChangePassword: %v", err)
	}
	if captured == nil || captured.GetKind() != pb.Actor_KIND_USER || captured.GetId() != u.ID || captured.GetName() != u.Username {
		t.Fatalf("actor = %v, want USER %s (%s)", captured, u.ID, u.Username)
	}
	if _, err := l.Authenticate(bearerRequest("Bearer " + tokens.AccessToken)); err != nil {
		t.Fatalf("new access token rejected: %v", err)
	}
}

func TestLogoutSyncsWhenSessionMissingOnLaggingVoter(t *testing.T) {
	f := newLocalFixture(t)
	syncErr := errors.New("cannot reach leader")
	l := f.localWith(nil, nil, nil)
	l.opts.SyncRead = func(context.Context) error { return syncErr }
	if err := l.Logout(f.ctx, "unknown-refresh-token"); !errors.Is(err, cluster.ErrNotApplied) {
		t.Fatalf("Logout with failing SyncRead = %v, want ErrNotApplied", err)
	}
	synced := false
	l.opts.SyncRead = func(context.Context) error { synced = true; return nil }
	if err := l.Logout(f.ctx, "unknown-refresh-token"); err != nil || !synced {
		t.Fatalf("Logout with succeeding SyncRead = %v, synced=%v; want nil, true", err, synced)
	}
}
