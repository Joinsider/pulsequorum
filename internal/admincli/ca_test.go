// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package admincli

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"

	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
)

func TestParseCAArgs(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		args    []string
		action  pb.RotateCARequest_Action
		json    bool
		yes     bool
		manual  bool
		emerg   bool
		force   bool
		usage   bool           // a usage error
		help    bool           // flag.ErrHelp
		wantAny bool           // error expected, class not checked
		alg     pb.CAAlgorithm // of rotate; unset means ML-DSA-65
	}{
		{name: "no action", args: nil, usage: true},
		{name: "help", args: []string{"help"}, help: true},
		{name: "short help", args: []string{"-h"}, help: true},
		{name: "long help", args: []string{"--help"}, help: true},
		{name: "status", args: []string{"status"}, action: pb.RotateCARequest_ACTION_STATUS},
		{name: "status as JSON", args: []string{"status", "--json"}, action: pb.RotateCARequest_ACTION_STATUS, json: true},
		{name: "rotate is only a preview without --yes", args: []string{"rotate"}, action: pb.RotateCARequest_ACTION_ROTATE},
		{name: "rotate with --yes", args: []string{"rotate", "--yes"}, action: pb.RotateCARequest_ACTION_ROTATE, yes: true},
		{name: "rotate to ECDSA", args: []string{"rotate", "--algorithm", "ecdsa-p256"}, action: pb.RotateCARequest_ACTION_ROTATE, alg: pb.CAAlgorithm_CA_ALGORITHM_ECDSA_P256},
		{name: "unknown algorithm", args: []string{"rotate", "--algorithm", "rsa"}, usage: true},
		{name: "algorithm is only an option of rotate", args: []string{"activate", "--algorithm", "ecdsa-p256"}, wantAny: true},
		{name: "manual rotation", args: []string{"rotate", "--manual", "--yes"}, action: pb.RotateCARequest_ACTION_ROTATE, manual: true, yes: true},
		{name: "emergency rotation", args: []string{"rotate", "--emergency", "--yes"}, action: pb.RotateCARequest_ACTION_ROTATE, emerg: true, yes: true},
		{name: "manual and emergency exclude each other", args: []string{"rotate", "--manual", "--emergency", "--yes"}, usage: true},
		{name: "activate", args: []string{"activate"}, action: pb.RotateCARequest_ACTION_ACTIVATE},
		{name: "activate forced", args: []string{"activate", "--force"}, action: pb.RotateCARequest_ACTION_ACTIVATE, force: true},
		{name: "finish forced", args: []string{"finish", "--force"}, action: pb.RotateCARequest_ACTION_FINISH, force: true},
		{name: "abort", args: []string{"abort"}, action: pb.RotateCARequest_ACTION_ABORT},
		{name: "abort with leftover argument", args: []string{"abort", "now"}, usage: true},
		{name: "status with leftover argument", args: []string{"status", "extra"}, usage: true},
		{name: "unknown action", args: []string{"bogus"}, usage: true},
		{name: "flag not known to the action", args: []string{"rotate", "--json"}, wantAny: true},
		{name: "unknown flag", args: []string{"status", "--unknown"}, wantAny: true},
		{name: "force is not an option of rotate", args: []string{"rotate", "--force", "--yes"}, wantAny: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var stderr bytes.Buffer
			r, err := parseCAArgs(tt.args, &stderr)
			switch {
			case tt.help:
				if !errors.Is(err, flag.ErrHelp) {
					t.Fatalf("error = %v, want flag.ErrHelp", err)
				}
				return
			case tt.usage:
				if !errors.Is(err, errUsage) {
					t.Fatalf("error = %v, want a usage error", err)
				}
				return
			case tt.wantAny:
				if err == nil {
					t.Fatal("no error")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if r.req.GetAction() != tt.action {
				t.Errorf("action = %v, want %v", r.req.GetAction(), tt.action)
			}
			wantAlg := tt.alg
			if tt.action == pb.RotateCARequest_ACTION_ROTATE && wantAlg == 0 {
				wantAlg = pb.CAAlgorithm_CA_ALGORITHM_ML_DSA_65
			}
			if r.req.GetAlgorithm() != wantAlg {
				t.Errorf("algorithm = %v, want %v", r.req.GetAlgorithm(), wantAlg)
			}
			if r.json != tt.json || r.yes != tt.yes {
				t.Errorf("json=%v yes=%v, want %v %v", r.json, r.yes, tt.json, tt.yes)
			}
			if r.req.GetManual() != tt.manual || r.req.GetEmergency() != tt.emerg || r.req.GetForce() != tt.force {
				t.Errorf("manual=%v emergency=%v force=%v, want %v %v %v",
					r.req.GetManual(), r.req.GetEmergency(), r.req.GetForce(), tt.manual, tt.emerg, tt.force)
			}
		})
	}
}

