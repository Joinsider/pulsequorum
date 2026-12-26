// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package clusterpki

import (
	"context"
	"crypto/x509"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/joinsider/pulsequorum/internal/cluster"
	"github.com/joinsider/pulsequorum/internal/pki"
	"github.com/joinsider/pulsequorum/internal/store"
)

// TestStoreBundle covers the trust bundle kept on disk for the bootstrap of
// this node (ADR 0039, 3).
func TestStoreBundle(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	node := uuid.NewString()
	dir := t.TempDir()
	nc := &NodeCert{DataDir: dir, NodeID: node}
	path := filepath.Join(dir, tlsDir, bundleFile)

	other, err := pki.NewCA(e.currentCA(t).ClusterID(), pki.DefaultAlgorithm, e.clock)
	if err != nil {
		t.Fatal(err)
	}
	both := []*x509.Certificate{e.currentCA(t).Cert, other.Cert}

	t.Run("without certificate does nothing", func(t *testing.T) {
		if err := nc.StoreBundle(both); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("bundle written without a node certificate: %v", err)
		}
	})

	key, csr, err := nc.NewCSR(pki.DefaultAlgorithm)
	if err != nil {
		t.Fatal(err)
	}
	issued, err := e.auth.IssueSelf(e.ctx, node, csr)
	if err != nil {
		t.Fatal(err)
	}
	if err := nc.Install(key, issued); err != nil {
		t.Fatal(err)
	}

	t.Run("writes the bundle", func(t *testing.T) {
		if err := nc.StoreBundle(both); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path) //nolint:gosec // G304: test file in a temporary directory
		if err != nil {
			t.Fatal(err)
		}
		if n := strings.Count(string(data), "BEGIN CERTIFICATE"); n != 2 {
			t.Errorf("bundle file has %d certificates, want 2", n)
		}
	})

	t.Run("unchanged bundle is not rewritten", func(t *testing.T) {
		const sentinel = "not rewritten\n"
		if err := os.WriteFile(path, []byte(sentinel), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := nc.StoreBundle(both); err != nil {
			t.Fatal(err)
		}
		data, _ := os.ReadFile(path) //nolint:gosec // G304: test file in a temporary directory
		if string(data) != sentinel {
			t.Error("an unchanged bundle was written again")
		}
	})

	t.Run("changed bundle is written", func(t *testing.T) {
		if err := nc.StoreBundle(both[:1]); err != nil {
			t.Fatal(err)
		}
		data, _ := os.ReadFile(path) //nolint:gosec // G304: test file in a temporary directory
		if n := strings.Count(string(data), "BEGIN CERTIFICATE"); n != 1 {
			t.Errorf("bundle file has %d certificates after the change, want 1", n)
		}
	})

	t.Run("Load reads the bundle back", func(t *testing.T) {
		if err := nc.StoreBundle(both); err != nil {
			t.Fatal(err)
		}
		reload := &NodeCert{DataDir: dir, NodeID: node}
		if err := reload.Load(); err != nil {
			t.Fatal(err)
		}
		got := reload.Bundle()
		if len(got) != 2 || !got[0].Equal(both[0]) || !got[1].Equal(both[1]) {
			t.Errorf("Bundle() after Load has %d certificates, want the stored two", len(got))
		}
		if reload.Leaf() == nil || reload.Leaf().SerialNumber.Cmp(issued.Leaf.SerialNumber) != 0 {
			t.Error("Load did not restore the node certificate")
		}
	})
}

// TestStoreBundleWithoutLeaf: a node that has no certificate yet keeps no
// bundle and creates no certificate either.
func TestStoreBundleWithoutLeaf(t *testing.T) {
	t.Parallel()
	nc := &NodeCert{DataDir: t.TempDir(), NodeID: uuid.NewString()}
	ca, err := pki.NewCA(uuid.NewString(), pki.DefaultAlgorithm, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := nc.StoreBundle([]*x509.Certificate{ca.Cert}); err != nil {
		t.Fatal(err)
	}
	if nc.Leaf() != nil {
		t.Error("StoreBundle created a certificate")
	}
}

// TestAddNext: the next CA belongs to the same cluster, its key is stored
// encrypted, and a second rotation is rejected while one is in progress.
func TestAddNext(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.raiseLevel(t)
	active := e.currentCA(t)

	fp, err := e.auth.AddNext(e.ctx, testActor, pki.DefaultAlgorithm, false, true)
	if err != nil {
		t.Fatalf("AddNext: %v", err)
	}
	cas, err := e.state.ListClusterCAs(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(cas) != 2 {
		t.Fatalf("%d CAs after AddNext, want 2", len(cas))
	}
	next := cas[1]
	if next.Fingerprint != fp || next.State != store.CAStateNext {
		t.Errorf("stored CA %s in state %s, want %s next", next.Fingerprint, next.State, fp)
	}
	if next.ClusterID != active.ClusterID() {
		t.Errorf("cluster ID %s, want %s", next.ClusterID, active.ClusterID())
	}
	if !next.Manual {
		t.Error("manual flag not stored")
	}

	keyDER, err := e.auth.Keyring.Decrypt(e.ctx, next.KeyEnc, caKeyAAD(fp))
	if err != nil {
		t.Fatalf("decrypt the key of the next CA: %v", err)
	}
	ca, err := pki.ParseCA(next.CertDER, keyDER)
	if err != nil {
		t.Fatalf("the stored key does not match the certificate: %v", err)
	}
	if pki.Fingerprint(ca.Cert) != fp {
		t.Errorf("fingerprint of the stored certificate = %s, want %s", pki.Fingerprint(ca.Cert), fp)
	}
	if _, err := e.auth.Keyring.Decrypt(e.ctx, next.KeyEnc, caKeyAAD(pki.Fingerprint(active.Cert))); err == nil {
		t.Error("the key decrypts with the AAD of another CA")
	}

	_, err = e.auth.AddNext(e.ctx, testActor, pki.DefaultAlgorithm, false, false)
	var cmdErr *cluster.CommandError
	if !errors.As(err, &cmdErr) || cmdErr.Code != cluster.CodeConflict {
		t.Errorf("second AddNext: %v, want a conflict", err)
	}
}

// TestCreateJoinTokenHonoursJoinReady: no join token is issued while the
// rotation has voters on the old CA.
func TestCreateJoinTokenHonoursJoinReady(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		ready   func() error
		wantErr error
	}{
		{name: "no check configured", ready: nil},
		{name: "ready", ready: func() error { return nil }},
		{name: "rotation in progress", ready: func() error { return ErrRotationInProgress }, wantErr: ErrRotationInProgress},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			if tt.ready != nil {
				e.auth.JoinReady = func(context.Context) error { return tt.ready() }
			}
			_, _, err := e.auth.CreateJoinToken(e.ctx, pki.RoleVoter, "", 0)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("CreateJoinToken: %v, want %v", err, tt.wantErr)
			}
		})
	}
}
