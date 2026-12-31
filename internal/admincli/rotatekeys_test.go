// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package admincli

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/alert"
	"github.com/joinsider/pulsequorum/internal/cluster"
	"github.com/joinsider/pulsequorum/internal/config"
	"github.com/joinsider/pulsequorum/internal/configsecret"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/secrets"
	"github.com/joinsider/pulsequorum/internal/store"
	"github.com/joinsider/pulsequorum/internal/store/sqlite"
)

// liveCluster is a running single-node cluster behind the fake cluster port:
// commands go through the real state machine.
type liveCluster struct {
	voter
	fake  *fakeCluster
	cfg   config.Config
	state *sqlite.StateStore
	node  *cluster.Node
	// voterKeys are the master keys the voter reports.
	voterKeys []string
	reachable bool
}

func newLiveCluster(t *testing.T) *liveCluster {
	t.Helper()
	settle := keySettleTime
	keySettleTime = 0
	t.Cleanup(func() { keySettleTime = settle })

	v := newVoterDataDir(t)
	ctx := t.Context()
	state, err := sqlite.OpenState(ctx, v.dir)
	if err != nil {
		t.Fatal(err)
	}
	node, err := cluster.Start(ctx, cluster.Config{NodeID: v.nodeID, Advertise: "n1:9443", DataDir: v.dir,
		Timeout: 200 * time.Millisecond, Logger: slog.New(slog.DiscardHandler), RaftLogLevel: "error"}, state, nil)
	if err != nil {
		_ = state.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = node.Shutdown()
		_ = state.Close()
	})
	if err := node.WaitLeader(ctx); err != nil {
		t.Fatal(err)
	}
	l := &liveCluster{voter: v, fake: &fakeCluster{}, state: state, node: node, reachable: true}
	l.voterKeys = l.kek(t, secrets.MasterKeys{Key: v.masterKey}).Fingerprints()
	l.fake.onStatus = func() *pb.GetStatusResponse {
		st := node.Status()
		return &pb.GetStatusResponse{NodeId: v.nodeID, RaftState: st.RaftState, LeaderId: v.nodeID, LeaderAddress: l.fake.addr,
			AppliedIndex: st.AppliedIndex, CommitIndex: st.CommitIndex}
	}
	l.fake.onApply = func(cmd *pb.Command) *pb.ApplyResponse {
		_, err := node.Apply(context.Background(), cmd)
		var ce *cluster.CommandError
		switch {
		case errors.As(err, &ce):
			return &pb.ApplyResponse{ErrorCode: ce.Code, ErrorMessage: ce.Message}
		case err != nil:
			return &pb.ApplyResponse{ErrorCode: "TEST", ErrorMessage: err.Error()}
		}
		return &pb.ApplyResponse{}
	}
	l.fake.onRotate = func() *pb.RotateCAResponse {
		return &pb.RotateCAResponse{Nodes: []*pb.NodeCertificateInfo{
			{NodeId: v.nodeID, Role: store.NodeRoleVoter, Reachable: l.reachable, KekFingerprints: l.voterKeys},
			{NodeId: "probe", Role: store.NodeRoleProbe},
		}}
	}
	l.cfg = v.config(startFakeCluster(t, v, l.fake))
	l.do(t, cluster.NewSetFeatureLevel("level", cluster.HardeningCommandLevel), nil)
	return l
}

