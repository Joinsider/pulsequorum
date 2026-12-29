// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package admincli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"filippo.io/age"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/joinsider/pulsequorum/internal/backup"
	"github.com/joinsider/pulsequorum/internal/config"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/secrets"
	"github.com/joinsider/pulsequorum/internal/store/sqlite/sqlitetest"
)

const restoreTestBackupID = "0190a6c2-7d1e-7b00-8000-0000000000a1"

// restoreTestBackup exports a fresh state store, sealed with sealer, and
// returns the file content.
func restoreTestBackup(t *testing.T, sealer backup.Sealer) []byte {
	t.Helper()
	st := sqlitetest.OpenState(t, t.TempDir())
	t.Cleanup(func() { _ = st.Close() })
	kek, err := secrets.LoadKEK(t.TempDir(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	_, err = backup.ExportLocal(t.Context(), st, nil, &buf, backup.Options{
		Sealer:         sealer,
		KEK:            kek,
		ProgramVersion: "test",
		BackupID:       restoreTestBackupID,
		CreatedMs:      1700000000000,
		SourceNode:     "n1",
		AuthMode:       "local",
	})
	if err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// restoreTestIdentity writes a new age identity to a file and returns the
// file and the sealer for its recipient.
func restoreTestIdentity(t *testing.T) (string, backup.Sealer) {
	t.Helper()
	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "identity.txt")
	if err := os.WriteFile(path, []byte(id.String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	recips, err := backup.ParseRecipients(id.Recipient().String())
	if err != nil {
		t.Fatal(err)
	}
	sealer, err := backup.ForRecipients(recips)
	if err != nil {
		t.Fatal(err)
	}
	return path, sealer
}

// restoreTestFile writes data to a new file in a temporary directory.
func restoreTestFile(t *testing.T, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "backup.sealed")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestRestoreFlagErrors: wrong flags fail as usage errors before anything is
// read or dialed.
func TestRestoreFlagErrors(t *testing.T) {
	identity, _ := restoreTestIdentity(t)
	pass := filepath.Join(t.TempDir(), "pass")
	if err := os.WriteFile(pass, []byte("a passphrase of sixteen+\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	in := restoreTestFile(t, []byte("not a backup"))
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"missing --in", []string{"--identity-file", identity}, "--in is required"},
		{"identity and passphrase", []string{"--in", in, "--identity-file", identity, "--passphrase-file", pass}, "not both"},
		{"unexpected argument", []string{"--in", in, "extra"}, "unexpected arguments"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env, stdout, _ := backupEnv("")
			err := runRestore(context.Background(), config.Config{}, tc.args, env)
			if err == nil || !errors.Is(err, errUsage) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want a usage error containing %q", err, tc.want)
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want nothing", stdout.String())
			}
		})
	}
}

// TestRestoreDryRun: without --yes the backup is verified and printed, the
// cluster is not dialed (the advertise address is invalid), and nothing is
// restored.
func TestRestoreDryRun(t *testing.T) {
	identity, sealer := restoreTestIdentity(t)
	in := restoreTestFile(t, restoreTestBackup(t, sealer))
	cfg := config.Config{DataDir: t.TempDir(), AuthMode: config.AuthLocal, ClusterAdvertise: "not a valid address"}
	env, stdout, stderr := backupEnv("")

	err := runRestore(context.Background(), cfg, []string{"--in", in, "--identity-file", identity}, env)
	if err != nil {
		t.Fatalf("dry run: %v; stderr %q", err, stderr.String())
	}
	out := stdout.String()
	for _, want := range []string{`"` + restoreTestBackupID + `"`, "2023-11-14T22:13:20Z", `source node:     "n1"`, `auth mode:       "local"`, "  plan                         2", "dry run only; rerun with --yes"} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(stderr.String(), "AUTH_MODE") {
		t.Errorf("unexpected AUTH_MODE warning: %q", stderr.String())
	}
}

// TestRestoreDryRunPassphraseStdin: a passphrase from stdin opens a backup
// sealed with that passphrase, and the stdin is read only once.
func TestRestoreDryRunPassphraseStdin(t *testing.T) {
	const pass = "a passphrase of sixteen+"
	passFile := filepath.Join(t.TempDir(), "pass")
	if err := os.WriteFile(passFile, []byte(pass+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env, _, _ := backupEnv("")
	choice, err := backupSealer(env, nil, "", passFile)
	if err != nil {
		t.Fatal(err)
	}
	in := restoreTestFile(t, restoreTestBackup(t, choice.Sealer))
	cfg := config.Config{DataDir: t.TempDir(), AuthMode: config.AuthLocal}
	env, stdout, _ := backupEnv(pass + "\n")
	if err := runRestore(context.Background(), cfg, []string{"--in", in}, env); err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if !strings.Contains(stdout.String(), restoreTestBackupID) {
		t.Errorf("stdout lacks the backup ID:\n%s", stdout.String())
	}
}

// TestRestoreWrongIdentity: a backup that another identity cannot open fails
// with the decryption error and prints no plan.
func TestRestoreWrongIdentity(t *testing.T) {
	_, sealer := restoreTestIdentity(t)
	other, _ := restoreTestIdentity(t)
	in := restoreTestFile(t, restoreTestBackup(t, sealer))
	cfg := config.Config{DataDir: t.TempDir(), AuthMode: config.AuthLocal}
	env, stdout, _ := backupEnv("")
	err := runRestore(context.Background(), cfg, []string{"--in", in, "--identity-file", other}, env)
	if !errors.Is(err, backup.ErrDecrypt) {
		t.Fatalf("err = %v, want backup.ErrDecrypt", err)
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want nothing", stdout.String())
	}
}

// TestRestoreAuthModeWarning: a backup from another AUTH_MODE is still a dry
// run, but the warning appears on stderr.
func TestRestoreAuthModeWarning(t *testing.T) {
	identity, sealer := restoreTestIdentity(t)
	in := restoreTestFile(t, restoreTestBackup(t, sealer))
	cfg := config.Config{DataDir: t.TempDir(), AuthMode: config.AuthOIDC}
	env, stdout, stderr := backupEnv("")
	if err := runRestore(context.Background(), cfg, []string{"--in", in, "--identity-file", identity}, env); err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if !strings.Contains(stderr.String(), `AUTH_MODE="local"`) || !strings.Contains(stderr.String(), "AUTH_MODE=oidc") {
		t.Errorf("stderr = %q, want the AUTH_MODE warning", stderr.String())
	}
	if !strings.Contains(stdout.String(), "dry run only") {
		t.Errorf("stdout lacks the dry run line:\n%s", stdout.String())
	}
}

// TestRestoreKey: the identity file and the passphrase yield the start
// message of their kind, and the opener of each one opens its backup.
func TestRestoreKey(t *testing.T) {
	identity, sealer := restoreTestIdentity(t)
	raw, err := os.ReadFile(identity) //nolint:gosec // G304: the test reads its own temporary file
	if err != nil {
		t.Fatal(err)
	}
	env, _, _ := backupEnv("")
	start, opener, err := restoreKey(env, identity, "")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(start.GetIdentity(), raw) || start.GetPassphrase() != "" {
		t.Fatalf("start = %v, want the identity file bytes", start)
	}
	if _, ok := start.GetKey().(*pb.RestoreBackupStart_Identity); !ok {
		t.Fatalf("key = %T, want identity", start.GetKey())
	}
	if _, err := backup.Verify(context.Background(), bytes.NewReader(restoreTestBackup(t, sealer)), opener); err != nil {
		t.Fatalf("identity opener: %v", err)
	}

	const pass = "a passphrase of sixteen+"
	passFile := filepath.Join(t.TempDir(), "pass")
	if err := os.WriteFile(passFile, []byte(pass+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	start, _, err = restoreKey(env, "", passFile)
	if err != nil {
		t.Fatal(err)
	}
	if start.GetPassphrase() != pass || start.GetIdentity() != nil {
		t.Fatalf("start = %v, want the passphrase", start)
	}
	if _, ok := start.GetKey().(*pb.RestoreBackupStart_Passphrase); !ok {
		t.Fatalf("key = %T, want passphrase", start.GetKey())
	}
}

// TestRestoreMapError: gRPC codes become the messages of the restore.
func TestRestoreMapError(t *testing.T) {
	tests := []struct {
		code codes.Code
		msg  string
		want string
	}{
		{codes.FailedPrecondition, "cluster has data", "this cluster is not fresh or this node is not its only member: cluster has data"},
		{codes.PermissionDenied, "only the local node may restore", "only the local node may restore"},
		{codes.Unimplemented, "", "this node does not support restore"},
	}
	for _, tc := range tests {
		err := mapRestoreError(status.Error(tc.code, tc.msg))
		if err == nil || err.Error() != tc.want {
			t.Errorf("mapRestoreError(%v) = %v, want %q", tc.code, err, tc.want)
		}
	}
}

func TestPrintRestorePlanQuotesAndWarnsPublishedStatusPages(t *testing.T) {
	var out bytes.Buffer
	s := restoreTestSummary()
	s.Header.SourceNode = "n1\x1b[31m"
	s.PublishedStatusPages = 2
	printRestorePlan(&out, s)
	got := out.String()
	if !strings.Contains(got, `source node:     "n1\x1b[31m"`) {
		t.Errorf("control characters were not escaped:\n%s", got)
	}
	if !strings.Contains(got, "2 status page(s) in this backup are published") {
		t.Errorf("missing published status pages warning:\n%s", got)
	}
}
