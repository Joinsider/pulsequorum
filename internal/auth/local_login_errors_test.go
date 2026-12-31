// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package auth

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/store"
)

// ctxIgnoringState looks users up with a background context, so that a canceled
// login reaches the password check instead of failing inside the store.
type ctxIgnoringState struct {
	store.State
}

func (s ctxIgnoringState) GetUserByUsername(_ context.Context, username string) (store.User, error) {
	return s.State.GetUserByUsername(context.Background(), username)
}

// localWithState returns a Local with the options of the fixture but another
// state.
func localWithState(f *localFixture, st store.State) *Local {
	return NewLocal(LocalOptions{
		State:   st,
		Cluster: f.node,
		Keyring: f.local.opts.Keyring,
		Logger:  slog.New(slog.DiscardHandler),
		Now:     func() time.Time { return f.now },
	})
}

// saturateArgon2 occupies every Argon2id slot, so that a password operation
// waits for one. The returned function frees the slots again.
func saturateArgon2(t *testing.T) func() {
	t.Helper()
	for range cap(argon2Sem) {
		argon2Sem <- struct{}{}
	}
	release := sync.OnceFunc(func() {
		for range cap(argon2Sem) {
			<-argon2Sem
		}
	})
	t.Cleanup(release)
	return release
}

func TestLoginRejectsBlankUserWithOverlongPassword(t *testing.T) {
	f := newLocalFixture(t)
	// The password is cut to MaxPasswordLen before it is checked; the attempt
	// still fails like any other rejected login.
	long := strings.Repeat("p", MaxPasswordLen+10)
	if _, err := f.local.Login(f.ctx, "   ", long, "198.51.100.7"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("Login(blank user, overlong password) = %v, want ErrInvalidCredentials", err)
	}
}

func TestLoginBlankUserCanceledWhileChecking(t *testing.T) {
	f := newLocalFixture(t)
	release := saturateArgon2(t)
	ctx, cancel := context.WithCancel(f.ctx)
	cancel()
	if _, err := f.local.Login(ctx, "", "some password", "198.51.100.7"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Login = %v, want context.Canceled", err)
	}
	release()
	// The canceled attempt was not counted: the next login from the same IP works.
	f.createUser("gina", string(RoleTenantViewer), false)
	if _, err := f.local.Login(f.ctx, "gina", testPassword, "198.51.100.7"); err != nil {
		t.Fatalf("login after canceled attempt: %v", err)
	}
}

func TestLoginUnknownUserCanceledWhileChecking(t *testing.T) {
	f := newLocalFixture(t)
	l := localWithState(f, ctxIgnoringState{State: f.state})
	release := saturateArgon2(t)
	ctx, cancel := context.WithCancel(f.ctx)
	cancel()
	if _, err := l.Login(ctx, "nobody", testPassword, "198.51.100.7"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Login(unknown user) = %v, want context.Canceled", err)
	}
	release()
	if _, err := l.Login(f.ctx, "nobody", testPassword, "198.51.100.7"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("Login(unknown user) after release = %v, want ErrInvalidCredentials", err)
	}
}

func TestLoginKnownUserCanceledWhileChecking(t *testing.T) {
	f := newLocalFixture(t)
	f.createUser("gina", string(RoleTenantViewer), false)
	l := localWithState(f, ctxIgnoringState{State: f.state})
	release := saturateArgon2(t)
	ctx, cancel := context.WithCancel(f.ctx)
	cancel()
	if _, err := l.Login(ctx, "gina", testPassword, "198.51.100.7"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Login = %v, want context.Canceled", err)
	}
	release()
	if _, err := l.Login(f.ctx, "gina", testPassword, "198.51.100.7"); err != nil {
		t.Fatalf("login after canceled attempt: %v", err)
	}
}
