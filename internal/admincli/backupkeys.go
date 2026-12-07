// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package admincli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/term"

	"github.com/joinsider/pulsequorum/internal/backup"
	"github.com/joinsider/pulsequorum/internal/cluster"
)

// maxKeyFileBytes bounds recipient, identity and passphrase files.
const maxKeyFileBytes = 1 << 20

// maxPassphraseBytes bounds a passphrase read from stdin.
const maxPassphraseBytes = 4096

// stringList is a repeatable string flag.
type stringList []string

func (l *stringList) String() string     { return strings.Join(*l, ",") }
func (l *stringList) Set(v string) error { *l = append(*l, v); return nil }

// sealerChoice is how an export is encrypted (ADR 0038, 4C).
type sealerChoice struct {
	Sealer       backup.Sealer
	Fingerprints []string // recipients; empty for a passphrase
	Passphrase   bool
}

// backupSealer builds the encryption of an export from the CLI flags:
// public-key recipients (--recipient, --recipients-file), or a passphrase
// from --passphrase-file or stdin. Recipients and passphrase exclude each
// other. Passphrases are never taken from arguments.
func backupSealer(env Env, recipients []string, recipientsFile, passphraseFile string) (sealerChoice, error) {
	if recipientsFile != "" {
		raw, err := readKeyFile(recipientsFile)
		if err != nil {
			return sealerChoice{}, fmt.Errorf("read recipients file: %w", err)
		}
		recipients = append(recipients, string(raw))
	}
	if len(recipients) > 0 {
		if passphraseFile != "" {
			return sealerChoice{}, usageError("use either recipients or a passphrase, not both")
		}
		rs, err := backup.ParseRecipients(recipients...)
		if err != nil {
			return sealerChoice{}, err
		}
		if n := len(rs.Fingerprints()); n > cluster.MaxBackupRecipients {
			return sealerChoice{}, fmt.Errorf("at most %d recipients are allowed, got %d", cluster.MaxBackupRecipients, n)
		}
		s, err := backup.ForRecipients(rs)
		if err != nil {
			return sealerChoice{}, err
		}
		return sealerChoice{Sealer: s, Fingerprints: rs.Fingerprints()}, nil
	}
	pass, err := readPassphrase(env, passphraseFile, true)
	if err != nil {
		return sealerChoice{}, err
	}
	s, err := backup.ForPassphrase(pass)
	if err != nil {
		return sealerChoice{}, err
	}
	return sealerChoice{Sealer: s, Passphrase: true}, nil
}

// backupOpener builds the decryption of a backup from --identity-file, or a
// passphrase from --passphrase-file or stdin.
func backupOpener(env Env, identityFile, passphraseFile string) (backup.Opener, error) {
	if identityFile != "" {
		if passphraseFile != "" {
			return backup.Opener{}, usageError("use either an identity file or a passphrase, not both")
		}
		f, err := os.Open(identityFile) //nolint:gosec // G304: the operator names the file
		if err != nil {
			return backup.Opener{}, fmt.Errorf("open identity file: %w", err)
		}
		defer func() { _ = f.Close() }()
		return backup.ParseIdentities(io.LimitReader(f, maxKeyFileBytes))
	}
	pass, err := readPassphrase(env, passphraseFile, false)
	if err != nil {
		return backup.Opener{}, err
	}
	return backup.WithPassphrase(pass)
}

// readPassphrase reads a passphrase from file, or from stdin: without echo on
// a terminal (twice if confirm), a single line otherwise (scripts, pipes).
func readPassphrase(env Env, file string, confirm bool) (string, error) {
	if file != "" {
		raw, err := readKeyFile(file)
		if err != nil {
			return "", fmt.Errorf("read passphrase file: %w", err)
		}
		return strings.TrimRight(string(raw), "\r\n"), nil
	}
	if f, ok := env.Stdin.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		_, _ = fmt.Fprint(env.Stderr, "Backup passphrase: ")
		first, err := term.ReadPassword(int(f.Fd()))
		_, _ = fmt.Fprintln(env.Stderr)
		if err != nil {
			return "", fmt.Errorf("read passphrase: %w", err)
		}
		if !confirm {
			return string(first), nil
		}
		_, _ = fmt.Fprint(env.Stderr, "Repeat passphrase: ")
		second, err := term.ReadPassword(int(f.Fd()))
		_, _ = fmt.Fprintln(env.Stderr)
		if err != nil {
			return "", fmt.Errorf("read passphrase: %w", err)
		}
		if string(first) != string(second) {
			return "", errors.New("the passphrases do not match")
		}
		return string(first), nil
	}
	line, err := bufio.NewReader(io.LimitReader(env.Stdin, maxPassphraseBytes)).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", fmt.Errorf("read passphrase: %w", err)
	}
	line = strings.TrimRight(line, "\r\n")
	if line == "" {
		return "", errors.New("no passphrase on stdin; pass --recipient, --recipients-file or --passphrase-file")
	}
	return line, nil
}

func readKeyFile(path string) ([]byte, error) {
	f, err := os.Open(path) //nolint:gosec // G304: the operator names the file
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, maxKeyFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxKeyFileBytes {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, maxKeyFileBytes)
	}
	return raw, nil
}
