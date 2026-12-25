// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package admincli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joinsider/pulsequorum/internal/config"
)

// backupEnv returns an Env with buffers and a configuration without secrets.
func backupEnv(stdin string) (Env, *bytes.Buffer, *bytes.Buffer) {
	var stdout, stderr bytes.Buffer
	return Env{Getenv: func(string) string { return "" }, Stdin: strings.NewReader(stdin), Stdout: &stdout, Stderr: &stderr}, &stdout, &stderr
}

// readTestFile reads a file the test itself created in a temporary directory.
func readTestFile(path string) ([]byte, error) {
	return os.ReadFile(path) //nolint:gosec // G304: the test reads its own temporary file
}

// TestBackupSealerRoundTrip: the passphrase file that seals a backup opens it
// again through backupOpener, so the two sides of the CLI agree.
func TestBackupSealerRoundTrip(t *testing.T) {
	pass := filepath.Join(t.TempDir(), "pass")
	if err := os.WriteFile(pass, []byte("a passphrase of sixteen+\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env, _, _ := backupEnv("")
	choice, err := backupSealer(env, nil, "", pass)
	if err != nil {
		t.Fatal(err)
	}
	if !choice.Passphrase || len(choice.Fingerprints) != 0 {
		t.Fatalf("choice = %+v, want a passphrase without recipients", choice)
	}
	var sealed bytes.Buffer
	w, err := choice.Sealer.Seal(&sealed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(w, "payload"); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	opener, err := backupOpener(env, "", pass)
	if err != nil {
		t.Fatal(err)
	}
	r, err := opener.Open(&sealed)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(r)
	if err != nil || string(got) != "payload" {
		t.Fatalf("opened %q, %v; want %q", got, err, "payload")
	}
}

// TestBackupFlagErrors: wrong flags fail as usage errors before a cluster is
// touched, so the empty data directory stays empty.
func TestBackupFlagErrors(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(t.TempDir(), "out.sealed")
	pass := filepath.Join(t.TempDir(), "pass")
	if err := os.WriteFile(pass, []byte("a passphrase of sixteen+\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"missing --out", []string{}, "--out is required"},
		{"--metrics-since without --metrics", []string{"--out", out, "--metrics-since", "1h"}, "needs --metrics"},
		{"negative --metrics-since", []string{"--out", out, "--metrics", "--metrics-since", "-1h"}, "must not be negative"},
		{"recipient and passphrase file", []string{"--out", out, "--recipient", "age1example", "--passphrase-file", pass}, "not both"},
		{"unexpected argument", []string{"--out", out, "extra"}, "unexpected arguments"},
		{"unknown flag", []string{"--out", out, "--bogus"}, "flag provided but not defined"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			before := dirEntries(t, dir)
			env, stdout, _ := backupEnv("")
			err := runBackup(context.Background(), config.Config{DataDir: dir}, tc.args, env)
			if err == nil || !errors.Is(err, errUsage) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want a usage error containing %q", err, tc.want)
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want nothing", stdout.String())
			}
			if after := dirEntries(t, dir); len(after) != len(before) {
				t.Errorf("data directory changed: %v -> %v", before, after)
			}
		})
	}
}

// TestBackupRefusesExistingOut: an existing file is never overwritten, and the
// refusal comes before the passphrase is read from stdin.
func TestBackupRefusesExistingOut(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(t.TempDir(), "backup.sealed")
	if err := os.WriteFile(out, []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}
	env, _, _ := backupEnv("passphrase from stdin\n")
	err := runBackup(context.Background(), config.Config{DataDir: dir}, []string{"--out", out}, env)
	if err == nil || !strings.Contains(err.Error(), "never overwritten") {
		t.Fatalf("err = %v, want the refusal to overwrite", err)
	}
	if got, _ := readTestFile(out); string(got) != "keep me" {
		t.Errorf("existing file changed to %q", got)
	}
	if _, err := os.Stat(out + partialSuffix); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("partial file exists: %v", err)
	}
}

// TestBackupHelp: -h prints the flags to stderr and exits 0 without touching
// anything.
func TestBackupHelp(t *testing.T) {
	dir := t.TempDir()
	before := dirEntries(t, dir)
	code, out, errOut := runCLI(t, dir, "backup", "-h")
	if code != ExitOK {
		t.Fatalf("exit %d, want %d; stderr %q", code, ExitOK, errOut)
	}
	for _, want := range []string{"--out", "--recipient", "--passphrase-file", "--metrics-since"} {
		if !strings.Contains(errOut, want) {
			t.Errorf("usage lacks %s: %q", want, errOut)
		}
	}
	if out != "" {
		t.Errorf("stdout = %q, want nothing", out)
	}
	if after := dirEntries(t, dir); len(after) != len(before) {
		t.Errorf("help changed the data directory: %v -> %v", before, after)
	}
}

// TestBackupRunUsageExit: a missing --out ends with ExitUsage through Run.
func TestBackupRunUsageExit(t *testing.T) {
	dir := t.TempDir()
	code, _, errOut := runCLI(t, dir, "backup")
	if code != ExitUsage {
		t.Fatalf("exit %d, want %d; stderr %q", code, ExitUsage, errOut)
	}
	if !strings.Contains(errOut, "--out is required") {
		t.Errorf("stderr = %q", errOut)
	}
}

func TestWriteFileAtomicSuccess(t *testing.T) {
	out := filepath.Join(t.TempDir(), "backup.sealed")
	err := writeFileAtomic(out, func(w io.Writer) error {
		_, err := io.WriteString(w, "sealed bytes")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := readTestFile(out)
	if err != nil || string(got) != "sealed bytes" {
		t.Fatalf("content = %q, %v", got, err)
	}
	info, err := os.Stat(out)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("mode = %o, want 600", perm)
	}
	if _, err := os.Stat(out + partialSuffix); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("partial file left behind: %v", err)
	}
}

// TestWriteFileAtomicFailureRemovesPartial: a failing write leaves neither the
// partial file nor the target.
func TestWriteFileAtomicFailureRemovesPartial(t *testing.T) {
	out := filepath.Join(t.TempDir(), "backup.sealed")
	boom := errors.New("export broke")
	err := writeFileAtomic(out, func(w io.Writer) error {
		_, _ = io.WriteString(w, "half a backup")
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want %v", err, boom)
	}
	for _, p := range []string{out, out + partialSuffix} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s exists after a failed export: %v", p, err)
		}
	}
}

