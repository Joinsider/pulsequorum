// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package cluster

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"

	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/pki"
	"github.com/joinsider/pulsequorum/internal/secrets"
	"github.com/joinsider/pulsequorum/internal/store"
)

// CA rotation in the replicated state (ADR 0039, FA-PKI-05). The FSM only
// guards the invariants: one active CA, at most one other, the same cluster.
// Whether the nodes are ready for the next phase depends on live state and is
// checked by the leader before it proposes.

// AddClusterCADocument is what NewAddClusterCA needs of the new CA.
type AddClusterCADocument struct {
	Fingerprint       string
	CertDER           []byte
	KeyEnc            string
	Emergency         bool
	Manual            bool
	KeepIssuedSerials []string
}

// NewAddClusterCA builds the command that starts a CA rotation.
func NewAddClusterCA(requestID string, actor *pb.Actor, doc AddClusterCADocument) *pb.Command {
	return stamp(&pb.Command{
		RequestId: requestID,
		Actor:     actor,
		Payload: &pb.Command_AddClusterCa{AddClusterCa: &pb.AddClusterCA{
			Fingerprint: doc.Fingerprint, CertDer: doc.CertDER, KeyEnc: doc.KeyEnc,
			Emergency: doc.Emergency, Manual: doc.Manual, KeepIssuedSerials: doc.KeepIssuedSerials,
		}},
	})
}

// NewActivateClusterCA builds the command that lets a CA sign.
func NewActivateClusterCA(requestID string, actor *pb.Actor, fingerprint string) *pb.Command {
	return stamp(&pb.Command{
		RequestId: requestID,
		Actor:     actor,
		Payload:   &pb.Command_ActivateClusterCa{ActivateClusterCa: &pb.ActivateClusterCA{Fingerprint: fingerprint}},
	})
}

// NewRemoveClusterCA builds the command that ends the trust in a CA.
func NewRemoveClusterCA(requestID string, actor *pb.Actor, fingerprint string) *pb.Command {
	return stamp(&pb.Command{
		RequestId: requestID,
		Actor:     actor,
		Payload:   &pb.Command_RemoveClusterCa{RemoveClusterCa: &pb.RemoveClusterCA{Fingerprint: fingerprint}},
	})
}

// NewRecordIssuedCertificate builds the command that records a certificate
// before it is handed out. The serial is pki.SerialString of the certificate.
func NewRecordIssuedCertificate(requestID, serial, nodeID, caFingerprint string, notAfterMs int64) *pb.Command {
	return NewRecordIssuedCertificateWithFingerprint(requestID, serial, nodeID, caFingerprint, notAfterMs, "")
}

// NewRecordIssuedCertificateWithFingerprint records a certificate along with
// its leaf DER SHA-256 fingerprint (ADR 0049, Level 17).
func NewRecordIssuedCertificateWithFingerprint(requestID, serial, nodeID, caFingerprint string, notAfterMs int64, certFingerprint string) *pb.Command {
	return stamp(&pb.Command{
		RequestId: requestID,
		Actor:     &pb.Actor{Kind: pb.Actor_KIND_SYSTEM, Id: "pki"},
		Payload: &pb.Command_RecordIssuedCertificate{RecordIssuedCertificate: &pb.RecordIssuedCertificate{
			Serial: serial, NodeId: nodeID, CaFingerprint: caFingerprint, NotAfterMs: notAfterMs,
			CertFingerprint: certFingerprint,
		}},
	})
}

// checkCARotationCommand holds the rules all rotation commands share. They are
// platform commands of the system: neither users nor API tokens propose them,
// since the API is read-only here (ADR 0039, 5).
func checkCARotationCommand(ctx context.Context, tx store.StateTx, cmd *pb.Command) error {
	if err := requireCommandLevel(ctx, tx, "CA rotation", CARotationCommandLevel); err != nil {
		return err
	}
	if cmd.GetTenantId() != "" {
		return invalid("CA commands have no tenant")
	}
	if cmd.GetActor().GetKind() != pb.Actor_KIND_SYSTEM || cmd.GetActor().GetId() == "" {
		return invalid("CA commands are only allowed for the system and the local CLI")
	}
	return nil
}

// clusterCAs returns the active CA and the other one, if any.
func clusterCAs(ctx context.Context, tx store.StateTx) (active store.ClusterCA, other *store.ClusterCA, err error) {
	cas, err := tx.ListClusterCAs(ctx)
	if err != nil {
		return store.ClusterCA{}, nil, err
	}
	if len(cas) == 0 || cas[0].State != store.CAStateActive {
		return store.ClusterCA{}, nil, &CommandError{Code: CodeConflict, Message: "the cluster has no active CA"}
	}
	if len(cas) > 1 {
		other = &cas[1]
	}
	return cas[0], other, nil
}

