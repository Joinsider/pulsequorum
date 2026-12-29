// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package admincli

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/config"
	"github.com/joinsider/pulsequorum/internal/store"
)

// TestJoinTokens lists and revokes open tokens, also with OIDC login, where no
// local administrator exists (ADR 0049).
func TestJoinTokens(t *testing.T) {
	l := newLiveCluster(t)
	l.cfg.AuthMode = config.AuthOIDC
	ctx := t.Context()
	now := time.Now().UnixMilli()
	if err := l.state.Update(ctx, func(tx store.StateTx) error {
		later := now + time.Hour.Milliseconds()
		return errors.Join(
			tx.InsertJoinToken(ctx, store.JoinToken{ID: "a", SecretHash: "h-a", Role: "voter", CreatedMs: now, ExpiresMs: later}),
			tx.InsertJoinToken(ctx, store.JoinToken{ID: "b", SecretHash: "h-b", Role: "probe", TenantID: "default", CreatedMs: now + 1, ExpiresMs: later}),
			tx.InsertJoinToken(ctx, store.JoinToken{ID: "c", SecretHash: "h-c", Role: "voter", CreatedMs: now + 2, ExpiresMs: later}),
			tx.InsertJoinToken(ctx, store.JoinToken{ID: "old", SecretHash: "h-o", Role: "voter", CreatedMs: now, ExpiresMs: now - 1}),
		)
	}); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, error) {
		env, stdout, _ := backupEnv("")
		err := runJoinTokens(ctx, l.cfg, args, env)
		return stdout.String(), err
	}
	out, err := run("list")
	if err != nil || strings.Count(out, "\n") != 4 || strings.Contains(out, "h-a") || strings.Contains(out, "old") {
		t.Fatalf("list = %q %v", out, err)
	}
	if _, err := run("revoke", "a", "old"); err == nil {
		t.Error("an expired token was accepted")
	}
	if out, _ := run("list"); strings.Count(out, "\n") != 4 {
		t.Errorf("a failed revoke changed something: %q", out)
	}
	if out, err := run("revoke", "b"); err != nil || !strings.Contains(out, "Revoked join token b") {
		t.Errorf("revoke b = %q %v", out, err)
	}
	if out, err := run("revoke", "--all"); err != nil || strings.Count(out, "Revoked") != 2 {
		t.Errorf("revoke --all = %q %v", out, err)
	}
	if out, err := run("list"); err != nil || !strings.Contains(out, "no open join tokens") {
		t.Errorf("list = %q %v", out, err)
	}
	for _, args := range [][]string{nil, {"x"}, {"list", "a"}, {"revoke"}, {"revoke", "--all", "a"}, {"revoke", "--x"}} {
		if _, err := run(args...); !errors.Is(err, errUsage) {
			t.Errorf("%v = %v, want a usage error", args, err)
		}
	}
	if _, err := run("--help"); err != nil {
		t.Errorf("--help = %v", err)
	}
}
