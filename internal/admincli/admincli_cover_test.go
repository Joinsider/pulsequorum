// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package admincli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joinsider/pulsequorum/internal/config"
)

// envFrom returns an Env whose configuration comes from vars, with stdin as
// the given input.
func envFrom(vars map[string]string, stdin string) (Env, *bytes.Buffer, *bytes.Buffer) {
	var stdout, stderr bytes.Buffer
	return Env{
		Getenv: func(k string) string { return vars[k] },
		Stdin:  strings.NewReader(stdin),
		Stdout: &stdout,
		Stderr: &stderr,
	}, &stdout, &stderr
}

// TestRunExitCodes: every way of calling the admin command maps to the exit
// code of ADR 0019 and says what went wrong on stderr.
func TestRunExitCodes(t *testing.T) {
	dir := t.TempDir()
	valid := map[string]string{"DATA_DIR": dir, "NODE_NAME": "node1"}
	badAuth := map[string]string{"DATA_DIR": dir, "NODE_NAME": "node1", "AUTH_MODE": "bogus"}
	tests := []struct {
		name   string
		args   []string
		vars   map[string]string
		code   int
		stdout string // substring, if set
		stderr string // substring, if set
	}{
		{name: "no command prints usage", args: nil, vars: valid, code: ExitOK, stdout: "usage: pulsequorum admin"},
		{name: "help", args: []string{"help"}, vars: valid, code: ExitOK, stdout: "commands:"},
		{name: "short help", args: []string{"-h"}, vars: valid, code: ExitOK, stdout: "commands:"},
		{name: "long help", args: []string{"--help"}, vars: valid, code: ExitOK, stdout: "commands:"},
		{name: "unknown command", args: []string{"explode"}, vars: valid, code: ExitUsage, stderr: `unknown admin command "explode"`},
		{name: "invalid configuration", args: []string{"raft-info"}, vars: badAuth, code: ExitUsage, stderr: "invalid configuration"},
		{name: "usage error of a command", args: []string{"ca"}, vars: valid, code: ExitUsage, stderr: "ca needs an action"},
		{name: "unknown flag of restore", args: []string{"restore", "--bogus"}, vars: valid, code: ExitUsage, stderr: "flag provided but not defined"},
		{name: "command help is not an error", args: []string{"restore", "-h"}, vars: valid, code: ExitOK},
		{name: "command failure", args: []string{"raft-info"}, vars: valid, code: ExitError, stderr: "admin raft-info:"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env, stdout, stderr := envFrom(tc.vars, "")
			code := Run(context.Background(), tc.args, env)
			if code != tc.code {
				t.Fatalf("exit %d, want %d; stderr %q", code, tc.code, stderr.String())
			}
			if tc.stdout != "" && !strings.Contains(stdout.String(), tc.stdout) {
				t.Errorf("stdout lacks %q: %q", tc.stdout, stdout.String())
			}
			if tc.stderr != "" && !strings.Contains(stderr.String(), tc.stderr) {
				t.Errorf("stderr lacks %q: %q", tc.stderr, stderr.String())
			}
		})
	}
}

// TestUsageListsEveryCommand: the overview names each subcommand with its
// summary, so no command can be missing from the help.
func TestUsageListsEveryCommand(t *testing.T) {
	var buf bytes.Buffer
	usage(&buf)
	out := buf.String()
	for _, c := range commands() {
		if !strings.Contains(out, "  "+c.name) || !strings.Contains(out, c.summary) {
			t.Errorf("usage lacks command %q with its summary", c.name)
		}
	}
	if !strings.Contains(out, "pulsequorum admin <command> -h") {
		t.Errorf("usage lacks the hint for per-command help: %q", out)
	}
}

