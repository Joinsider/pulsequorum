// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package auth

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/joinsider/pulsequorum/internal/store"
)

// levelErrState is a store whose command level cannot be read.
type levelErrState struct {
	store.State
	err error
}

func (s levelErrState) CommandLevel(context.Context) (uint32, error) {
	return 0, s.err
}

// localWithLevelErr returns a Local on the fixture's cluster whose state fails
// to report the command level.
func localWithLevelErr(f *localFixture, err error) *Local {
	return NewLocal(LocalOptions{
		State:   levelErrState{State: f.state, err: err},
		Cluster: f.node,
		Keyring: f.local.opts.Keyring,
		Logger:  slog.New(slog.DiscardHandler),
		Now:     func() time.Time { return f.now },
	})
}

func TestEnsureSigningKeyReturnsLevelError(t *testing.T) {
	f := newLocalFixture(t)
	boom := errors.New("command level unavailable")
	if err := localWithLevelErr(f, boom).EnsureSigningKey(f.ctx); !errors.Is(err, boom) {
		t.Fatalf("EnsureSigningKey = %v, want %v", err, boom)
	}
}

func TestRotateSigningKeysImmediatelyReturnsLevelError(t *testing.T) {
	f := newLocalFixture(t)
	boom := errors.New("command level unavailable")
	if err := localWithLevelErr(f, boom).RotateSigningKeysImmediately(f.ctx); !errors.Is(err, boom) {
		t.Fatalf("RotateSigningKeysImmediately = %v, want %v", err, boom)
	}
}

func TestNewSigningKeyCommandByAlg(t *testing.T) {
	tests := []struct {
		name    string
		alg     string
		wantErr string
	}{
		{"EdDSA", algEdDSA, ""},
		{"HS256", algHS256, ""},
		{"unsupported", "RS256", "unsupported signing algorithm"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd, err := newSigningKeyCommand(testKeyring(t), uuid.NewString(), tt.alg)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("newSigningKeyCommand(%q) error = %v, want %q", tt.alg, err, tt.wantErr)
				}
				return
			}
			if err != nil || cmd == nil {
				t.Fatalf("newSigningKeyCommand(%q) = %v, %v; want a command", tt.alg, cmd, err)
			}
		})
	}
}
