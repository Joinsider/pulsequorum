// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// signer creates signed tags in a throwaway repository with throwaway keys.
type signer struct {
	t    *testing.T
	dir  string // repository and working directory
	gpg  string // GNUPGHOME of the "user", holds all OpenPGP keys
	keys string
}

func newSigner(t *testing.T) *signer {
	t.Helper()
	for _, bin := range []string{"bash", "git", "gpg", "gpgconf", "ssh-keygen"} {
		if _, err := exec.LookPath(bin); err != nil {
			if os.Getenv("CI") != "" {
				t.Fatalf("%s is required in CI: %v", bin, err)
			}
			t.Skipf("%s not found", bin)
		}
	}
	// The socket path of gpg-agent is limited to about 100 bytes; t.TempDir is too long on macOS.
	home, err := os.MkdirTemp("/tmp", "pqgpg") //nolint:usetesting // see above
	if err != nil {
		t.Fatal(err)
	}
	s := &signer{t: t, dir: t.TempDir(), gpg: home, keys: t.TempDir()}
	t.Cleanup(func() {
		_ = exec.Command("gpgconf", "--homedir", home, "--kill", "all").Run() //nolint:gosec // G204: test helper
		_ = os.RemoveAll(home)
	})
	t.Setenv("GNUPGHOME", home)
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Chdir(s.dir)
	s.run("git", "init", "--quiet")
	s.run("git", "config", "user.name", "Test")
	s.run("git", "config", "user.email", "test@example.org")
	s.run("git", "commit", "--quiet", "--allow-empty", "--message", "initial")
	return s
}

func (s *signer) run(name string, args ...string) string {
	s.t.Helper()
	out, err := exec.Command(name, args...).CombinedOutput() //nolint:gosec // G204: test helper
	if err != nil {
		s.t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, out)
	}
	return string(out)
}

func (s *signer) write(path, content string, mode os.FileMode) string {
	s.t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil { //nolint:gosec // G703: path from the test
		s.t.Fatal(err)
	}
	return path
}

// sshKey returns the path of a new private key.
func (s *signer) sshKey(name string) string {
	s.t.Helper()
	path := filepath.Join(s.keys, name)
	s.run("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", name, "-f", path)
	return path
}

// gpgKey adds a key to the user's keyring; extra are gpg options such as a faked time.
func (s *signer) gpgKey(email, expire string, extra ...string) {
	s.t.Helper()
	args := append([]string{"--batch", "--quiet", "--pinentry-mode", "loopback", "--passphrase", ""}, extra...)
	s.run("gpg", append(args, "--quick-generate-key", email, "ed25519", "sign", expire)...)
}

// revoke imports the revocation certificate that gpg wrote when it created the key.
func (s *signer) revoke(email string) {
	s.t.Helper()
	var fpr string
	for _, line := range strings.Split(s.run("gpg", "--batch", "--with-colons", "--list-keys", email), "\n") {
		if f := strings.Split(line, ":"); f[0] == "fpr" && len(f) > 9 {
			fpr = f[9]
			break
		}
	}
	raw, err := os.ReadFile(filepath.Join(s.gpg, "openpgp-revocs.d", fpr+".rev")) //nolint:gosec // G304: path from the test
	if err != nil {
		s.t.Fatal(err)
	}
	// gpg disables the certificate with a leading colon against accidental use.
	cert := strings.Replace(string(raw), ":-----BEGIN", "-----BEGIN", 1)
	s.run("gpg", "--batch", "--quiet", "--import", s.write(filepath.Join(s.keys, "revocation.asc"), cert, 0o600))
}

// trust writes both trust anchors with exactly the given keys.
func (s *signer) trust(sshKey, gpgEmail string) string {
	s.t.Helper()
	dir := s.t.TempDir()
	pub, err := os.ReadFile(sshKey + ".pub") //nolint:gosec // G304: path from the test
	if err != nil {
		s.t.Fatal(err)
	}
	s.write(filepath.Join(dir, "allowed_signers"), `test@example.org namespaces="git" `+string(pub), 0o600)
	s.write(filepath.Join(dir, "release_signers.asc"), s.run("gpg", "--armor", "--export", gpgEmail), 0o600)
	return dir
}

func TestVerifyReleaseTag(t *testing.T) {
	script, err := filepath.Abs("../../.github/scripts/verify-release-tag.sh")
	if err != nil {
		t.Fatal(err)
	}
	s := newSigner(t)
	trustedSSH, otherSSH := s.sshKey("trusted"), s.sshKey("other")
	s.gpgKey("trusted@example.org", "never")
	s.gpgKey("other@example.org", "never")
	s.gpgKey("revoked@example.org", "never")
	const past = "20200101T000000!"
	s.gpgKey("expired@example.org", "1d", "--faked-system-time", past)
	pastGPG := s.write(filepath.Join(s.keys, "past-gpg"),
		"#!/bin/sh\nexec gpg --faked-system-time '"+past+"' \"$@\"\n", 0o700)

	trust := s.trust(trustedSSH, "trusted@example.org")
	trustExpired := s.trust(trustedSSH, "expired@example.org")

	tagSSH := func(tag, key string) {
		s.run("git", "-c", "gpg.format=ssh", "-c", "user.signingKey="+key, "tag", "--sign", "--message", tag, tag)
	}
	tagGPG := func(tag, email string, extra ...string) {
		s.run("git", append(extra, "-c", "gpg.format=openpgp", "-c", "user.signingKey="+email, "tag", "--sign", "--message", tag, tag)...)
	}
	tagSSH("v1.0.0", trustedSSH)
	tagGPG("v1.0.1", "trusted@example.org")
	tagSSH("v1.0.2", otherSSH)
	tagGPG("v1.0.3", "other@example.org")
	tagGPG("v1.0.4", "expired@example.org", "-c", "gpg.program="+pastGPG)
	s.run("git", "tag", "--annotate", "--message", "unsigned", "v1.0.5")
	s.run("git", "tag", "v1.0.6")
	tagGPG("v1.0.8", "revoked@example.org")
	s.revoke("revoked@example.org")
	trustRevoked := s.trust(trustedSSH, "revoked@example.org")
	s.run("git", "update-ref", "refs/tags/v1.0.7", "refs/tags/v1.0.1")

	// The old check relied on the user's keyring and accepted this tag.
	s.run("git", "verify-tag", "v1.0.3")

	tests := []struct {
		name, tag, trust string
		ok               bool
	}{
		{name: "trusted SSH key", tag: "v1.0.0", trust: trust, ok: true},
		{name: "trusted OpenPGP key", tag: "v1.0.1", trust: trust, ok: true},
		{name: "unknown SSH key", tag: "v1.0.2", trust: trust},
		{name: "OpenPGP key only in the user's keyring", tag: "v1.0.3", trust: trust},
		{name: "expired OpenPGP key", tag: "v1.0.4", trust: trustExpired},
		{name: "revoked OpenPGP key", tag: "v1.0.8", trust: trustRevoked},
		{name: "annotated but unsigned", tag: "v1.0.5", trust: trust},
		{name: "lightweight tag", tag: "v1.0.6", trust: trust},
		{name: "signed tag under another name", tag: "v1.0.7", trust: trust},
		{name: "missing tag", tag: "v9.9.9", trust: trust},
		{name: "missing trust anchors", tag: "v1.0.0", trust: t.TempDir()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := verifyTag(script, tt.tag, tt.trust)
			if ok := err == nil; ok != tt.ok {
				t.Errorf("verifyTag(%s) = %v, want ok %v", tt.tag, err, tt.ok)
			}
		})
	}
}
