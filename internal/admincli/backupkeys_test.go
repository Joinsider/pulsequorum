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

	"filippo.io/age"

	"github.com/joinsider/pulsequorum/internal/backup"
	"github.com/joinsider/pulsequorum/internal/cluster"
)

// backupTestRecipient returns a new age recipient line and its public key.
func backupTestRecipient(t *testing.T) string {
	t.Helper()
	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	return id.Recipient().String()
}

// TestBackupSealerRecipients: recipients from the command line and from a file
// seal the backup with public keys and report their fingerprints. Mixing them
// with a passphrase is refused.
func TestBackupSealerRecipients(t *testing.T) {
	r1, r2 := backupTestRecipient(t), backupTestRecipient(t)
	file := filepath.Join(t.TempDir(), "recipients")
	if err := os.WriteFile(file, []byte("# operators\n"+r1+"\n\n"+r2+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env, _, _ := backupEnv("")

	choice, err := backupSealer(env, []string{r1}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if choice.Passphrase || len(choice.Fingerprints) != 1 {
		t.Errorf("command line: choice = %+v, want one fingerprint and no passphrase", choice)
	}

	choice, err = backupSealer(env, nil, file, "")
	if err != nil {
		t.Fatal(err)
	}
	if choice.Passphrase || len(choice.Fingerprints) != 2 {
		t.Errorf("recipients file: choice = %+v, want two fingerprints", choice)
	}

	choice, err = backupSealer(env, []string{r1, r1}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(choice.Fingerprints) != 1 {
		t.Errorf("duplicate recipient: %d fingerprints, want 1", len(choice.Fingerprints))
	}

	if _, err := backupSealer(env, []string{r1}, "", backupTestPassFile(t)); err == nil || !strings.Contains(err.Error(), "not both") {
		t.Errorf("recipient and passphrase file: err = %v, want a usage error", err)
	}
}

// TestBackupSealerRefusals: unreadable or invalid recipient input, too many
// recipients and an empty passphrase on stdin are refused.
func TestBackupSealerRefusals(t *testing.T) {
	env, _, _ := backupEnv("")
	tooMany := make([]string, 0, cluster.MaxBackupRecipients+1)
	for range cluster.MaxBackupRecipients + 1 {
		tooMany = append(tooMany, backupTestRecipient(t))
	}
	tests := []struct {
		name    string
		recips  []string
		recFile string
		passFil string
		stdin   string
		wantErr string
	}{
		{"recipients file missing", nil, filepath.Join(t.TempDir(), "missing"), "", "", "read recipients file"},
		{"invalid recipient", []string{"age1notarecipient"}, "", "", "", ""},
		{"too many recipients", tooMany, "", "", "", "at most 16 recipients are allowed, got 17"},
		{"passphrase file missing", nil, "", filepath.Join(t.TempDir(), "missing"), "", "read passphrase file"},
		{"no passphrase on stdin", nil, "", "", "", "no passphrase on stdin"},
		{"passphrase too short", nil, "", "", "too short\n", ""},
		{"recipients file without recipients", nil, "", "", "", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env.Stdin = strings.NewReader(tc.stdin)
			recFile := tc.recFile
			if tc.name == "recipients file without recipients" {
				recFile = filepath.Join(t.TempDir(), "comments")
				if err := os.WriteFile(recFile, []byte("# no recipient here\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			_, err := backupSealer(env, tc.recips, recFile, tc.passFil)
			if err == nil {
				t.Fatal("no error")
			}
			if tc.wantErr != "" && !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("err = %v, want %q", err, tc.wantErr)
			}
			if tc.name == "passphrase too short" && !errors.Is(err, backup.ErrShortPassphrase) {
				t.Errorf("err = %v, want backup.ErrShortPassphrase", err)
			}
			if tc.name == "recipients file without recipients" && !errors.Is(err, backup.ErrNoRecipients) {
				t.Errorf("err = %v, want backup.ErrNoRecipients", err)
			}
		})
	}
}

// TestBackupSealerPassphraseStdin: without files the passphrase is the first
// line on stdin, and it seals a backup that opens with that passphrase.
func TestBackupSealerPassphraseStdin(t *testing.T) {
	env, _, _ := backupEnv(backupTestPassphrase + "\r\nignored\n")
	choice, err := backupSealer(env, nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if !choice.Passphrase || len(choice.Fingerprints) != 0 {
		t.Fatalf("choice = %+v, want a passphrase", choice)
	}
	var sealed bytes.Buffer
	w, err := choice.Sealer.Seal(&sealed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("payload")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	r, err := openerOf(t, backupTestPassphrase).Open(&sealed)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	got, err := io.ReadAll(r)
	if err != nil || string(got) != "payload" {
		t.Fatalf("opened %q, %v; want the payload", got, err)
	}
}

// openerOf returns the passphrase opener, failing the test on error.
func openerOf(t *testing.T, pass string) backup.Opener {
	t.Helper()
	o, err := backup.WithPassphrase(pass)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

// TestBackupOpenerKinds: an identity file opens a backup sealed to its
// recipient, and a passphrase file opens a passphrase backup. Both at once and
// a missing identity file are refused.
func TestBackupOpenerKinds(t *testing.T) {
	identity, sealer := restoreTestIdentity(t)
	env, _, _ := backupEnv("")
	in := restoreTestFile(t, restoreTestBackup(t, sealer))

	opener, err := backupOpener(env, identity, "")
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := readTestFile(in)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := backup.Verify(context.Background(), bytes.NewReader(sealed), opener); err != nil {
		t.Fatalf("identity opener: %v", err)
	}

	if _, err := backupOpener(env, identity, backupTestPassFile(t)); err == nil || !errors.Is(err, errUsage) {
		t.Errorf("identity and passphrase: err = %v, want a usage error", err)
	}
	if _, err := backupOpener(env, filepath.Join(t.TempDir(), "missing"), ""); err == nil || !strings.Contains(err.Error(), "open identity file") {
		t.Errorf("missing identity: err = %v", err)
	}
	if _, err := backupOpener(env, "", filepath.Join(t.TempDir(), "missing")); err == nil || !strings.Contains(err.Error(), "read passphrase file") {
		t.Errorf("missing passphrase file: err = %v", err)
	}
}

// TestReadPassphraseSources: a passphrase file loses its trailing line break
// (LF or CRLF); stdin without a line break is read to its end; a failing
// reader is reported.
func TestReadPassphraseSources(t *testing.T) {
	for _, content := range []string{"secret phrase\n", "secret phrase\r\n", "secret phrase"} {
		file := filepath.Join(t.TempDir(), "pass")
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		env, _, _ := backupEnv("")
		got, err := readPassphrase(env, file, false)
		if err != nil || got != "secret phrase" {
			t.Errorf("file %q: got %q, %v", content, got, err)
		}
	}

	env, _, _ := backupEnv("no line break")
	if got, err := readPassphrase(env, "", false); err != nil || got != "no line break" {
		t.Errorf("stdin without newline: got %q, %v", got, err)
	}

	boom := errors.New("stdin closed")
	env.Stdin = errReader{err: boom}
	if _, err := readPassphrase(env, "", false); !errors.Is(err, boom) {
		t.Errorf("failing stdin: err = %v, want %v", err, boom)
	}
}

// TestReadKeyFileLimit: a key file one byte over the limit is refused.
func TestReadKeyFileLimit(t *testing.T) {
	over := filepath.Join(t.TempDir(), "over")
	if err := os.WriteFile(over, bytes.Repeat([]byte("k"), maxKeyFileBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readKeyFile(over); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("oversized key file: err = %v", err)
	}
	if _, err := readKeyFile(filepath.Join(t.TempDir(), "missing")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing key file: err = %v", err)
	}
	// A directory opens but cannot be read.
	if _, err := readKeyFile(t.TempDir()); err == nil {
		t.Error("directory read as a key file")
	}
}

// TestStringListFlag: the repeatable flag keeps the values in order.
func TestStringListFlag(t *testing.T) {
	var l stringList
	for _, v := range []string{"a", "b", "c"} {
		if err := l.Set(v); err != nil {
			t.Fatal(err)
		}
	}
	if got := l.String(); got != "a,b,c" || len(l) != 3 {
		t.Errorf("list = %q (%d values), want a,b,c", got, len(l))
	}
}
