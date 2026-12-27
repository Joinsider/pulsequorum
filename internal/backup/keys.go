// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package backup

import (
	"errors"
	"fmt"
	"log/slog"

	"github.com/joinsider/pulsequorum/internal/secrets"
	"github.com/joinsider/pulsequorum/internal/store"
)

// SecretKey is the backup record of one data key (type "secret_key"). DEK is
// the raw key: it exists only inside the age envelope and briefly in memory
// (ADR 0038, 4C). The ciphertexts in other records keep their key_id and AAD,
// so they stay valid once the DEK is wrapped with the new cluster's KEK.
type SecretKey struct {
	KeyID     string `json:"key_id"`
	DEK       []byte `json:"dek"`
	CreatedMs int64  `json:"created_ms"`
	RetiredMs int64  `json:"retired_ms"`
}

// ErrKeyRecord reports an invalid secret_key record.
var ErrKeyRecord = errors.New("backup: invalid secret_key record")

// UnwrapKeys unwraps the data keys of the source cluster with its KEK for the
// export. The caller writes the result into the sealed stream and then calls
// Wipe.
func UnwrapKeys(kek *secrets.KEK, keys []store.SecretKey) ([]SecretKey, error) {
	if kek == nil {
		return nil, errors.New("backup: no master key")
	}
	out := make([]SecretKey, 0, len(keys))
	for _, k := range keys {
		dek, err := kek.Unwrap(k.KeyID, k.WrappedDEK)
		if err != nil {
			Wipe(out)
			return nil, fmt.Errorf("backup: unwrap data key %s: %w", k.KeyID, err)
		}
		out = append(out, SecretKey{KeyID: k.KeyID, DEK: dek, CreatedMs: k.CreatedMs, RetiredMs: k.RetiredMs})
	}
	return out, nil
}

// WrapKeys wraps restored data keys with the KEK of the restoring cluster,
// under their original key IDs. It does not modify recs; the caller wipes them.
func WrapKeys(kek *secrets.KEK, recs []SecretKey) ([]store.SecretKey, error) {
	if kek == nil {
		return nil, errors.New("backup: no master key")
	}
	out := make([]store.SecretKey, 0, len(recs))
	seen := make(map[string]struct{}, len(recs))
	for _, r := range recs {
		if err := r.Validate(); err != nil {
			return nil, err
		}
		if _, dup := seen[r.KeyID]; dup {
			return nil, fmt.Errorf("%w: duplicate key_id", ErrKeyRecord)
		}
		seen[r.KeyID] = struct{}{}
		wrapped, err := kek.Wrap(r.KeyID, r.DEK)
		if err != nil {
			return nil, fmt.Errorf("backup: wrap data key %s: %w", r.KeyID, err)
		}
		out = append(out, store.SecretKey{
			KeyID:          r.KeyID,
			WrappedDEK:     wrapped,
			KEKFingerprint: kek.Fingerprint,
			CreatedMs:      r.CreatedMs,
			RetiredMs:      r.RetiredMs,
		})
	}
	return out, nil
}

// Validate checks the shape of a secret_key record without revealing the key.
func (k SecretKey) Validate() error {
	switch {
	case k.KeyID == "":
		return fmt.Errorf("%w: empty key_id", ErrKeyRecord)
	case len(k.DEK) != secrets.KeySize:
		return fmt.Errorf("%w: key %s has %d bytes, want %d", ErrKeyRecord, k.KeyID, len(k.DEK), secrets.KeySize)
	case k.CreatedMs <= 0, k.RetiredMs < 0:
		return fmt.Errorf("%w: key %s has invalid timestamps", ErrKeyRecord, k.KeyID)
	}
	return nil
}

// Wipe overwrites the raw keys in recs.
func Wipe(recs []SecretKey) {
	for i := range recs {
		clear(recs[i].DEK)
	}
}

// String keeps the raw key out of fmt output.
func (k SecretKey) String() string { return "secret_key(" + k.KeyID + ")" }

// GoString keeps the raw key out of %#v output.
func (k SecretKey) GoString() string { return k.String() }

// LogValue keeps the raw key out of logs.
func (k SecretKey) LogValue() slog.Value { return slog.StringValue(k.String()) }
