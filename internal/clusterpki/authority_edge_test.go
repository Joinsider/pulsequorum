// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package clusterpki

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/joinsider/pulsequorum/internal/cluster"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/pki"
	"github.com/joinsider/pulsequorum/internal/secrets"
	"github.com/joinsider/pulsequorum/internal/store"
	"github.com/joinsider/pulsequorum/internal/store/sqlite"
)

// fakeStore overrides selected reads of the state; everything else is served
// by the real state store.
type fakeStore struct {
	store.State
	cas       []store.ClusterCA
	casErr    error
	casSet    bool
	level     uint32
	levelErr  error
	issued    store.IssuedCert
	issuedErr error
	issuedSet bool
	token     store.JoinToken
	tokenErr  error
	tokenSet  bool
}

func (f *fakeStore) ListClusterCAs(ctx context.Context) ([]store.ClusterCA, error) {
	if f.casSet {
		return f.cas, f.casErr
	}
	if f.casErr != nil {
		return nil, f.casErr
	}
	return f.State.ListClusterCAs(ctx)
}

func (f *fakeStore) CommandLevel(ctx context.Context) (uint32, error) {
	if f.levelErr != nil {
		return 0, f.levelErr
	}
	if f.level != 0 {
		return f.level, nil
	}
	return f.State.CommandLevel(ctx)
}

func (f *fakeStore) GetIssuedCert(ctx context.Context, serial string) (store.IssuedCert, error) {
	if f.issuedSet {
		return f.issued, f.issuedErr
	}
	return f.State.GetIssuedCert(ctx, serial)
}

func (f *fakeStore) GetJoinToken(ctx context.Context, id string) (store.JoinToken, error) {
	if f.tokenSet {
		return f.token, f.tokenErr
	}
	return f.State.GetJoinToken(ctx, id)
}

// withState returns a copy of the authority that reads through fs.
func (e *env) withState(fs *fakeStore) *Authority {
	a := *e.auth
	fs.State = e.state
	a.State = fs
	return &a
}

// hookApplier answers a command itself when hook reports handled.
type hookApplier struct {
	next Applier
	hook func(cmd *pb.Command) (cluster.ApplyResult, error, bool)
}

func (h hookApplier) Apply(ctx context.Context, cmd *pb.Command) (cluster.ApplyResult, error) {
	if res, err, handled := h.hook(cmd); handled {
		return res, err
	}
	return h.next.Apply(ctx, cmd)
}

// emptyEnv is newEnv before the bootstrap: the state holds no CA yet.
func emptyEnv(t *testing.T) *env {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	dir := t.TempDir()
	state, err := sqlite.OpenState(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	node, err := cluster.Start(ctx, cluster.Config{NodeID: uuid.NewString(), Advertise: "n:9443", DataDir: dir,
		Timeout: 200 * time.Millisecond, Logger: slog.New(slog.DiscardHandler), RaftLogLevel: "error"}, state, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = node.Shutdown()
		_ = state.Close()
	})
	if err := cluster.EnsureDefaultTenant(ctx, node, state); err != nil {
		t.Fatal(err)
	}
	kek, err := secrets.LoadKEK("", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("k"), 32)), "")
	if err != nil {
		t.Fatal(err)
	}
	if err := cluster.EnsureSecretKey(ctx, node, state, kek); err != nil {
		t.Fatal(err)
	}
	kr := secrets.NewKeyring(kek, state.ListSecretKeys)
	if err := kr.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	e := &env{ctx: ctx, dir: dir, node: node, state: state, clock: time.Now()}
	e.auth = &Authority{State: state, Cluster: node, Keyring: kr, Now: func() time.Time { return e.clock }}
	if cas, err := state.ListClusterCAs(ctx); err != nil || len(cas) != 0 {
		t.Fatalf("bare state has %d CAs, %v", len(cas), err)
	}
	return e
}

type encryptFail struct{ Keyring }

func (encryptFail) Encrypt([]byte, string) (string, error) { return "", errors.New("hsm offline") }

