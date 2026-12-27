// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package probegw

import (
	"bytes"
	"context"
	"encoding/base64"
	"slices"
	"testing"
	"time"

	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/pki"
)

// trustFingerprint returns a well-formed CA fingerprint built from seed.
func trustFingerprint(seed byte) string {
	return base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{seed}, 32))
}

// TestSetTrustDropsInvalidFingerprints: what a probe reports as its CA
// fingerprints is shown to every voter and to the admin CLI (ADR 0039, 4), so
// only values with the shape of pki.Fingerprint are kept.
func TestSetTrustDropsInvalidFingerprints(t *testing.T) {
	t.Parallel()
	valid := trustFingerprint(1)
	tests := []struct {
		name   string
		issuer string
		bundle []string
		want   []string
	}{
		{name: "valid values are kept in order", issuer: valid, bundle: []string{valid, trustFingerprint(2)},
			want: []string{valid, trustFingerprint(2)}},
		{name: "too short", issuer: valid[:42], bundle: []string{valid[:42]}, want: nil},
		{name: "too long", issuer: valid + "A", bundle: []string{valid + "A"}, want: nil},
		{name: "line break inside", issuer: valid[:20] + "\n" + valid[20:], bundle: []string{valid[:20] + "\n" + valid[20:]}, want: nil},
		{name: "carriage return and line feed inside", issuer: valid[:20] + "\r\n" + valid[20:], bundle: []string{valid[:20] + "\r\n" + valid[20:]}, want: nil},
		{name: "NUL inside", issuer: valid[:10] + "\x00" + valid[10:], bundle: []string{valid[:10] + "\x00" + valid[10:]}, want: nil},
		{name: "tab inside", issuer: valid[:10] + "\t" + valid[10:], bundle: []string{valid[:10] + "\t" + valid[10:]}, want: nil},
		{name: "escape sequence", issuer: "\x1b[31m" + valid, bundle: []string{"\x1b[31m" + valid}, want: nil},
		{name: "padding", issuer: valid + "=", bundle: []string{valid + "="}, want: nil},
		{name: "standard alphabet with plus", issuer: valid[:42] + "+", bundle: []string{valid[:42] + "+"}, want: nil},
		{name: "empty", issuer: "", bundle: []string{""}, want: nil},
		{name: "invalid values among valid ones", issuer: valid,
			bundle: []string{"bad\n", trustFingerprint(3), "", trustFingerprint(4)},
			want:   []string{trustFingerprint(3), trustFingerprint(4)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r, cancel := registryWithSession(t, "p1")
			defer cancel()
			r.setTrust("p1", tt.issuer, tt.bundle)
			got := sessionOf(t, r, "p1")
			wantIssuer := ""
			if tt.issuer == valid {
				wantIssuer = valid
			}
			if got.GetCertIssuerFingerprint() != wantIssuer {
				t.Errorf("issuer = %q, want %q", got.GetCertIssuerFingerprint(), wantIssuer)
			}
			if !slices.Equal(got.GetTrustBundleFingerprints(), tt.want) {
				t.Errorf("bundle = %q, want %q", got.GetTrustBundleFingerprints(), tt.want)
			}
		})
	}
}

// TestSetTrustKeepsAtMostFour: a cluster has at most two CAs; a probe that
// reports more does not fill the admin view.
func TestSetTrustKeepsAtMostFour(t *testing.T) {
	t.Parallel()
	var bundle []string
	for i := range 6 {
		bundle = append(bundle, trustFingerprint(byte(10+i)))
	}
	r, cancel := registryWithSession(t, "p1")
	defer cancel()
	r.setTrust("p1", trustFingerprint(10), bundle)
	got := sessionOf(t, r, "p1").GetTrustBundleFingerprints()
	if !slices.Equal(got, bundle[:4]) {
		t.Errorf("bundle = %d entries %q, want the first four", len(got), got)
	}
}

// TestSetTrustAppearsInSessions: the trust of a session is part of what the
// server reports; a probe without session gets no entry.
func TestSetTrustAppearsInSessions(t *testing.T) {
	t.Parallel()
	r, cancel := registryWithSession(t, "p1")
	defer cancel()
	fp := trustFingerprint(7)
	r.setTrust("p1", fp, []string{fp})
	r.setTrust("missing", fp, []string{fp})

	srv := &Server{sessions: r}
	list := srv.Sessions()
	if len(list) != 1 {
		t.Fatalf("Sessions() has %d entries, want 1", len(list))
	}
	if list[0].GetNodeId() != "p1" || list[0].GetCertIssuerFingerprint() != fp || !slices.Equal(list[0].GetTrustBundleFingerprints(), []string{fp}) {
		t.Errorf("Sessions()[0] = %v", list[0])
	}
}

// TestSetTrustKeepsCAOfProbeCertificate: the fingerprint that is reported is
// the one pki.Fingerprint computes, so a real CA is recognised.
func TestSetTrustKeepsCAOfProbeCertificate(t *testing.T) {
	t.Parallel()
	ca, err := pki.NewCA("00000000-0000-4000-8000-000000000002", pki.DefaultAlgorithm, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	fp := pki.Fingerprint(ca.Cert)
	r, cancel := registryWithSession(t, "p1")
	defer cancel()
	r.setTrust("p1", fp, []string{fp})
	if got := sessionOf(t, r, "p1"); got.GetCertIssuerFingerprint() != fp {
		t.Errorf("issuer = %q, want the real fingerprint %q", got.GetCertIssuerFingerprint(), fp)
	}
}

// registryWithSession returns a registry with a live session of nodeID.
func registryWithSession(t *testing.T, nodeID string) (*sessionRegistry, context.CancelFunc) {
	t.Helper()
	r := newSessionRegistry()
	_, cancel := context.WithCancel(context.Background())
	r.registerSubscribe(nodeID, "inc-1", 1_000, nil, cancel)
	return r, cancel
}

// sessionOf returns the reported session of nodeID.
func sessionOf(t *testing.T, r *sessionRegistry, nodeID string) *pb.ProbeSession {
	t.Helper()
	for _, s := range r.sessionsProto() {
		if s.GetNodeId() == nodeID {
			return s
		}
	}
	t.Fatalf("no session of %s", nodeID)
	return nil
}
