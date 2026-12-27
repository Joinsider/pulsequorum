// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package metrics

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/store"
)

// testCA returns a self-signed certificate that expires at notAfter.
func testCA(t *testing.T, notAfter time.Time) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: fmt.Sprintf("ca-%d", notAfter.Unix())},
		NotBefore:    notAfter.Add(-time.Hour),
		NotAfter:     notAfter,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return der
}

// caLine is the exposition line of the expiry of a CA in the given state.
func caLine(state string, notAfter time.Time) string {
	return fmt.Sprintf(`pulsequorum_ca_not_after_seconds{state=%q} %s`, state,
		strconv.FormatFloat(float64(notAfter.Unix()), 'g', -1, 64))
}

// TestCAMetrics: the expiry of every CA by state and the rotation phase, from
// the local state only. A CA that is removed stops being exported.
func TestCAMetrics(t *testing.T) {
	activeEnd := time.Date(2036, 1, 1, 0, 0, 0, 0, time.UTC)
	nextEnd := time.Date(2046, 6, 1, 0, 0, 0, 0, time.UTC)
	prevEnd := time.Date(2035, 3, 1, 0, 0, 0, 0, time.UTC)

	tests := []struct {
		name  string
		cas   []store.ClusterCA
		want  []string
		gone  []string
		phase string
	}{
		{
			name:  "no rotation",
			cas:   []store.ClusterCA{{CertDER: testCA(t, activeEnd), State: store.CAStateActive}},
			want:  []string{caLine("active", activeEnd)},
			gone:  []string{`state="next"`, `state="previous"`},
			phase: `pulsequorum_ca_rotation_phase 0`,
		},
		{
			name: "empty state is the active CA",
			cas:  []store.ClusterCA{{CertDER: testCA(t, activeEnd)}},
			want: []string{caLine("active", activeEnd)},
			gone: []string{`state="next"`}, phase: `pulsequorum_ca_rotation_phase 0`,
		},
		{
			name: "trust phase",
			cas: []store.ClusterCA{
				{CertDER: testCA(t, activeEnd), State: store.CAStateActive},
				{CertDER: testCA(t, nextEnd), State: store.CAStateNext},
			},
			want: []string{
				caLine("active", activeEnd),
				caLine("next", nextEnd),
			},
			gone: []string{`state="previous"`}, phase: `pulsequorum_ca_rotation_phase 1`,
		},
		{
			name: "issue phase",
			cas: []store.ClusterCA{
				{CertDER: testCA(t, nextEnd), State: store.CAStateActive, ActivatedMs: 1},
				{CertDER: testCA(t, prevEnd), State: store.CAStatePrevious, ActivatedMs: 1},
			},
			want: []string{
				caLine("active", nextEnd),
				caLine("previous", prevEnd),
			},
			gone: []string{`state="next"`}, phase: `pulsequorum_ca_rotation_phase 2`,
		},
		{
			name: "abort phase reports the issue value",
			cas: []store.ClusterCA{
				{CertDER: testCA(t, activeEnd), State: store.CAStateActive, ActivatedMs: 5},
				{CertDER: testCA(t, nextEnd), State: store.CAStateNext, ActivatedMs: 1},
			},
			want: []string{
				caLine("next", nextEnd),
			},
			gone: []string{`state="previous"`}, phase: `pulsequorum_ca_rotation_phase 2`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src := Sources{ClusterCAs: func(context.Context) ([]store.ClusterCA, error) { return tt.cas, nil }}
			body := scrape(t, New(src).Handler())
			for _, line := range tt.want {
				if !hasLine(body, line) {
					t.Errorf("missing line %q in:\n%s", line, body)
				}
			}
			if !hasLine(body, tt.phase) {
				t.Errorf("missing line %q in:\n%s", tt.phase, body)
			}
			for _, g := range tt.gone {
				if strings.Contains(body, g) {
					t.Errorf("%s exported without such a CA:\n%s", g, body)
				}
			}
		})
	}
}

// TestCAMetricsDropWithCA: after the old CA is removed, its series disappears
// and the phase falls back to 0 at the next scrape.
func TestCAMetricsDropWithCA(t *testing.T) {
	prevEnd := time.Date(2035, 3, 1, 0, 0, 0, 0, time.UTC)
	cas := []store.ClusterCA{
		{CertDER: testCA(t, time.Date(2046, 1, 1, 0, 0, 0, 0, time.UTC)), State: store.CAStateActive},
		{CertDER: testCA(t, prevEnd), State: store.CAStatePrevious},
	}
	m := New(Sources{ClusterCAs: func(context.Context) ([]store.ClusterCA, error) { return cas, nil }})
	if body := scrape(t, m.Handler()); !strings.Contains(body, `state="previous"`) || !hasLine(body, "pulsequorum_ca_rotation_phase 2") {
		t.Fatalf("before removal:\n%s", body)
	}
	cas = cas[:1]
	body := scrape(t, m.Handler())
	if strings.Contains(body, `state="previous"`) {
		t.Errorf("series of the removed CA still exported:\n%s", body)
	}
	if !hasLine(body, "pulsequorum_ca_rotation_phase 0") {
		t.Errorf("phase after removal:\n%s", body)
	}
}

// TestCAMetricsReadError: a failing read exports neither CA metric.
func TestCAMetricsReadError(t *testing.T) {
	src := Sources{ClusterCAs: func(context.Context) ([]store.ClusterCA, error) { return nil, errors.New("boom") }}
	body := scrape(t, New(src).Handler())
	if strings.Contains(body, "pulsequorum_ca_") {
		t.Errorf("CA metrics exported after a read error:\n%s", body)
	}
}
