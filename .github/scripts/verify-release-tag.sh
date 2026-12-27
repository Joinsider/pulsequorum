#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) 2026 The Pulsequorum Authors
#
# Verifies the signature of a release tag (ADR 0040, change of 2026-12-27).
# A tag is valid with an SSH or an OpenPGP signature, but only from a key in one
# of the two versioned trust anchors:
#   TRUST_DIR/allowed_signers      SSH keys
#   TRUST_DIR/release_signers.asc  OpenPGP public keys
# `make release` and the release workflow both use this script, so that a tag
# that passes locally also passes in CI. The workflow takes the script and the
# trust anchors from master, never from the tagged commit.
#
# Usage: verify-release-tag.sh TAG TRUST_DIR
set -euo pipefail

tag="${1:?usage: verify-release-tag.sh TAG TRUST_DIR}"
trust="${2:?usage: verify-release-tag.sh TAG TRUST_DIR}"
ref="refs/tags/$tag"

fail() {
  echo "verify-release-tag: $*" >&2
  exit 1
}

for anchor in allowed_signers release_signers.asc; do
  [[ -s "$trust/$anchor" ]] || fail "trust anchor $trust/$anchor is missing or empty"
done
[[ "$(git cat-file -t "$ref")" == tag ]] || fail "$tag is not an annotated tag"

# The signature covers the name inside the tag object, not the ref. Without this
# check, an old signed tag could be pushed again under a new version.
name="$(git for-each-ref --format='%(tag)' "$ref")"
[[ "$name" == "$tag" ]] || fail "the signed tag is named '$name', not '$tag'"

# A fresh keyring: keys that happen to be in the user's own keyring do not count.
GNUPGHOME="$(mktemp -d)"
export GNUPGHOME
trap 'rm -rf "$GNUPGHOME"' EXIT
gpg --batch --quiet --no-autostart --import "$trust/release_signers.asc" \
  || fail "cannot import $trust/release_signers.asc"

# The programs are fixed, so that the local git configuration cannot replace them.
result=0
output="$(git -c gpg.program=gpg -c gpg.openpgp.program=gpg -c gpg.ssh.program=ssh-keygen \
  -c gpg.ssh.allowedSignersFile="$trust/allowed_signers" \
  verify-tag --raw "$ref" 2>&1)" || result=$?
printf '%s\n' "$output"
[[ "$result" == 0 ]] || fail "$tag is not signed with a trusted release key"

# git also accepts expired OpenPGP keys and signatures. GOODSIG is the only status
# of gpg for a good signature from a key that is neither expired nor revoked.
if grep -q '^\[GNUPG:\] ' <<< "$output" && ! grep -q '^\[GNUPG:\] GOODSIG ' <<< "$output"; then
  fail "the OpenPGP key or signature of $tag is expired or revoked"
fi
echo "$tag is signed with a trusted release key"
