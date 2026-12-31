// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package probe

import (
	"context"
	"net/netip"
	"testing"

	"github.com/joinsider/pulsequorum/internal/probepolicy"
)

func TestVoterFiltersAndRevokedAndPolicyCoverage(t *testing.T) {
	t.Parallel()

	// AllSeedsPublic edge cases.
	if AllSeedsPublic(nil) {
		t.Fatal("empty seeds should be false")
	}
	if AllSeedsPublic([]string{"://bad"}) {
		t.Fatal("bad seed should be false")
	}
	if AllSeedsPublic([]string{"localhost:9443"}) {
		t.Fatal("localhost should be false")
	}
	if AllSeedsPublic([]string{"10.0.0.1:9443"}) {
		t.Fatal("private IP should be false")
	}
	if !AllSeedsPublic([]string{"1.1.1.1:9443"}) {
		t.Fatal("public IP should be true")
	}

	// TargetsLearnedFilter edge cases.
	targets, err := probepolicy.ParseTargets("127.0.0.1:9443,198.51.100.0/24")
	if err != nil {
		t.Fatal(err)
	}
	tf := TargetsLearnedFilter(targets)
	if tf("bad\x00addr") {
		t.Fatal("invalid addr should be rejected")
	}
	if tf("127.0.0.1:99999") {
		t.Fatal("out-of-range port should be rejected")
	}
	if !tf("localhost:9443") {
		t.Fatal("localhost:9443 should be allowed")
	}
	if tf("localhost:80") {
		t.Fatal("localhost:80 should be rejected")
	}
	if !tf("198.51.100.9:9443") || tf("192.0.2.9:9443") {
		t.Fatal("IP range filter mismatch")
	}
	if !tf("voter.example.com:9443") {
		t.Fatal("hostname should pass pre-DNS filter")
	}

	// PublicSeedLearnedFilter edge cases.
	if PublicSeedLearnedFilter([]string{"127.0.0.1:9443"}) != nil {
		t.Fatal("private seed should return nil filter")
	}
	pf := PublicSeedLearnedFilter([]string{"1.1.1.1:9443"})
	if pf == nil || pf("bad\x00addr") || pf("localhost:9443") || pf("10.0.0.1:9443") || !pf("8.8.8.8:9443") {
		t.Fatal("PublicSeedLearnedFilter mismatch")
	}

	// VoterList.IsSeed.
	vl, err := NewVoterList("v1", []string{"1.1.1.1:9443"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !vl.IsSeed("1.1.1.1:9443") || vl.IsSeed("8.8.8.8:9443") || vl.IsSeed("bad\x00addr") {
		t.Fatal("IsSeed mismatch")
	}

	// DenyAllAddressPolicy and TargetsAddressPolicy.
	deny := DenyAllAddressPolicy()
	if deny.Check(netip.MustParseAddr("1.1.1.1")) == nil {
		t.Fatal("expected deny Check error")
	}
	if err := deny.(interface{ CheckAddrPort(netip.AddrPort) error }).CheckAddrPort(netip.MustParseAddrPort("1.1.1.1:9443")); err == nil {
		t.Fatal("expected deny CheckAddrPort error")
	}
	tp := TargetsAddressPolicy(targets)
	if tp.Check(netip.MustParseAddr("198.51.100.1")) != nil || tp.Check(netip.MustParseAddr("192.0.2.1")) == nil {
		t.Fatal("TargetsAddressPolicy Check mismatch")
	}
	tpa := tp.(interface{ CheckAddrPort(netip.AddrPort) error })
	if tpa.CheckAddrPort(netip.MustParseAddrPort("127.0.0.1:9443")) != nil || tpa.CheckAddrPort(netip.MustParseAddrPort("127.0.0.1:80")) == nil {
		t.Fatal("TargetsAddressPolicy CheckAddrPort mismatch")
	}

	// RevokedVoters leafRevoked & peerLeaf nil branches.
	rv := &RevokedVoters{}
	if rv.leafRevoked(nil) {
		t.Fatal("nil leaf should not be revoked")
	}
	if peerLeaf(context.Background()) != nil {
		t.Fatal("empty ctx should yield nil peer leaf")
	}
}
