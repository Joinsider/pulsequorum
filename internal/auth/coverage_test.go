// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package auth

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/cluster"
	"github.com/joinsider/pulsequorum/internal/store"
)

func TestThrottleCoverageBranches(t *testing.T) {
	t.Parallel()
	now := time.Unix(1000, 0)

	// Free <= 0 returns Base immediately.
	zero := &Throttle{Free: 0, Base: time.Second, Max: time.Minute, Limit: 4}
	if wait := zero.Reserve("k", now); wait != time.Second {
		t.Fatalf("Free<=0 wait = %v", wait)
	}

	// Eviction on Reserve when Limit reached.
	ev := &Throttle{Free: 2, Base: time.Second, Max: 10 * time.Second, Limit: 2}
	if ev.Reserve("k1", now) != 0 {
		t.Fatal("k1 reserve")
	}
	ev.FailReserved("k1", now)
	if ev.Reserve("k2", now.Add(time.Second)) != 0 {
		t.Fatal("k2 reserve")
	}
	if ev.Reserve("k3", now.Add(2*time.Second)) != 0 {
		t.Fatal("k3 reserve should evict")
	}

	// Reset after Max when idle, and blocking while inFlight > 0 at Free.
	tr := &Throttle{Free: 1, Base: time.Second, Max: 10 * time.Second, Limit: 4}
	if tr.Reserve("u", now) != 0 {
		t.Fatal("first reserve")
	}
	// Second concurrent attempt while inFlight == 1 and failures+inFlight >= Free.
	if wait := tr.Reserve("u", now); wait != time.Second {
		t.Fatalf("in-flight block wait = %v", wait)
	}
	tr.FailReserved("u", now)
	// After backoff + Max, entry resets cleanly.
	later := now.Add(12 * time.Second)
	if wait := tr.Reserve("u", later); wait != 0 {
		t.Fatalf("after Max reset wait = %v", wait)
	}
	// CancelReserved on missing key is a no-op; SucceedReserved on missing key is a no-op.
	tr.CancelReserved("missing")
	tr.SucceedReserved("missing")
}

func TestPasswordAndTicketCoverageBranches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// Saturate argon2Sem to test ErrPasswordBusy and context cancellation.
	filled := make([]chan struct{}, cap(argon2Sem))
	for range filled {
		argon2Sem <- struct{}{}
	}
	t.Cleanup(func() {
		for range filled {
			<-argon2Sem
		}
	})
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := acquireArgon2(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if _, err := HashPasswordContext(canceled, "pw"); !errors.Is(err, context.Canceled) {
		t.Fatalf("HashPasswordContext canceled = %v", err)
	}
	if _, _, err := VerifyPasswordContext(canceled, "pw", "hash"); !errors.Is(err, context.Canceled) {
		t.Fatalf("VerifyPasswordContext canceled = %v", err)
	}
	if err := DummyVerifyContext(canceled, "pw"); !errors.Is(err, context.Canceled) {
		t.Fatalf("DummyVerifyContext canceled = %v", err)
	}

	// Ticket per-principal default limit and expired ticket cleanup.
	now := time.Unix(2000, 0)
	tk := NewTickets()
	tk.Limit = 100
	tk.TTL = time.Minute
	tk.PerPrincipalLimit = 0 // uses DefaultPerPrincipalTickets
	p := Principal{TenantID: "t1", UserID: "u1"}
	for range DefaultPerPrincipalTickets + 2 {
		if _, _, err := tk.Issue(p, now); err != nil {
			t.Fatalf("Issue: %v", err)
		}
	}
	// Expire all entries and issue again to exercise expired cleanup branch.
	now = now.Add(2 * time.Minute)
	if _, _, err := tk.Issue(p, now); err != nil {
		t.Fatalf("Issue after expiry: %v", err)
	}
}

