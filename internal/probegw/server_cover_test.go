// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package probegw

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"slices"
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/cluster"
	"github.com/joinsider/pulsequorum/internal/clusterpki"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/pki"
	"github.com/joinsider/pulsequorum/internal/store/sqlite"
)

// caTestCert returns a self-signed ECDSA P-256 certificate with the given serial.
func caTestCert(t *testing.T, serial int64) *x509.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(serial),
		Subject:               pkix.Name{CommonName: "test CA"},
		NotBefore:             time.Unix(0, 0),
		NotAfter:              time.Unix(1<<31, 0),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return cert
}

// TestSessionDetailsListsConnectedProbes: the API view lists each connected
// probe with its connection time and buffer status, and is empty without any.
func TestSessionDetailsListsConnectedProbes(t *testing.T) {
	ctx := context.Background()
	state, err := sqlite.OpenState(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	srv := New(Options{NodeID: "voter-1", State: state, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Clock: func() time.Time { return time.UnixMilli(1_700_000_000_000) }})

	if got := srv.SessionDetails(); len(got) != 0 {
		t.Fatalf("SessionDetails without probes = %v, want none", got)
	}
	_, cancel := context.WithCancel(ctx)
	defer cancel()
	srv.sessions.registerUpload("probe-a", 1_700_000_000_000, cancel)
	details := srv.SessionDetails()
	d, ok := details["probe-a"]
	if !ok || len(details) != 1 {
		t.Fatalf("SessionDetails = %v, want probe-a only", details)
	}
	if d.NodeID != "probe-a" || d.ConnectedSinceMs != 1_700_000_000_000 {
		t.Errorf("detail = %+v", d)
	}
}

// TestCAInfoFromBundle: the active CA is the first certificate of the bundle;
// the fingerprints of the bundle are sorted and listed once.
func TestCAInfoFromBundle(t *testing.T) {
	ctx := context.Background()
	a, b := caTestCert(t, 1), caTestCert(t, 2)
	tests := []struct {
		name       string
		bundle     func(context.Context) ([]*x509.Certificate, string, error)
		wantActive string
		wantAlg    pb.CAAlgorithm
		wantList   int
	}{
		{
			name:   "no bundle function",
			bundle: nil,
		},
		{
			name:   "bundle read fails",
			bundle: func(context.Context) ([]*x509.Certificate, string, error) { return nil, "", errors.New("no CA") },
		},
		{
			name:   "empty bundle",
			bundle: func(context.Context) ([]*x509.Certificate, string, error) { return nil, "", nil },
		},
		{
			name: "duplicates removed, first certificate active",
			bundle: func(context.Context) ([]*x509.Certificate, string, error) {
				return []*x509.Certificate{a, b, a}, "cluster", nil
			},
			wantActive: pki.Fingerprint(a),
			wantList:   2,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := &Server{opts: Options{Bundle: tc.bundle}}
			active, alg, list := srv.caInfo(ctx)
			if active != tc.wantActive || len(list) != tc.wantList {
				t.Fatalf("caInfo = %q, %v, %v; want active %q with %d fingerprints", active, alg, list, tc.wantActive, tc.wantList)
			}
			if tc.wantList == 0 {
				return
			}
			if !slices.IsSorted(list) {
				t.Errorf("fingerprints not sorted: %v", list)
			}
			if want := clusterpki.AlgorithmToProto(pki.ECDSAP256); alg != want {
				t.Errorf("algorithm = %v, want %v", alg, want)
			}
		})
	}
}

// TestEffectiveLevelFromStore: without a cluster handle the level comes from
// the local state, with one from the cluster; a failing read is returned.
func TestEffectiveLevelFromStore(t *testing.T) {
	ctx := context.Background()
	state, err := sqlite.OpenState(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	local := New(Options{NodeID: "voter-1", State: state, Log: discard})
	gotLocal, err := local.effectiveLevel(ctx)
	if err != nil {
		t.Fatalf("effectiveLevel from state: %v", err)
	}
	stored, err := state.CommandLevel(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if gotLocal != cluster.EffectiveCommandLevel(stored) {
		t.Errorf("effectiveLevel = %d, want %d", gotLocal, cluster.EffectiveCommandLevel(stored))
	}

	clusterSide := New(Options{NodeID: "voter-1", State: state, Cluster: &fakeCluster{level: cluster.ProbeCommandLevel}, Log: discard})
	gotCluster, err := clusterSide.effectiveLevel(ctx)
	if err != nil || gotCluster != cluster.EffectiveCommandLevel(cluster.ProbeCommandLevel) {
		t.Errorf("effectiveLevel from cluster = %d, %v", gotCluster, err)
	}
}
