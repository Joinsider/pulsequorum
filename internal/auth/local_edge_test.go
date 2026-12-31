// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package auth

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/joinsider/pulsequorum/internal/cluster"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/store"
)

// hookState overrides selected reads; the rest is served by the embedded state.
type hookState struct {
	store.State
	listKeys   func(context.Context) ([]store.SigningKey, error)
	countUsers func(context.Context) (int, error)
	userByName func(context.Context, string) (store.User, error)
	getUser    func(context.Context, string, string) (store.User, error)
	getTenant  func(context.Context, string) (store.Tenant, error)
	getSession func(context.Context, string) (store.Session, error)
}

func (h *hookState) ListSigningKeys(ctx context.Context) ([]store.SigningKey, error) {
	if h.listKeys != nil {
		return h.listKeys(ctx)
	}
	return h.State.ListSigningKeys(ctx)
}

func (h *hookState) CountUsers(ctx context.Context) (int, error) {
	if h.countUsers != nil {
		return h.countUsers(ctx)
	}
	return h.State.CountUsers(ctx)
}

func (h *hookState) GetUserByUsername(ctx context.Context, name string) (store.User, error) {
	if h.userByName != nil {
		return h.userByName(ctx, name)
	}
	return h.State.GetUserByUsername(ctx, name)
}

func (h *hookState) GetUser(ctx context.Context, tenantID, id string) (store.User, error) {
	if h.getUser != nil {
		return h.getUser(ctx, tenantID, id)
	}
	return h.State.GetUser(ctx, tenantID, id)
}

func (h *hookState) GetTenant(ctx context.Context, id string) (store.Tenant, error) {
	if h.getTenant != nil {
		return h.getTenant(ctx, id)
	}
	return h.State.GetTenant(ctx, id)
}

func (h *hookState) GetSession(ctx context.Context, hash string) (store.Session, error) {
	if h.getSession != nil {
		return h.getSession(ctx, hash)
	}
	return h.State.GetSession(ctx, hash)
}

// hookCluster answers commands itself when hook reports handled.
type hookCluster struct {
	next Applier
	hook func(cmd *pb.Command) (cluster.ApplyResult, error, bool)
}

func (h hookCluster) Apply(ctx context.Context, cmd *pb.Command) (cluster.ApplyResult, error) {
	if res, err, handled := h.hook(cmd); handled {
		return res, err
	}
	return h.next.Apply(ctx, cmd)
}

// localWith builds a Local over the fixture's state with the given overrides.
func (f *localFixture) localWith(st store.State, c Applier, kr Keyring) *Local {
	if st == nil {
		st = f.state
	}
	if h, ok := st.(*hookState); ok && h.State == nil {
		h.State = f.state
	}
	if c == nil {
		c = f.node
	}
	if kr == nil {
		kr = f.local.opts.Keyring
	}
	return NewLocal(LocalOptions{State: st, Cluster: c, Keyring: kr, Logger: slog.New(slog.DiscardHandler),
		Now: func() time.Time { return f.now }})
}

// keyringFunc is a Keyring whose operations can be replaced.
type keyringFunc struct {
	enc func([]byte, string) (string, error)
	dec func(context.Context, string, string) ([]byte, error)
}

func (k keyringFunc) Encrypt(p []byte, aad string) (string, error) { return k.enc(p, aad) }
func (k keyringFunc) Decrypt(ctx context.Context, c, aad string) ([]byte, error) {
	return k.dec(ctx, c, aad)
}

func TestThrottledErrorText(t *testing.T) {
	if got := (&ThrottledError{RetryAfter: time.Second}).Error(); got == "" {
		t.Fatal("empty error text")
	}
}

func TestNewLocalDefaults(t *testing.T) {
	f := newLocalFixture(t)
	l := NewLocal(LocalOptions{State: f.state, Cluster: f.node, Keyring: f.local.opts.Keyring})
	if l.opts.Logger == nil || l.opts.Now == nil || l.opts.Now().IsZero() {
		t.Fatal("defaults not applied")
	}
}

