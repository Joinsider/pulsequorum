// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package backup

import (
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"errors"
	"io"
	"strings"
	"testing"

	"filippo.io/age"
)

// cryptIdentity returns a fresh X25519 identity and its age1 recipient string.
func cryptIdentity(t *testing.T) (*age.X25519Identity, string) {
	t.Helper()
	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatalf("generate identity: %v", err)
	}
	return id, id.Recipient().String()
}

// cryptSeal compresses and encrypts plaintext with s and returns the ciphertext.
func cryptSeal(t *testing.T, s Sealer, plaintext []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w, err := s.Seal(&buf)
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if _, err := w.Write(plaintext); err != nil {
		t.Fatalf("write plaintext: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close sealer: %v", err)
	}
	return buf.Bytes()
}

// cryptOpenAll opens ciphertext with o and reads the plaintext to EOF.
func cryptOpenAll(o Opener, ciphertext []byte) ([]byte, error) {
	r, err := o.Open(bytes.NewReader(ciphertext))
	if err != nil {
		return nil, err
	}
	return io.ReadAll(r)
}

// cryptOpener parses a single AGE-SECRET-KEY line into an Opener.
func cryptOpener(t *testing.T, secret string) Opener {
	t.Helper()
	o, err := ParseIdentities(strings.NewReader(secret + "\n"))
	if err != nil {
		t.Fatalf("ParseIdentities: %v", err)
	}
	return o
}

func TestCryptSealOpenRoundTripMultipleRecipients(t *testing.T) {
	idA, recA := cryptIdentity(t)
	idB, recB := cryptIdentity(t)
	rs, err := ParseRecipients(recA, recB)
	if err != nil {
		t.Fatalf("ParseRecipients: %v", err)
	}
	s, err := ForRecipients(rs)
	if err != nil {
		t.Fatalf("ForRecipients: %v", err)
	}
	plain := []byte(`{"type":"hello"}` + "\n")
	ct := cryptSeal(t, s, plain)

	for name, id := range map[string]*age.X25519Identity{"A": idA, "B": idB} {
		o := cryptOpener(t, id.String())
		got, err := cryptOpenAll(o, ct)
		if err != nil {
			t.Fatalf("identity %s: Open: %v", name, err)
		}
		if !bytes.Equal(got, plain) {
			t.Fatalf("identity %s: plaintext mismatch: %q", name, got)
		}
	}
}

func TestCryptSealOpenRoundTripHybridRecipient(t *testing.T) {
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatalf("GenerateHybridIdentity: %v", err)
	}
	rs, err := ParseRecipients(id.Recipient().String())
	if err != nil {
		t.Fatalf("ParseRecipients(hybrid): %v", err)
	}
	s, err := ForRecipients(rs)
	if err != nil {
		t.Fatalf("ForRecipients: %v", err)
	}
	plain := bytes.Repeat([]byte("pq "), 1000)
	ct := cryptSeal(t, s, plain)

	got, err := cryptOpenAll(cryptOpener(t, id.String()), ct)
	if err != nil {
		t.Fatalf("Open(hybrid): %v", err)
	}
	if !bytes.Equal(got, plain) {
		t.Fatalf("hybrid plaintext mismatch")
	}
}

func TestCryptSealOpenRoundTripPassphrase(t *testing.T) {
	const pass = "correct horse battery staple"
	s, err := ForPassphrase(pass)
	if err != nil {
		t.Fatalf("ForPassphrase: %v", err)
	}
	plain := []byte("secret backup content\n")
	ct := cryptSeal(t, s, plain)

	o, err := WithPassphrase(pass)
	if err != nil {
		t.Fatalf("WithPassphrase: %v", err)
	}
	got, err := cryptOpenAll(o, ct)
	if err != nil {
		t.Fatalf("Open(passphrase): %v", err)
	}
	if !bytes.Equal(got, plain) {
		t.Fatalf("passphrase plaintext mismatch: %q", got)
	}

	wrong, err := WithPassphrase("this is the wrong passphrase")
	if err != nil {
		t.Fatalf("WithPassphrase(wrong): %v", err)
	}
	if _, err := cryptOpenAll(wrong, ct); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("wrong passphrase: err = %v, want ErrDecrypt", err)
	}
}

func TestCryptForPassphraseLength(t *testing.T) {
	if _, err := ForPassphrase(strings.Repeat("x", 15)); !errors.Is(err, ErrShortPassphrase) {
		t.Fatalf("15 chars: err = %v, want ErrShortPassphrase", err)
	}
	if _, err := ForPassphrase(strings.Repeat("x", 16)); err != nil {
		t.Fatalf("16 chars: unexpected error %v", err)
	}
	// 15 runes but 30 bytes: must be rejected, so the length counts runes.
	if _, err := ForPassphrase(strings.Repeat("ä", 15)); !errors.Is(err, ErrShortPassphrase) {
		t.Fatalf("15 runes of ä: err = %v, want ErrShortPassphrase", err)
	}
	// 16 runes but 32 bytes: accepted.
	if _, err := ForPassphrase(strings.Repeat("ä", 16)); err != nil {
		t.Fatalf("16 runes of ä: unexpected error %v", err)
	}
	if _, err := WithPassphrase(""); err == nil {
		t.Fatal("WithPassphrase(\"\"): expected error")
	}
}

