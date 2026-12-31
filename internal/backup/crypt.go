// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

// Package backup implements the logical, versioned backup format of ADR 0038:
// a file is age(gzip(NDJSON)). Encryption is mandatory; there is no plaintext
// export.
package backup

import (
	"bufio"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode/utf8"

	"filippo.io/age"
)

// MinPassphraseLen is the minimum length of a backup passphrase in characters
// (ADR 0038, 4C).
const MinPassphraseLen = 16

// maxScryptWorkFactor caps the scrypt cost a backup file may demand on
// decryption, so a crafted file cannot tie up the CPU (ADR 0038, 4C). age
// encrypts with work factor 18 by default.
const maxScryptWorkFactor = 20

// Errors of the encryption layer.
var (
	ErrNoRecipients         = errors.New("backup: at least one recipient is required")
	ErrShortPassphrase      = fmt.Errorf("backup: passphrase must have at least %d characters", MinPassphraseLen)
	ErrRecipientType        = errors.New("backup: only X25519 or hybrid age recipients are allowed")
	ErrMixedRecipients      = errors.New("backup: hybrid (age1pq1…) and classic (age1…) recipients cannot be mixed")
	ErrDecrypt              = errors.New("backup: cannot decrypt (wrong identity or passphrase, or damaged file)")
	ErrNoIdentities         = errors.New("backup: at least one identity is required")
	ErrDecompressedTooLarge = errors.New("backup: decompressed stream exceeds size limit")
)

// maxDecompressedBytes caps the decompressed NDJSON stream size so a small
// crafted gzip stream cannot exhaust memory during verification. It is a var
// so unit tests can lower it without allocating gigabytes.
var maxDecompressedBytes int64 = 64 << 30

type boundedReader struct {
	r         io.Reader
	remaining int64
}

func (b *boundedReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if b.remaining <= 0 {
		var probe [1]byte
		n, err := b.r.Read(probe[:])
		if n > 0 {
			return 0, ErrDecompressedTooLarge
		}
		if err != nil {
			return 0, err
		}
		return 0, nil
	}
	if int64(len(p)) > b.remaining {
		p = p[:b.remaining]
	}
	n, err := b.r.Read(p)
	b.remaining -= int64(n)
	return n, err
}

// Recipients is the parsed set of public-key recipients of a backup together
// with their canonical string form (age1…), used for the audit fingerprints.
type Recipients struct {
	list    []age.Recipient
	strings []string
}

