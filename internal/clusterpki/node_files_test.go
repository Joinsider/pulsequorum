// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package clusterpki

import (
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/joinsider/pulsequorum/internal/pki"
)

// A node that stops at any point of an installation starts again with a
// certificate and its key, and can install the next one (FA-PKI-03).
func TestInstallSurvivesACrash(t *testing.T) {
	e := newEnv(t)
	id := uuid.NewString()
	issue := e.auth.IssueSelf
	install := func(n *NodeCert) {
		t.Helper()
		key, csrDER, err := n.NewCSR(pki.DefaultAlgorithm)
		if err != nil {
			t.Fatal(err)
		}
		issued, err := issue(e.ctx, id, csrDER)
		if err != nil {
			t.Fatal(err)
		}
		if err := n.Install(key, issued); err != nil {
			t.Fatal(err)
		}
	}
	read := func(dir, name string) []byte {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, tlsDir, name)) //nolint:gosec // G304: test directory
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	src := &NodeCert{DataDir: t.TempDir(), NodeID: id}
	install(src)
	oldKey, oldCert, oldSerial := read(src.DataDir, keyFile), read(src.DataDir, certFile), pki.SerialString(src.Leaf())
	install(src)
	newKey, newCert, newSerial := read(src.DataDir, keyFile), read(src.DataDir, certFile), pki.SerialString(src.Leaf())

	for _, tt := range []struct {
		name            string
		key, next, cert []byte
		want            string
	}{
		{"before the certificate", oldKey, newKey, oldCert, oldSerial},
		{"after the certificate", oldKey, newKey, newCert, newSerial},
		{"first certificate, key not in place", nil, newKey, newCert, newSerial},
		{"complete", newKey, nil, newCert, newSerial},
		{"damaged next key", oldKey, []byte("x"), oldCert, oldSerial},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.Mkdir(filepath.Join(dir, tlsDir), 0o700); err != nil {
				t.Fatal(err)
			}
			for name, data := range map[string][]byte{keyFile: tt.key, nextKeyFile: tt.next, certFile: tt.cert} {
				if data == nil {
					continue
				}
				if err := os.WriteFile(filepath.Join(dir, tlsDir, name), data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			n := &NodeCert{DataDir: dir, NodeID: id}
			if err := n.Load(); err != nil {
				t.Fatal(err)
			}
			if got := pki.SerialString(n.Leaf()); got != tt.want {
				t.Fatalf("serial = %s, want %s", got, tt.want)
			}
			// An interrupted second attempt must not lose the only matching key.
			if err := finishInstall(filepath.Join(dir, tlsDir)); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, tlsDir, nextKeyFile), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := (&NodeCert{DataDir: dir, NodeID: id}).Load(); err != nil {
				t.Fatalf("load after the next key was overwritten: %v", err)
			}
			install(n)
			if _, err := os.Stat(filepath.Join(dir, tlsDir, nextKeyFile)); !os.IsNotExist(err) {
				t.Errorf("next key file left behind: %v", err)
			}
		})
	}
}

// Admin commands read the files while the node renews its certificate.
func TestLoadDuringInstall(t *testing.T) {
	e := newEnv(t)
	n := &NodeCert{DataDir: t.TempDir(), NodeID: uuid.NewString()}
	install := func() error {
		key, csrDER, err := n.NewCSR(pki.DefaultAlgorithm)
		if err != nil {
			return err
		}
		issued, err := e.auth.IssueSelf(e.ctx, n.NodeID, csrDER)
		if err != nil {
			return err
		}
		return n.Install(key, issued)
	}
	if err := install(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for {
				select {
				case <-done:
					return
				default:
				}
				if err := (&NodeCert{DataDir: n.DataDir, NodeID: n.NodeID}).Load(); err != nil {
					t.Errorf("load during an installation: %v", err)
					return
				}
			}
		})
	}
	for range 100 {
		if err := install(); err != nil {
			t.Error(err)
			break
		}
	}
	close(done)
	wg.Wait()
}
