// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package api

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/api/gen"
	"github.com/joinsider/pulsequorum/internal/clusterpki"
	"github.com/joinsider/pulsequorum/internal/membership"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
)

const caPath = "/api/v1/admin/cluster/ca"

// rotationView is a rotation in its trust phase with one node that has not
// followed yet.
func rotationView() *pb.RotateCAResponse {
	return &pb.RotateCAResponse{
		Phase:     pb.RotateCAResponse_PHASE_TRUST,
		Emergency: false,
		Manual:    true,
		Cas: []*pb.ClusterCAInfo{
			{Fingerprint: "sha256:aaaa1111", State: "previous", NotAfterMs: time.Date(2031, 1, 2, 3, 4, 5, 0, time.UTC).UnixMilli(), CreatedMs: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli()},
			{Fingerprint: "sha256:bbbb2222", State: "active", NotAfterMs: time.Date(2036, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli(), CreatedMs: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC).UnixMilli()},
		},
		Nodes: []*pb.NodeCertificateInfo{
			{NodeId: "n1", Name: "vie-1", Role: "voter", Reachable: true, IssuerFingerprint: "sha256:aaaa1111", TrustsNewCa: true},
			{NodeId: "p1", Name: "fra-1", Role: "probe", Reachable: false},
		},
		Blockers:     []string{"probe fra-1 is not reachable"},
		PhaseSinceMs: time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC).UnixMilli(),
	}
}

func TestGetClusterCAPhases(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		phase pb.RotateCAResponse_Phase
		want  gen.ClusterCAStatusPhase
	}{
		{"none", pb.RotateCAResponse_PHASE_NONE, gen.None},
		{"trust", pb.RotateCAResponse_PHASE_TRUST, gen.Trust},
		{"issue", pb.RotateCAResponse_PHASE_ISSUE, gen.Issue},
		{"abort", pb.RotateCAResponse_PHASE_ABORT, gen.Abort},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			fake := &fakeClusterAdmin{caView: &pb.RotateCAResponse{Phase: c.phase}}
			e := clusterEnv(t, fake)
			res := e.do("GET", caPath, platformAdmin, nil)
			if res.code != http.StatusOK {
				t.Fatalf("= %d %s", res.code, res.body)
			}
			got := decode[gen.ClusterCAStatus](t, res)
			if got.Phase != c.want {
				t.Errorf("phase = %q, want %q", got.Phase, c.want)
			}
			if got.PhaseSince != nil {
				t.Errorf("phaseSince = %v without a rotation", got.PhaseSince)
			}
			if got.Cas == nil || got.Nodes == nil || got.Blockers == nil {
				t.Errorf("lists must be empty arrays, not null: %s", res.body)
			}
			if fake.caCall != 1 {
				t.Errorf("view calls = %d, want 1", fake.caCall)
			}
		})
	}
}

func TestGetClusterCAMapsRotation(t *testing.T) {
	t.Parallel()
	fake := &fakeClusterAdmin{caView: rotationView()}
	e := clusterEnv(t, fake)
	res := e.do("GET", caPath, platformAdmin, nil)
	if res.code != http.StatusOK {
		t.Fatalf("= %d %s", res.code, res.body)
	}
	got := decode[gen.ClusterCAStatus](t, res)

	if got.Phase != gen.Trust || got.Emergency || !got.Manual {
		t.Errorf("phase=%q emergency=%v manual=%v", got.Phase, got.Emergency, got.Manual)
	}
	wantSince := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	if got.PhaseSince == nil || !got.PhaseSince.Equal(wantSince) {
		t.Errorf("phaseSince = %v, want %v", got.PhaseSince, wantSince)
	}
	if len(got.Cas) != 2 {
		t.Fatalf("cas = %d, want 2", len(got.Cas))
	}
	if ca := got.Cas[1]; ca.Fingerprint != "sha256:bbbb2222" || ca.State != gen.ClusterCAState("active") ||
		!ca.NotAfter.Equal(time.Date(2036, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("active CA = %+v", ca)
	}
	if len(got.Nodes) != 2 {
		t.Fatalf("nodes = %d, want 2", len(got.Nodes))
	}
	voter, probe := got.Nodes[0], got.Nodes[1]
	if voter.Id != "n1" || voter.Role != gen.ClusterCANodeRole("voter") || !voter.Reachable || !voter.TrustsNewCa {
		t.Errorf("voter = %+v", voter)
	}
	if voter.IssuerFingerprint == nil || *voter.IssuerFingerprint != "sha256:aaaa1111" {
		t.Errorf("voter issuerFingerprint = %v", voter.IssuerFingerprint)
	}
	if probe.Role != gen.ClusterCANodeRole("probe") || probe.Reachable || probe.TrustsNewCa {
		t.Errorf("probe = %+v", probe)
	}
	if probe.IssuerFingerprint != nil {
		t.Errorf("probe issuerFingerprint = %v, want absent when unknown", *probe.IssuerFingerprint)
	}
	if len(got.Blockers) != 1 || got.Blockers[0] != "probe fra-1 is not reachable" {
		t.Errorf("blockers = %v", got.Blockers)
	}
	if strings.Contains(string(res.body), "PRIVATE KEY") || strings.Contains(string(res.body), "BEGIN CERTIFICATE") {
		t.Errorf("response contains key or certificate material: %s", res.body)
	}
}

func TestGetClusterCAAlgorithm(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		alg  pb.CAAlgorithm
		want *gen.ClusterCAAlgorithm
	}{
		{"ml-dsa-65", pb.CAAlgorithm_CA_ALGORITHM_ML_DSA_65, ptr(gen.ClusterCAAlgorithm("ml-dsa-65"))},
		{"ecdsa-p256", pb.CAAlgorithm_CA_ALGORITHM_ECDSA_P256, ptr(gen.ClusterCAAlgorithm("ecdsa-p256"))},
		{"unspecified is absent", pb.CAAlgorithm_CA_ALGORITHM_UNSPECIFIED, nil},
		{"unknown value is absent", pb.CAAlgorithm(99), nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			view := &pb.RotateCAResponse{
				Phase: pb.RotateCAResponse_PHASE_NONE,
				Cas:   []*pb.ClusterCAInfo{{Fingerprint: "sha256:cccc3333", State: "active", Algorithm: c.alg}},
			}
			e := clusterEnv(t, &fakeClusterAdmin{caView: view})
			res := e.do("GET", caPath, platformAdmin, nil)
			if res.code != http.StatusOK {
				t.Fatalf("= %d %s", res.code, res.body)
			}
			got := decode[gen.ClusterCAStatus](t, res)
			if len(got.Cas) != 1 {
				t.Fatalf("cas = %d, want 1", len(got.Cas))
			}
			switch {
			case c.want == nil && got.Cas[0].Algorithm != nil:
				t.Errorf("algorithm = %q, want absent", *got.Cas[0].Algorithm)
			case c.want != nil && (got.Cas[0].Algorithm == nil || *got.Cas[0].Algorithm != *c.want):
				t.Errorf("algorithm = %v, want %q", got.Cas[0].Algorithm, *c.want)
			}
			if c.want == nil && strings.Contains(string(res.body), `"algorithm"`) {
				t.Errorf("algorithm key present without a known value: %s", res.body)
			}
		})
	}
}