func TestCryptOpenWrongIdentityErrDecrypt(t *testing.T) {
	_, rec := cryptIdentity(t)
	other, _ := cryptIdentity(t)
	rs, err := ParseRecipients(rec)
	if err != nil {
		t.Fatalf("ParseRecipients: %v", err)
	}
	s, err := ForRecipients(rs)
	if err != nil {
		t.Fatalf("ForRecipients: %v", err)
	}
	ct := cryptSeal(t, s, []byte("data"))

	_, err = Opener{identities: []age.Identity{other}}.Open(bytes.NewReader(ct))
	if !errors.Is(err, ErrDecrypt) {
		t.Fatalf("wrong identity: err = %v, want ErrDecrypt", err)
	}
}

func TestCryptForRecipientsRequiresOne(t *testing.T) {
	if _, err := ForRecipients(Recipients{}); !errors.Is(err, ErrNoRecipients) {
		t.Fatalf("ForRecipients(empty): err = %v, want ErrNoRecipients", err)
	}
	if _, err := (Sealer{}).Seal(io.Discard); !errors.Is(err, ErrNoRecipients) {
		t.Fatalf("Seal without recipients: err = %v, want ErrNoRecipients", err)
	}
	if _, err := (Opener{}).Open(bytes.NewReader(nil)); !errors.Is(err, ErrNoIdentities) {
		t.Fatalf("Open without identities: err = %v, want ErrNoIdentities", err)
	}
}

func TestCryptParseRecipientsCommentsAndDedup(t *testing.T) {
	_, a := cryptIdentity(t)
	_, b := cryptIdentity(t)
	input := "# first key\n\n   " + a + "  \n# comment\n" + b + "\n\n"
	rs, err := ParseRecipients(input, a)
	if err != nil {
		t.Fatalf("ParseRecipients: %v", err)
	}
	fps := rs.Fingerprints()
	if len(fps) != 2 {
		t.Fatalf("got %d recipients, want 2 (duplicate deduped)", len(fps))
	}
	if fps[0] == fps[1] {
		t.Fatal("distinct recipients produced equal fingerprints")
	}
}

func TestCryptParseRecipientsEmpty(t *testing.T) {
	for _, in := range []string{"", "   \n\n", "# only a comment\n"} {
		if _, err := ParseRecipients(in); !errors.Is(err, ErrNoRecipients) {
			t.Fatalf("ParseRecipients(%q): err = %v, want ErrNoRecipients", in, err)
		}
	}
	if _, err := ParseRecipients(); !errors.Is(err, ErrNoRecipients) {
		t.Fatalf("ParseRecipients(): err = %v, want ErrNoRecipients", err)
	}
}

// TestCryptParseRecipientsRejectsMixedTypes: a classic recipient next to a
// hybrid one would make the file decryptable by a quantum computer.
func TestCryptParseRecipientsRejectsMixedTypes(t *testing.T) {
	_, classic := cryptIdentity(t)
	var hybrids []string
	for range 2 {
		id, err := age.GenerateHybridIdentity()
		if err != nil {
			t.Fatal(err)
		}
		hybrids = append(hybrids, id.Recipient().String())
	}
	if _, err := ParseRecipients(hybrids...); err != nil {
		t.Fatalf("two hybrid recipients: %v", err)
	}
	for _, in := range [][]string{{classic, hybrids[0]}, {hybrids[0], hybrids[1], classic}} {
		if _, err := ParseRecipients(in...); !errors.Is(err, ErrMixedRecipients) {
			t.Errorf("mixed recipients: err = %v, want ErrMixedRecipients", err)
		}
	}
}

func TestCryptParseRecipientsRejectsSSH(t *testing.T) {
	const ssh = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl"
	_, err := ParseRecipients(ssh)
	if !errors.Is(err, ErrRecipientType) {
		t.Fatalf("ssh key: err = %v, want ErrRecipientType", err)
	}
}

func TestCryptParseRecipientsRejectsSecretKeyWithoutLeak(t *testing.T) {
	id, _ := cryptIdentity(t)
	secret := id.String()
	_, err := ParseRecipients(secret)
	if !errors.Is(err, ErrRecipientType) {
		t.Fatalf("secret key as recipient: err = %v, want ErrRecipientType", err)
	}
	msg := err.Error()
	body := secret[len("AGE-SECRET-KEY-1"):]
	if strings.Contains(msg, secret) || strings.Contains(msg, body[:20]) || strings.Contains(msg, "AGE-SECRET-KEY") {
		t.Fatalf("error leaks secret key material: %q", msg)
	}
}

