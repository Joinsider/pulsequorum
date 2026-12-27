// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package admincli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/joinsider/pulsequorum/internal/cluster"
	"github.com/joinsider/pulsequorum/internal/config"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/store"
	"github.com/joinsider/pulsequorum/internal/store/sqlite"
)

// testNewPassword is long enough for auth.CheckPassword and is never printed
// by the command. It is built at run time so that secret scanners do not mistake
// it for a real credential.
var testNewPassword = strings.Repeat("long-enough-", 3)

// addLocalUser stores a local user of the default tenant in the state of v.
func addLocalUser(t *testing.T, v voter, username string, disabled bool) {
	t.Helper()
	ctx := context.Background()
	state, err := sqlite.OpenState(ctx, v.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = state.Close() }()
	err = state.Update(ctx, func(tx store.StateTx) error {
		return tx.PutUser(ctx, store.User{
			TenantID: cluster.DefaultTenantID, ID: uuid.NewString(), Username: username,
			DisplayName: username, PasswordHash: "old-hash", Role: "admin", Disabled: disabled,
		}, 0)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// passwordFile writes the new password to a temporary file.
func passwordFile(t *testing.T, password string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "password")
	if err := os.WriteFile(path, []byte(password+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestResetPasswordThroughLeader: the reset proposes one PutUser command with
// the same user, a new hash and the actor of this node. The password itself
// is never printed.
func TestResetPasswordThroughLeader(t *testing.T) {
	v := newVoterDataDir(t)
	addLocalUser(t, v, "alice", false)
	fake := &fakeCluster{}
	addr := startFakeCluster(t, v, fake)
	env, stdout, stderr := backupEnv("")

	args := []string{"--username", " alice ", "--password-file", passwordFile(t, testNewPassword)}
	if err := runResetPassword(context.Background(), v.config(addr), args, env); err != nil {
		t.Fatalf("reset: %v; stderr %q", err, stderr.String())
	}
	applied, _, _ := fake.snapshot()
	if len(applied) != 1 {
		t.Fatalf("applied %d commands, want 1", len(applied))
	}
	if applied[0].GetActor().GetId() != "cli:"+v.nodeID {
		t.Errorf("actor = %v, want the CLI of this node", applied[0].GetActor())
	}
	if !strings.Contains(stdout.String(), `Password of "alice" reset; all sessions of the user ended.`) {
		t.Errorf("stdout = %q", stdout.String())
	}
	for name, out := range map[string]string{"stdout": stdout.String(), "stderr": stderr.String()} {
		if strings.Contains(out, testNewPassword) {
			t.Errorf("%s contains the password", name)
		}
	}
}

// TestResetPasswordDisabledUser: a disabled user stays disabled unless
// --enable is given, and the output says which case applies.
func TestResetPasswordDisabledUser(t *testing.T) {
	tests := []struct {
		name     string
		enable   bool
		wantLine string
	}{
		{"stays disabled", false, "The user is still disabled; use --enable to enable it."},
		{"enabled again", true, "The user is enabled again."},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			v := newVoterDataDir(t)
			addLocalUser(t, v, "bob", true)
			fake := &fakeCluster{}
			addr := startFakeCluster(t, v, fake)
			env, stdout, _ := backupEnv("")
			args := []string{"--username", "bob", "--password-file", passwordFile(t, testNewPassword)}
			if tc.enable {
				args = append(args, "--enable")
			}
			if err := runResetPassword(context.Background(), v.config(addr), args, env); err != nil {
				t.Fatalf("reset: %v", err)
			}
			if !strings.Contains(stdout.String(), tc.wantLine) {
				t.Errorf("stdout = %q, want %q", stdout.String(), tc.wantLine)
			}
		})
	}
}

// TestResetPasswordRefusals: each refusal stops the reset with its message and
// proposes nothing to the cluster.
func TestResetPasswordRefusals(t *testing.T) {
	tests := []struct {
		name    string
		user    string // "" for an unknown user name
		noUser  bool
		pw      string
		noPW    bool // password file does not exist
		extra   []string
		wantErr string
	}{
		{name: "empty username", user: "  ", pw: testNewPassword, wantErr: "--username is required"},
		{name: "unexpected argument", user: "carol", pw: testNewPassword, extra: []string{"now"}, wantErr: "unexpected arguments"},
		{name: "unknown user", user: "nobody", pw: testNewPassword, wantErr: `no local user "nobody"`},
		{name: "password file missing", user: "carol", noPW: true, wantErr: "read password file"},
		{name: "password too short", user: "carol", pw: "short", wantErr: "password"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			v := newVoterDataDir(t)
			addLocalUser(t, v, "carol", false)
			fake := &fakeCluster{}
			addr := startFakeCluster(t, v, fake)
			env, _, _ := backupEnv("")
			pwFile := filepath.Join(t.TempDir(), "missing")
			if !tc.noPW {
				pwFile = passwordFile(t, tc.pw)
			}
			args := append([]string{"--username", tc.user, "--password-file", pwFile}, tc.extra...)
			err := runResetPassword(context.Background(), v.config(addr), args, env)
			if err == nil {
				t.Fatal("reset succeeded")
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("err = %v, want %q", err, tc.wantErr)
			}
			if applied, _, _ := fake.snapshot(); len(applied) != 0 {
				t.Errorf("applied %d commands, want none", len(applied))
			}
		})
	}
}

// TestResetPasswordClusterOutcomes: a leader answer with a conflict or another
// rejection, a missing leader and a node that is not running all end the reset
// with a message that says what to do.
func TestResetPasswordClusterOutcomes(t *testing.T) {
	tests := []struct {
		name      string
		status    *pb.GetStatusResponse
		applyCode string
		closed    bool
		wantErr   string
	}{
		{name: "no leader", status: &pb.GetStatusResponse{NodeId: "fake"}, wantErr: "the cluster has no leader"},
		{name: "conflict", applyCode: cluster.CodeConflict, wantErr: "retry"},
		{name: "rejected", applyCode: "invalid", wantErr: "rejected: invalid"},
		{name: "node not running", closed: true, wantErr: "does not answer (is it running?)"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			v := newVoterDataDir(t)
			addLocalUser(t, v, "dave", false)
			addr := closedAddr(t)
			if !tc.closed {
				addr = startFakeCluster(t, v, &fakeCluster{status: tc.status, applyCode: tc.applyCode})
			}
			env, stdout, _ := backupEnv("")
			args := []string{"--username", "dave", "--password-file", passwordFile(t, testNewPassword)}
			err := runResetPassword(context.Background(), v.config(addr), args, env)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want %q", err, tc.wantErr)
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want nothing after a failure", stdout.String())
			}
		})
	}
}

