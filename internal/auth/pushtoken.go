// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package auth

import "strings"

// PushTokenPrefix starts every push token (ADR 0045), so that secret scanners
// find leaked ones and they are never confused with API tokens.
const PushTokenPrefix = "ucp_"

// pushTokenLen is the length of "ucp_" + base64url(32 bytes).
const pushTokenLen = len(PushTokenPrefix) + 43

// NewPushToken returns a push token, which is shown once, and the hash that is
// stored.
func NewPushToken() (token, tokenHash string, err error) {
	raw, err := NewOpaqueToken()
	if err != nil {
		return "", "", err
	}
	token = PushTokenPrefix + raw
	return token, HashToken(token), nil
}

// PushTokenHash returns the lookup hash of a presented push token. It is false
// for values that cannot be one, which need no lookup.
func PushTokenHash(token string) (string, bool) {
	if len(token) != pushTokenLen || !strings.HasPrefix(token, PushTokenPrefix) {
		return "", false
	}
	return HashToken(token), true
}