func TestReloadKeysFailures(t *testing.T) {
	f := newLocalFixture(t)
	boom := errors.New("state down")
	stored, err := f.state.ListSigningKeys(f.ctx)
	if err != nil || len(stored) != 1 {
		t.Fatalf("keys = %d, %v", len(stored), err)
	}
	tests := []struct {
		name    string
		state   *hookState
		kr      Keyring
		wantErr string
	}{
		{name: "list fails", state: &hookState{listKeys: func(context.Context) ([]store.SigningKey, error) { return nil, boom }}, wantErr: "state down"},
		{name: "decrypt fails", state: &hookState{listKeys: func(context.Context) ([]store.SigningKey, error) { return stored, nil }},
			kr: keyringFunc{dec: func(context.Context, string, string) ([]byte, error) { return nil, errors.New("no key") }}, wantErr: "decrypt signing key"},
		{name: "wrong private key size", state: &hookState{listKeys: func(context.Context) ([]store.SigningKey, error) { return stored, nil }},
			kr: keyringFunc{dec: func(context.Context, string, string) ([]byte, error) { return []byte("short"), nil }}, wantErr: "wrong private key size"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			kr := tc.kr
			if kr == nil {
				kr = f.local.opts.Keyring
			}
			l := f.localWith(tc.state, nil, kr)
			err := l.ReloadKeys(f.ctx)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want %q", err, tc.wantErr)
			}
			if _, _, ok := l.active(); ok {
				t.Fatal("keys replaced despite the error")
			}
		})
	}
}

func TestReloadKeysRetirementWindow(t *testing.T) {
	f := newLocalFixture(t)
	active, _ := f.state.ListSigningKeys(f.ctx)
	old := store.SigningKey{KID: "old-recent", Alg: algEdDSA, PublicKey: make([]byte, ed25519.PublicKeySize),
		CreatedMs: f.now.Add(-40 * 24 * time.Hour).UnixMilli(), RetiredMs: f.now.Add(-time.Hour).UnixMilli()}
	ancient := store.SigningKey{KID: "old-ancient", Alg: algEdDSA, PublicKey: make([]byte, ed25519.PublicKeySize),
		CreatedMs: f.now.Add(-400 * 24 * time.Hour).UnixMilli(), RetiredMs: f.now.Add(-(keyOverlap + time.Hour)).UnixMilli()}
	st := &hookState{listKeys: func(context.Context) ([]store.SigningKey, error) {
		return append(append([]store.SigningKey{}, active...), old, ancient), nil
	}}
	l := f.localWith(st, nil, nil)
	if err := l.ReloadKeys(f.ctx); err != nil {
		t.Fatal(err)
	}
	l.mu.RLock()
	_, hasRecent := l.keys["old-recent"]
	_, hasAncient := l.keys["old-ancient"]
	l.mu.RUnlock()
	if !hasRecent || hasAncient {
		t.Fatalf("recently retired kept = %v, long retired kept = %v", hasRecent, hasAncient)
	}
	// A retired key is only for verification: it has no private key in memory.
	l.mu.RLock()
	if l.keys["old-recent"].priv != nil {
		t.Error("retired key holds a private key")
	}
	l.mu.RUnlock()
}

func TestLookupReloadsOnUnknownKeyAndRespectsOverlap(t *testing.T) {
	f := newLocalFixture(t)
	boom := errors.New("state down")
	var fail bool
	st := &hookState{listKeys: func(ctx context.Context) ([]store.SigningKey, error) {
		if fail {
			return nil, boom
		}
		return f.state.ListSigningKeys(ctx)
	}}
	l := f.localWith(st, nil, nil)
	lookup := l.lookup(f.ctx)

	// Unknown key and stale cache: reload fails, the lookup answers no.
	l.lastReload = f.now.Add(-time.Hour)
	fail = true
	if _, ok := lookup("nope"); ok {
		t.Fatal("unknown key found")
	}
	// Reload succeeds but the key is still unknown.
	fail = false
	if _, ok := lookup("still-nope"); ok {
		t.Fatal("unknown key found after reload")
	}
	// A key retired longer than the overlap is refused even when cached.
	l.mu.Lock()
	l.keys["expired"] = signingKey{pub: make([]byte, ed25519.PublicKeySize), retired: f.now.Add(-(keyOverlap + time.Hour))}
	l.lastReload = f.now
	l.mu.Unlock()
	if _, ok := lookup("expired"); ok {
		t.Fatal("key retired beyond the overlap still verifies")
	}
}

