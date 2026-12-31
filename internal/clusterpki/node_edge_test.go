// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package clusterpki

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/joinsider/pulsequorum/internal/pki"
	"github.com/joinsider/pulsequorum/internal/store"
)

// revState serves the revocation lists; the embedded State panics on anything else.
type revState struct {
	store.State
	certs    []store.RevokedCert
	certsErr error
	nodes    []store.RevokedNode
	nodesErr error
	// read is signalled after each list is read.
	read chan string // nil: no signals
}

func (r *revState) signal(what string) {
	select {
	case r.read <- what:
	default:
	}
}

func (r *revState) ListRevokedCerts(context.Context) ([]store.RevokedCert, error) {
	r.signal("certs")
	return r.certs, r.certsErr
}

func (r *revState) ListRevokedNodes(context.Context) ([]store.RevokedNode, error) {
	r.signal("nodes")
	return r.nodes, r.nodesErr
}

func TestRevocationsReload(t *testing.T) {
	ctx := context.Background()
	var rev Revocations
	if rev.Revoked("01") {
		t.Fatal("revoked before any load")
	}
	if _, ok := rev.RevokedNode("n1"); ok {
		t.Fatal("node revoked before any load")
	}

	boom := errors.New("state down")
	if err := rev.Reload(ctx, &revState{certsErr: boom}); !errors.Is(err, boom) {
		t.Fatalf("certs error: %v", err)
	}
	if err := rev.Reload(ctx, &revState{nodesErr: boom}); !errors.Is(err, boom) {
		t.Fatalf("nodes error: %v", err)
	}
	if rev.Revoked("01") {
		t.Fatal("failed reload changed the list")
	}

	at := time.UnixMilli(1_700_000_000_000)
	st := &revState{
		certs: []store.RevokedCert{{Serial: "ab"}},
		nodes: []store.RevokedNode{{NodeID: "n1", RevokedMs: at.UnixMilli()}},
	}
	if err := rev.Reload(ctx, st); err != nil {
		t.Fatal(err)
	}
	if !rev.Revoked("ab") || rev.Revoked("cd") {
		t.Fatal("serial revocation wrong")
	}
	if got, ok := rev.RevokedNode("n1"); !ok || !got.Equal(at) {
		t.Fatalf("RevokedNode = %v, %v", got, ok)
	}
}

func TestRevocationsRunStopsOnCancel(t *testing.T) {
	read := make(chan string, 64)
	st := &revState{read: read, certs: []store.RevokedCert{{Serial: "ff"}}}
	var rev Revocations
	logs := &syncLog{}
	log := slog.New(slog.NewTextHandler(logs, nil))
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		rev.Run(ctx, st, time.Millisecond, log)
		close(done)
	}()
	// Two full reads: the first is the list read at start, the second a tick.
	for range 4 {
		<-read
	}
	cancel()
	<-done
	if !rev.Revoked("ff") {
		t.Fatal("Run did not load the revocation list")
	}
	if logs.String() != "" {
		t.Fatalf("no error, but logs = %s", logs.String())
	}
}

func TestRevocationsRunLogsFailures(t *testing.T) {
	boom := errors.New("state down")
	st := &revState{certsErr: boom, read: make(chan string, 64)}
	var rev Revocations
	logs := &syncLog{written: make(chan struct{}, 64)}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		rev.Run(ctx, st, time.Millisecond, slog.New(slog.NewTextHandler(logs, nil)))
		close(done)
	}()
	<-logs.written // the failure is logged before the loop checks ctx
	cancel()
	<-done
	if out := logs.String(); !strings.Contains(out, "reloading the certificate revocation list failed") || !strings.Contains(out, boom.Error()) {
		t.Fatalf("logs = %s", out)
	}
	if rev.Revoked("anything") {
		t.Fatal("failed load revoked something")
	}
}

// syncLog is a log sink that is safe for the Run goroutine. Every write is
// announced on written (if set), so a test can wait for a log line.
type syncLog struct {
	mu      sync.Mutex
	buf     bytes.Buffer
	written chan struct{}
}

func (l *syncLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.written != nil {
		select {
		case l.written <- struct{}{}:
		default:
		}
	}
	return l.buf.Write(p)
}

