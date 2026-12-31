// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package probegw

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/pki"
	"github.com/joinsider/pulsequorum/internal/store"
)

type stubRevokedState struct {
	store.State
	nodes []store.RevokedNode
	certs []store.RevokedCert
	err   error
}

func (s stubRevokedState) ListRevokedNodes(context.Context) ([]store.RevokedNode, error) {
	return slices.Clone(s.nodes), s.err
}

func (s stubRevokedState) ListRevokedCerts(context.Context) ([]store.RevokedCert, error) {
	return slices.Clone(s.certs), s.err
}

type stubQuotaMetrics struct {
	store.Replicated
	positions []store.StreamPosition
	posErr    error
	hasHB     map[string]bool
	hasErr    error
	delErr    error
	advErr    error
	deleted   []string
}

func (m *stubQuotaMetrics) NodeStreamPositions(context.Context, string) ([]store.StreamPosition, error) {
	return m.positions, m.posErr
}

func (m *stubQuotaMetrics) StreamHasHeartbeats(_ context.Context, _, inc string) (bool, error) {
	return m.hasHB[inc], m.hasErr
}

func (m *stubQuotaMetrics) DeleteStreamPosition(_ context.Context, _, inc string) error {
	if m.delErr != nil {
		return m.delErr
	}
	m.deleted = append(m.deleted, inc)
	return nil
}

func (m *stubQuotaMetrics) StreamPosition(context.Context, string, string) (uint64, bool, error) {
	return 5, true, nil
}

func (m *stubQuotaMetrics) AdvanceStreamPosition(context.Context, store.StreamPosition) error {
	return m.advErr
}