func TestCryptFingerprintsStable(t *testing.T) {
	_, a := cryptIdentity(t)
	rs, err := ParseRecipients(a)
	if err != nil {
		t.Fatalf("ParseRecipients: %v", err)
	}
	first := rs.Fingerprints()
	second := rs.Fingerprints()
	if len(first) != 1 || len(first[0]) != 32 {
		t.Fatalf("fingerprints = %v, want one 32-char hex value", first)
	}
	for _, c := range first[0] {
		if !strings.ContainsRune("0123456789abcdef", c) {
			t.Fatalf("fingerprint %q is not lowercase hex", first[0])
		}
	}
	if first[0] != second[0] {
		t.Fatal("fingerprints are not stable across calls")
	}
	rs2, err := ParseRecipients(a)
	if err != nil {
		t.Fatalf("ParseRecipients (again): %v", err)
	}
	if rs2.Fingerprints()[0] != first[0] {
		t.Fatal("fingerprint differs for the same recipient parsed again")
	}
}

func TestCryptParseIdentitiesGarbageDoesNotEcho(t *testing.T) {
	const garbage = "NOTAKEY-AGE-SECRET-KEY-1ZZZZZsomethingsecret"
	_, err := ParseIdentities(strings.NewReader(garbage))
	if err == nil {
		t.Fatal("ParseIdentities(garbage): expected error")
	}
	if strings.Contains(err.Error(), "somethingsecret") || strings.Contains(err.Error(), "1ZZZZZ") {
		t.Fatalf("error echoes input: %q", err.Error())
	}
}

func TestCryptParseIdentitiesEmpty(t *testing.T) {
	if _, err := ParseIdentities(strings.NewReader("# nothing here\n")); err == nil {
		t.Fatal("ParseIdentities(no identities): expected error")
	}
}

func TestCryptOpenTruncatedCiphertext(t *testing.T) {
	ident, rec := cryptIdentity(t)
	rs, err := ParseRecipients(rec)
	if err != nil {
		t.Fatalf("ParseRecipients: %v", err)
	}
	s, err := ForRecipients(rs)
	if err != nil {
		t.Fatalf("ForRecipients: %v", err)
	}
	plain := make([]byte, 200<<10)
	if _, err := rand.Read(plain); err != nil {
		t.Fatal(err)
	}
	ct := cryptSeal(t, s, plain)

	o := cryptOpener(t, ident.String())
	for _, cut := range []int{1, 10, 100} {
		truncated := ct[:len(ct)-cut]
		r, err := o.Open(bytes.NewReader(truncated))
		if err == nil {
			_, err = io.ReadAll(r)
		}
		if err == nil {
			t.Fatalf("truncated by %d bytes: read to EOF succeeded", cut)
		}
	}
}

func TestCryptOpenFlippedByteInMiddle(t *testing.T) {
	ident, rec := cryptIdentity(t)
	rs, err := ParseRecipients(rec)
	if err != nil {
		t.Fatalf("ParseRecipients: %v", err)
	}
	s, err := ForRecipients(rs)
	if err != nil {
		t.Fatalf("ForRecipients: %v", err)
	}
	plain := make([]byte, 200<<10)
	if _, err := rand.Read(plain); err != nil {
		t.Fatal(err)
	}
	ct := cryptSeal(t, s, plain)

	bad := bytes.Clone(ct)
	bad[len(bad)/2] ^= 0x01
	o := cryptOpener(t, ident.String())
	r, err := o.Open(bytes.NewReader(bad))
	if err == nil {
		_, err = io.ReadAll(r)
	}
	if err == nil {
		t.Fatal("flipped byte in the middle: read to EOF succeeded")
	}
}

func TestCryptWithPassphraseRejectsHighWorkFactor(t *testing.T) {
	// A file demanding a higher scrypt work factor than the cap must be refused
	// (ADR 0038, 4C). A low cap keeps the test cheap; WithPassphrase uses
	// maxScryptWorkFactor.
	const pass = "a passphrase of sufficient length"
	r, err := age.NewScryptRecipient(pass)
	if err != nil {
		t.Fatalf("NewScryptRecipient: %v", err)
	}
	r.SetWorkFactor(11)

	var buf bytes.Buffer
	w, err := age.Encrypt(&buf, r)
	if err != nil {
		t.Fatalf("age.Encrypt: %v", err)
	}
	gz := gzip.NewWriter(w)
	if _, err := gz.Write([]byte("payload")); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	o, err := withPassphraseCap(pass, 10)
	if err != nil {
		t.Fatalf("withPassphraseCap: %v", err)
	}
	if _, err := cryptOpenAll(o, buf.Bytes()); err == nil {
		t.Fatal("work factor 11 with cap 10: Open succeeded, want refusal")
	}
	ok, err := withPassphraseCap(pass, 11)
	if err != nil {
		t.Fatalf("withPassphraseCap: %v", err)
	}
	if _, err := cryptOpenAll(ok, buf.Bytes()); err != nil {
		t.Fatalf("work factor 11 with cap 11: %v", err)
	}
}