func TestLocalAuthHelperCoverageBranches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	kr := testKeyring(t)
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	enc, err := kr.Encrypt(priv, privateKeyAAD("k1"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	// RotateSigningKeysCommands skips already-expired retired keys and keeps active/overlap.
	stored := []store.SigningKey{
		{KID: "active", Alg: algEdDSA, PublicKey: pub, PrivateKeyEnc: enc, CreatedMs: now.UnixMilli()},
		{KID: "overlap", Alg: algEdDSA, PublicKey: pub, PrivateKeyEnc: enc, RetiredMs: now.Add(-time.Minute).UnixMilli()},
		{KID: "expired", Alg: algEdDSA, PublicKey: pub, PrivateKeyEnc: enc, RetiredMs: now.Add(-keyOverlap - time.Hour).UnixMilli()},
	}
	kid, cmds, err := RotateSigningKeysCommands(kr, stored, cluster.CommandVersion, now)
	if err != nil || kid == "" || len(cmds) != 3 {
		t.Fatalf("RotateSigningKeysCommands = %q %d %v", kid, len(cmds), err)
	}

	// checkTenant branches: system tenant, missing tenant, suspended tenant.
	l := NewLocal(LocalOptions{
		State:   covAuthState{err: store.ErrNotFound},
		Keyring: kr,
		Logger:  slog.New(slog.DiscardHandler),
		Now:     func() time.Time { return now },
	})
	if err := l.checkTenant(ctx, store.SystemTenantID); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("system tenant = %v", err)
	}
	if err := l.checkTenant(ctx, "missing"); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("missing tenant = %v", err)
	}
	l.opts.State = covAuthState{tenant: store.Tenant{ID: "t1", Suspended: true}}
	if err := l.checkTenant(ctx, "t1"); !errors.Is(err, ErrTenantSuspended) {
		t.Fatalf("suspended tenant = %v", err)
	}

	// Login with empty username and overlong password.
	if _, err := l.Login(ctx, "", "pw", "127.0.0.1"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("empty username = %v", err)
	}
	if _, err := l.Login(ctx, "alice", strings.Repeat("a", MaxPasswordLen+5), "127.0.0.1"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("overlong password = %v", err)
	}

	// keyMaintenanceWait & waitKeyMaintenance branches.
	if wait := l.keyMaintenanceWait(func() bool { return false }, false, time.Hour); wait > reloadMinInterval {
		t.Fatalf("follower wait = %v", wait)
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if l.waitKeyMaintenance(cctx, time.Minute, time.Millisecond, nil) {
		t.Fatal("expected false on canceled ctx")
	}
	changes := make(chan struct{}, 1)
	changes <- struct{}{}
	l.opts.State = covAuthState{err: errors.New("reload fail")}
	if !l.waitKeyMaintenance(ctx, time.Minute, time.Millisecond, changes) {
		t.Fatal("expected true after change reload")
	}

	// loadSigningKey: wrong size, decrypt error, retired overlap kept & expired skipped.
	badSizeEnc, err := kr.Encrypt([]byte("short"), privateKeyAAD("bad-size"))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := l.loadSigningKey(ctx, store.SigningKey{KID: "bad-size", PrivateKeyEnc: badSizeEnc}, now, nil); err == nil {
		t.Fatal("expected wrong key size error")
	}
	if _, _, err := l.loadSigningKey(ctx, store.SigningKey{KID: "bad-dec", PrivateKeyEnc: "not-cipher"}, now, nil); err == nil {
		t.Fatal("expected decrypt error")
	}
	if _, keep, err := l.loadSigningKey(ctx, store.SigningKey{KID: "old", RetiredMs: now.Add(-keyOverlap - time.Hour).UnixMilli()}, now, nil); err != nil || keep {
		t.Fatalf("expired key should be dropped: %v %v", keep, err)
	}
	if _, keep, err := l.loadSigningKey(ctx, store.SigningKey{KID: "ov", RetiredMs: now.Add(-time.Minute).UnixMilli()}, now, nil); err != nil || !keep {
		t.Fatalf("overlap key should be kept: %v %v", keep, err)
	}
	// RotateSigningKeysImmediately surfaces state error.
	if err := l.RotateSigningKeysImmediately(ctx); err == nil {
		t.Fatal("expected ListSigningKeys error")
	}

	// Authenticate missing header and invalid token.
	if _, err := l.Authenticate(httptest.NewRequest(http.MethodGet, "/", nil)); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("missing bearer = %v", err)
	}
	reqBad := httptest.NewRequest(http.MethodGet, "/", nil)
	reqBad.Header.Set("Authorization", "Bearer not-a-jwt")
	if _, err := l.Authenticate(reqBad); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("bad bearer = %v", err)
	}

	// Login throttling branches for accountIPs, accounts, and ips.
	for range 10 {
		l.accountIPs.Fail("uip:alice|127.0.0.1", now)
	}
	var throttled *ThrottledError
	if _, err := l.Login(ctx, "alice", "pw", "127.0.0.1"); !errors.As(err, &throttled) {
		t.Fatalf("expected accountIP throttled error, got %v", err)
	}
	l.accountIPs.Succeed("uip:alice|127.0.0.1")
	for range 10 {
		l.accounts.Fail("u:alice", now)
	}
	if _, err := l.Login(ctx, "alice", "pw", "127.0.0.1"); !errors.As(err, &throttled) {
		t.Fatalf("expected account throttled error, got %v", err)
	}
	l.accounts.Succeed("u:alice")
	for range 50 {
		l.ips.Fail("ip:127.0.0.1", now)
	}
	if _, err := l.Login(ctx, "alice", "pw", "127.0.0.1"); !errors.As(err, &throttled) {
		t.Fatalf("expected IP throttled error, got %v", err)
	}
	if _, err := l.Login(ctx, "", "pw", "127.0.0.1"); !errors.As(err, &throttled) {
		t.Fatalf("expected empty-user IP throttled error, got %v", err)
	}
}

type covAuthState struct {
	store.State
	tenant store.Tenant
	err    error
}

func (s covAuthState) GetTenant(context.Context, string) (store.Tenant, error) {
	return s.tenant, s.err
}

func (s covAuthState) ListSigningKeys(context.Context) ([]store.SigningKey, error) {
	return nil, s.err
}

func (s covAuthState) GetUserByUsername(context.Context, string) (store.User, error) {
	return store.User{}, store.ErrNotFound
}