func applyAddClusterCA(ctx context.Context, tx store.StateTx, cmd *pb.Command, add *pb.AddClusterCA) (json.RawMessage, error) {
	if err := checkCARotationCommand(ctx, tx, cmd); err != nil {
		return nil, err
	}
	active, other, err := clusterCAs(ctx, tx)
	if err != nil {
		return nil, err
	}
	if other != nil {
		return nil, &CommandError{Code: CodeConflict, Message: "a CA rotation is already in progress"}
	}
	if err := validateNextCA(add, active); err != nil {
		return nil, err
	}
	feature := "ML-DSA cluster CA"
	if len(add.GetKeepIssuedSerials()) > 0 {
		feature = "emergency CA allowlist"
	}
	if err := requireCommandLevel(ctx, tx, feature, addClusterCALevel(add)); err != nil {
		return nil, err
	}
	if keep := add.GetKeepIssuedSerials(); len(keep) > 0 {
		if !add.GetEmergency() {
			return nil, invalid("keep_issued_serials is only allowed for emergency rotations")
		}
		for _, s := range keep {
			if len(s) > 40 || !isLowerHex(s) {
				return nil, invalid("keep_issued_serials entries must be lower-case hex of at most 40 characters")
			}
		}
	}
	err = tx.PutClusterCA(ctx, store.ClusterCA{
		Fingerprint: add.GetFingerprint(), ClusterID: active.ClusterID, CertDER: add.GetCertDer(),
		KeyEnc: add.GetKeyEnc(), CreatedMs: cmd.GetIssuedAtMs(), State: store.CAStateNext,
		Emergency: add.GetEmergency(), Manual: add.GetManual(),
	})
	if err != nil {
		return nil, storeError(err)
	}
	if keep := add.GetKeepIssuedSerials(); len(keep) > 0 {
		if err := tx.PruneIssuedCertsByCAExcept(ctx, active.Fingerprint, keep); err != nil {
			return nil, storeError(err)
		}
	}
	return json.Marshal(PutResult{ID: add.GetFingerprint()})
}

// addClusterCALevel returns the command level add needs. It depends on the key,
// because voters below MLDSACommandLevel accept only ECDSA P-256 and would
// otherwise reject what newer ones apply (ADR 0048, 4), and on
// keep_issued_serials (Command Level 17, ADR 0049).
func addClusterCALevel(add *pb.AddClusterCA) uint32 {
	if len(add.GetKeepIssuedSerials()) > 0 {
		return HardeningCommandLevel
	}
	if cert, err := x509.ParseCertificate(add.GetCertDer()); err == nil {
		if alg, err := pki.AlgorithmOf(cert.PublicKey); err == nil && alg == pki.MLDSA65 {
			return MLDSACommandLevel
		}
	}
	return CARotationCommandLevel
}

// validateNextCA checks the certificate of a new CA against the active one.
func validateNextCA(add *pb.AddClusterCA, active store.ClusterCA) error {
	if !isFingerprint(add.GetFingerprint()) {
		return invalid("cluster CA ID must be a base64url SHA-256 fingerprint")
	}
	if add.GetFingerprint() == active.Fingerprint {
		return invalid("the new cluster CA must have a new key")
	}
	if !secrets.IsEncrypted(add.GetKeyEnc()) {
		return invalid("cluster CA key must be encrypted")
	}
	cert, err := x509.ParseCertificate(add.GetCertDer())
	if err != nil {
		return invalid("cluster CA certificate: %v", err)
	}
	if _, err := pki.AlgorithmOf(cert.PublicKey); err != nil {
		return invalid("cluster CA key: %v", err)
	}
	switch {
	case !cert.IsCA || !cert.MaxPathLenZero:
		return invalid("cluster CA certificate must be a CA without intermediates")
	case pki.Fingerprint(cert) != add.GetFingerprint():
		return invalid("cluster CA certificate does not match its fingerprint")
	case pki.ClusterIDOfCA(cert) != active.ClusterID:
		return invalid("cluster CA certificate belongs to another cluster")
	case cert.CheckSignature(cert.SignatureAlgorithm, cert.RawTBSCertificate, cert.Signature) != nil:
		return invalid("cluster CA certificate is not self-signed")
	}
	return nil
}

