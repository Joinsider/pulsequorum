// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package admincli

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"

	"github.com/joinsider/pulsequorum/internal/cluster"
	"github.com/joinsider/pulsequorum/internal/config"
	"github.com/joinsider/pulsequorum/internal/configsecret"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/pki"
	"github.com/joinsider/pulsequorum/internal/secrets"
	"github.com/joinsider/pulsequorum/internal/store"
	"github.com/joinsider/pulsequorum/internal/store/sqlite"
)

type stubClusterClient struct {
	pb.ClusterServiceClient
	rotateResp *pb.RotateCAResponse
	rotateErr  error
	applyResp  *pb.ApplyResponse
	applyErr   error
	applyCalls int
	onApply    func(cmd *pb.Command) (*pb.ApplyResponse, error)
}

func (s *stubClusterClient) RotateCA(context.Context, *pb.RotateCARequest, ...grpc.CallOption) (*pb.RotateCAResponse, error) {
	return s.rotateResp, s.rotateErr
}

func (s *stubClusterClient) Apply(_ context.Context, req *pb.ApplyRequest, _ ...grpc.CallOption) (*pb.ApplyResponse, error) {
	s.applyCalls++
	if s.onApply != nil {
		return s.onApply(req.GetCommand())
	}
	return s.applyResp, s.applyErr
}

func TestParseKeyFlagsAndJoinTokensCoverage(t *testing.T) {
	t.Parallel()
	var stderr bytes.Buffer
	env := Env{Stderr: &stderr, Stdout: &bytes.Buffer{}}

	if _, ok, err := parseKeyFlags("cmd", "usage", []string{"--help"}, env, nil); err != nil || ok {
		t.Fatalf("--help = %v %v", ok, err)
	}
	if _, _, err := parseKeyFlags("cmd", "usage", []string{"--unknown"}, env, nil); err == nil {
		t.Fatal("expected unknown flag error")
	}
	if _, _, err := parseKeyFlags("cmd", "usage", []string{"extra"}, env, nil); err == nil {
		t.Fatal("expected extra arg error")
	}
	var extra bool
	yes, ok, err := parseKeyFlags("cmd", "usage", []string{"--yes", "--extra"}, env, func(fs *flag.FlagSet) {
		fs.BoolVar(&extra, "extra", false, "extra")
	})
	if err != nil || !ok || !yes || !extra {
		t.Fatalf("parseKeyFlags valid = %v %v %v %v", yes, ok, extra, err)
	}

	// parseJoinTokensArgs branches.
	for _, args := range [][]string{
		nil,
		{"unknown"},
		{"list", "--bad"},
		{"list", "extra"},
		{"revoke", "--all", "id1"},
		{"revoke"},
	} {
		if _, _, _, err := parseJoinTokensArgs(args, &stderr); err == nil {
			t.Fatalf("args %v: expected error", args)
		}
	}
	if _, _, _, err := parseJoinTokensArgs([]string{"help"}, &stderr); !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("help err = %v", err)
	}
	if _, _, _, err := parseJoinTokensArgs([]string{"list", "-h"}, &stderr); !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("list -h err = %v", err)
	}

	var out bytes.Buffer
	if err := printJoinTokens(&out, nil, nil); err != nil || !strings.Contains(out.String(), "no open join tokens") {
		t.Fatalf("empty print = %q %v", out.String(), err)
	}
	out.Reset()
	open := map[string]store.JoinToken{
		"j1": {ID: "j1", Role: store.NodeRoleProbe, CreatedMs: 1000, ExpiresMs: 2000},
		"j2": {ID: "j2", Role: store.NodeRoleVoter, TenantID: "t1", CreatedByUserID: "u1", CreatedMs: 1000, ExpiresMs: 2000},
	}
	if err := printJoinTokens(&out, []string{"j1", "j2"}, open); err != nil || !strings.Contains(out.String(), "j2") {
		t.Fatalf("populated print = %q %v", out.String(), err)
	}
}