func (l *liveCluster) kek(t *testing.T, keys secrets.MasterKeys) *secrets.KEK {
	t.Helper()
	k, err := secrets.LoadKEKs(l.dir, keys)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func (l *liveCluster) do(t *testing.T, cmd *pb.Command, err error) {
	t.Helper()
	if err == nil {
		_, err = l.node.Apply(t.Context(), cmd)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func (l *liveCluster) keyring(t *testing.T, keys secrets.MasterKeys) *secrets.Keyring {
	t.Helper()
	kr := secrets.NewKeyring(l.kek(t, keys), l.state.ListSecretKeys)
	if err := kr.Reload(t.Context()); err != nil {
		t.Fatal(err)
	}
	return kr
}

func (l *liveCluster) keys(t *testing.T) []store.SecretKey {
	t.Helper()
	keys, err := l.state.ListSecretKeys(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return keys
}

// TestRotateKEK walks through a master key rotation: it waits for all voters,
// changes nothing in the preview, and afterwards the old key opens nothing.
func TestRotateKEK(t *testing.T) {
	l := newLiveCluster(t)
	ctx := t.Context()
	fresh := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, secrets.KeySize))
	newKeys := secrets.MasterKeys{Key: fresh, Previous: l.masterKey}
	newFP := l.kek(t, newKeys).Fingerprint
	run := func(args ...string) (string, error) {
		env, stdout, _ := backupEnv("")
		err := runRotateKEK(ctx, l.cfg, args, env)
		return stdout.String(), err
	}

	if out, err := run("--yes"); err != nil || !strings.Contains(out, "already use master key") {
		t.Fatalf("without a new key: %q %v", out, err)
	}
	l.cfg.MasterKey, l.cfg.MasterKeyPrevious = newKeys.Key, newKeys.Previous
	if _, err := run("--yes"); err == nil || !strings.Contains(err.Error(), "does not have the new master key") {
		t.Fatalf("voter without the new key: %v", err)
	}
	l.reachable = false
	if _, err := run("--yes"); err == nil || !strings.Contains(err.Error(), "not reachable") {
		t.Fatalf("unreachable voter: %v", err)
	}
	l.reachable = true
	l.voterKeys = append([]string{newFP}, l.voterKeys...)
	if out, err := run(); err != nil || !strings.Contains(out, "preview") {
		t.Fatalf("preview: %q %v", out, err)
	}
	if got := l.keys(t)[0].KEKFingerprint; got == newFP {
		t.Fatal("the preview changed the keys")
	}
	enc, err := l.keyring(t, newKeys).Encrypt([]byte("v"), "a")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run("--yes"); err != nil {
		t.Fatal(err)
	}
	if plain, err := l.keyring(t, secrets.MasterKeys{Key: fresh}).Decrypt(ctx, enc, "a"); err != nil || string(plain) != "v" {
		t.Errorf("value after the rotation = %q %v", plain, err)
	}
	old := secrets.NewKeyring(l.kek(t, secrets.MasterKeys{Key: l.masterKey}), l.state.ListSecretKeys)
	if err := old.Reload(ctx); !errors.Is(err, secrets.ErrKEKMismatch) {
		t.Errorf("old master key: %v, want ErrKEKMismatch", err)
	}
	if out, err := run("--yes"); err != nil || !strings.Contains(out, "no longer needed") {
		t.Errorf("second run: %q %v", out, err)
	}
}

// TestRotateDEK: every stored secret moves to the new data key and stays
// readable; the CA key keeps the old one, which is then not retired.
func TestRotateDEK(t *testing.T) {
	l := newLiveCluster(t)
	ctx := t.Context()
	keys := secrets.MasterKeys{Key: l.masterKey}
	kr := l.keyring(t, keys)
	encrypt := func(v, aad string) string {
		enc, err := kr.Encrypt([]byte(v), aad)
		if err != nil {
			t.Fatal(err)
		}
		return enc
	}
	const tenantID, monitorID, channelID, kid = cluster.DefaultTenantID, "m1", "c1", "kid1"
	urlEnc, err := alert.EncryptURL(kr, channelID, "https://hook.example/x")
	if err != nil {
		t.Fatal(err)
	}
	headers, err := alert.EncryptHeaders(kr, channelID, map[string]string{"X-Key": "h"}, nil, "***")
	if err != nil {
		t.Fatal(err)
	}
	if err := l.state.Update(ctx, func(tx store.StateTx) error {
		return errors.Join(
			tx.PutMonitor(ctx, store.Monitor{TenantID: tenantID, ID: monitorID, Name: "m", Type: "http", IntervalSeconds: 60,
				Config: json.RawMessage(`{"password":"***"}`), Secrets: map[string]string{"/password": encrypt(`"p"`, configsecret.AAD(monitorID, "/password"))}}, 0),
			tx.PutChannel(ctx, store.NotificationChannel{TenantID: tenantID, ID: channelID, Name: "c", Kind: "webhook", URLEnc: urlEnc, WebhookHeaders: headers}, 0),
			tx.PutSigningKey(ctx, store.SigningKey{KID: kid, Alg: "EdDSA", PublicKey: make([]byte, 32), PrivateKeyEnc: encrypt("s", "signing_keys/"+kid+"/private"), CreatedMs: 1}),
		)
	}); err != nil {
		t.Fatal(err)
	}
	before := l.keys(t)

	env, stdout, _ := backupEnv("")
	if err := runRotateDEK(ctx, l.cfg, nil, env); err != nil || len(l.keys(t)) != len(before) {
		t.Fatalf("preview: %v, %d keys", err, len(l.keys(t)))
	}
	if err := runRotateDEK(ctx, l.cfg, []string{"--yes"}, env); err != nil {
		t.Fatalf("rotate: %v\n%s", err, stdout)
	}
	kr = l.keyring(t, keys)
	active := kr.ActiveKeyID()
	if active == before[0].KeyID {
		t.Fatal("the data key did not change")
	}
	m, err := l.state.GetMonitor(ctx, tenantID, monitorID)
	if err != nil {
		t.Fatal(err)
	}
	ch, err := l.state.GetChannel(ctx, tenantID, channelID)
	if err != nil {
		t.Fatal(err)
	}
	signing, err := l.state.ListSigningKeys(ctx)
	if err != nil || len(signing) != 1 {
		t.Fatal(signing, err)
	}
	for name, v := range map[string]string{"monitor": m.Secrets["/password"], "url": ch.URLEnc, "header": ch.WebhookHeaders["X-Key"], "signing key": signing[0].PrivateKeyEnc} {
		if id, _ := secrets.KeyID(v); id != active {
			t.Errorf("%s uses key %q, want %q", name, id, active)
		}
	}
	if cfg, err := configsecret.Resolve(ctx, kr, m.ID, m.Config, m.Secrets); err != nil || string(cfg) != `{"password":"p"}` {
		t.Errorf("monitor config = %s %v", cfg, err)
	}
	if target, err := alert.DecryptTarget(ctx, kr, ch); err != nil || target.URL != "https://hook.example/x" || target.Headers["X-Key"] != "h" {
		t.Errorf("channel = %v", err)
	}
	if !strings.Contains(stdout.String(), "still protects the key of cluster CA") || l.keys(t)[0].RetiredMs != 0 {
		t.Errorf("the key of the CA was retired or not mentioned: %s", stdout)
	}

	// The first new key protects nothing any more after another rotation.
	if err := runRotateDEK(ctx, l.cfg, []string{"--yes"}, env); err != nil {
		t.Fatal(err)
	}
	for _, k := range l.keys(t) {
		if retired := k.RetiredMs != 0; retired != (k.KeyID == active) {
			t.Errorf("key %s retired = %v", k.KeyID, retired)
		}
	}
}

func TestRotateKeysNeedTheLevel(t *testing.T) {
	l := newLiveCluster(t)
	if err := l.state.Update(t.Context(), func(tx store.StateTx) error {
		return tx.SetCommandLevel(t.Context(), cluster.HardeningCommandLevel-1)
	}); err != nil {
		t.Fatal(err)
	}
	env, _, _ := backupEnv("")
	for name, run := range map[string]func(context.Context, config.Config, []string, Env) error{"kek": runRotateKEK, "dek": runRotateDEK} {
		if err := run(t.Context(), l.cfg, []string{"--yes"}, env); err == nil || !strings.Contains(err.Error(), "being updated") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestRotateJWTKeys(t *testing.T) {
	l := newLiveCluster(t)
	ctx := t.Context()
	keys := secrets.MasterKeys{Key: l.masterKey}
	kr := l.keyring(t, keys)
	enc1, err := kr.Encrypt([]byte("s1"), "signing_keys/old-active/private")
	if err != nil {
		t.Fatal(err)
	}
	enc2, err := kr.Encrypt([]byte("s2"), "signing_keys/old-overlap/private")
	if err != nil {
		t.Fatal(err)
	}
	nowMs := time.Now().UnixMilli()
	if err := l.state.Update(ctx, func(tx store.StateTx) error {
		if err := tx.PutSigningKey(ctx, store.SigningKey{
			KID: "old-active", Alg: "EdDSA", PublicKey: make([]byte, 32), PrivateKeyEnc: enc1, CreatedMs: nowMs - 1000,
		}); err != nil {
			return err
		}
		return tx.PutSigningKey(ctx, store.SigningKey{
			KID: "old-overlap", Alg: "EdDSA", PublicKey: make([]byte, 32), PrivateKeyEnc: enc2, CreatedMs: nowMs - 2000, RetiredMs: nowMs - 500,
		})
	}); err != nil {
		t.Fatal(err)
	}

	oidcCfg := l.cfg
	oidcCfg.AuthMode = config.AuthOIDC
	env, stdout, _ := backupEnv("")
	if err := runRotateJWTKeys(ctx, oidcCfg, []string{"--yes"}, env); err == nil || !strings.Contains(err.Error(), "AUTH_MODE=local") {
		t.Fatalf("non-local auth mode: %v", err)
	}

	if err := runRotateJWTKeys(ctx, l.cfg, nil, env); err != nil || !strings.Contains(stdout.String(), "preview") {
		t.Fatalf("preview: %q %v", stdout.String(), err)
	}
	if stored, err := l.state.ListSigningKeys(ctx); err != nil || len(stored) != 2 {
		t.Fatalf("preview changed signing keys: %d %v", len(stored), err)
	}

	stdout.Reset()
	if err := runRotateJWTKeys(ctx, l.cfg, []string{"--yes"}, env); err != nil {
		t.Fatalf("rotate-jwt-keys: %v\n%s", err, stdout.String())
	}
	stored, err := l.state.ListSigningKeys(ctx)
	if err != nil || len(stored) != 3 {
		t.Fatalf("after rotate: %d keys, %v", len(stored), err)
	}
	active := 0
	for _, k := range stored {
		if k.KID == "old-active" || k.KID == "old-overlap" {
			if k.RetiredMs != 1 {
				t.Errorf("old key %s retired_ms = %d, want 1", k.KID, k.RetiredMs)
			}
		} else {
			active++
			if k.RetiredMs != 0 {
				t.Errorf("new key %s retired_ms = %d, want 0", k.KID, k.RetiredMs)
			}
			if id, _ := secrets.KeyID(k.PrivateKeyEnc); id != kr.ActiveKeyID() {
				t.Errorf("new key uses DEK %q, want %q", id, kr.ActiveKeyID())
			}
		}
	}
	if active != 1 {
		t.Errorf("active keys = %d, want 1", active)
	}
}
