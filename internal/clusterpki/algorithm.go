// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package clusterpki

import (
	"context"
	"errors"
	"fmt"

	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/pki"
)

// AlgorithmToProto returns the protocol value of alg.
func AlgorithmToProto(alg pki.Algorithm) pb.CAAlgorithm {
	switch alg {
	case pki.MLDSA65:
		return pb.CAAlgorithm_CA_ALGORITHM_ML_DSA_65
	case pki.ECDSAP256:
		return pb.CAAlgorithm_CA_ALGORITHM_ECDSA_P256
	}
	return pb.CAAlgorithm_CA_ALGORITHM_UNSPECIFIED
}

// AlgorithmFromProto returns the algorithm of a protocol value. Unspecified
// yields "", a value of a newer version is an error.
func AlgorithmFromProto(alg pb.CAAlgorithm) (pki.Algorithm, error) {
	switch alg {
	case pb.CAAlgorithm_CA_ALGORITHM_UNSPECIFIED:
		return "", nil
	case pb.CAAlgorithm_CA_ALGORITHM_ML_DSA_65:
		return pki.MLDSA65, nil
	case pb.CAAlgorithm_CA_ALGORITHM_ECDSA_P256:
		return pki.ECDSAP256, nil
	}
	return "", fmt.Errorf("unknown CA algorithm %d", alg)
}

// IssuerAlgorithm returns the algorithm of the CA that issued the current
// certificate; it is an AlgorithmFunc for nodes that know no newer CA.
func (n *NodeCert) IssuerAlgorithm(context.Context) (pki.Algorithm, error) {
	n.mu.RLock()
	defer n.mu.RUnlock()
	if n.ca == nil {
		return "", errors.New("no node certificate")
	}
	return pki.AlgorithmOf(n.ca.PublicKey)
}