func TestProbeGWRevokedAndQuotaAndChunkCoverage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Unix(1_700_000_000, 0)
	s := &Server{
		opts: Options{
			State: stubRevokedState{
				nodes: []store.RevokedNode{
					{NodeID: "v-expired", Role: store.NodeRoleVoter, NotAfterMs: 1},
					{NodeID: "v-active", Role: store.NodeRoleVoter, RevokedMs: 100},
					{NodeID: "legacy-blank", Role: "", RevokedMs: 90},
					{NodeID: "p-private", Role: store.NodeRoleProbe, RevokedMs: 110},
				},
				certs: []store.RevokedCert{
					{Serial: "expired", NotAfterMs: 1},
					{Serial: "s2", NotAfterMs: now.Add(time.Hour).UnixMilli()},
					{Serial: "s1", NotAfterMs: now.Add(2 * time.Hour).UnixMilli()},
				},
			},
			Clock: nil,
		},
		log: slog.New(slog.DiscardHandler),
	}
	// revokedCutoffMs with nil Clock.
	if s.revokedCutoffMs() == 0 {
		t.Fatal("expected non-zero cutoff")
	}
	s.opts.Clock = func() time.Time { return now }
	// Tenant probe sees only voter role, not legacy blank-role or probe.
	gotTenant := s.revokedVoters(ctx, pki.Identity{TenantID: "t1"})
	if len(gotTenant) != 1 || gotTenant[0].NodeID != "v-active" {
		t.Fatalf("tenant revokedVoters = %+v", gotTenant)
	}
	// Public probe sees voter + legacy blank-role.
	gotPublic := s.revokedVoters(ctx, pki.Identity{})
	if len(gotPublic) != 2 {
		t.Fatalf("public revokedVoters = %+v", gotPublic)
	}
	// revokedCerts filters expired and sorts by NotAfterMs desc.
	certs := s.revokedCerts(ctx)
	if len(certs) != 2 || certs[0].Serial != "s1" {
		t.Fatalf("revokedCerts = %+v", certs)
	}
	// Store errors return nil gracefully.
	s.opts.State = stubRevokedState{err: errors.New("boom")}
	if s.revokedVoters(ctx, pki.Identity{}) != nil || s.revokedCerts(ctx) != nil {
		t.Fatal("expected nil on store error")
	}

	// ensureStreamQuota & advanceLostPosition branches.
	qm := &stubQuotaMetrics{posErr: errors.New("list fail")}
	s.opts.Metrics = qm
	if err := s.ensureStreamQuota(ctx, "p1", "new"); err == nil {
		t.Fatal("expected list error")
	}
	qm.posErr = nil
	full := make([]store.StreamPosition, maxStreamsPerProbe)
	for i := range full {
		full[i] = store.StreamPosition{NodeID: "p1", Incarnation: "inc-" + string(rune('a'+i))}
	}
	qm.positions = full
	qm.hasHB = map[string]bool{"inc-a": true}
	if err := s.ensureStreamQuota(ctx, "p1", "inc-a"); err != nil {
		t.Fatalf("existing inc should pass: %v", err)
	}
	qm.hasErr = errors.New("has fail")
	if err := s.ensureStreamQuota(ctx, "p1", "new"); err == nil {
		t.Fatal("expected StreamHasHeartbeats error")
	}
	qm.hasErr = nil
	qm.delErr = errors.New("del fail")
	if err := s.ensureStreamQuota(ctx, "p1", "new"); err == nil {
		t.Fatal("expected DeleteStreamPosition error")
	}
	qm.delErr = nil
	if err := s.ensureStreamQuota(ctx, "p1", "new"); err != nil {
		t.Fatalf("reclaiming empty stream should succeed: %v", err)
	}
	// advanceLostPosition <= current seq is no-op; error propagates.
	if err := s.advanceLostPosition(ctx, "p1", "inc-a", 3); err != nil {
		t.Fatalf("lost <= seq should be no-op: %v", err)
	}
	qm.advErr = errors.New("adv fail")
	if err := s.advanceLostPosition(ctx, "p1", "inc-a", 10); err == nil {
		t.Fatal("expected AdvanceStreamPosition error")
	}

	// appendProbeRemoved & appendProbeUpsert skip oversized items cleanly.
	w := newProbeChunkWriter(1, &pb.SubscribeResponse{Revision: 1}, nil)
	bigID := strings.Repeat("x", maxWireChunkBytes+1)
	if err := s.appendProbeRemoved(w, bigID); err != nil {
		t.Fatalf("oversized removed should be skipped: %v", err)
	}
	if err := s.appendProbeUpsert(w, &pb.ProbeMonitor{Id: bigID}, "p1"); err != nil {
		t.Fatalf("oversized snapshot upsert should be skipped: %v", err)
	}
	if err := s.appendProbeUpsert(w, &pb.ProbeMonitor{Id: bigID}, ""); err != nil {
		t.Fatalf("oversized delta upsert should be skipped: %v", err)
	}

	// validateSubscribeRequest error branches.
	badInc := &pb.SubscribeRequest{Incarnation: "bad\x00inc"}
	if err := validateSubscribeRequest(badInc); err == nil {
		t.Fatal("expected bad incarnation error")
	}
	validInc := "inc-1"
	if err := validateSubscribeRequest(&pb.SubscribeRequest{Incarnation: validInc, Name: strings.Repeat("a", maxSubNameBytes+1)}); err == nil {
		t.Fatal("expected oversized name error")
	}
	tooManyCaps := make([]string, maxSubCaps+1)
	if err := validateSubscribeRequest(&pb.SubscribeRequest{Incarnation: validInc, Capabilities: tooManyCaps}); err == nil {
		t.Fatal("expected too many capabilities error")
	}
	if err := validateSubscribeRequest(&pb.SubscribeRequest{Incarnation: validInc, Capabilities: []string{strings.Repeat("c", maxSubCapBytes+1)}}); err == nil {
		t.Fatal("expected capability too long error")
	}
	tooManyLabels := make(map[string]string, maxSubLabels+1)
	for i := range maxSubLabels + 1 {
		tooManyLabels[fmt.Sprintf("k-%d", i)] = "v"
	}
	if err := validateSubscribeRequest(&pb.SubscribeRequest{Incarnation: validInc, Labels: tooManyLabels}); err == nil {
		t.Fatal("expected too many labels error")
	}
	if err := validateSubscribeRequest(&pb.SubscribeRequest{Incarnation: validInc, Labels: map[string]string{strings.Repeat("k", maxSubLabelKeyBytes+1): "v"}}); err == nil {
		t.Fatal("expected label too long error")
	}

	// probeBucket: create, idle eviction, rate update, maxProbeBuckets eviction.
	s.probeBuckets = map[string]*probeBucketEntry{
		"idle": {bucket: newTokenBucket(1, 1, s.opts.Clock), lastUsed: now.Add(-probeBucketIdleMax - time.Second)},
	}
	s.opts.PerProbeBurst = 5
	b1 := s.probeBucket("p1", 1.0)
	b2 := s.probeBucket("p1", 2.0)
	if b1 != b2 {
		t.Fatal("expected reused bucket for p1")
	}
	if _, still := s.probeBuckets["idle"]; still {
		t.Fatal("expected idle bucket evicted")
	}
	for i := range maxProbeBuckets + 2 {
		s.probeBucket(fmt.Sprintf("p-fill-%d", i), 1.0)
	}
	if len(s.probeBuckets) > maxProbeBuckets {
		t.Fatalf("bucket map exceeded cap: %d", len(s.probeBuckets))
	}
}