// caFakeClient answers RotateCA with resp or err and records the request.
type caFakeClient struct {
	pb.ClusterServiceClient
	resp *pb.RotateCAResponse
	err  error
	reqs []*pb.RotateCARequest
}

func (c *caFakeClient) RotateCA(_ context.Context, req *pb.RotateCARequest, _ ...grpc.CallOption) (*pb.RotateCAResponse, error) {
	c.reqs = append(c.reqs, req)
	if c.err != nil {
		return nil, c.err
	}
	return c.resp, nil
}

// caSampleStatus is a rotation in the trust phase with one unreachable voter
// and a node name that contains an escape sequence.
func caSampleStatus() *pb.RotateCAResponse {
	return &pb.RotateCAResponse{
		Phase:        pb.RotateCAResponse_PHASE_TRUST,
		PhaseSinceMs: 1_800_000_000_000,
		Cas: []*pb.ClusterCAInfo{
			{Fingerprint: "old-fp", State: "active", NotAfterMs: 1_900_000_000_000},
			{Fingerprint: "new-fp", State: "next", NotAfterMs: 1_950_000_000_000},
		},
		Nodes: []*pb.NodeCertificateInfo{
			{NodeId: "v1", Name: "alpha", Role: "voter", Reachable: true, IssuerFingerprint: "old-fp", TrustsNewCa: true},
			{NodeId: "v2", Name: "bad\x1b[31mname", Role: "voter", Reachable: false},
		},
		Blockers: []string{"voter v2 is not reachable"},
	}
}

func TestCallCAPreviewSendsOnlyStatus(t *testing.T) {
	t.Parallel()
	// Without a rotation the preview describes what --yes would start.
	idle := &pb.RotateCAResponse{
		Phase: pb.RotateCAResponse_PHASE_NONE,
		Nodes: []*pb.NodeCertificateInfo{{NodeId: "v2", Name: "node-v2", Role: "voter", Reachable: false}},
	}
	client := &caFakeClient{resp: idle}
	var out bytes.Buffer
	r, err := parseCAArgs([]string{"rotate"}, &out)
	if err != nil {
		t.Fatal(err)
	}
	if err := callCA(context.Background(), client, r, &out); err != nil {
		t.Fatal(err)
	}
	if len(client.reqs) != 1 || client.reqs[0].GetAction() != pb.RotateCARequest_ACTION_STATUS {
		t.Fatalf("requests = %v, want one STATUS", client.reqs)
	}
	if !strings.Contains(out.String(), "preview:") || !strings.Contains(out.String(), "--yes") {
		t.Errorf("preview text missing:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "Rerun with --yes to start.") {
		t.Errorf("rerun hint missing:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "1 node(s) are not reachable") {
		t.Errorf("unreachable count missing:\n%s", out.String())
	}
}

func TestCallCAPreviewWithRotationInProgress(t *testing.T) {
	t.Parallel()
	client := &caFakeClient{resp: caSampleStatus()}
	var out bytes.Buffer
	r := caRequest{req: &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_ROTATE}}
	if err := callCA(context.Background(), client, r, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "a rotation is already in progress") {
		t.Errorf("no warning about the running rotation:\n%s", out.String())
	}
}

func TestCallCAYesSendsRotate(t *testing.T) {
	t.Parallel()
	client := &caFakeClient{resp: caSampleStatus()}
	var out bytes.Buffer
	r := caRequest{req: &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_ROTATE, Emergency: true}, yes: true}
	if err := callCA(context.Background(), client, r, &out); err != nil {
		t.Fatal(err)
	}
	if len(client.reqs) != 1 {
		t.Fatalf("%d requests, want 1", len(client.reqs))
	}
	got := client.reqs[0]
	if got.GetAction() != pb.RotateCARequest_ACTION_ROTATE || !got.GetEmergency() {
		t.Errorf("request = %v, want ROTATE with emergency", got)
	}
	if strings.Contains(out.String(), "preview:") {
		t.Errorf("a started rotation printed a preview:\n%s", out.String())
	}
}