func TestWriteFileAtomicRefusesExisting(t *testing.T) {
	out := filepath.Join(t.TempDir(), "backup.sealed")
	if err := os.WriteFile(out, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	called := false
	err := writeFileAtomic(out, func(io.Writer) error { called = true; return nil })
	if err == nil || called {
		t.Fatalf("err = %v, called = %v; want refusal before writing", err, called)
	}
	if got, _ := readTestFile(out); string(got) != "old" {
		t.Errorf("existing file changed to %q", got)
	}
	if _, err := os.Stat(out + partialSuffix); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("partial file exists: %v", err)
	}
}

// TestWriteFileAtomicKeepsForeignPartial: a leftover partial file of someone
// else is not reused or removed; the export fails instead.
func TestWriteFileAtomicKeepsForeignPartial(t *testing.T) {
	out := filepath.Join(t.TempDir(), "backup.sealed")
	partial := out + partialSuffix
	if err := os.WriteFile(partial, []byte("leftover"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := writeFileAtomic(out, func(w io.Writer) error {
		_, err := io.WriteString(w, "new")
		return err
	})
	if err == nil {
		t.Fatal("no error with an existing partial file")
	}
	if got, _ := readTestFile(partial); string(got) != "leftover" {
		t.Errorf("foreign partial file changed to %q", got)
	}
	if _, err := os.Stat(out); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("target exists: %v", err)
	}
}

func TestRefuseExistingStdout(t *testing.T) {
	if err := refuseExisting(stdoutOut); err != nil {
		t.Errorf("stdout refused: %v", err)
	}
}