func TestEnsureErrors(t *testing.T) {
	boom := errors.New("state unreadable")

	t.Run("state read error is returned", func(t *testing.T) {
		e := newEnv(t)
		a := e.withState(&fakeStore{casErr: boom, casSet: true})
		if err := a.Ensure(e.ctx, true); !errors.Is(err, boom) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("follower without CA does nothing", func(t *testing.T) {
		e := newEnv(t)
		a := e.withState(&fakeStore{cas: nil, casSet: true})
		a.Cluster = hookApplier{next: e.node, hook: func(*pb.Command) (cluster.ApplyResult, error, bool) {
			t.Error("follower proposed a CA")
			return cluster.ApplyResult{}, nil, true
		}}
		if err := a.Ensure(e.ctx, false); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("leader without CA creates one and stores its key encrypted", func(t *testing.T) {
		e := emptyEnv(t)
		if err := e.auth.Ensure(e.ctx, true); err != nil {
			t.Fatal(err)
		}
		cas, err := e.state.ListClusterCAs(e.ctx)
		if err != nil || len(cas) != 1 || !secrets.IsEncrypted(cas[0].KeyEnc) {
			t.Fatalf("CAs = %d, %v", len(cas), err)
		}
		if _, _, err := e.auth.Bundle(e.ctx); err != nil {
			t.Fatalf("bundle of the new CA: %v", err)
		}
		// A second leader finds the CA and does nothing.
		if err := e.auth.Ensure(e.ctx, true); err != nil {
			t.Fatal(err)
		}
		if again, _ := e.state.ListClusterCAs(e.ctx); len(again) != 1 {
			t.Fatalf("second Ensure created %d CAs", len(again))
		}
	})

	t.Run("encryption failure leaves no CA", func(t *testing.T) {
		e := emptyEnv(t)
		a := e.withState(&fakeStore{casSet: true})
		a.Keyring = encryptFail{e.auth.Keyring}
		applied := false
		a.Cluster = hookApplier{next: e.node, hook: func(*pb.Command) (cluster.ApplyResult, error, bool) {
			applied = true
			return cluster.ApplyResult{}, nil, true
		}}
		err := a.Ensure(e.ctx, true)
		if err == nil || !strings.Contains(err.Error(), "encrypt CA key") {
			t.Fatalf("err = %v", err)
		}
		if applied {
			t.Fatal("CA stored without an encrypted key")
		}
	})

	t.Run("store error is reported", func(t *testing.T) {
		e := emptyEnv(t)
		a := e.withState(&fakeStore{casSet: true})
		a.Cluster = hookApplier{next: e.node, hook: func(*pb.Command) (cluster.ApplyResult, error, bool) {
			return cluster.ApplyResult{}, cluster.ErrNotApplied, true
		}}
		if err := a.Ensure(e.ctx, true); err == nil || !strings.Contains(err.Error(), "store cluster CA") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("conflict means another leader won", func(t *testing.T) {
		e := emptyEnv(t)
		a := e.withState(&fakeStore{casSet: true})
		a.Cluster = hookApplier{next: e.node, hook: func(*pb.Command) (cluster.ApplyResult, error, bool) {
			return cluster.ApplyResult{Err: &cluster.CommandError{Code: cluster.CodeConflict}}, nil, true
		}}
		if err := a.Ensure(e.ctx, true); err != nil {
			t.Fatalf("conflict treated as error: %v", err)
		}
	})
}

func TestAddNextErrors(t *testing.T) {
	e := newEnv(t)
	before, _ := e.state.ListClusterCAs(e.ctx)

	if _, err := e.auth.AddNext(e.ctx, testActor, pki.Algorithm("rsa-2048"), false, false); err == nil {
		t.Fatal("unknown algorithm accepted")
	}

	noCA := emptyEnv(t)
	if _, err := noCA.auth.AddNext(noCA.ctx, testActor, pki.DefaultAlgorithm, false, false); !errors.Is(err, ErrNoCA) {
		t.Fatalf("no CA: err = %v, want ErrNoCA", err)
	}

	a := e.withState(&fakeStore{})
	a.Cluster = hookApplier{next: e.node, hook: func(*pb.Command) (cluster.ApplyResult, error, bool) {
		return cluster.ApplyResult{}, cluster.ErrNotApplied, true
	}}
	if _, err := a.AddNext(e.ctx, testActor, pki.ECDSAP256, false, false); err == nil || !strings.Contains(err.Error(), "add cluster CA") {
		t.Fatalf("store error: err = %v", err)
	}
	after, _ := e.state.ListClusterCAs(e.ctx)
	if len(after) != len(before) {
		t.Fatalf("CA added despite failure: %d -> %d", len(before), len(after))
	}
}

func TestBundleAndAlgorithmErrors(t *testing.T) {
	e := newEnv(t)
	boom := errors.New("read failed")

	if _, _, err := e.withState(&fakeStore{casErr: boom, casSet: true}).Bundle(e.ctx); !errors.Is(err, boom) {
		t.Errorf("Bundle read error: %v", err)
	}
	if _, err := e.withState(&fakeStore{casErr: boom, casSet: true}).Algorithm(e.ctx); !errors.Is(err, boom) {
		t.Errorf("Algorithm read error: %v", err)
	}
	corrupt := e.withState(&fakeStore{cas: []store.ClusterCA{{Fingerprint: "f", ClusterID: "c1", CertDER: []byte("junk")}}, casSet: true})
	if _, _, err := corrupt.Bundle(e.ctx); err == nil || !strings.Contains(err.Error(), "parse cluster CA") {
		t.Errorf("corrupt CA certificate: err = %v", err)
	}
	empty := e.withState(&fakeStore{casSet: true})
	if _, _, err := empty.Bundle(e.ctx); !errors.Is(err, ErrNoCA) {
		t.Errorf("no CA: err = %v", err)
	}
	if _, err := empty.Algorithm(e.ctx); !errors.Is(err, ErrNoCA) {
		t.Errorf("Algorithm without CA: err = %v", err)
	}
	if alg, err := e.auth.Algorithm(e.ctx); err != nil || alg != pki.DefaultAlgorithm {
		t.Errorf("Algorithm = %v, %v", alg, err)
	}
}

func TestSignerErrors(t *testing.T) {
	e := newEnv(t)
	row, err := e.state.ListClusterCAs(e.ctx)
	if err != nil || len(row) != 1 {
		t.Fatal(err)
	}
	cur := row[0]
	other := freshCA(t, e.currentCA(t).ClusterID())
	otherDER, _ := other.MarshalKey()
	otherEnc, err := e.auth.Keyring.Encrypt(otherDER, caKeyAAD(pki.Fingerprint(other.Cert)))
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		cas     []store.ClusterCA
		casErr  error
		wantErr string
	}{
		{name: "state error", casErr: errors.New("db"), wantErr: "db"},
		{name: "key encrypted for another CA", cas: []store.ClusterCA{{Fingerprint: cur.Fingerprint, ClusterID: cur.ClusterID,
			CertDER: cur.CertDER, KeyEnc: otherEnc}}, wantErr: "decrypt CA key"},
		{name: "key does not match certificate", cas: []store.ClusterCA{{Fingerprint: cur.Fingerprint, ClusterID: cur.ClusterID,
			CertDER: other.Cert.Raw, KeyEnc: cur.KeyEnc}}, wantErr: "does not match"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a := e.withState(&fakeStore{cas: tc.cas, casErr: tc.casErr, casSet: true})
			ca, err := a.signer(e.ctx)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) || ca != nil {
				t.Fatalf("signer: ca=%v err=%v", ca, err)
			}
		})
	}
	// Positive control with the real state.
	if _, err := e.auth.signer(e.ctx); err != nil {
		t.Fatalf("signer with real state: %v", err)
	}
}

func TestIssueAndRecordErrors(t *testing.T) {
	e := newEnv(t)
	node := uuid.NewString()

	t.Run("invalid CSR", func(t *testing.T) {
		if _, err := e.auth.IssueSelf(e.ctx, node, []byte("not a csr")); err == nil {
			t.Fatal("garbage CSR issued")
		}
	})

	t.Run("signer failure", func(t *testing.T) {
		a := e.withState(&fakeStore{casErr: errors.New("gone"), casSet: true})
		if _, err := a.IssueSelf(e.ctx, node, csr(t)); err == nil {
			t.Fatal("issued without a CA")
		}
	})

	t.Run("command level read error", func(t *testing.T) {
		a := e.withState(&fakeStore{levelErr: errors.New("level unreadable")})
		_, err := a.IssueSelf(e.ctx, node, csr(t))
		if err == nil || !strings.Contains(err.Error(), "read command level") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("record failure after rotation level", func(t *testing.T) {
		e.raiseLevel(t)
		a := e.withState(&fakeStore{})
		a.Cluster = hookApplier{next: e.node, hook: func(cmd *pb.Command) (cluster.ApplyResult, error, bool) {
			return cluster.ApplyResult{}, cluster.ErrNotApplied, cmd.GetRecordIssuedCertificate() != nil
		}}
		if _, err := a.IssueSelf(e.ctx, node, csr(t)); err == nil || !strings.Contains(err.Error(), "record issued certificate") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestAcceptLeafErrors(t *testing.T) {
	e := newEnv(t)
	boom := errors.New("state down")
	leaf := issue(t, e.currentCA(t), voter(e.currentCA(t).ClusterID(), "n1"), e.clock).cert
	stranger := issue(t, freshCA(t, "c1"), voter("c1", "n2"), e.clock).cert

	if err := e.withState(&fakeStore{casErr: boom, casSet: true}).AcceptLeaf(e.ctx, leaf); !errors.Is(err, boom) {
		t.Errorf("CA read error: %v", err)
	}

	// Two CAs, issue phase: the introduced emergency CA's certificate is unreadable.
	emergencyBroken := []store.ClusterCA{
		{Fingerprint: "a", CertDER: []byte("junk"), State: store.CAStateActive, Emergency: true},
		{Fingerprint: "b", CertDER: e.currentCA(t).Cert.Raw, State: store.CAStatePrevious},
	}
	if err := e.withState(&fakeStore{cas: emergencyBroken, casSet: true}).AcceptLeaf(e.ctx, leaf); err == nil ||
		!strings.Contains(err.Error(), "parse cluster CA") {
		t.Errorf("broken emergency CA: %v", err)
	}

	// Emergency rotation: a certificate of neither CA is always rejected.
	compromisedCA := e.currentCA(t)
	emergency := []store.ClusterCA{
		{Fingerprint: "a", CertDER: compromisedCA.Cert.Raw, State: store.CAStateActive},
		{Fingerprint: "b", CertDER: freshCA(t, "c1").Cert.Raw, State: store.CAStateNext, Emergency: true},
	}
	fs := &fakeStore{cas: emergency, casSet: true}
	a := e.withState(fs)

	if err := a.AcceptLeaf(e.ctx, stranger); !errors.Is(err, ErrUntrustedLeaf) {
		t.Errorf("stranger: err = %v, want ErrUntrustedLeaf", err)
	}

	// Emergency rotation: a certificate of the compromised CA is checked against the records.
	fs.issuedSet, fs.issuedErr = true, boom
	if err := a.AcceptLeaf(e.ctx, leaf); !errors.Is(err, boom) {
		t.Errorf("record read error: %v", err)
	}
	fs.issuedErr = store.ErrNotFound
	if err := a.AcceptLeaf(e.ctx, leaf); !errors.Is(err, ErrUntrustedLeaf) {
		t.Errorf("unrecorded: %v", err)
	}
	fs.issued = store.IssuedCert{Serial: pki.SerialString(leaf), NodeID: "someone-else", CAFingerprint: "a"}
	fs.issuedErr = nil
	if err := a.AcceptLeaf(e.ctx, leaf); !errors.Is(err, ErrUntrustedLeaf) {
		t.Errorf("record of another node: %v", err)
	}
	fs.issued = store.IssuedCert{Serial: pki.SerialString(leaf), NodeID: "n1", CAFingerprint: "other-ca"}
	if err := a.AcceptLeaf(e.ctx, leaf); !errors.Is(err, ErrUntrustedLeaf) {
		t.Errorf("record of another CA: %v", err)
	}
	fs.issued = store.IssuedCert{Serial: pki.SerialString(leaf), NodeID: "n1", CAFingerprint: "a"}
	if err := a.AcceptLeaf(e.ctx, leaf); err != nil {
		t.Errorf("recorded certificate of its node rejected: %v", err)
	}
}

func TestAcceptLeafIdentityError(t *testing.T) {
	e := newEnv(t)
	ca := e.currentCA(t)
	// A certificate of the emergency-rotation CA set without a valid identity.
	noID := certWithoutIdentityFor(t, ca)
	emergency := []store.ClusterCA{
		{Fingerprint: "a", CertDER: ca.Cert.Raw},
		{Fingerprint: "b", CertDER: freshCA(t, "c1").Cert.Raw, Emergency: true},
	}
	a := e.withState(&fakeStore{cas: emergency, casSet: true})
	if err := a.AcceptLeaf(e.ctx, noID); err == nil {
		t.Fatal("certificate without identity accepted during emergency rotation")
	}
}

// freshCA creates a CA of the default algorithm for the given cluster.
func freshCA(t *testing.T, clusterID string) *pki.CA {
	t.Helper()
	ca, err := pki.NewCA(clusterID, pki.DefaultAlgorithm, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return ca
}

// issuedLeaf is a CA-signed voter certificate with its identity.
type issuedLeaf struct{ cert *x509.Certificate }

func issue(t *testing.T, ca *pki.CA, id pki.Identity, at time.Time) issuedLeaf {
	t.Helper()
	c, err := ca.Issue(csr(t), id, at)
	if err != nil {
		t.Fatal(err)
	}
	return issuedLeaf{cert: c}
}

func voter(clusterID, nodeID string) pki.Identity {
	return pki.Identity{ClusterID: clusterID, NodeID: nodeID, Role: pki.RoleVoter}
}

// certWithoutIdentityFor is signed by the CA but carries no identity URI.
func certWithoutIdentityFor(t *testing.T, ca *pki.CA) *x509.Certificate {
	t.Helper()
	key, err := pki.NewKey(pki.DefaultAlgorithm)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(42), Subject: pkix.Name{CommonName: "bare"},
		NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.Cert, key.Public(), ca.Key)
	if err != nil {
		t.Fatal(err)
	}
	c, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestCreateJoinTokenErrors(t *testing.T) {
	e := newEnv(t)
	tests := []struct {
		name string
		role pki.Role
		ten  string
		ttl  time.Duration
	}{
		{"invalid role", pki.Role("admin"), "", 0},
		{"negative lifetime", pki.RoleVoter, "", -time.Second},
		{"lifetime above maximum", pki.RoleVoter, "", MaxTokenTTL + time.Second},
		{"tenant on voter", pki.RoleVoter, "t1", 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := e.auth.CreateJoinToken(e.ctx, tc.role, tc.ten, tc.ttl); err == nil {
				t.Fatal("accepted")
			}
		})
	}

	t.Run("bundle read error", func(t *testing.T) {
		a := e.withState(&fakeStore{casErr: errors.New("db"), casSet: true})
		if _, _, err := a.CreateJoinToken(e.ctx, pki.RoleVoter, "", 0); err == nil {
			t.Fatal("token created without CA")
		}
	})

	t.Run("join readiness error", func(t *testing.T) {
		a := e.withState(&fakeStore{})
		a.JoinReady = func(context.Context) error { return ErrRotationInProgress }
		if _, _, err := a.CreateJoinToken(e.ctx, pki.RoleVoter, "", 0); !errors.Is(err, ErrRotationInProgress) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("store error", func(t *testing.T) {
		a := e.withState(&fakeStore{})
		a.Cluster = hookApplier{next: e.node, hook: func(*pb.Command) (cluster.ApplyResult, error, bool) {
			return cluster.ApplyResult{}, cluster.ErrNotApplied, true
		}}
		tok, _, err := a.CreateJoinToken(e.ctx, pki.RoleVoter, "", 0)
		if err == nil || tok != "" || !strings.Contains(err.Error(), "store join token") {
			t.Fatalf("tok=%q err=%v", tok, err)
		}
	})

	t.Run("actor is stored with the token", func(t *testing.T) {
		var seen *pb.Actor
		a := e.withState(&fakeStore{})
		a.Cluster = hookApplier{next: e.node, hook: func(cmd *pb.Command) (cluster.ApplyResult, error, bool) {
			seen = cmd.GetActor()
			return cluster.ApplyResult{}, cluster.ErrNotApplied, true
		}}
		_, _, _ = a.CreateJoinTokenFor(e.ctx, pki.RoleProbe, "", 0, testActor)
		if seen == nil || seen.Id != testActor.Id {
			t.Fatalf("actor = %v", seen)
		}
	})
}

// redeemFixture creates a token and returns it with its parts.
func redeemFixture(t *testing.T, e *env, ttl time.Duration) (string, pki.JoinToken) {
	t.Helper()
	token, _, err := e.auth.CreateJoinToken(e.ctx, pki.RoleVoter, "", ttl)
	if err != nil {
		t.Fatal(err)
	}
	tok, err := pki.ParseJoinToken(token)
	if err != nil {
		t.Fatal(err)
	}
	return token, tok
}

func TestRedeemRefusesWithoutSpendingToken(t *testing.T) {
	e := newEnv(t)
	token, tok := redeemFixture(t, e, 0)
	stored, err := e.state.GetJoinToken(e.ctx, tok.ID)
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		auth    *Authority
		token   string
		node    string
		csr     []byte
		wantInv bool
	}{
		{name: "malformed token", auth: e.auth, token: "garbage", node: uuid.NewString(), csr: csr(t), wantInv: true},
		{name: "bundle read error", auth: e.withState(&fakeStore{casErr: errors.New("db"), casSet: true}), token: token, node: uuid.NewString(), csr: csr(t)},
		{name: "token not stored", auth: e.withState(&fakeStore{tokenErr: store.ErrNotFound, tokenSet: true}), token: token, node: uuid.NewString(), csr: csr(t), wantInv: true},
		{name: "token read error", auth: e.withState(&fakeStore{tokenErr: errors.New("db"), tokenSet: true}), token: token, node: uuid.NewString(), csr: csr(t)},
		{name: "token already used", auth: e.withState(&fakeStore{token: store.JoinToken{ID: tok.ID, SecretHash: stored.SecretHash, Role: "voter", UsedMs: 1, ExpiresMs: e.clock.Add(time.Hour).UnixMilli()}, tokenSet: true}), token: token, node: uuid.NewString(), csr: csr(t), wantInv: true},
		{name: "token expired by the clock", auth: e.withState(&fakeStore{token: store.JoinToken{ID: tok.ID, SecretHash: stored.SecretHash, Role: "voter", ExpiresMs: e.clock.Add(-time.Second).UnixMilli()}, tokenSet: true}), token: token, node: uuid.NewString(), csr: csr(t), wantInv: true},
		{name: "node ID not a UUID", auth: e.auth, token: token, node: "node-1", csr: csr(t)},
		{name: "CSR for another algorithm", auth: e.auth, token: token, node: uuid.NewString(), csr: csrOf(t, pki.ECDSAP256)},
		{name: "CSR garbage", auth: e.auth, token: token, node: uuid.NewString(), csr: []byte("nope")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			issued, err := tc.auth.Redeem(e.ctx, tc.token, tc.node, tc.csr)
			if err == nil || issued.Leaf != nil {
				t.Fatalf("redeemed: %+v, %v", issued.Identity, err)
			}
			if tc.wantInv && !errors.Is(err, ErrInvalidToken) {
				t.Fatalf("err = %v, want ErrInvalidToken", err)
			}
			if after, _ := e.state.GetJoinToken(e.ctx, tok.ID); after.UsedMs != 0 {
				t.Fatal("token spent by a refused request")
			}
		})
	}
}

func TestRedeemApplyOutcomes(t *testing.T) {
	tests := []struct {
		name    string
		result  cluster.ApplyResult
		err     error
		wantErr error
		wantSub string
	}{
		{name: "command rejected", err: nil, result: cluster.ApplyResult{Err: &cluster.CommandError{Code: "x", Message: "y"}}, wantErr: ErrInvalidToken},
		{name: "not applied keeps token", err: cluster.ErrNotApplied, wantErr: ErrTokenNotSpent},
		{name: "other failure", err: errors.New("raft gone"), wantSub: "redeem join token"},
		{name: "duplicate request", result: cluster.ApplyResult{Duplicate: true, Result: json.RawMessage(`{"role":"voter"}`)}, wantErr: ErrInvalidToken},
		{name: "result not JSON", result: cluster.ApplyResult{Result: json.RawMessage(`{`)}, wantSub: "redeem join token"},
		{name: "granted role differs", result: cluster.ApplyResult{Result: json.RawMessage(`{"role":"probe"}`)}, wantErr: ErrInvalidToken},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			token, tok := redeemFixture(t, e, 0)
			a := e.withState(&fakeStore{})
			a.Cluster = hookApplier{next: e.node, hook: func(cmd *pb.Command) (cluster.ApplyResult, error, bool) {
				if cmd.GetRedeemJoinToken() == nil {
					return cluster.ApplyResult{}, nil, false
				}
				return tc.result, tc.err, true
			}}
			_, err := a.Redeem(e.ctx, token, uuid.NewString(), csr(t))
			if err == nil {
				t.Fatal("redeemed")
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if tc.wantSub != "" && !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("err = %v, want %q", err, tc.wantSub)
			}
			if strings.Contains(err.Error(), tok.Secret) {
				t.Fatal("error leaks the join token secret")
			}
		})
	}
}

func TestRedeemRecordFailureKeepsToken(t *testing.T) {
	e := newEnv(t)
	token, tok := redeemFixture(t, e, 0)
	e.raiseLevel(t) // certificates are recorded from here on
	a := e.withState(&fakeStore{})
	a.Cluster = hookApplier{next: e.node, hook: func(cmd *pb.Command) (cluster.ApplyResult, error, bool) {
		return cluster.ApplyResult{}, errors.New("leader changed"), cmd.GetRecordIssuedCertificate() != nil
	}}
	_, err := a.Redeem(e.ctx, token, uuid.NewString(), csr(t))
	if !errors.Is(err, ErrTokenNotSpent) {
		t.Fatalf("err = %v, want ErrTokenNotSpent", err)
	}
	if after, _ := e.state.GetJoinToken(e.ctx, tok.ID); after.UsedMs != 0 {
		t.Fatal("token spent although the certificate was not recorded")
	}
}

func TestRenewErrors(t *testing.T) {
	e := newEnv(t)
	ca := e.currentCA(t)
	clusterID := ca.ClusterID()
	n1 := issue(t, ca, voter(clusterID, "n1"), e.clock)
	n2 := issue(t, ca, voter(clusterID, "n2"), e.clock)
	peer := voter(clusterID, "n1")

	t.Run("bundle read error", func(t *testing.T) {
		a := e.withState(&fakeStore{casErr: errors.New("db"), casSet: true})
		if _, err := a.Renew(e.ctx, peer, n1.cert, csr(t)); err == nil {
			t.Fatal("renewed without CA")
		}
	})

	t.Run("no current certificate with several CAs", func(t *testing.T) {
		e2 := newEnv(t)
		e2.raiseLevel(t)
		e2.addCA(t, false)
		if _, err := e2.auth.Renew(e2.ctx, peer, nil, csr(t)); !errors.Is(err, ErrUntrustedLeaf) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("current certificate of another identity", func(t *testing.T) {
		if _, err := e.auth.Renew(e.ctx, peer, n2.cert, csr(t)); !errors.Is(err, ErrUntrustedLeaf) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("current certificate from a foreign CA", func(t *testing.T) {
		foreign := issue(t, freshCA(t, clusterID), voter(clusterID, "n1"), e.clock)
		if _, err := e.auth.Renew(e.ctx, peer, foreign.cert, csr(t)); !errors.Is(err, ErrUntrustedLeaf) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("emergency rule rejects the current certificate", func(t *testing.T) {
		emergency := []store.ClusterCA{
			{Fingerprint: "a", CertDER: ca.Cert.Raw},
			{Fingerprint: "b", CertDER: freshCA(t, clusterID).Cert.Raw, Emergency: true},
		}
		a := e.withState(&fakeStore{cas: emergency, casSet: true})
		if _, err := a.Renew(e.ctx, peer, n1.cert, csr(t)); !errors.Is(err, ErrUntrustedLeaf) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("invalid CSR", func(t *testing.T) {
		if _, err := e.auth.Renew(e.ctx, peer, n1.cert, []byte("bad")); err == nil {
			t.Fatal("renewed with a garbage CSR")
		}
	})

	t.Run("premature renewal limit rejects after max unexpired active-CA certs", func(t *testing.T) {
		e3 := newEnv(t)
		e3.raiseLevel(t)
		ca3 := e3.currentCA(t)
		p3 := voter(ca3.ClusterID(), "n-cap")
		first, err := e3.auth.IssueSelf(e3.ctx, p3.NodeID, csr(t))
		if err != nil {
			t.Fatal(err)
		}
		cur := first.Leaf
		for i := 1; i < maxActiveUnexpiredCertsPerNode; i++ {
			next, err := e3.auth.Renew(e3.ctx, p3, cur, csr(t))
			if err != nil {
				t.Fatalf("premature renew %d failed: %v", i, err)
			}
			cur = next.Leaf
		}
		if _, err := e3.auth.Renew(e3.ctx, p3, cur, csr(t)); !errors.Is(err, ErrRenewalLimitExceeded) {
			t.Fatalf("err = %v, want ErrRenewalLimitExceeded", err)
		}
	})
}

func TestRevokeErrors(t *testing.T) {
	e := newEnv(t)
	ca := e.currentCA(t)
	c := issue(t, ca, voter(ca.ClusterID(), "n1"), e.clock).cert
	if err := e.auth.Revoke(e.ctx, certWithoutIdentityFor(t, ca)); err == nil {
		t.Fatal("revoked a certificate without identity")
	}
	a := e.withState(&fakeStore{})
	a.Cluster = hookApplier{next: e.node, hook: func(cmd *pb.Command) (cluster.ApplyResult, error, bool) {
		return cluster.ApplyResult{}, cluster.ErrNotApplied, cmd.GetRevokeCertificate() != nil
	}}
	if err := a.Revoke(e.ctx, c); err == nil || !strings.Contains(err.Error(), "revoke certificate") {
		t.Fatalf("err = %v", err)
	}
	if err := e.auth.Revoke(e.ctx, c); err != nil {
		t.Fatalf("revoke: %v", err)
	}
}

// Without a clock the authority reads the wall clock.
func TestAuthorityDefaultClock(t *testing.T) {
	before := time.Now()
	got := (&Authority{}).now()
	if got.Before(before) || got.After(time.Now().Add(time.Second)) {
		t.Fatalf("default clock = %v, not near %v", got, before)
	}
}
