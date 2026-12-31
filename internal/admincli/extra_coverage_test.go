// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package admincli

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/cluster"
	"github.com/joinsider/pulsequorum/internal/pki"
	"github.com/joinsider/pulsequorum/internal/secrets"
	"github.com/joinsider/pulsequorum/internal/store"
)

func TestRotateKEKAndJoinTokensExtraCoverage(t *testing.T) {
	l := newLiveCluster(t)
	ctx := t.Context()
	var stdout, stderr bytes.Buffer
	env := Env{Stdout: &stdout, Stderr: &stderr}

	// Ensure one DEK exists wrapped under l.masterKey.
	oldKEK := l.kek(t, secrets.MasterKeys{Key: l.masterKey})
	if keys, err := l.state.ListSecretKeys(ctx); err == nil && len(keys) == 0 {
		cmd, _, err := cluster.NewSecretKey("init-dek-extra", oldKEK, nil)
		if err != nil {
			t.Fatal(err)
		}
		l.do(t, cmd, nil)
	}

	// Configure a new MASTER_KEY with the old one as MASTER_KEY_PREVIOUS.
	newMaster := "AgICAgICAgICAgICAgICAgICAgICAgICAgICAgICAgI="
	rotCfg := l.cfg
	rotCfg.MasterKeyPrevious = l.masterKey
	rotCfg.MasterKey = newMaster
	bothKEK := l.kek(t, secrets.MasterKeys{Key: newMaster, Previous: l.masterKey})
	l.voterKeys = bothKEK.Fingerprints()

	// rotate-kek preview (no --yes).
	stdout.Reset()
	if err := runRotateKEK(ctx, rotCfg, nil, env); err != nil || !strings.Contains(stdout.String(), "preview") {
		t.Fatalf("rotate-kek preview = %q %v", stdout.String(), err)
	}
	// rotate-kek --yes succeeds.
	stdout.Reset()
	if err := runRotateKEK(ctx, rotCfg, []string{"--yes"}, env); err != nil || !strings.Contains(stdout.String(), "new master key") {
		t.Fatalf("rotate-kek --yes = %q %v", stdout.String(), err)
	}

	// Seed an open join token, list it, and revoke it via runJoinTokens.
	tok, err := pki.NewJoinToken(strings.Repeat("A", 43))
	if err != nil {
		t.Fatal(err)
	}
	if err := l.state.Update(ctx, func(tx store.StateTx) error {
		return tx.InsertJoinToken(ctx, store.JoinToken{
			ID: tok.ID, SecretHash: pki.HashSecret(tok.Secret), Role: store.NodeRoleProbe,
			ExpiresMs: time.Now().Add(time.Hour).UnixMilli(), CreatedMs: time.Now().UnixMilli(),
		})
	}); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	if err := runJoinTokens(ctx, l.cfg, []string{"list"}, env); err != nil || !strings.Contains(stdout.String(), tok.ID) {
		t.Fatalf("join-tokens list = %q %v", stdout.String(), err)
	}
	stdout.Reset()
	if err := runJoinTokens(ctx, l.cfg, []string{"revoke", tok.ID}, env); err != nil || !strings.Contains(stdout.String(), "Revoked join token") {
		t.Fatalf("join-tokens revoke = %q %v", stdout.String(), err)
	}

	// runRotateDEK --yes full path (newDataKey + reencryptAll + retireUnused).
	stdout.Reset()
	if err := runRotateDEK(ctx, rotCfg, []string{"--yes"}, env); err != nil || !strings.Contains(stdout.String(), "Re-encrypted") {
		t.Fatalf("rotate-dek --yes = %q %v", stdout.String(), err)
	}
}