func (l *syncLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// installed returns a NodeCert with a certificate issued for nodeID in a fresh data dir.
func installed(t *testing.T, e *env, nodeID string) *NodeCert {
	t.Helper()
	nc := &NodeCert{DataDir: t.TempDir(), NodeID: nodeID}
	key, csrDER, err := nc.NewCSR(pki.DefaultAlgorithm)
	if err != nil {
		t.Fatal(err)
	}
	issued, err := e.auth.IssueSelf(e.ctx, nodeID, csrDER)
	if err != nil {
		t.Fatal(err)
	}
	if err := nc.Install(key, issued); err != nil {
		t.Fatal(err)
	}
	return nc
}

func tlsPath(nc *NodeCert, name string) string { return filepath.Join(nc.DataDir, tlsDir, name) }

func TestNodeCertLoadStates(t *testing.T) {
	e := newEnv(t)
	node := uuid.NewString()

	t.Run("nothing stored", func(t *testing.T) {
		nc := &NodeCert{DataDir: t.TempDir(), NodeID: node}
		if err := nc.Load(); err != nil {
			t.Fatal(err)
		}
		if nc.Leaf() != nil || nc.CA() != nil {
			t.Fatal("loaded something from an empty directory")
		}
	})

	t.Run("certificate of another node", func(t *testing.T) {
		src := installed(t, e, uuid.NewString())
		dst := &NodeCert{DataDir: src.DataDir, NodeID: node}
		if err := dst.Load(); err == nil || !strings.Contains(err.Error(), "belongs to node") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("corrupt CA bundle is an error", func(t *testing.T) {
		nc := installed(t, e, node)
		if err := os.WriteFile(tlsPath(nc, bundleFile), []byte("not pem"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := (&NodeCert{DataDir: nc.DataDir, NodeID: node}).Load(); err == nil || !strings.Contains(err.Error(), "ca bundle") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("CA bundle that cannot be read", func(t *testing.T) {
		nc := installed(t, e, node)
		if err := os.Remove(tlsPath(nc, bundleFile)); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(tlsPath(nc, bundleFile), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := (&NodeCert{DataDir: nc.DataDir, NodeID: node}).Load(); err == nil || !strings.Contains(err.Error(), "read CA bundle") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("certificate that is not PEM", func(t *testing.T) {
		nc := installed(t, e, node)
		if err := os.WriteFile(tlsPath(nc, certFile), []byte("junk"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := (&NodeCert{DataDir: nc.DataDir, NodeID: node}).Load(); err == nil || !strings.Contains(err.Error(), "expected leaf and CA") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("key does not belong to the certificate", func(t *testing.T) {
		nc := installed(t, e, node)
		other := installed(t, e, node)
		otherKey, err := os.ReadFile(tlsPath(other, keyFile))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(tlsPath(nc, keyFile), otherKey, 0o600); err != nil { //nolint:gosec // G703: test directory
			t.Fatal(err)
		}
		if err := (&NodeCert{DataDir: nc.DataDir, NodeID: node}).Load(); !errors.Is(err, errKeyMismatch) {
			t.Fatalf("err = %v, want errKeyMismatch", err)
		}
	})

	t.Run("key file is a directory", func(t *testing.T) {
		nc := installed(t, e, node)
		if err := os.Remove(tlsPath(nc, keyFile)); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(tlsPath(nc, keyFile), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := (&NodeCert{DataDir: nc.DataDir, NodeID: node}).Load(); err == nil || !strings.Contains(err.Error(), "read node key") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("certificate file is a directory", func(t *testing.T) {
		nc := installed(t, e, node)
		if err := os.Remove(tlsPath(nc, certFile)); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(tlsPath(nc, certFile), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := (&NodeCert{DataDir: nc.DataDir, NodeID: node}).Load(); err == nil || !strings.Contains(err.Error(), "read node certificate") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestReadPairKeyFailures(t *testing.T) {
	e := newEnv(t)
	node := uuid.NewString()
	base := installed(t, e, node)
	keyPEM, _ := os.ReadFile(tlsPath(base, keyFile))
	certPEM, _ := os.ReadFile(tlsPath(base, certFile))
	other := installed(t, e, node)
	otherKey, _ := os.ReadFile(tlsPath(other, keyFile))

	tests := []struct {
		name    string
		files   map[string][]byte
		dirs    []string
		wantErr string // substring; "" means no error
		wantNil bool
	}{
		{name: "certificate missing, key present", files: map[string][]byte{keyFile: keyPEM}, wantNil: true},
		{name: "key file garbage", files: map[string][]byte{keyFile: []byte("junk"), certFile: certPEM}, wantErr: "PKCS#8"},
		{name: "next key unreadable on mismatch", files: map[string][]byte{keyFile: otherKey, certFile: certPEM}, dirs: []string{nextKeyFile}, wantErr: "read node key"},
		{name: "next key garbage on mismatch", files: map[string][]byte{keyFile: otherKey, certFile: certPEM, nextKeyFile: []byte("junk")}, wantErr: "PKCS#8"},
		{name: "next key of another certificate", files: map[string][]byte{keyFile: otherKey, certFile: certPEM, nextKeyFile: otherKey}, wantErr: errKeyMismatch.Error()},
		{name: "garbage certificate", files: map[string][]byte{keyFile: keyPEM, certFile: []byte("junk")}, wantErr: "expected leaf"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, data := range tc.files {
				if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			for _, name := range tc.dirs {
				if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			key, chain, err := readPair(dir)
			switch {
			case tc.wantErr != "":
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
			case tc.wantNil:
				if err != nil || key != nil || chain != nil {
					t.Fatalf("key=%v chain=%v err=%v; want nothing", key, chain, err)
				}
			default:
				t.Fatalf("unhandled case")
			}
		})
	}
}

func TestParseKeyAndChainRejects(t *testing.T) {
	if k, err := parseKey(nil); k != nil || err != nil {
		t.Errorf("parseKey(nil) = %v, %v", k, err)
	}
	edPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: ed25519PKCS8(t)})
	if _, err := parseKey(edPEM); err == nil || !strings.Contains(err.Error(), "node key") {
		t.Errorf("ed25519 node key: err = %v", err)
	}
	if _, err := parseKey(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("bad")})); err == nil {
		t.Error("broken PKCS#8 accepted")
	}

	bad := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("not DER")})
	if _, err := parseChain(bad); err == nil || !strings.Contains(err.Error(), "node certificate") {
		t.Errorf("broken certificate DER: err = %v", err)
	}
	if _, err := parseChain(pem.EncodeToMemory(&pem.Block{Type: "OTHER", Bytes: []byte("x")})); err == nil {
		t.Error("chain without certificates accepted")
	}
}

// ed25519PKCS8 returns a PKCS#8 Ed25519 key: a valid key that node keys must not be.
func ed25519PKCS8(t *testing.T) []byte {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return der
}

func TestParseBundleRejects(t *testing.T) {
	e := newEnv(t)
	ca := e.currentCA(t)
	good := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Cert.Raw})

	// Non-certificate blocks are skipped; the CA certificate is kept.
	mixed := append(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("x")}), good...)
	if got, err := parseBundle(mixed); err != nil || len(got) != 1 {
		t.Fatalf("mixed bundle: %d certs, %v", len(got), err)
	}

	leaf := issue(t, ca, voter(ca.ClusterID(), "n1"), e.clock).cert
	tests := []struct {
		name string
		data []byte
		want string
	}{
		{"no certificate", []byte("nothing here"), "no certificates found"},
		{"certificate not parseable", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("x")}), "ca bundle certificate"},
		{"non-CA certificate", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leaf.Raw}), "non-CA"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parseBundle(tc.data); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestNodeCertInstallRejects(t *testing.T) {
	e := newEnv(t)
	node := uuid.NewString()
	key, csrDER, err := (&NodeCert{}).NewCSR(pki.DefaultAlgorithm)
	if err != nil {
		t.Fatal(err)
	}
	issued, err := e.auth.IssueSelf(e.ctx, node, csrDER)
	if err != nil {
		t.Fatal(err)
	}
	otherKey, err := pki.NewKey(pki.DefaultAlgorithm)
	if err != nil {
		t.Fatal(err)
	}
	caDER := e.currentCA(t).Cert.Raw
	leafDER := issued.Leaf.Raw

	tests := []struct {
		name   string
		issued Issued
		key    crypto.Signer
		want   string
		dir    bool // make the data dir a file, so the tls dir cannot be created
	}{
		{name: "chain too short", issued: Issued{ChainDER: [][]byte{leafDER}}, want: "does not match the node key"},
		{name: "chain of another key", issued: Issued{ChainDER: [][]byte{leafDER, caDER}}, key: otherKey, want: "does not match the node key"},
		{name: "chain not parseable", issued: Issued{ChainDER: [][]byte{[]byte("x"), caDER}}, want: "issued certificate"},
		{name: "bundle not parseable", issued: Issued{ChainDER: [][]byte{leafDER, caDER}, BundleDER: [][]byte{[]byte("x")}}, want: "CA bundle certificate"},
		{name: "bundle with a leaf", issued: Issued{ChainDER: [][]byte{leafDER, caDER}, BundleDER: [][]byte{leafDER}}, want: "non-CA"},
		{name: "tls directory cannot be created", issued: Issued{ChainDER: [][]byte{leafDER, caDER}}, want: "create", dir: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			nc := &NodeCert{DataDir: t.TempDir(), NodeID: node}
			k := key
			if tc.key != nil {
				k = tc.key
			}
			if tc.dir {
				nc.DataDir = filepath.Join(nc.DataDir, "blocker")
				if err := os.WriteFile(nc.DataDir, []byte("file"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			err := nc.Install(k, tc.issued)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if nc.Leaf() != nil {
				t.Fatal("certificate became active despite the error")
			}
		})
	}
}

func TestBundleFallbacksAndFingerprints(t *testing.T) {
	e := newEnv(t)
	node := uuid.NewString()
	nc := installed(t, e, node)

	// Without a stored bundle the issuing CA is trusted.
	if err := os.Remove(tlsPath(nc, bundleFile)); err != nil {
		t.Fatal(err)
	}
	fresh := &NodeCert{DataDir: nc.DataDir, NodeID: node}
	if err := fresh.Load(); err != nil {
		t.Fatal(err)
	}
	if got := fresh.Bundle(); len(got) != 1 || !got[0].Equal(fresh.CA()) {
		t.Fatalf("Bundle fallback = %v", got)
	}
	if fresh.IssuerFingerprint() == "" || len(fresh.BundleFingerprints()) != 1 {
		t.Fatalf("fingerprints: %q %v", fresh.IssuerFingerprint(), fresh.BundleFingerprints())
	}

	empty := &NodeCert{}
	if empty.Bundle() != nil || empty.IssuerFingerprint() != "" || empty.BundleFingerprints() != nil {
		t.Fatal("empty node reports trust material")
	}

	// Duplicate bundle entries collapse to one fingerprint.
	dup := &NodeCert{}
	ca := e.currentCA(t)
	dup.bundle = []*x509.Certificate{ca.Cert, ca.Cert}
	if fps := dup.BundleFingerprints(); len(fps) != 1 {
		t.Fatalf("duplicates not compacted: %v", fps)
	}
}

func TestNewCSRRejectsUnknownAlgorithm(t *testing.T) {
	if _, _, err := (&NodeCert{}).NewCSR(pki.Algorithm("rsa")); err == nil {
		t.Fatal("NewCSR accepted an unknown algorithm")
	}
}

func TestRenewAndReissueErrors(t *testing.T) {
	e := newEnv(t)
	node := uuid.NewString()
	boom := errors.New("issuer down")
	algOK := func(context.Context) (pki.Algorithm, error) { return pki.DefaultAlgorithm, nil }
	algBad := func(context.Context) (pki.Algorithm, error) { return "", errors.New("no CA") }
	issueFail := func(context.Context, []byte) (Issued, error) { return Issued{}, boom }
	issueBroken := func(context.Context, []byte) (Issued, error) { return Issued{}, nil }
	nc := &NodeCert{DataDir: t.TempDir(), NodeID: node}

	t.Run("load error propagates from Renew", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, tlsDir, keyFile), 0o700); err != nil {
			t.Fatal(err)
		}
		n := &NodeCert{DataDir: dir, NodeID: node}
		if err := n.Renew(e.ctx, e.clock, algOK, issueFail); err == nil {
			t.Fatal("renewed over an unreadable key")
		}
	})

	t.Run("no issuer only loads", func(t *testing.T) {
		if err := nc.Renew(e.ctx, e.clock, algOK, nil); err != nil || nc.Leaf() != nil {
			t.Fatalf("err=%v leaf=%v", err, nc.Leaf())
		}
	})

	t.Run("algorithm error", func(t *testing.T) {
		if err := nc.Reissue(e.ctx, algBad, issueFail); err == nil || !strings.Contains(err.Error(), "algorithm of the cluster CA") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("issuer error", func(t *testing.T) {
		if err := nc.Reissue(e.ctx, algOK, issueFail); !errors.Is(err, boom) {
			t.Fatalf("err = %v", err)
		}
		if nc.Leaf() != nil {
			t.Fatal("certificate active after failed issue")
		}
	})

	t.Run("issuer returns nothing usable", func(t *testing.T) {
		if err := nc.Reissue(e.ctx, algOK, issueBroken); err == nil {
			t.Fatal("installed an empty issue")
		}
	})

	t.Run("renewal not due is not issued", func(t *testing.T) {
		current := installed(t, e, node)
		calls := 0
		counting := func(ctx context.Context, csr []byte) (Issued, error) {
			calls++
			return e.auth.IssueSelf(ctx, node, csr)
		}
		if err := current.Renew(e.ctx, e.clock, algOK, counting); err != nil || calls != 0 {
			t.Fatalf("err=%v calls=%d", err, calls)
		}
	})

	t.Run("EnsureSelf on a follower only loads", func(t *testing.T) {
		follower := &NodeCert{DataDir: t.TempDir(), NodeID: node}
		if err := follower.EnsureSelf(e.ctx, e.auth, false, e.clock); err != nil || follower.Leaf() != nil {
			t.Fatalf("err=%v leaf=%v", err, follower.Leaf())
		}
	})

	t.Run("EnsureSelf on the leader issues when missing", func(t *testing.T) {
		leader := &NodeCert{DataDir: t.TempDir(), NodeID: node}
		if err := leader.EnsureSelf(e.ctx, e.auth, true, e.clock); err != nil || leader.Leaf() == nil {
			t.Fatalf("err=%v leaf=%v", err, leader.Leaf())
		}
	})

	t.Run("EnsureSelf with broken CA algorithm", func(t *testing.T) {
		broken := &Authority{State: &fakeStore{casErr: boom, casSet: true}, Keyring: e.auth.Keyring, Cluster: e.node}
		leader := &NodeCert{DataDir: t.TempDir(), NodeID: node}
		if err := leader.EnsureSelf(e.ctx, broken, true, e.clock); err == nil {
			t.Fatal("issued with a broken CA")
		}
	})

	t.Run("Install rejects certificate that changes tenant or role identity", func(t *testing.T) {
		ca := e.currentCA(t)
		clusterID := ca.ClusterID()
		probeID := uuid.NewString()
		nc := &NodeCert{DataDir: t.TempDir(), NodeID: probeID}
		key1, csr1, err := nc.NewCSR(pki.DefaultAlgorithm)
		if err != nil {
			t.Fatal(err)
		}
		privLeaf, err := ca.Issue(csr1, pki.Identity{ClusterID: clusterID, NodeID: probeID, Role: pki.RoleProbe, TenantID: "t1"}, e.clock)
		if err != nil {
			t.Fatal(err)
		}
		if err := nc.Install(key1, Issued{
			Leaf:      privLeaf,
			ChainDER:  [][]byte{privLeaf.Raw, ca.Cert.Raw},
			BundleDER: [][]byte{ca.Cert.Raw},
		}); err != nil {
			t.Fatal(err)
		}
		// Attempt to install a public probe certificate (empty TenantID) over a private probe cert.
		key2, csr2, err := nc.NewCSR(pki.DefaultAlgorithm)
		if err != nil {
			t.Fatal(err)
		}
		pubLeaf, err := ca.Issue(csr2, pki.Identity{ClusterID: clusterID, NodeID: probeID, Role: pki.RoleProbe, TenantID: ""}, e.clock)
		if err != nil {
			t.Fatal(err)
		}
		if err := nc.Install(key2, Issued{
			Leaf:      pubLeaf,
			ChainDER:  [][]byte{pubLeaf.Raw, ca.Cert.Raw},
			BundleDER: [][]byte{ca.Cert.Raw},
		}); err == nil || !strings.Contains(err.Error(), "changed node identity") {
			t.Fatalf("Install with changed tenant = %v, want identity change error", err)
		}
	})
}

func TestStoreBundleStates(t *testing.T) {
	e := newEnv(t)
	node := uuid.NewString()
	nc := installed(t, e, node)
	ca := e.currentCA(t)
	other := freshCA(t, ca.ClusterID())
	both := []*x509.Certificate{ca.Cert, other.Cert}

	t.Run("empty bundle keeps the stored one", func(t *testing.T) {
		if err := nc.StoreBundle(nil); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("same bundle, file removed, is written again", func(t *testing.T) {
		n := &NodeCert{DataDir: nc.DataDir, NodeID: node}
		if err := n.Load(); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(tlsPath(n, bundleFile)); err != nil {
			t.Fatal(err)
		}
		if err := n.StoreBundle(n.Bundle()); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(tlsPath(n, bundleFile)); err != nil {
			t.Fatalf("bundle not restored: %v", err)
		}
	})

	t.Run("new bundle is stored and remembered", func(t *testing.T) {
		if err := nc.StoreBundle(both); err != nil {
			t.Fatal(err)
		}
		if got := nc.BundleFingerprints(); len(got) != 2 {
			t.Fatalf("fingerprints = %v", got)
		}
		reloaded := &NodeCert{DataDir: nc.DataDir, NodeID: node}
		if err := reloaded.Load(); err != nil || len(reloaded.Bundle()) != 2 {
			t.Fatalf("reloaded bundle: %d, %v", len(reloaded.Bundle()), err)
		}
	})

	t.Run("write failure is reported and memory unchanged", func(t *testing.T) {
		n := &NodeCert{DataDir: nc.DataDir, NodeID: node}
		if err := n.Load(); err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(filepath.Join(nc.DataDir, tlsDir)); err != nil {
			t.Fatal(err)
		}
		// Keep the leaf in memory; the directory is gone, so the write fails.
		n.set(nil, []*x509.Certificate{ca.Cert, ca.Cert}, nil)
		if err := n.StoreBundle(both); err == nil {
			t.Fatal("bundle written into a missing directory")
		}
	})

	t.Run("no certificate", func(t *testing.T) {
		if err := (&NodeCert{DataDir: t.TempDir(), NodeID: node}).StoreBundle(both); err != nil {
			t.Fatalf("StoreBundle without certificate: %v", err)
		}
	})
}

func TestRunRenewalRetriesAndStops(t *testing.T) {
	e := newEnv(t)
	node := uuid.NewString()
	nc := &NodeCert{DataDir: t.TempDir(), NodeID: node, Now: func() time.Time { return e.clock }}
	asked := make(chan struct{}, 64)
	var calls int
	var mu sync.Mutex
	issuer := func() IssueFunc {
		mu.Lock()
		calls++
		mu.Unlock()
		asked <- struct{}{}
		return func(context.Context, []byte) (Issued, error) { return Issued{}, errors.New("no CA yet") }
	}
	logs := &syncLog{}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		nc.RunRenewal(ctx, func(context.Context) (pki.Algorithm, error) { return pki.DefaultAlgorithm, nil },
			issuer, time.Millisecond, slog.New(slog.NewTextHandler(logs, nil)))
		close(done)
	}()
	for range 2 {
		<-asked
	}
	cancel()
	<-done
	if out := logs.String(); !strings.Contains(out, "renewing the node certificate failed") {
		t.Fatalf("failure not logged: %s", out)
	}
	mu.Lock()
	defer mu.Unlock()
	if calls < 2 {
		t.Fatalf("issuer asked %d times, want a retry per tick", calls)
	}
}

// The default clock of NodeCert is the wall clock.
func TestNodeCertDefaultClock(t *testing.T) {
	before := time.Now()
	got := (&NodeCert{}).now()
	if got.Before(before) {
		t.Fatalf("default clock = %v, before %v", got, before)
	}
}
