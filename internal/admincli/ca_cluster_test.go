// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package admincli

import (
	"context"
	"errors"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/joinsider/pulsequorum/internal/config"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
)

// TestRunCAPreconditions: without the advertised address or without state
// the command stops before it dials anything and changes nothing.
func TestRunCAPreconditions(t *testing.T) {
	v := newVoterDataDir(t)
	noState := t.TempDir()
	writeNodeID(t, noState, testNodeID)
	tests := []struct {
		name    string
		cfg     config.Config
		wantErr string
	}{
		{"advertise address not set", config.Config{DataDir: v.dir}, "CLUSTER_ADVERTISE is not set"},
		{"no node ID", config.Config{DataDir: t.TempDir(), ClusterAdvertise: "127.0.0.1:1"}, "read node ID"},
		{"no state", config.Config{DataDir: noState, ClusterAdvertise: "127.0.0.1:1"}, "no state in"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env, stdout, _ := backupEnv("")
			err := runCA(context.Background(), tc.cfg, []string{"status"}, env)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want %q", err, tc.wantErr)
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want nothing", stdout.String())
			}
		})
	}
}

// TestRunCAUsageErrorsStopBeforeDialing: a wrong invocation is reported before
// the node is contacted; help exits without an error.
func TestRunCAUsageErrorsStopBeforeDialing(t *testing.T) {
	v := newVoterDataDir(t)
	fake := &fakeCluster{}
	addr := startFakeCluster(t, v, fake)
	tests := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{"no action", nil, "ca needs an action"},
		{"unknown action", []string{"explode"}, "unknown ca action"},
		{"manual and emergency", []string{"rotate", "--manual", "--emergency", "--yes"}, "exclude each other"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env, _, _ := backupEnv("")
			err := runCA(context.Background(), v.config(addr), tc.args, env)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want %q", err, tc.wantErr)
			}
		})
	}
	if n := len(fake.rotateRequests()); n != 0 {
		t.Errorf("node received %d RotateCA calls, want none", n)
	}
	env, _, _ := backupEnv("")
	if err := runCA(context.Background(), v.config(addr), []string{"help"}, env); err != nil {
		t.Errorf("help: %v", err)
	}
}

// TestRunCAStatusThroughNode: status is forwarded to the node as a STATUS
// action and the phase and the CA table are printed.
func TestRunCAStatusThroughNode(t *testing.T) {
	v := newVoterDataDir(t)
	fake := &fakeCluster{rotateResp: caSampleStatus()}
	addr := startFakeCluster(t, v, fake)
	env, stdout, _ := backupEnv("")

	if err := runCA(context.Background(), v.config(addr), []string{"status"}, env); err != nil {
		t.Fatalf("status: %v", err)
	}
	reqs := fake.rotateRequests()
	if len(reqs) != 1 || reqs[0].GetAction() != pb.RotateCARequest_ACTION_STATUS {
		t.Fatalf("RotateCA requests = %v, want one STATUS", reqs)
	}
	if !strings.Contains(stdout.String(), "phase: ") {
		t.Errorf("stdout lacks the phase: %q", stdout.String())
	}
}

// TestRunCARotatePreviewSendsStatusOnly: without --yes a rotation is only
// previewed, so the node receives a STATUS request and nothing rotates.
func TestRunCARotatePreviewSendsStatusOnly(t *testing.T) {
	v := newVoterDataDir(t)
	fake := &fakeCluster{rotateResp: &pb.RotateCAResponse{Phase: pb.RotateCAResponse_PHASE_NONE}}
	addr := startFakeCluster(t, v, fake)
	env, stdout, _ := backupEnv("")

	if err := runCA(context.Background(), v.config(addr), []string{"rotate"}, env); err != nil {
		t.Fatalf("rotate preview: %v", err)
	}
	reqs := fake.rotateRequests()
	if len(reqs) != 1 || reqs[0].GetAction() != pb.RotateCARequest_ACTION_STATUS {
		t.Fatalf("RotateCA requests = %v, want one STATUS", reqs)
	}
	if !strings.Contains(stdout.String(), "--yes") {
		t.Errorf("preview does not say how to start: %q", stdout.String())
	}
}

// TestRunCARotateWithYesStartsRotation: --yes sends the ROTATE request with
// the chosen algorithm and the manual flag.
func TestRunCARotateWithYesStartsRotation(t *testing.T) {
	v := newVoterDataDir(t)
	fake := &fakeCluster{}
	addr := startFakeCluster(t, v, fake)
	env, _, _ := backupEnv("")

	args := []string{"rotate", "--manual", "--algorithm", "ecdsa-p256", "--yes"}
	if err := runCA(context.Background(), v.config(addr), args, env); err != nil {
		t.Fatalf("rotate: %v", err)
	}
	reqs := fake.rotateRequests()
	if len(reqs) != 1 {
		t.Fatalf("RotateCA calls = %d, want 1", len(reqs))
	}
	r := reqs[0]
	if r.GetAction() != pb.RotateCARequest_ACTION_ROTATE || !r.GetManual() || r.GetEmergency() {
		t.Errorf("request = %v, want ROTATE, manual, not emergency", r)
	}
	if r.GetAlgorithm() != pb.CAAlgorithm_CA_ALGORITHM_ECDSA_P256 {
		t.Errorf("algorithm = %v, want ECDSA P-256", r.GetAlgorithm())
	}
}

// TestRunCAErrorsFromNode: the node's refusals reach the operator with the
// meaning the error mapping gives them.
func TestRunCAErrorsFromNode(t *testing.T) {
	v := newVoterDataDir(t)
	tests := []struct {
		name    string
		err     error
		wantErr string
	}{
		{"precondition", status.Error(codes.FailedPrecondition, "no probe has joined"), "no probe has joined"},
		{"unavailable", status.Error(codes.Unavailable, "leader changed"), "not possible at the moment, retry: leader changed"},
		{"unimplemented", status.Error(codes.Unimplemented, "old binary"), "cluster is being updated"},
		{"other", errors.New("boom"), "CA rotation: rpc error"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			addr := startFakeCluster(t, v, &fakeCluster{rotateErr: tc.err})
			env, _, _ := backupEnv("")
			err := runCA(context.Background(), v.config(addr), []string{"activate"}, env)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want %q", err, tc.wantErr)
			}
		})
	}
}

// TestRunCANodeNotRunning: a node that does not listen yields an error and no
// output.
func TestRunCANodeNotRunning(t *testing.T) {
	v := newVoterDataDir(t)
	env, stdout, _ := backupEnv("")
	err := runCA(context.Background(), v.config(closedAddr(t)), []string{"status"}, env)
	if err == nil {
		t.Fatal("status against a closed port succeeded")
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want nothing", stdout.String())
	}
}

// TestRunCADataDirUnchanged: a failing call leaves the data directory alone.
func TestRunCADataDirUnchanged(t *testing.T) {
	v := newVoterDataDir(t)
	before := dirEntries(t, v.dir)
	env, _, _ := backupEnv("")
	_ = runCA(context.Background(), v.config(closedAddr(t)), []string{"abort"}, env)
	if after := dirEntries(t, v.dir); len(after) != len(before) {
		t.Errorf("data directory changed: %v -> %v", before, after)
	}
}