func ptr[T any](v T) *T { return &v }

func TestGetClusterCAErrorMapping(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		err  error
		code int
	}{
		{"no CA yet", clusterpki.ErrNoCA, http.StatusServiceUnavailable},
		{"not leader", membership.ErrNotLeader, http.StatusServiceUnavailable},
		{"unexpected", errors.New("disk on fire"), http.StatusInternalServerError},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			e := clusterEnv(t, &fakeClusterAdmin{caErr: c.err})
			res := e.do("GET", caPath, platformAdmin, nil)
			if res.code != c.code {
				t.Fatalf("= %d, want %d: %s", res.code, c.code, res.body)
			}
			if c.code == http.StatusServiceUnavailable && res.hdr.Get("Retry-After") != "1" {
				t.Errorf("Retry-After = %q, want 1", res.hdr.Get("Retry-After"))
			}
			if strings.Contains(string(res.body), "disk on fire") {
				t.Errorf("internal error leaked: %s", res.body)
			}
		})
	}
}

func TestGetClusterCAUnexpectedPhase(t *testing.T) {
	t.Parallel()
	e := clusterEnv(t, &fakeClusterAdmin{caView: &pb.RotateCAResponse{Phase: pb.RotateCAResponse_PHASE_UNSPECIFIED}})
	if res := e.do("GET", caPath, platformAdmin, nil); res.code != http.StatusInternalServerError {
		t.Fatalf("unspecified phase = %d, want 500: %s", res.code, res.body)
	}
}

func TestGetClusterCAAuthorization(t *testing.T) {
	t.Parallel()
	t.Run("unauthenticated is 401", func(t *testing.T) {
		t.Parallel()
		fake := &fakeClusterAdmin{caView: &pb.RotateCAResponse{}}
		e := clusterEnv(t, fake)
		if res := e.do("GET", caPath, "", nil); res.code != http.StatusUnauthorized {
			t.Fatalf("= %d, want 401: %s", res.code, res.body)
		}
		if fake.caCall != 0 {
			t.Errorf("unauthenticated caller reached the cluster")
		}
	})
	t.Run("non platform admins are 403", func(t *testing.T) {
		t.Parallel()
		fake := &fakeClusterAdmin{caView: &pb.RotateCAResponse{}}
		e := clusterEnv(t, fake)
		for _, p := range []string{tenantAdmin, tenantEditor, tenantViewer} {
			if res := e.do("GET", caPath, p, nil); res.code != http.StatusForbidden {
				t.Errorf("as %s = %d, want 403: %s", p, res.code, res.body)
			}
		}
		if fake.caCall != 0 {
			t.Errorf("forbidden callers reached the cluster: %d", fake.caCall)
		}
	})
	t.Run("without cluster administration is 503", func(t *testing.T) {
		t.Parallel()
		e := clusterEnv(t, nil)
		if res := e.do("GET", caPath, platformAdmin, nil); res.code != http.StatusServiceUnavailable {
			t.Fatalf("= %d, want 503: %s", res.code, res.body)
		}
	})
}