// applyActivateClusterCA swaps the signing CA. Join tokens pin the CA that was
// active when they were created, so the unused ones are deleted: a token of a
// compromised CA must never be redeemable again.
func applyActivateClusterCA(ctx context.Context, tx store.StateTx, cmd *pb.Command, a *pb.ActivateClusterCA) (json.RawMessage, error) {
	if err := checkCARotationCommand(ctx, tx, cmd); err != nil {
		return nil, err
	}
	active, other, err := clusterCAs(ctx, tx)
	if err != nil {
		return nil, err
	}
	if other == nil || other.Fingerprint != a.GetFingerprint() {
		return nil, &CommandError{Code: CodeConflict, Message: "this CA is not waiting for activation"}
	}
	oldState := store.CAStatePrevious
	if other.State == store.CAStatePrevious {
		// The rollback. After a compromise there is no way back to the old CA.
		if active.Emergency {
			return nil, &CommandError{Code: CodeConflict, Message: "an emergency rotation cannot return to the compromised CA"}
		}
		oldState = store.CAStateNext
	}
	if err := tx.SetClusterCAState(ctx, active.Fingerprint, oldState, active.ActivatedMs); err != nil {
		return nil, storeError(err)
	}
	if err := tx.SetClusterCAState(ctx, other.Fingerprint, store.CAStateActive, cmd.GetIssuedAtMs()); err != nil {
		return nil, storeError(err)
	}
	if err := tx.DeleteUnusedJoinTokens(ctx); err != nil {
		return nil, storeError(err)
	}
	return json.Marshal(PutResult{ID: other.Fingerprint})
}

func applyRemoveClusterCA(ctx context.Context, tx store.StateTx, cmd *pb.Command, r *pb.RemoveClusterCA) (json.RawMessage, error) {
	if err := checkCARotationCommand(ctx, tx, cmd); err != nil {
		return nil, err
	}
	_, other, err := clusterCAs(ctx, tx)
	if err != nil {
		return nil, err
	}
	switch {
	case other == nil || other.Fingerprint != r.GetFingerprint():
		return nil, &CommandError{Code: CodeConflict, Message: "only the CA that is not active can be removed"}
	case other.State == store.CAStateNext && other.Emergency:
		return nil, &CommandError{Code: CodeConflict, Message: "an emergency rotation cannot return to the compromised CA"}
	}
	if err := tx.DeleteClusterCA(ctx, other.Fingerprint); err != nil {
		return nil, storeError(err)
	}
	return json.Marshal(PutResult{ID: other.Fingerprint})
}

func applyRecordIssuedCertificate(ctx context.Context, tx store.StateTx, cmd *pb.Command, r *pb.RecordIssuedCertificate) (json.RawMessage, error) {
	if err := checkCARotationCommand(ctx, tx, cmd); err != nil {
		return nil, err
	}
	now := cmd.GetIssuedAtMs()
	switch {
	case len(r.GetSerial()) > 40 || !isLowerHex(r.GetSerial()):
		return nil, invalid("certificate serial must be lower-case hex of at most 40 characters")
	case !isNodeID(r.GetNodeId()):
		return nil, invalid("node ID must be 1 to 128 characters of [A-Za-z0-9_-]")
	case r.GetNotAfterMs() <= now:
		return nil, invalid("the issued certificate already expired")
	}
	// Only the active CA signs. A leader that lost a race with an activation
	// must not hand out a certificate of the other CA.
	active, _, err := clusterCAs(ctx, tx)
	if err != nil {
		return nil, err
	}
	if active.Fingerprint != r.GetCaFingerprint() {
		return nil, &CommandError{Code: CodeConflict, Message: "the issuing CA is not active"}
	}
	if fp := r.GetCertFingerprint(); fp != "" && (len(fp) != 64 || !isLowerHex(fp)) {
		return nil, invalid("certificate fingerprint must be 64 lower-case hex characters")
	}
	err = tx.PutIssuedCert(ctx, store.IssuedCert{
		Serial: r.GetSerial(), NodeID: r.GetNodeId(), CAFingerprint: r.GetCaFingerprint(),
		NotAfterMs: r.GetNotAfterMs(), IssuedMs: now, CertFingerprint: r.GetCertFingerprint(),
	})
	if errors.Is(err, store.ErrConflict) {
		return nil, &CommandError{Code: CodeConflict, Message: "certificate serial already recorded"}
	}
	if err != nil {
		return nil, storeError(err)
	}
	if err := tx.PruneIssuedCerts(ctx, now); err != nil {
		return nil, err
	}
	return json.Marshal(PutResult{ID: r.GetSerial()})
}