func TestEnsureSigningKeyFailures(t *testing.T) {
	f := newLocalFixture(t)
	boom := errors.New("boom")

	t.Run("reload fails", func(t *testing.T) {
		l := f.localWith(&hookState{listKeys: func(context.Context) ([]store.SigningKey, error) { return nil, boom }}, nil, nil)
		if err := l.EnsureSigningKey(f.ctx); !errors.Is(err, boom) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("encryption fails, nothing stored", func(t *testing.T) {
		before, _ := f.state.ListSigningKeys(f.ctx)
		l := f.localWith(&hookState{listKeys: func(context.Context) ([]store.SigningKey, error) { return nil, nil }}, nil,
			keyringFunc{enc: func([]byte, string) (string, error) { return "", errors.New("hsm") }})
		if err := l.EnsureSigningKey(f.ctx); err == nil || !strings.Contains(err.Error(), "encrypt signing key") {
			t.Fatalf("err = %v", err)
		}
		after, _ := f.state.ListSigningKeys(f.ctx)
		if len(after) != len(before) {
			t.Fatal("key stored despite encryption failure")
		}
	})

	t.Run("store fails", func(t *testing.T) {
		l := f.localWith(&hookState{listKeys: func(context.Context) ([]store.SigningKey, error) { return nil, nil }},
			hookCluster{next: f.node, hook: func(*pb.Command) (cluster.ApplyResult, error, bool) {
				return cluster.ApplyResult{}, cluster.ErrNotApplied, true
			}}, nil)
		if err := l.EnsureSigningKey(f.ctx); err == nil || !strings.Contains(err.Error(), "store signing key") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("list after store fails", func(t *testing.T) {
		calls := 0
		st := &hookState{listKeys: func(context.Context) ([]store.SigningKey, error) {
			calls++
			if calls == 1 {
				return nil, nil // no active key: a new one is created
			}
			return nil, boom
		}}
		l := f.localWith(st, nil, nil)
		if err := l.EnsureSigningKey(f.ctx); !errors.Is(err, boom) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("retiring an old key fails", func(t *testing.T) {
		privEnc, err := f.local.opts.Keyring.Encrypt(make([]byte, ed25519.PrivateKeySize), privateKeyAAD("old"))
		if err != nil {
			t.Fatal(err)
		}
		old := store.SigningKey{KID: "old", Alg: algEdDSA, PublicKey: make([]byte, ed25519.PublicKeySize), PrivateKeyEnc: privEnc, CreatedMs: 1}
		st := &hookState{listKeys: func(context.Context) ([]store.SigningKey, error) {
			return []store.SigningKey{old}, nil
		}}
		l := f.localWith(st, hookCluster{next: f.node, hook: func(cmd *pb.Command) (cluster.ApplyResult, error, bool) {
			if strings.HasPrefix(cmd.RequestId, "retire:") {
				return cluster.ApplyResult{}, cluster.ErrNotApplied, true
			}
			return cluster.ApplyResult{}, nil, false
		}}, nil)
		if err := l.EnsureSigningKey(f.ctx); err == nil || !strings.Contains(err.Error(), "retire signing key old") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestRunKeyMaintenance(t *testing.T) {
	f := newLocalFixture(t)
	boom := errors.New("state down")
	var failing atomic.Bool
	reads := make(chan struct{}, 64)
	st := &hookState{State: f.state, listKeys: func(ctx context.Context) ([]store.SigningKey, error) {
		keys, err := f.state.ListSigningKeys(ctx)
		select {
		case reads <- struct{}{}:
		default:
		}
		if failing.Load() {
			return nil, boom
		}
		return keys, err
	}}
	logs := &signalBuf{written: make(chan struct{}, 64)}
	l := NewLocal(LocalOptions{State: st, Cluster: f.node, Keyring: f.local.opts.Keyring,
		Logger: slog.New(slog.NewTextHandler(logs, nil)), Now: func() time.Time { return f.now }})

	// Leader path: one maintenance pass reads the keys; the active key from the
	// fixture is kept. Cancelling returns only after the pass has finished.
	ctx, cancel := context.WithCancel(f.ctx)
	done := make(chan struct{})
	go func() {
		l.RunKeyMaintenance(ctx, func() bool { return true }, time.Millisecond)
		close(done)
	}()
	<-reads
	cancel()
	<-done
	if kid, _, ok := l.active(); !ok || kid == "" {
		t.Fatal("leader has no active key after maintenance")
	}

	// Follower path with a failing state: the failure is logged, and the loop
	// keeps going until it is cancelled.
	failing.Store(true)
	ctx2, cancel2 := context.WithCancel(f.ctx)
	done2 := make(chan struct{})
	go func() {
		l.RunKeyMaintenance(ctx2, func() bool { return false }, time.Millisecond)
		close(done2)
	}()
	<-logs.written
	cancel2()
	<-done2
	if !strings.Contains(logs.String(), "signing key maintenance failed") {
		t.Fatalf("logs = %s", logs.String())
	}
}

// signalBuf is a log sink that is safe for goroutines and announces each write.
type signalBuf struct {
	mu      sync.Mutex
	buf     strings.Builder
	written chan struct{}
}

func (b *signalBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	select {
	case b.written <- struct{}{}:
	default:
	}
	return b.buf.Write(p)
}

func (b *signalBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestPrepareSetupStates(t *testing.T) {
	f := newLocalFixture(t)
	boom := errors.New("count failed")
	l := f.localWith(&hookState{countUsers: func(context.Context) (int, error) { return 0, boom }}, nil, nil)
	if _, _, err := l.PrepareSetup(f.ctx); !errors.Is(err, boom) {
		t.Fatalf("count error: %v", err)
	}
	f.createUser("alice", string(RolePlatformAdmin), false)
	if tok, ok, err := f.local.PrepareSetup(f.ctx); err != nil || ok || tok != "" {
		t.Fatalf("with users: tok=%q ok=%v err=%v", tok, ok, err)
	}
}

func TestSetupRejects(t *testing.T) {
	f := newLocalFixture(t)
	token, ok, err := f.local.PrepareSetup(f.ctx)
	if err != nil || !ok {
		t.Fatalf("PrepareSetup: %v %v", ok, err)
	}
	if _, err := f.local.Setup(f.ctx, token, "root", "Root", "short"); !errors.Is(err, ErrWeakPassword) {
		t.Fatalf("weak password: %v", err)
	}
	if _, err := f.local.Setup(f.ctx, token+"x", "root", "Root", testPassword); !errors.Is(err, ErrSetupUnavailable) {
		t.Fatalf("wrong token: %v", err)
	}
	l := f.localWith(nil, hookCluster{next: f.node, hook: func(*pb.Command) (cluster.ApplyResult, error, bool) {
		return cluster.ApplyResult{}, cluster.ErrNotApplied, true
	}}, nil)
	l.setupHash, l.setupExpires = f.local.setupHash, f.local.setupExpires
	if _, err := l.Setup(f.ctx, token, "root", "Root", testPassword); err == nil {
		t.Fatal("setup succeeded although the command failed")
	}
	// The token survives a failed attempt, so the operator can retry.
	if _, err := f.local.Setup(f.ctx, token, "root", "Root", testPassword); err != nil {
		t.Fatalf("retry after failure: %v", err)
	}
	if _, err := f.local.Setup(f.ctx, token, "other", "Other", testPassword); !errors.Is(err, ErrSetupUnavailable) {
		t.Fatalf("token reused: %v", err)
	}
}

func TestSetupReadBackFailure(t *testing.T) {
	f := newLocalFixture(t)
	token, _, err := f.local.PrepareSetup(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	boom := errors.New("read back failed")
	l := f.localWith(&hookState{getUser: func(context.Context, string, string) (store.User, error) { return store.User{}, boom }}, nil, nil)
	l.setupHash, l.setupExpires = f.local.setupHash, f.local.setupExpires
	if _, err := l.Setup(f.ctx, token, "root", "Root", testPassword); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
}

func TestLoginFailures(t *testing.T) {
	f := newLocalFixture(t)
	f.createUser("bob", string(RoleTenantViewer), false)
	boom := errors.New("db")

	t.Run("lookup fails", func(t *testing.T) {
		l := f.localWith(&hookState{userByName: func(context.Context, string) (store.User, error) { return store.User{}, boom }}, nil, nil)
		if _, err := l.Login(f.ctx, "bob", testPassword, testIP); !errors.Is(err, boom) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("tenant lookup fails after password check", func(t *testing.T) {
		l := f.localWith(&hookState{getTenant: func(context.Context, string) (store.Tenant, error) { return store.Tenant{}, boom }}, nil, nil)
		_, err := l.Login(f.ctx, "bob", testPassword, testIP)
		if err == nil || !strings.Contains(err.Error(), "tenant lookup") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("session cannot be stored", func(t *testing.T) {
		l := f.localWith(nil, hookCluster{next: f.node, hook: func(cmd *pb.Command) (cluster.ApplyResult, error, bool) {
			return cluster.ApplyResult{}, cluster.ErrNotApplied, cmd.GetCreateSession() != nil
		}}, nil)
		if _, err := l.Login(f.ctx, "bob", testPassword, testIP); err == nil {
			t.Fatal("login succeeded without a stored session")
		}
	})

	t.Run("system tenant users cannot log in", func(t *testing.T) {
		l := f.localWith(&hookState{getTenant: func(context.Context, string) (store.Tenant, error) {
			return store.Tenant{}, store.ErrNotFound
		}}, nil, nil)
		if _, err := l.Login(f.ctx, "bob", testPassword, testIP); !errors.Is(err, ErrUnauthenticated) {
			t.Fatalf("deleted tenant: err = %v", err)
		}
	})

	t.Run("no signing key and no way to get one", func(t *testing.T) {
		l := NewLocal(LocalOptions{State: f.state, Cluster: f.node, Keyring: f.local.opts.Keyring,
			Logger: slog.New(slog.DiscardHandler), Now: func() time.Time { return f.now }})
		l.keys, l.lastReload = map[string]signingKey{}, f.now.Add(-time.Hour)
		l.opts.State = &hookState{State: f.state, listKeys: func(context.Context) ([]store.SigningKey, error) { return nil, boom }}
		if _, err := l.Login(f.ctx, "bob", testPassword, testIP); err == nil {
			t.Fatal("token issued without a signing key")
		}
	})
}

func TestRefreshFailures(t *testing.T) {
	f := newLocalFixture(t)
	boom := errors.New("raft")
	f.createUser("viewer", string(RoleTenantViewer), false)
	tokens := f.mustLogin("viewer")

	if _, err := f.local.Refresh(f.ctx, ""); !errors.Is(err, ErrInvalidSession) {
		t.Fatalf("empty token: %v", err)
	}

	tests := []struct {
		name    string
		apply   func(cmd *pb.Command) (cluster.ApplyResult, error, bool)
		wantIs  error
		wantSub string
	}{
		{name: "unknown session", apply: func(*pb.Command) (cluster.ApplyResult, error, bool) {
			return cluster.ApplyResult{}, store.ErrNotFound, true
		}, wantIs: ErrInvalidSession},
		{name: "invalid command", apply: func(*pb.Command) (cluster.ApplyResult, error, bool) {
			return cluster.ApplyResult{}, cluster.ErrInvalidCommand, true
		}, wantIs: ErrInvalidSession},
		{name: "raft failure", apply: func(*pb.Command) (cluster.ApplyResult, error, bool) {
			return cluster.ApplyResult{}, boom, true
		}, wantIs: boom},
		{name: "undecodable result", apply: func(*pb.Command) (cluster.ApplyResult, error, bool) {
			return cluster.ApplyResult{Result: json.RawMessage(`{`)}, nil, true
		}, wantSub: "decode session result"},
		{name: "unknown status", apply: func(*pb.Command) (cluster.ApplyResult, error, bool) {
			return cluster.ApplyResult{Result: json.RawMessage(`{"status":"expired"}`)}, nil, true
		}, wantIs: ErrInvalidSession},
		{name: "reused token revokes the family", apply: func(*pb.Command) (cluster.ApplyResult, error, bool) {
			return cluster.ApplyResult{Result: json.RawMessage(`{"status":"reused","userId":"u","tenantId":"t"}`)}, nil, true
		}, wantIs: ErrInvalidSession},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			l := f.localWith(nil, hookCluster{next: f.node, hook: func(cmd *pb.Command) (cluster.ApplyResult, error, bool) {
				if cmd.GetRotateSession() == nil {
					return cluster.ApplyResult{}, nil, false
				}
				return tc.apply(cmd)
			}}, nil)
			_, err := l.Refresh(f.ctx, tokens.RefreshToken)
			if err == nil {
				t.Fatal("refresh succeeded")
			}
			if tc.wantIs != nil && !errors.Is(err, tc.wantIs) {
				t.Fatalf("err = %v, want %v", err, tc.wantIs)
			}
			if tc.wantSub != "" && !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("err = %v, want %q", err, tc.wantSub)
			}
		})
	}

	t.Run("rotated token but user is gone", func(t *testing.T) {
		f.createUser("carol", string(RoleTenantViewer), false)
		tok := f.mustLogin("carol")
		l := f.localWith(&hookState{getUser: func(context.Context, string, string) (store.User, error) {
			return store.User{}, store.ErrNotFound
		}}, nil, nil)
		if _, err := l.Refresh(f.ctx, tok.RefreshToken); !errors.Is(err, ErrInvalidSession) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("rotated token of a deleted tenant", func(t *testing.T) {
		tok := f.mustLogin("viewer")
		l := f.localWith(&hookState{getTenant: func(context.Context, string) (store.Tenant, error) {
			return store.Tenant{}, store.ErrNotFound
		}}, nil, nil)
		if _, err := l.Refresh(f.ctx, tok.RefreshToken); !errors.Is(err, ErrInvalidSession) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("rotated token with tenant lookup failure", func(t *testing.T) {
		tok := f.mustLogin("viewer")
		l := f.localWith(&hookState{getTenant: func(context.Context, string) (store.Tenant, error) { return store.Tenant{}, boom }}, nil, nil)
		if _, err := l.Refresh(f.ctx, tok.RefreshToken); !errors.Is(err, boom) {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestLogoutFailures(t *testing.T) {
	f := newLocalFixture(t)
	boom := errors.New("db")
	f.createUser("viewer", string(RoleTenantViewer), false)
	tok := f.mustLogin("viewer")

	if err := f.local.Logout(f.ctx, ""); err != nil {
		t.Fatalf("empty token: %v", err)
	}
	if err := f.localWith(&hookState{getSession: func(context.Context, string) (store.Session, error) { return store.Session{}, boom }}, nil, nil).Logout(f.ctx, tok.RefreshToken); !errors.Is(err, boom) {
		t.Fatalf("session read: %v", err)
	}
	l := f.localWith(nil, hookCluster{next: f.node, hook: func(cmd *pb.Command) (cluster.ApplyResult, error, bool) {
		return cluster.ApplyResult{}, boom, cmd.GetRevokeSessions() != nil
	}}, nil)
	if err := l.Logout(f.ctx, tok.RefreshToken); !errors.Is(err, boom) {
		t.Fatalf("revoke: %v", err)
	}
}

func TestChangePasswordFailures(t *testing.T) {
	f := newLocalFixture(t)
	boom := errors.New("db")
	u := f.createUser("dave", string(RoleTenantViewer), false)
	p := Principal{UserID: u.ID, Username: u.Username, TenantID: u.TenantID, Roles: []Role{RoleTenantViewer}}

	if _, err := f.localWith(&hookState{getUser: func(context.Context, string, string) (store.User, error) { return store.User{}, boom }}, nil, nil).
		ChangePassword(f.ctx, p, testPassword, testPasswordNew); !errors.Is(err, boom) {
		t.Fatalf("user read: %v", err)
	}
	if _, err := f.local.ChangePassword(f.ctx, p, strings.Repeat("x", MaxPasswordLen+1), testPasswordNew); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("overlong current password: %v", err)
	}
	if _, err := f.local.ChangePassword(f.ctx, p, testPassword, "short"); !errors.Is(err, ErrWeakPassword) {
		t.Fatalf("weak new password: %v", err)
	}
	l := f.localWith(nil, hookCluster{next: f.node, hook: func(cmd *pb.Command) (cluster.ApplyResult, error, bool) {
		return cluster.ApplyResult{}, boom, cmd.GetPutEntity() != nil
	}}, nil)
	if _, err := l.ChangePassword(f.ctx, p, testPassword, testPasswordNew); !errors.Is(err, boom) {
		t.Fatalf("store: %v", err)
	}
	// Failed attempts do not change the password: the old one still works.
	if _, err := f.login("dave", testPassword); err != nil {
		t.Fatalf("old password no longer works: %v", err)
	}
}

func TestAuthenticateRejects(t *testing.T) {
	f := newLocalFixture(t)
	boom := errors.New("db")
	u := f.createUser("erin", string(RoleTenantViewer), false)
	tok := f.mustLogin("erin")
	access := tok.AccessToken

	tests := []struct {
		name string
		req  *http.Request
		st   *hookState
		want error
	}{
		{name: "garbage token", req: bearer("not.a.jwt"), want: ErrUnauthenticated},
		{name: "user lookup fails", req: bearer(access), st: &hookState{getUser: func(context.Context, string, string) (store.User, error) { return store.User{}, boom }}, want: ErrUnauthenticated},
		{name: "tenant lookup fails", req: bearer(access), st: &hookState{getTenant: func(context.Context, string) (store.Tenant, error) { return store.Tenant{}, boom }}},
		{name: "user disabled after login", req: bearer(access), st: &hookState{getUser: func(context.Context, string, string) (store.User, error) {
			disabled := u
			disabled.Disabled = true
			return disabled, nil
		}}, want: ErrUnauthenticated},
		{name: "role no longer valid", req: bearer(access), st: &hookState{getUser: func(context.Context, string, string) (store.User, error) {
			changed := u
			changed.Role = "root"
			return changed, nil
		}}, want: ErrUnauthenticated},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			st := tc.st
			var state store.State
			if st != nil {
				st.State = f.state
				state = st
			}
			l := f.localWith(state, nil, nil)
			_, err := l.Authenticate(tc.req)
			if err == nil {
				t.Fatal("authenticated")
			}
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

// Sign with a key that is not in the state: the signature check fails, not the lookup.
func TestAuthenticateRejectsForgedToken(t *testing.T) {
	f := newLocalFixture(t)
	f.createUser("frank", string(RoleTenantViewer), false)
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	forged := mint("forged-kid", TokenKey{Alg: algEdDSA, Secret: priv, Public: pub}, uuid.NewString(), f.now)
	if _, err := f.local.Authenticate(bearer(forged)); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("forged token: err = %v", err)
	}
}