// ParseRecipients parses age recipients, one per line or entry. Blank lines and
// lines starting with '#' are ignored (age recipients-file syntax). Only native
// public-key recipients (X25519 and the hybrid post-quantum type) are accepted;
// passphrases go through PassphraseRecipient and SSH keys are rejected. The two
// types cannot be mixed: a classic recipient would undo the protection of the
// hybrid ones, and age refuses it, but only once the export has started.
func ParseRecipients(entries ...string) (Recipients, error) {
	var out Recipients
	n, hybrid := 0, 0
	for line := range strings.SplitSeq(strings.Join(entries, "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		n++
		r, err := parseRecipient(line)
		if err != nil {
			return Recipients{}, fmt.Errorf("%w (entry %d)", err, n)
		}
		s := r.String()
		if slices.Contains(out.strings, s) {
			continue
		}
		if _, ok := r.(*age.HybridRecipient); ok {
			hybrid++
		}
		out.list = append(out.list, r)
		out.strings = append(out.strings, s)
	}
	if len(out.list) == 0 {
		return Recipients{}, ErrNoRecipients
	}
	if hybrid > 0 && hybrid < len(out.list) {
		return Recipients{}, ErrMixedRecipients
	}
	return out, nil
}

// publicKeyRecipient is a native age recipient with a canonical string form.
type publicKeyRecipient interface {
	age.Recipient
	fmt.Stringer
}

// parseRecipient parses one line and accepts only the native public-key types.
func parseRecipient(line string) (publicKeyRecipient, error) {
	rs, err := age.ParseRecipients(strings.NewReader(line))
	if err != nil || len(rs) != 1 {
		return nil, ErrRecipientType
	}
	switch r := rs[0].(type) {
	case *age.X25519Recipient:
		return r, nil
	case *age.HybridRecipient:
		return r, nil
	}
	return nil, ErrRecipientType
}

// Fingerprints returns the SHA-256 (hex, first 16 bytes) of each recipient's
// canonical string, in input order. They identify recipients in the audit log
// without spelling out the key.
func (r Recipients) Fingerprints() []string {
	out := make([]string, len(r.strings))
	for i, s := range r.strings {
		sum := sha256.Sum256([]byte(s))
		out[i] = hex.EncodeToString(sum[:16])
	}
	return out
}

// Sealer is the encryption side of a backup: the public-key recipients or a
// single passphrase.
type Sealer struct {
	recipients []age.Recipient
}

// ForRecipients seals for public-key recipients.
func ForRecipients(r Recipients) (Sealer, error) {
	if len(r.list) == 0 {
		return Sealer{}, ErrNoRecipients
	}
	return Sealer{recipients: slices.Clone(r.list)}, nil
}

// ForPassphrase seals with a passphrase (scrypt). Only the CLI offers this
// (ADR 0038, open question 3).
func ForPassphrase(passphrase string) (Sealer, error) {
	if utf8.RuneCountInString(passphrase) < MinPassphraseLen {
		return Sealer{}, ErrShortPassphrase
	}
	r, err := age.NewScryptRecipient(passphrase)
	if err != nil {
		return Sealer{}, fmt.Errorf("backup: %w", err)
	}
	return Sealer{recipients: []age.Recipient{r}}, nil
}

// sealWriter closes the gzip and then the age stream. Only a successful Close
// produces a complete, authenticated file.
type sealWriter struct {
	gz  *gzip.Writer
	enc io.WriteCloser
}

func (s *sealWriter) Write(p []byte) (int, error) { return s.gz.Write(p) }

func (s *sealWriter) Close() error {
	if err := s.gz.Close(); err != nil {
		_ = s.enc.Close()
		return fmt.Errorf("backup: gzip: %w", err)
	}
	if err := s.enc.Close(); err != nil {
		return fmt.Errorf("backup: age: %w", err)
	}
	return nil
}

// Seal returns a writer that compresses and encrypts everything written to it
// into dst. The caller must Close it; dst itself is not closed.
func (s Sealer) Seal(dst io.Writer) (io.WriteCloser, error) {
	if len(s.recipients) == 0 {
		return nil, ErrNoRecipients
	}
	enc, err := age.Encrypt(dst, s.recipients...)
	if err != nil {
		return nil, fmt.Errorf("backup: age: %w", err)
	}
	gz, err := gzip.NewWriterLevel(enc, gzip.DefaultCompression)
	if err != nil {
		_ = enc.Close()
		return nil, fmt.Errorf("backup: gzip: %w", err)
	}
	return &sealWriter{gz: gz, enc: enc}, nil
}

// Opener is the decryption side: age identities or a passphrase.
type Opener struct {
	identities []age.Identity
}

// ParseIdentities reads an age identity file (AGE-SECRET-KEY-…, also the
// hybrid type). The content is never logged or echoed.
func ParseIdentities(r io.Reader) (Opener, error) {
	ids, err := age.ParseIdentities(r)
	if err != nil {
		// age's message can quote the offending line; do not pass it on.
		return Opener{}, errors.New("backup: invalid identity file")
	}
	if len(ids) == 0 {
		return Opener{}, ErrNoIdentities
	}
	return Opener{identities: ids}, nil
}

// WithPassphrase opens a passphrase-sealed backup. The scrypt work factor is
// capped (ADR 0038, 4C).
func WithPassphrase(passphrase string) (Opener, error) {
	return withPassphraseCap(passphrase, maxScryptWorkFactor)
}

// withPassphraseCap is WithPassphrase with an explicit work-factor cap, so
// tests can check the cap without a multi-GiB scrypt run.
func withPassphraseCap(passphrase string, maxLogN int) (Opener, error) {
	if passphrase == "" {
		return Opener{}, ErrNoIdentities
	}
	id, err := age.NewScryptIdentity(passphrase)
	if err != nil {
		return Opener{}, fmt.Errorf("backup: %w", err)
	}
	id.SetMaxWorkFactor(maxLogN)
	return Opener{identities: []age.Identity{id}}, nil
}

// Open decrypts and decompresses src. Reading the result surfaces truncation
// and tampering as errors (age authenticates each chunk); a reader must consume
// it to EOF before trusting the content.
func (o Opener) Open(src io.Reader) (io.Reader, error) {
	if len(o.identities) == 0 {
		return nil, ErrNoIdentities
	}
	dec, err := age.Decrypt(bufio.NewReader(src), o.identities...)
	if err != nil {
		return nil, ErrDecrypt
	}
	gz, err := gzip.NewReader(dec)
	if err != nil {
		return nil, fmt.Errorf("backup: gzip: %w", err)
	}
	gz.Multistream(false)
	return &boundedReader{r: gz, remaining: maxDecompressedBytes}, nil
}