func TestCallCAJSONIsValid(t *testing.T) {
	t.Parallel()
	client := &caFakeClient{resp: caSampleStatus()}
	var out bytes.Buffer
	r := caRequest{req: &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_STATUS}, json: true}
	if err := callCA(context.Background(), client, r, &out); err != nil {
		t.Fatal(err)
	}
	var back pb.RotateCAResponse
	if err := protojson.Unmarshal(out.Bytes(), &back); err != nil {
		t.Fatalf("output is not valid JSON: %v\n%s", err, out.String())
	}
	if back.GetPhase() != pb.RotateCAResponse_PHASE_TRUST || len(back.GetCas()) != 2 || len(back.GetNodes()) != 2 {
		t.Errorf("JSON round trip lost data: %v", &back)
	}
	if !strings.Contains(out.String(), `"phase"`) {
		t.Error("JSON output does not name the phase")
	}
}

func TestCallCAStatusOutput(t *testing.T) {
	t.Parallel()
	client := &caFakeClient{resp: caSampleStatus()}
	var out bytes.Buffer
	r := caRequest{req: &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_STATUS}}
	if err := callCA(context.Background(), client, r, &out); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	for _, want := range []string{
		"1/2 trust",
		"old-fp", "new-fp", "active", "next",
		"waiting for:",
		"voter v2 is not reachable",
		fmt.Sprintf("%q", "alpha"),
		fmt.Sprintf("%q", "bad\x1b[31mname"),
	} {
		if !strings.Contains(text, want) {
			t.Errorf("output does not contain %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "\x1b") {
		t.Errorf("a control character reached the terminal:\n%q", text)
	}
	if !strings.Contains(text, "unknown") {
		t.Error("an unreachable node should show its trust as unknown")
	}
}

func TestCallCAStatusPhases(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		phase     pb.RotateCAResponse_Phase
		emergency bool
		manual    bool
		want      string
	}{
		{name: "none", phase: pb.RotateCAResponse_PHASE_NONE, want: "phase: no rotation"},
		{name: "trust", phase: pb.RotateCAResponse_PHASE_TRUST, want: "1/2 trust"},
		{name: "issue", phase: pb.RotateCAResponse_PHASE_ISSUE, want: "2/2 issue"},
		{name: "abort", phase: pb.RotateCAResponse_PHASE_ABORT, want: "aborted"},
		{name: "emergency manual", phase: pb.RotateCAResponse_PHASE_ISSUE, emergency: true, manual: true, want: "2/2 issue: the new CA signs, the old one is still trusted (emergency) (manual)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			client := &caFakeClient{resp: &pb.RotateCAResponse{Phase: tt.phase, Emergency: tt.emergency, Manual: tt.manual}}
			var out bytes.Buffer
			r := caRequest{req: &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_STATUS}}
			if err := callCA(context.Background(), client, r, &out); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out.String(), tt.want) {
				t.Errorf("output does not contain %q:\n%s", tt.want, out.String())
			}
		})
	}
}

func TestCallCAErrorMapping(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		err     error
		wantMsg string
	}{
		{name: "rejected by the cluster", err: status.Error(codes.FailedPrecondition, "voter v2 is not reachable"), wantMsg: "voter v2 is not reachable"},
		{name: "temporarily unavailable", err: status.Error(codes.Unavailable, "not the leader"), wantMsg: "not possible at the moment, retry: not the leader"},
		{name: "old binary", err: status.Error(codes.Unimplemented, "RotateCA"), wantMsg: "the cluster is being updated"},
		{name: "unexpected", err: status.Error(codes.Internal, "disk on fire"), wantMsg: "CA rotation:"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			client := &caFakeClient{err: tt.err}
			var out bytes.Buffer
			r := caRequest{req: &pb.RotateCARequest{Action: pb.RotateCARequest_ACTION_STATUS}}
			err := callCA(context.Background(), client, r, &out)
			if err == nil || !strings.Contains(err.Error(), tt.wantMsg) {
				t.Fatalf("error = %v, want it to contain %q", err, tt.wantMsg)
			}
			if out.Len() != 0 {
				t.Errorf("output written on error: %q", out.String())
			}
		})
	}
}