// TestReadPassphraseNonTerminal: passphrases from a file or from a pipe are
// read without their line break; oversized or missing input is refused.
func TestReadPassphraseNonTerminal(t *testing.T) {
	dir := t.TempDir()
	crlf := filepath.Join(dir, "crlf")
	if err := os.WriteFile(crlf, []byte("file passphrase value\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	huge := filepath.Join(dir, "huge")
	if err := os.WriteFile(huge, bytes.Repeat([]byte("p"), maxKeyFileBytes+10), 0o600); err != nil {
		t.Fatal(err)
	}
	env, _, _ := envFrom(nil, "pipe passphrase\nsecond line\n")
	emptyEnv, _, _ := envFrom(nil, "")

	got, err := readPassphrase(env, crlf, false)
	if err != nil || got != "file passphrase value" {
		t.Errorf("file = %q, %v", got, err)
	}
	if _, err := readPassphrase(env, filepath.Join(dir, "missing"), false); err == nil || !strings.Contains(err.Error(), "read passphrase file") {
		t.Errorf("missing file: %v", err)
	}
	if _, err := readPassphrase(env, huge, false); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("oversized file: %v", err)
	}
	got, err = readPassphrase(env, "", false)
	if err != nil || got != "pipe passphrase" {
		t.Errorf("stdin = %q, %v; want the first line only", got, err)
	}
	if _, err := readPassphrase(emptyEnv, "", false); err == nil || !strings.Contains(err.Error(), "no passphrase on stdin") {
		t.Errorf("empty stdin: %v", err)
	}
	long := strings.Repeat("q", 3*maxPassphraseBytes)
	longEnv, _, _ := envFrom(nil, long)
	got, err = readPassphrase(longEnv, "", true)
	if err != nil || len(got) != maxPassphraseBytes {
		t.Errorf("unbounded stdin read %d bytes, err %v; want the %d-byte cap", len(got), err, maxPassphraseBytes)
	}
}

// TestRestoreKeyFileErrors: an identity file that cannot be read or parsed stops
// the restore before the node is contacted, and the message names the file.
func TestRestoreKeyFileErrors(t *testing.T) {
	dir := t.TempDir()
	garbage := filepath.Join(dir, "identity")
	if err := os.WriteFile(garbage, []byte("this is not an age identity\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env, _, _ := envFrom(nil, "")
	if _, _, err := restoreKey(env, filepath.Join(dir, "missing"), ""); err == nil || !strings.Contains(err.Error(), "read identity file") {
		t.Errorf("missing identity: %v", err)
	}
	if _, _, err := restoreKey(env, garbage, ""); err == nil {
		t.Error("a file that is not an identity was accepted")
	}
}

// TestRestoreHelpAndUnknownFlag: -h prints the restore usage and succeeds;
// an unknown flag is a usage error and nothing is printed to stdout.
func TestRestoreHelpAndUnknownFlag(t *testing.T) {
	env, stdout, stderr := backupEnv("")
	if err := runRestore(context.Background(), config.Config{}, []string{"-h"}, env); err != nil {
		t.Fatalf("restore -h: %v", err)
	}
	if !strings.Contains(stderr.String(), "--identity-file") {
		t.Errorf("help lacks the flags: %q", stderr.String())
	}
	env, stdout2, _ := backupEnv("")
	err := runRestore(context.Background(), config.Config{}, []string{"--nope"}, env)
	if err == nil || !strings.Contains(err.Error(), "flag provided but not defined") {
		t.Fatalf("unknown flag: %v", err)
	}
	if stdout.Len() != 0 || stdout2.Len() != 0 {
		t.Errorf("stdout = %q / %q, want nothing", stdout.String(), stdout2.String())
	}
}

// TestRestoreRefusesBeforeContactingNode: a backup that cannot be opened or
// verified stops the restore before any connection is made; the messages name
// the step that failed.
func TestRestoreRefusesBeforeContactingNode(t *testing.T) {
	identity, _ := restoreTestIdentity(t)
	tests := []struct {
		name    string
		in      func(t *testing.T) string
		wantErr string
	}{
		{"backup file missing", func(t *testing.T) string {
			return filepath.Join(t.TempDir(), "missing.sealed")
		}, "open backup"},
		{"file is not a backup", func(t *testing.T) string {
			return restoreTestFile(t, []byte("plain text, not a sealed backup"))
		}, "cannot decrypt"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env, _, _ := backupEnv("")
			args := []string{"--in", tc.in(t), "--identity-file", identity, "--yes"}
			err := runRestore(context.Background(), config.Config{DataDir: t.TempDir()}, args, env)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want %q", err, tc.wantErr)
			}
		})
	}
}