func TestKeyRotationUnitBranchesCoverage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// votersHaveKey: RPC error, 0 voters, unreachable voter, missing key, non-voter skipped.
	kr := &keyRotation{leader: leaderConn{client: &stubClusterClient{rotateErr: errors.New("rpc fail")}}}
	if err := kr.votersHaveKey(ctx, "fp1"); err == nil {
		t.Fatal("expected RPC error")
	}
	kr.leader.client = &stubClusterClient{rotateResp: &pb.RotateCAResponse{Nodes: []*pb.NodeCertificateInfo{
		{NodeId: "p1", Role: store.NodeRoleProbe},
	}}}
	if err := kr.votersHaveKey(ctx, "fp1"); err == nil || !strings.Contains(err.Error(), "no voters") {
		t.Fatalf("expected no voters error, got %v", err)
	}
	kr.leader.client = &stubClusterClient{rotateResp: &pb.RotateCAResponse{Nodes: []*pb.NodeCertificateInfo{
		{NodeId: "v1", Name: "one", Role: store.NodeRoleVoter, Reachable: false},
		{NodeId: "v2", Name: "two", Role: store.NodeRoleVoter, Reachable: true, KekFingerprints: []string{"other"}},
	}}}
	if err := kr.votersHaveKey(ctx, "fp1"); err == nil || !strings.Contains(err.Error(), "not reachable") || !strings.Contains(err.Error(), "does not have") {
		t.Fatalf("expected missing voter errors, got %v", err)
	}

	// apply error branches.
	kr.src = &backupSource{id: "n1"}
	kr.leader.client = &stubClusterClient{applyErr: errors.New("net err")}
	if _, err := kr.apply(ctx, &pb.Command{}); err == nil {
		t.Fatal("expected apply transport error")
	}
	kr.leader.client = &stubClusterClient{applyResp: &pb.ApplyResponse{ErrorCode: "CONFLICT", ErrorMessage: "stale"}}
	if code, err := kr.apply(ctx, &pb.Command{}); code != "CONFLICT" || err == nil {
		t.Fatalf("expected apply rejection, got %q %v", code, err)
	}

	// runRotateJWTKeys rejects non-local auth mode.
	var stderr bytes.Buffer
	if err := runRotateJWTKeys(ctx, config.Config{AuthMode: config.AuthOIDC}, nil, Env{Stderr: &stderr, Stdout: &bytes.Buffer{}}); err == nil {
		t.Fatal("expected oidc mode rejection")
	}
	if err := runRotateJWTKeys(ctx, config.Config{AuthMode: config.AuthLocal}, []string{"--help"}, Env{Stderr: &stderr, Stdout: &bytes.Buffer{}}); err != nil {
		t.Fatalf("help should return nil: %v", err)
	}
	if err := runRotateKEK(ctx, config.Config{}, []string{"--help"}, Env{Stderr: &stderr, Stdout: &bytes.Buffer{}}); err != nil {
		t.Fatalf("rotate-kek help should return nil: %v", err)
	}
	if err := runRotateDEK(ctx, config.Config{}, []string{"--help"}, Env{Stderr: &stderr, Stdout: &bytes.Buffer{}}); err != nil {
		t.Fatalf("rotate-dek help should return nil: %v", err)
	}
	if err := runJoinTokens(ctx, config.Config{}, []string{"--help"}, Env{Stderr: &stderr, Stdout: &bytes.Buffer{}}); err != nil {
		t.Fatalf("join-tokens help should return nil: %v", err)
	}
}

