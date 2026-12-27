// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package pki

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/x509"
	"errors"
	"fmt"
)

// Algorithm is the signature algorithm of a cluster CA and of the node
// certificates it issues (ADR 0048).
type Algorithm string

// Supported algorithms.
const (
	// MLDSA65 is ML-DSA-65 (FIPS 204), which withstands quantum computers.
	MLDSA65 Algorithm = "ml-dsa-65"
	// ECDSAP256 is ECDSA with P-256, the classical alternative.
	ECDSAP256 Algorithm = "ecdsa-p256"

	// DefaultAlgorithm is used for new clusters and new CAs.
	DefaultAlgorithm = MLDSA65
)

// ParseAlgorithm returns the algorithm named s.
func ParseAlgorithm(s string) (Algorithm, error) {
	switch a := Algorithm(s); a {
	case MLDSA65, ECDSAP256:
		return a, nil
	}
	return "", fmt.Errorf("unknown algorithm %q, want %s or %s", s, MLDSA65, ECDSAP256)
}

// AlgorithmOf returns the algorithm of a CA or node public key. Other key
// types, curves and ML-DSA parameter sets are errors.
func AlgorithmOf(pub crypto.PublicKey) (Algorithm, error) {
	switch k := pub.(type) {
	case *mldsa.PublicKey:
		if k.Parameters() != mldsa.MLDSA65() {
			return "", errors.New("ML-DSA keys must use ML-DSA-65")
		}
		return MLDSA65, nil
	case *ecdsa.PublicKey:
		if k.Curve != elliptic.P256() {
			return "", errors.New("ECDSA keys must use P-256")
		}
		return ECDSAP256, nil
	}
	return "", fmt.Errorf("unsupported key type %T", pub)
}

// CheckLeafKey reports whether ca may certify pub; see CA.CheckLeafKey.
func CheckLeafKey(ca *x509.Certificate, pub crypto.PublicKey) error {
	want, err := AlgorithmOf(ca.PublicKey)
	if err != nil {
		return fmt.Errorf("cluster CA: %w", err)
	}
	got, err := AlgorithmOf(pub)
	if err != nil {
		return err
	}
	if got != want {
		return fmt.Errorf("the key uses %s, but the cluster CA uses %s", got, want)
	}
	return nil
}

// NewKey creates a node or CA key.
func NewKey(alg Algorithm) (crypto.Signer, error) {
	var (
		key crypto.Signer
		err error
	)
	switch alg {
	case MLDSA65:
		key, err = mldsa.GenerateKey(mldsa.MLDSA65())
	case ECDSAP256:
		key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	default:
		return nil, fmt.Errorf("generate key: unknown algorithm %q", alg)
	}
	if err != nil {
		return nil, fmt.Errorf("generate key: %w", err)
	}
	return key, nil
}

// SamePublicKey reports whether a and b are the same key.
func SamePublicKey(a, b crypto.PublicKey) bool {
	k, ok := a.(interface{ Equal(crypto.PublicKey) bool })
	return ok && k.Equal(b)
}
