// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package proberun

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/checker"
	"github.com/joinsider/pulsequorum/internal/config"
	"github.com/joinsider/pulsequorum/internal/pki"
	"github.com/joinsider/pulsequorum/internal/probepolicy"
)

func selfSignedProbeLeaf(t *testing.T, id pki.Identity) *x509.Certificate {
	t.Helper()
	now := time.Now()
	ca, err := pki.NewCA(id.ClusterID, pki.ECDSAP256, now)
	if err != nil {
		t.Fatal(err)
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	csrDER, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, leafKey)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := ca.Issue(csrDER, id, now)
	if err != nil {
		t.Fatal(err)
	}
	return leaf
}

func TestVoterPolicyAndPinIdentityCoverage(t *testing.T) {
	t.Parallel()

	// voterPolicy branches.
	f, p := voterPolicy(config.Config{ProbeAllowVotersSeeds: true}, true)
	if f == nil || p == nil || f("1.1.1.1:9443") {
		t.Fatal("seeds policy should deny learned voters")
	}
	targets, err := probepolicy.ParseTargets("198.51.100.0/24")
	if err != nil {
		t.Fatal(err)
	}
	f, p = voterPolicy(config.Config{ProbeAllowVoters: targets}, true)
	if f == nil || p == nil || !f("198.51.100.5:9443") || f("192.0.2.5:9443") {
		t.Fatal("targets policy filter mismatch")
	}
	f, p = voterPolicy(config.Config{ClusterSeeds: []string{"1.1.1.1:9443"}}, true)
	if f == nil || p == nil || f("127.0.0.1:9443") {
		t.Fatal("public-seed private policy should deny loopback")
	}
	f, p = voterPolicy(config.Config{ClusterSeeds: []string{"127.0.0.1:9443"}}, true)
	if f == nil || p == nil || f("1.1.1.1:9443") {
		t.Fatal("private-seed private policy should deny learned voters")
	}
	if f, p = voterPolicy(config.Config{}, false); f != nil || p != nil {
		t.Fatal("public probe without restrictions should return nil, nil")
	}
	if policyString("") != "unrestricted" || policyString("deny") != "deny" {
		t.Fatal("policyString mismatch")
	}

	// pinProbeIdentity: missing leaf, non-probe role, first pin, reload match, mismatch, corrupt JSON.
	dir := t.TempDir()
	if _, err := pinProbeIdentity(dir, nil); err == nil {
		t.Fatal("expected missing leaf error")
	}
	voterLeaf := selfSignedProbeLeaf(t, pki.Identity{ClusterID: "c1", NodeID: "v1", Role: pki.RoleVoter})
	if _, err := pinProbeIdentity(dir, voterLeaf); err == nil {
		t.Fatal("expected non-probe role error")
	}
	probeLeaf := selfSignedProbeLeaf(t, pki.Identity{ClusterID: "c1", NodeID: "p1", Role: pki.RoleProbe, TenantID: "t1"})
	id, err := pinProbeIdentity(dir, probeLeaf)
	if err != nil || id.NodeID != "p1" {
		t.Fatalf("first pin = %+v %v", id, err)
	}
	if _, err := pinProbeIdentity(dir, probeLeaf); err != nil {
		t.Fatalf("reload same pin: %v", err)
	}
	otherTenant := selfSignedProbeLeaf(t, pki.Identity{ClusterID: "c1", NodeID: "p1", Role: pki.RoleProbe, TenantID: "t2"})
	if _, err := pinProbeIdentity(dir, otherTenant); err == nil {
		t.Fatal("expected identity mismatch error")
	}
	idPath := filepath.Join(dir, "probe", "identity.json")
	if err := os.WriteFile(idPath, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := pinProbeIdentity(dir, probeLeaf); err == nil {
		t.Fatal("expected corrupt identity error")
	}

	// verifyProbeIdentityAndMethods branches.
	dir2 := t.TempDir()
	privLeaf := selfSignedProbeLeaf(t, pki.Identity{ClusterID: "c1", NodeID: "p2", Role: pki.RoleProbe, TenantID: "t1"})
	if _, err := verifyProbeIdentityAndMethods(config.Config{DataDir: dir2, ProbeMode: "public"}, privLeaf, false); err == nil {
		t.Fatal("expected tenant binding mismatch error")
	}
	if _, err := verifyProbeIdentityAndMethods(config.Config{DataDir: dir2, ProbeMode: "private"}, privLeaf, true); err == nil {
		t.Fatal("expected missing PROBE_ALLOW_TARGETS error")
	}
	targets2, err := probepolicy.ParseTargets("198.51.100.0/24")
	if err != nil {
		t.Fatal(err)
	}
	if methods, err := verifyProbeIdentityAndMethods(config.Config{DataDir: dir2, ProbeMode: "private", ProbeAllowTargets: targets2}, privLeaf, true); err != nil || methods == nil {
		t.Fatalf("default private methods = %v %v", methods, err)
	}

	// logProbeDNSResolvers branches.
	log := slog.New(slog.DiscardHandler)
	logProbeDNSResolvers(config.Config{SSRFProtection: "off"}, true, log)
	logProbeDNSResolvers(config.Config{SSRFProtection: "on"}, false, log)
	logProbeDNSResolvers(config.Config{
		SSRFProtection:     "on",
		DNSPublicResolvers: []checker.DNSResolver{{Transport: checker.DNSOverUDP, Address: "1.1.1.1:53"}},
	}, false, log)

	// normalizeProbeExit branches.
	causeErr := errors.New("fatal")
	cctx, cancelCause := context.WithCancelCause(context.Background())
	cancelCause(causeErr)
	if !errors.Is(normalizeProbeExit(cctx, context.Canceled), causeErr) {
		t.Fatal("expected cause error")
	}
	if err := normalizeProbeExit(context.Background(), context.Canceled); err != nil {
		t.Fatalf("canceled without cause = %v", err)
	}
	if !errors.Is(normalizeProbeExit(context.Background(), causeErr), causeErr) {
		t.Fatal("expected passthrough error")
	}
}