func TestKeyRotationClusterBranchesCoverage(t *testing.T) {
	l := newLiveCluster(t)
	ctx := t.Context()
	var stdout, stderr bytes.Buffer
	env := Env{Stdout: &stdout, Stderr: &stderr}

	// Create initial data key if newLiveCluster did not seed one.
	if keys, err := l.state.ListSecretKeys(ctx); err == nil && len(keys) == 0 {
		if err := runRotateKEK(ctx, l.cfg, nil, env); err == nil {
			t.Fatal("expected error with no data keys")
		}
		kek := l.kek(t, secrets.MasterKeys{Key: l.masterKey})
		cmd, _, err := cluster.NewSecretKey("init-dek", kek, nil)
		if err != nil {
			t.Fatal(err)
		}
		l.do(t, cmd, nil)
	}

	// rotate-kek already on current master key.
	stdout.Reset()
	if err := runRotateKEK(ctx, l.cfg, nil, env); err != nil || !strings.Contains(stdout.String(), "already use master key") {
		t.Fatalf("rotate-kek noop = %q %v", stdout.String(), err)
	}

	// rotate-dek previews (normal and --reencrypt-only).
	stdout.Reset()
	if err := runRotateDEK(ctx, l.cfg, nil, env); err != nil || !strings.Contains(stdout.String(), "preview") {
		t.Fatalf("rotate-dek preview = %q %v", stdout.String(), err)
	}
	stdout.Reset()
	if err := runRotateDEK(ctx, l.cfg, []string{"--reencrypt-only"}, env); err != nil || !strings.Contains(stdout.String(), "re-encrypt all secrets with this key") {
		t.Fatalf("rotate-dek reencrypt preview = %q %v", stdout.String(), err)
	}
	// rotate-dek --reencrypt-only --yes succeeds on clean cluster.
	stdout.Reset()
	if err := runRotateDEK(ctx, l.cfg, []string{"--reencrypt-only", "--yes"}, env); err != nil {
		t.Fatalf("rotate-dek --reencrypt-only --yes: %v", err)
	}

	// runRotateJWTKeys preview and --yes with overlap key.
	l.cfg.AuthMode = config.AuthLocal
	stdout.Reset()
	if err := runRotateJWTKeys(ctx, l.cfg, nil, env); err != nil || !strings.Contains(stdout.String(), "preview") {
		t.Fatalf("rotate-jwt-keys preview = %q %v", stdout.String(), err)
	}
	stdout.Reset()
	if err := runRotateJWTKeys(ctx, l.cfg, []string{"--yes"}, env); err != nil || !strings.Contains(stdout.String(), "New active signing key") {
		t.Fatalf("rotate-jwt-keys --yes = %q %v", stdout.String(), err)
	}

	// runJoinTokens empty list, unknown revoke, --all empty.
	stdout.Reset()
	if err := runJoinTokens(ctx, l.cfg, []string{"list"}, env); err != nil || !strings.Contains(stdout.String(), "no open join tokens") {
		t.Fatalf("join-tokens list = %q %v", stdout.String(), err)
	}
	if err := runJoinTokens(ctx, l.cfg, []string{"revoke", "missing"}, env); err == nil {
		t.Fatal("expected unknown join token error")
	}
	stdout.Reset()
	if err := runJoinTokens(ctx, l.cfg, []string{"revoke", "--all"}, env); err != nil || !strings.Contains(stdout.String(), "no open join tokens") {
		t.Fatalf("join-tokens revoke --all = %q %v", stdout.String(), err)
	}

	// retireUnused with CA still pointing to old DEK.
	kr := l.keyring(t, secrets.MasterKeys{Key: l.masterKey})
	oldID := kr.ActiveKeyID()
	encOld, err := kr.Encrypt([]byte("ca-key"), "ca")
	if err != nil {
		t.Fatal(err)
	}
	ca, err := pki.NewCA("cid", pki.ECDSAP256, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := l.state.Update(ctx, func(tx store.StateTx) error {
		return tx.PutClusterCA(ctx, store.ClusterCA{
			Fingerprint: pki.Fingerprint(ca.Cert), ClusterID: "cid", CertDER: ca.Cert.Raw,
			KeyEnc: encOld, CreatedMs: time.Now().UnixMilli(), State: store.CAStatePrevious,
		})
	}); err != nil {
		t.Fatal(err)
	}
	stub := &stubClusterClient{applyResp: &pb.ApplyResponse{}}
	rot := &keyRotation{src: &backupSource{id: "n1", state: l.state, node: localNode{}}, leader: leaderConn{client: stub}}
	stdout.Reset()
	if err := rot.retireUnused(ctx, "some-other-active-key", env); err != nil {
		t.Fatalf("retireUnused: %v", err)
	}
	if !strings.Contains(stdout.String(), oldID) {
		t.Fatalf("expected CA DEK warning for %s, got %q", oldID, stdout.String())
	}

	// openKeyRotation rejects bad master key.
	badCfg := l.cfg
	badCfg.MasterKey = "not-a-valid-key"
	if _, err := openKeyRotation(ctx, badCfg, env); err == nil {
		t.Fatal("expected bad master key error")
	}

	// reencryptAll: fatal apply error, CodeConflict retry exhaustion, and retireUnused apply error.
	encMon, err := kr.Encrypt([]byte("header-val"), configsecret.AAD("m1", "/headers/X-A"))
	if err != nil {
		t.Fatal(err)
	}
	if err := l.state.Update(ctx, func(tx store.StateTx) error {
		if err := tx.PutTenant(ctx, store.Tenant{ID: "t1", Name: "one", Plan: "default"}); err != nil {
			return err
		}
		return tx.PutMonitor(ctx, store.Monitor{
			TenantID: "t1", ID: "m1", Name: "m", Type: "http", IntervalSeconds: 60, TimeoutSeconds: 10,
			ConsensusPolicy: "majority", Assignment: store.Assignment{Mode: "all"},
			Config: []byte(`{"url":"https://example.com"}`), Secrets: map[string]string{"/headers/X-A": encMon},
		}, 0)
	}); err != nil {
		t.Fatal(err)
	}
	// Rotate active DEK directly so encMon is stale.
	newCmd, _, err := cluster.NewSecretKey("new-dek-2", l.kek(t, secrets.MasterKeys{Key: l.masterKey}), mustKeys(t, l.state))
	if err != nil {
		t.Fatal(err)
	}
	l.do(t, newCmd, nil)
	krNew := l.keyring(t, secrets.MasterKeys{Key: l.masterKey})

	rot, err = openKeyRotation(ctx, l.cfg, env)
	if err != nil {
		t.Fatal(err)
	}
	defer rot.close()
	origClient := rot.leader.client
	rot.leader.client = &stubClusterClient{applyErr: errors.New("boom")}
	if _, err := rot.reencryptAll(ctx, krNew); err == nil {
		t.Fatal("expected fatal reencrypt error")
	}
	if err := l.state.Update(ctx, func(tx store.StateTx) error {
		return tx.PutSecretKey(ctx, store.SecretKey{KeyID: "unused-dek", WrappedDEK: []byte{1}, KEKFingerprint: "fp", CreatedMs: 1})
	}); err != nil {
		t.Fatal(err)
	}
	if err := rot.retireUnused(ctx, krNew.ActiveKeyID(), env); err == nil {
		t.Fatal("expected retireUnused apply error")
	}
	rot.leader.client = &stubClusterClient{applyResp: &pb.ApplyResponse{ErrorCode: cluster.CodeConflict, ErrorMessage: "busy"}}
	if _, err := rot.reencryptAll(ctx, krNew); err == nil || !strings.Contains(err.Error(), "kept changing") {
		t.Fatalf("expected kept changing error, got %v", err)
	}
	rot.leader.client = origClient
}

func mustKeys(t *testing.T, st *sqlite.StateStore) []store.SecretKey {
	t.Helper()
	keys, err := st.ListSecretKeys(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return keys
}
