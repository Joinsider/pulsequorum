// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package admincli

import (
	"context"
	"database/sql"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joinsider/pulsequorum/internal/cluster"
	"github.com/joinsider/pulsequorum/internal/configsecret"
	"github.com/joinsider/pulsequorum/internal/secrets"
	"github.com/joinsider/pulsequorum/internal/store"
	"github.com/joinsider/pulsequorum/internal/store/sqlite"
)

// rotationFixture is a live single-voter cluster whose state holds a tenant,
// and a keyRotation that reads that state directly.
type rotationFixture struct {
	l  *liveCluster
	kr *secrets.Keyring
	k  *keyRotation
}

func newRotationFixture(t *testing.T) rotationFixture {
	t.Helper()
	l := newLiveCluster(t)
	kr := l.keyring(t, secrets.MasterKeys{Key: l.masterKey})
	k := &keyRotation{src: &backupSource{state: l.state}, log: slog.New(slog.DiscardHandler)}
	if err := l.state.Update(t.Context(), func(tx store.StateTx) error {
		return tx.PutTenant(t.Context(), store.Tenant{ID: "t1", Name: "t1", Plan: "default", CreatedMs: 1, UpdatedMs: 1})
	}); err != nil {
		t.Fatal(err)
	}
	return rotationFixture{l: l, kr: kr, k: k}
}

// put stores values in the state through one transaction.
func (f rotationFixture) put(t *testing.T, fn func(ctx context.Context, tx store.StateTx) error) {
	t.Helper()
	ctx := t.Context()
	if err := f.l.state.Update(ctx, func(tx store.StateTx) error { return fn(ctx, tx) }); err != nil {
		t.Fatal(err)
	}
}

// noopAdd discards the queued re-encryptions.
func noopAdd(cluster.ReencryptTarget, map[string]string) {}

func TestStaleObjectsHealthyValuesQueueNothing(t *testing.T) {
	f := newRotationFixture(t)
	enc, err := f.kr.Encrypt([]byte("token-value"), configsecret.AAD("m1", "/token"))
	if err != nil {
		t.Fatal(err)
	}
	f.put(t, func(ctx context.Context, tx store.StateTx) error {
		return tx.PutMonitor(ctx, store.Monitor{TenantID: "t1", ID: "m1", Name: "m", Type: "http", IntervalSeconds: 60,
			TimeoutSeconds: 10, Assignment: store.Assignment{Mode: "all"}, ConsensusPolicy: "majority",
			Secrets: map[string]string{"/token": enc}}, 0)
	})
	cmds, err := f.k.staleObjects(t.Context(), f.kr)
	if err != nil || len(cmds) != 0 {
		t.Fatalf("staleObjects = %d commands, %v; want none", len(cmds), err)
	}
}

func TestStaleMonitorsCorruptSecretFails(t *testing.T) {
	f := newRotationFixture(t)
	f.put(t, func(ctx context.Context, tx store.StateTx) error {
		return tx.PutMonitor(ctx, store.Monitor{TenantID: "t1", ID: "m1", Name: "m", Type: "http", IntervalSeconds: 60,
			TimeoutSeconds: 10, Assignment: store.Assignment{Mode: "all"}, ConsensusPolicy: "majority",
			Secrets: map[string]string{"/token": "not-encrypted"}}, 0)
	})
	err := f.k.staleMonitors(t.Context(), f.kr, noopAdd)
	if err == nil || !strings.Contains(err.Error(), "monitor m1") {
		t.Fatalf("staleMonitors = %v, want an error naming monitor m1", err)
	}
	if _, err := f.k.staleObjects(t.Context(), f.kr); err == nil {
		t.Error("staleObjects accepted a corrupt monitor secret")
	}
}

func TestStaleChannelsCorruptURLFails(t *testing.T) {
	f := newRotationFixture(t)
	f.put(t, func(ctx context.Context, tx store.StateTx) error {
		return tx.PutChannel(ctx, store.NotificationChannel{TenantID: "t1", ID: "c1", Name: "c", Kind: "webhook",
			URLEnc: "not-encrypted", Events: []string{"down"}, State: "ok", CreatedMs: 1, UpdatedMs: 1}, 0)
	})
	err := f.k.staleChannels(t.Context(), f.kr, noopAdd)
	if err == nil || !strings.Contains(err.Error(), "channel c1") {
		t.Fatalf("staleChannels = %v, want an error naming channel c1", err)
	}
}

// TestStaleChannelsUnreadableRowFails corrupts the stored event list of a
// channel, so that listing the channels of its tenant fails.
func TestStaleChannelsUnreadableRowFails(t *testing.T) {
	f := newRotationFixture(t)
	f.put(t, func(ctx context.Context, tx store.StateTx) error {
		return tx.PutChannel(ctx, store.NotificationChannel{TenantID: "t1", ID: "c1", Name: "c", Kind: "webhook",
			URLEnc: "not-encrypted", Events: []string{"down"}, State: "ok", CreatedMs: 1, UpdatedMs: 1}, 0)
	})
	db, err := sql.Open("sqlite", filepath.Join(f.l.dir, sqlite.StateFile))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.ExecContext(t.Context(), "UPDATE notification_channels SET events_json = 'not json' WHERE id = 'c1'"); err != nil {
		t.Fatal(err)
	}
	if err := f.k.staleChannels(t.Context(), f.kr, noopAdd); err == nil {
		t.Fatal("staleChannels accepted a channel row that cannot be decoded")
	}
}

func TestStaleSigningKeysCorruptKeyFails(t *testing.T) {
	f := newRotationFixture(t)
	f.put(t, func(ctx context.Context, tx store.StateTx) error {
		return tx.PutSigningKey(ctx, store.SigningKey{KID: "sk1", Alg: "EdDSA", PublicKey: make([]byte, 32),
			PrivateKeyEnc: "not-encrypted", CreatedMs: 1})
	})
	err := f.k.staleSigningKeys(t.Context(), f.kr, noopAdd)
	if err == nil || !strings.Contains(err.Error(), "signing key sk1") {
		t.Fatalf("staleSigningKeys = %v, want an error naming signing key sk1", err)
	}
}

// TestStaleStepsFailWhenStateIsClosed checks that every read of the state is
// reported, not swallowed: with a closed store each step fails at its first read.
func TestStaleStepsFailWhenStateIsClosed(t *testing.T) {
	ctx := t.Context()
	f := newRotationFixture(t)
	closed, err := sqlite.OpenState(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	k := &keyRotation{src: &backupSource{state: closed}, log: slog.New(slog.DiscardHandler)}
	steps := map[string]func(*keyRotation) error{
		"staleMonitors":    func(k *keyRotation) error { return k.staleMonitors(ctx, f.kr, noopAdd) },
		"staleChannels":    func(k *keyRotation) error { return k.staleChannels(ctx, f.kr, noopAdd) },
		"staleSigningKeys": func(k *keyRotation) error { return k.staleSigningKeys(ctx, f.kr, noopAdd) },
	}
	for name, step := range steps {
		if err := step(k); err == nil {
			t.Errorf("%s succeeded on a closed state", name)
		}
	}
	if cmds, err := k.staleObjects(ctx, f.kr); err == nil || cmds != nil {
		t.Errorf("staleObjects = %d commands, %v; want an error and no commands", len(cmds), err)
	}
}