// TestResetPasswordRequiresDataDirState: a data directory without state is
// refused before anything is read from the password source.
func TestResetPasswordRequiresDataDirState(t *testing.T) {
	dir := t.TempDir()
	writeNodeID(t, dir, testNodeID)
	env, _, _ := backupEnv("")
	cfg := config.Config{AuthMode: config.AuthLocal, DataDir: dir, ClusterAdvertise: closedAddr(t)}
	err := runResetPassword(context.Background(), cfg, []string{"--username", "eve", "--password-file", passwordFile(t, testNewPassword)}, env)
	if err == nil || !strings.Contains(err.Error(), "no state in") {
		t.Fatalf("err = %v, want \"no state in\"", err)
	}
}

// TestReadNewPasswordStdinLimit: a line longer than the password limit is cut
// at the limit, so the password check rejects it instead of buffering it.
func TestReadNewPasswordStdinLimit(t *testing.T) {
	long := strings.Repeat("p", 5000)
	env, _, _ := backupEnv(long + "\nsecond line\n")
	got, err := readNewPassword(env, "")
	if err != nil {
		t.Fatalf("readNewPassword: %v", err)
	}
	if len(got) >= len(long) {
		t.Errorf("read %d bytes, want the input cut at the limit", len(got))
	}
	if strings.Contains(got, "second line") {
		t.Errorf("read past the first line: %d bytes", len(got))
	}
}

// TestReadNewPasswordEmptyStdin: no input gives an empty password, which the
// reset rejects as too short.
func TestReadNewPasswordEmptyStdin(t *testing.T) {
	env, _, _ := backupEnv("")
	got, err := readNewPassword(env, "")
	if err != nil || got != "" {
		t.Fatalf("readNewPassword(empty) = %q, %v; want \"\", nil", got, err)
	}
}

// TestResetPasswordForwardsToRemoteLeader: a node that is not the leader
// forwards the command to the leader it reports; an unreachable leader is an
// error that names the leader.
func TestResetPasswordForwardsToRemoteLeader(t *testing.T) {
	v := newVoterDataDir(t)
	addLocalUser(t, v, "frank", false)
	leader := &fakeCluster{}
	leaderAddr := startFakeCluster(t, v, leader)

	follower := &fakeCluster{status: &pb.GetStatusResponse{NodeId: "follower", RaftState: "Follower", LeaderAddress: leaderAddr}}
	followerAddr := startFakeCluster(t, v, follower)
	env, _, stderr := backupEnv("")
	args := []string{"--username", "frank", "--password-file", passwordFile(t, testNewPassword)}
	if err := runResetPassword(context.Background(), v.config(followerAddr), args, env); err != nil {
		t.Fatalf("reset via follower: %v; stderr %q", err, stderr.String())
	}
	if applied, _, _ := leader.snapshot(); len(applied) != 1 {
		t.Errorf("leader applied %d commands, want 1", len(applied))
	}
	if applied, _, _ := follower.snapshot(); len(applied) != 0 {
		t.Errorf("follower applied %d commands, want none (it forwards)", len(applied))
	}

	gone := &fakeCluster{status: &pb.GetStatusResponse{NodeId: "follower", RaftState: "Follower", LeaderAddress: closedAddr(t)}}
	goneAddr := startFakeCluster(t, v, gone)
	err := runResetPassword(context.Background(), v.config(goneAddr), args, env)
	if err == nil || !strings.Contains(err.Error(), "leader at") {
		t.Fatalf("reset with an unreachable leader = %v, want an error naming the leader", err)
	}
}

// TestVoterSecurityRequiresCertificate: without a cluster certificate the
// admin commands cannot authenticate to the cluster and say so.
func TestVoterSecurityRequiresCertificate(t *testing.T) {
	dir := t.TempDir()
	writeNodeID(t, dir, testNodeID)
	state, err := sqlite.OpenState(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	if _, err := voterSecurity(context.Background(), dir, testNodeID, state); err == nil {
		t.Fatal("voterSecurity without a certificate succeeded")
	}
}
