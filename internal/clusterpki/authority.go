// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

// Package clusterpki runs the cluster CA on top of the replicated state
// (ADR 0006, FA-PKI-01..04): it creates the CA at bootstrap, issues and
// redeems join tokens, issues and renews node certificates, keeps the
// revocation list at hand for TLS handshakes and manages this node's own
// certificate.
package clusterpki

import (
	"context"
	"crypto/subtle"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/joinsider/pulsequorum/internal/cluster"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/pki"
	"github.com/joinsider/pulsequorum/internal/store"
)

// Join token lifetimes (FA-PKI-02).
const (
	DefaultTokenTTL = time.Hour
	MaxTokenTTL     = 24 * time.Hour
)

const bootstrapCARequestID = "bootstrap:cluster-ca"

// ErrInvalidToken is the only error a joining node sees for a bad token,
// whatever the reason (unknown, used, expired, wrong secret or CA).
var ErrInvalidToken = errors.New("invalid join token")

// ErrTokenNotSpent means that a join failed for a reason that may pass, such as
// a leader change, and that the token is certainly still usable: the node may
// retry with it.
var ErrTokenNotSpent = errors.New("the join token was not used, retry")

// ErrNoCA means the cluster has no CA yet (bootstrap still running).
var ErrNoCA = errors.New("cluster CA does not exist yet")

// ErrUntrustedLeaf means a certificate is signed by a cluster CA, but was not
// recorded when it was issued and the CA key is considered compromised, or
// its CA is no longer trusted (ADR 0039, 7).
var ErrUntrustedLeaf = errors.New("certificate is not accepted during the CA rotation")

// ErrRotationInProgress means that a join token cannot be created right now:
// some voters still have a certificate of the CA that no longer signs, and a
// node joining through them would reject it (ADR 0039, 3).
var ErrRotationInProgress = errors.New("a CA rotation is in progress; retry when all voters have a certificate of the active CA")

// ErrRenewalLimitExceeded rejects premature renewals once a node already has
// too many unexpired certificates under the active CA (audit #58).
var ErrRenewalLimitExceeded = errors.New("certificate renewal limit exceeded")

const maxActiveUnexpiredCertsPerNode = 6

// renewalRetryWindow is how long a node can still renew with a certificate
// whose record has no fingerprint after it got a newer one. The answer of the
// first renewal may have been lost, and the node must not be locked out then.
const renewalRetryWindow = 5 * time.Minute

// Applier proposes commands to the Raft cluster.
type Applier interface {
	Apply(ctx context.Context, cmd *pb.Command) (cluster.ApplyResult, error)
}

// Keyring encrypts the CA key (ADR 0011).
type Keyring interface {
	Encrypt(plaintext []byte, aad string) (string, error)
	Decrypt(ctx context.Context, ciphertext, aad string) ([]byte, error)
}

// Authority is the cluster CA. Issuing needs the CA key and therefore runs on
// the leader; reading the bundle works on every node.
type Authority struct {
	State   store.State
	Cluster Applier
	Keyring Keyring
	// Now is the clock; nil uses time.Now.
	Now func() time.Time
	// JoinReady returns an error, usually ErrRotationInProgress, while no join
	// token may be created; nil always allows it.
	JoinReady func(ctx context.Context) error
}

func (a *Authority) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

// caKeyAAD binds the encrypted CA key to its CA (ADR 0011).
func caKeyAAD(fingerprint string) string { return "cluster_ca/" + fingerprint + "/key" }

// Ensure creates the cluster CA if none exists. Only the leader creates it;
// followers receive it through Raft. Concurrent attempts are harmless: the
// FSM keeps the first CA and rejects any other.
func (a *Authority) Ensure(ctx context.Context, isLeader bool) error {
	if _, err := a.current(ctx); !errors.Is(err, ErrNoCA) || !isLeader {
		return ignoreNoCA(err)
	}
	clusterID, err := uuid.NewRandom()
	if err != nil {
		return fmt.Errorf("cluster ID: %w", err)
	}
	fp, certDER, keyEnc, err := a.newCA(clusterID.String(), pki.DefaultAlgorithm)
	if err != nil {
		return err
	}
	cmd, err := cluster.NewPutClusterCA(bootstrapCARequestID, fp, cluster.CADocument{
		ClusterID: clusterID.String(), CertDER: certDER, KeyEnc: keyEnc,
	})
	if err != nil {
		return err
	}
	res, err := a.Cluster.Apply(ctx, cmd)
	if err == nil {
		err = res.Err
	}
	var cmdErr *cluster.CommandError
	if errors.As(err, &cmdErr) && cmdErr.Code == cluster.CodeConflict {
		return nil // another leader created it first
	}
	if err != nil {
		return fmt.Errorf("store cluster CA: %w", err)
	}
	return nil
}

// newCA creates a CA and encrypts its key, which leaves this function only as
// ciphertext bound to the CA (ADR 0011).
func (a *Authority) newCA(clusterID string, alg pki.Algorithm) (fingerprint string, certDER []byte, keyEnc string, err error) {
	ca, err := pki.NewCA(clusterID, alg, a.now())
	if err != nil {
		return "", nil, "", err
	}
	keyDER, err := ca.MarshalKey()
	if err != nil {
		return "", nil, "", fmt.Errorf("marshal CA key: %w", err)
	}
	fingerprint = pki.Fingerprint(ca.Cert)
	keyEnc, err = a.Keyring.Encrypt(keyDER, caKeyAAD(fingerprint))
	clear(keyDER)
	if err != nil {
		return "", nil, "", fmt.Errorf("encrypt CA key: %w", err)
	}
	return fingerprint, ca.Cert.Raw, keyEnc, nil
}

// AddNext creates a new CA for the same cluster and starts its rotation
// (ADR 0039, 2). It runs on the leader. The FSM rejects it while another
// rotation is in progress. The algorithm may differ from the active CA's
// (ADR 0048, 3).
func (a *Authority) AddNext(ctx context.Context, actor *pb.Actor, alg pki.Algorithm, emergency, manual bool) (string, error) {
	return a.AddNextWithAllowlist(ctx, actor, alg, emergency, manual, nil)
}

// AddNextWithAllowlist is AddNext with an optional emergency allowlist of
// recorded serials to retain for the active (compromised) CA (ADR 0049).
func (a *Authority) AddNextWithAllowlist(ctx context.Context, actor *pb.Actor, alg pki.Algorithm, emergency, manual bool, keepSerials []string) (string, error) {
	active, err := a.current(ctx)
	if err != nil {
		return "", err
	}
	fp, certDER, keyEnc, err := a.newCA(active.ClusterID, alg)
	if err != nil {
		return "", err
	}
	res, err := a.Cluster.Apply(ctx, cluster.NewAddClusterCA(uuid.NewString(), actor, cluster.AddClusterCADocument{
		Fingerprint: fp, CertDER: certDER, KeyEnc: keyEnc, Emergency: emergency, Manual: manual,
		KeepIssuedSerials: keepSerials,
	}))
	if err == nil {
		err = res.Err
	}
	if err != nil {
		return "", fmt.Errorf("add cluster CA: %w", err)
	}
	return fp, nil
}

func ignoreNoCA(err error) error {
	if errors.Is(err, ErrNoCA) {
		return nil
	}
	return err
}

// current returns the CA row of the cluster.
func (a *Authority) current(ctx context.Context) (store.ClusterCA, error) {
	cas, err := a.State.ListClusterCAs(ctx)
	if err != nil {
		return store.ClusterCA{}, err
	}
	if len(cas) == 0 {
		return store.ClusterCA{}, ErrNoCA
	}
	return cas[0], nil
}

// Algorithm returns the algorithm of the active CA; it is an AlgorithmFunc.
func (a *Authority) Algorithm(ctx context.Context) (pki.Algorithm, error) {
	bundle, _, err := a.Bundle(ctx)
	if err != nil {
		return "", err
	}
	return pki.AlgorithmOf(bundle[0].PublicKey)
}

// Bundle returns the trusted CA certificates, the active one first, and the
// cluster ID.
func (a *Authority) Bundle(ctx context.Context) ([]*x509.Certificate, string, error) {
	cas, err := a.State.ListClusterCAs(ctx)
	if err != nil {
		return nil, "", err
	}
	if len(cas) == 0 {
		return nil, "", ErrNoCA
	}
	out := make([]*x509.Certificate, 0, len(cas))
	for _, c := range cas {
		cert, err := x509.ParseCertificate(c.CertDER)
		if err != nil {
			return nil, "", fmt.Errorf("parse cluster CA: %w", err)
		}
		out = append(out, cert)
	}
	return out, cas[0].ClusterID, nil
}

// signer loads the CA with its decrypted key. The key stays in memory only
// for the duration of the caller's operation.
func (a *Authority) signer(ctx context.Context) (*pki.CA, error) {
	row, err := a.current(ctx)
	if err != nil {
		return nil, err
	}
	keyDER, err := a.Keyring.Decrypt(ctx, row.KeyEnc, caKeyAAD(row.Fingerprint))
	if err != nil {
		return nil, fmt.Errorf("decrypt CA key: %w", err)
	}
	defer clear(keyDER)
	return pki.ParseCA(row.CertDER, keyDER)
}

// Issued is a node certificate with the trust bundle to send to the node.
type Issued struct {
	Identity pki.Identity
	Leaf     *x509.Certificate
	// ChainDER is leaf then CA, as nodes present it (pki.Leaf).
	ChainDER [][]byte
	// BundleDER are the trusted CA certificates.
	BundleDER [][]byte
}

func (a *Authority) issue(ctx context.Context, csrDER []byte, id pki.Identity) (Issued, error) {
	ca, err := a.signer(ctx)
	if err != nil {
		return Issued{}, err
	}
	leaf, err := ca.Issue(csrDER, id, a.now())
	if err != nil {
		return Issued{}, err
	}
	bundle, _, err := a.Bundle(ctx)
	if err != nil {
		return Issued{}, err
	}
	if err := a.record(ctx, leaf, id.NodeID, pki.Fingerprint(ca.Cert)); err != nil {
		return Issued{}, err
	}
	out := Issued{Identity: id, Leaf: leaf, ChainDER: [][]byte{leaf.Raw, ca.Cert.Raw}}
	for _, c := range bundle {
		out.BundleDER = append(out.BundleDER, c.Raw)
	}
	return out, nil
}

// record stores the certificate in the replicated state before anyone receives
// it (ADR 0039, 1). The FSM rejects a CA that is no longer active, so a leader
// that raced with an activation hands nothing out. Below the command level
// certificates stay unrecorded.
func (a *Authority) record(ctx context.Context, leaf *x509.Certificate, nodeID, caFingerprint string) error {
	level, err := a.State.CommandLevel(ctx)
	if err != nil {
		return fmt.Errorf("read command level: %w", err)
	}
	if level < cluster.CARotationCommandLevel {
		return nil
	}
	certFingerprint := ""
	if level >= cluster.HardeningCommandLevel {
		certFingerprint = pki.LeafFingerprint(leaf)
	}
	res, err := a.Cluster.Apply(ctx, cluster.NewRecordIssuedCertificateWithFingerprint(uuid.NewString(),
		pki.SerialString(leaf), nodeID, caFingerprint, leaf.NotAfter.UnixMilli(), certFingerprint))
	if err == nil {
		err = res.Err
	}
	if err != nil {
		return fmt.Errorf("record issued certificate: %w", err)
	}
	return nil
}

// AcceptLeaf is the pki.Verifier.Accept of a cluster node. While an emergency
// rotation has two CAs, a certificate of the compromised CA is accepted only
// if the cluster recorded it for that node and CA: whoever holds the old key
// can sign any certificate, but cannot record it. State errors reject.
// Only the CA introduced by the current rotation is exempt (matching
// rotationOf), so a second consecutive emergency rotation does not exempt the
// newly compromised CA (audit #51).
func (a *Authority) AcceptLeaf(ctx context.Context, leaf *x509.Certificate) error {
	cas, err := a.State.ListClusterCAs(ctx)
	if err != nil {
		return fmt.Errorf("read cluster CAs: %w", err)
	}
	if len(cas) < 2 {
		return nil
	}
	// cas[0] is the active CA; match membership.rotationOf to find which CA
	// the current rotation introduced.
	introduced, compromised := cas[1], cas[0]
	if cas[1].State == store.CAStatePrevious {
		introduced, compromised = cas[0], cas[1]
	}
	if !introduced.Emergency {
		return nil
	}
	introducedCert, err := x509.ParseCertificate(introduced.CertDER)
	if err != nil {
		return fmt.Errorf("parse cluster CA: %w", err)
	}
	if leaf.CheckSignatureFrom(introducedCert) == nil {
		return nil
	}
	compromisedCert, err := x509.ParseCertificate(compromised.CertDER)
	if err != nil {
		return fmt.Errorf("parse cluster CA: %w", err)
	}
	if leaf.CheckSignatureFrom(compromisedCert) != nil {
		return ErrUntrustedLeaf
	}
	id, err := pki.IdentityOf(leaf)
	if err != nil {
		return err
	}
	rec, err := a.State.GetIssuedCert(ctx, pki.SerialString(leaf))
	switch {
	case errors.Is(err, store.ErrNotFound):
		return ErrUntrustedLeaf
	case err != nil:
		return fmt.Errorf("read issued certificate: %w", err)
	case rec.NodeID != id.NodeID || rec.CAFingerprint != compromised.Fingerprint:
		return ErrUntrustedLeaf
	}
	if rec.CertFingerprint != "" {
		return matchRecord(rec, leaf)
	}
	// The serial and the node ID of a certificate are public, so a record
	// without the fingerprint does not prove that this is the certificate.
	level, err := a.State.CommandLevel(ctx)
	if err != nil {
		return fmt.Errorf("read command level: %w", err)
	}
	if level >= cluster.HardeningCommandLevel {
		return ErrUntrustedLeaf
	}
	return nil
}

// matchRecord checks that leaf is the recorded certificate and not another one
// with the same serial (ADR 0049). A record from before command level 17 has no
// fingerprint and matches.
func matchRecord(rec store.IssuedCert, leaf *x509.Certificate) error {
	if rec.CertFingerprint == "" {
		return nil
	}
	if subtle.ConstantTimeCompare([]byte(rec.CertFingerprint), []byte(pki.LeafFingerprint(leaf))) != 1 {
		return ErrUntrustedLeaf
	}
	return nil
}

// IssueSelf issues a voter certificate for this node directly, without a
// token: the bootstrap node and the leader renewing its own certificate.
func (a *Authority) IssueSelf(ctx context.Context, nodeID string, csrDER []byte) (Issued, error) {
	_, clusterID, err := a.Bundle(ctx)
	if err != nil {
		return Issued{}, err
	}
	return a.issue(ctx, csrDER, pki.Identity{ClusterID: clusterID, NodeID: nodeID, Role: pki.RoleVoter})
}

// CreateJoinToken stores a new one-time token and returns it for the
// operator; the secret itself is never stored (FA-PKI-02). ttl 0 means
// DefaultTokenTTL.
func (a *Authority) CreateJoinToken(ctx context.Context, role pki.Role, tenantID string, ttl time.Duration) (string, time.Time, error) {
	return a.CreateJoinTokenFor(ctx, role, tenantID, ttl, nil)
}

// CreateJoinTokenFor stores a new one-time join token on behalf of actor.
// Tenant-bound probe tokens at command level 10+ require a KIND_USER actor (ADR 0035).
func (a *Authority) CreateJoinTokenFor(ctx context.Context, role pki.Role, tenantID string, ttl time.Duration, actor *pb.Actor) (string, time.Time, error) {
	if ttl == 0 {
		ttl = DefaultTokenTTL
	}
	switch {
	case !role.Valid():
		return "", time.Time{}, fmt.Errorf("invalid role %q", role)
	case ttl < 0 || ttl > MaxTokenTTL:
		return "", time.Time{}, fmt.Errorf("token lifetime must be between 0 and %s", MaxTokenTTL)
	case tenantID != "" && role != pki.RoleProbe:
		return "", time.Time{}, errors.New("only probe tokens can be bound to a tenant")
	}
	if a.JoinReady != nil {
		if err := a.JoinReady(ctx); err != nil {
			return "", time.Time{}, err
		}
	}
	bundle, _, err := a.Bundle(ctx)
	if err != nil {
		return "", time.Time{}, err
	}
	tok, err := pki.NewJoinToken(pki.Fingerprint(bundle[0]))
	if err != nil {
		return "", time.Time{}, err
	}
	expires := a.now().Add(ttl)
	cmd, err := cluster.NewPutJoinToken(uuid.NewString(), tok.ID, cluster.JoinTokenDocument{
		SecretHash: pki.HashSecret(tok.Secret), Role: string(role), TenantID: tenantID, ExpiresMs: expires.UnixMilli(),
		CAFingerprint: pki.Fingerprint(bundle[0]), CreatedByUserID: actor.GetId(),
	})
	if err != nil {
		return "", time.Time{}, err
	}
	cmd.Actor = actor
	res, err := a.Cluster.Apply(ctx, cmd)
	if err == nil {
		err = res.Err
	}
	if err != nil {
		return "", time.Time{}, fmt.Errorf("store join token: %w", err)
	}
	return tok.String(), expires, nil
}

// ValidateJoinToken checks whether a join token is valid, pinned to the
// current CA bundle, unused, unexpired, and matches its stored hash, without
// spending it. Every token problem yields ErrInvalidToken.
func (a *Authority) ValidateJoinToken(ctx context.Context, token string) (pki.Role, error) {
	tok, err := pki.ParseJoinToken(token)
	if err != nil {
		return "", ErrInvalidToken
	}
	bundle, _, err := a.Bundle(ctx)
	if err != nil {
		return "", err
	}
	if !pinned(bundle, tok.Fingerprint) {
		return "", ErrInvalidToken
	}
	stored, err := a.State.GetJoinToken(ctx, tok.ID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return "", ErrInvalidToken
	case err != nil:
		return "", err
	}
	if stored.UsedMs != 0 || a.now().UnixMilli() >= stored.ExpiresMs || !pki.SecretMatches(tok.Secret, stored.SecretHash) {
		return "", ErrInvalidToken
	}
	return pki.Role(stored.Role), nil
}

// Redeem enrolls a node with a join token: it checks the token, uses it up
// through Raft and issues a certificate with the token's role and tenant.
// The CSR is checked before the token is used, so a broken request does not
// burn it. Every token problem yields ErrInvalidToken.
func (a *Authority) Redeem(ctx context.Context, token, nodeID string, csrDER []byte) (Issued, error) {
	tok, err := pki.ParseJoinToken(token)
	if err != nil {
		return Issued{}, ErrInvalidToken
	}
	bundle, clusterID, err := a.Bundle(ctx)
	if err != nil {
		return Issued{}, err
	}
	if !pinned(bundle, tok.Fingerprint) {
		return Issued{}, ErrInvalidToken
	}
	stored, err := a.State.GetJoinToken(ctx, tok.ID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return Issued{}, ErrInvalidToken
	case err != nil:
		return Issued{}, err
	}
	// The FSM decides on use and expiry; checking here first keeps useless
	// tokens from issuing and recording certificates.
	if stored.UsedMs != 0 || a.now().UnixMilli() >= stored.ExpiresMs || !pki.SecretMatches(tok.Secret, stored.SecretHash) {
		return Issued{}, ErrInvalidToken
	}
	// Validate the node ID and CSR before the token is spent.
	id := pki.Identity{ClusterID: clusterID, NodeID: nodeID, Role: pki.Role(stored.Role), TenantID: stored.TenantID}
	if err := checkCSR(bundle[0], csrDER); err != nil {
		return Issued{}, err
	}
	if _, err := uuid.Parse(nodeID); err != nil {
		return Issued{}, errors.New("node ID must be a UUID")
	}

	// The certificate is issued and recorded before the token is spent, but
	// returned only after: a leader change between the two writes must not cost
	// the node its single-use token. A certificate whose token was not redeemed
	// is dropped here; its record only ever matches that certificate. An
	// activation in between deletes the token, so the redemption fails.
	issued, err := a.issue(ctx, csrDER, id)
	if err != nil {
		return Issued{}, fmt.Errorf("%w: %w", ErrTokenNotSpent, err)
	}

	// A random request ID on purpose: a request ID derived from the token
	// would let anyone holding a used token replay it and receive the
	// deduplicated success. A join whose outcome is unknown needs a new token.
	res, err := a.Cluster.Apply(ctx, cluster.NewRedeemJoinToken(uuid.NewString(), tok.ID, pki.HashSecret(tok.Secret), nodeID))
	if err == nil {
		err = res.Err
	}
	var cmdErr *cluster.CommandError
	if errors.As(err, &cmdErr) {
		return Issued{}, ErrInvalidToken
	}
	if errors.Is(err, cluster.ErrNotApplied) {
		return Issued{}, fmt.Errorf("%w: %w", ErrTokenNotSpent, err)
	}
	if err != nil {
		return Issued{}, fmt.Errorf("redeem join token: %w", err)
	}
	var granted cluster.JoinTokenResult
	if err := json.Unmarshal(res.Result, &granted); err != nil {
		return Issued{}, fmt.Errorf("redeem join token: %w", err)
	}
	if res.Duplicate {
		return Issued{}, ErrInvalidToken
	}
	if pki.Role(granted.Role) != issued.Identity.Role || granted.TenantID != issued.Identity.TenantID {
		return Issued{}, ErrInvalidToken
	}
	return issued, nil
}

// Renew issues a new certificate for an authenticated peer, keeping its
// identity (FA-PKI-03). The caller must have verified the peer's current
// certificate (mTLS) and passes the identity from it and the certificate.
//
// The certificate is checked again against the CAs and the emergency rule,
// because the connection may be older than the rotation (ADR 0039, 3). In a
// regular rotation a certificate without a record is renewed too: it may be
// from before certificates were recorded. current may be nil only while the
// cluster has a single CA (a voter of an older version forwards without it).
func (a *Authority) Renew(ctx context.Context, peer pki.Identity, current *x509.Certificate, csrDER []byte) (Issued, error) {
	bundle, _, err := a.Bundle(ctx)
	if err != nil {
		return Issued{}, err
	}
	if current == nil {
		return a.renewWithoutCurrent(ctx, peer, bundle, csrDER)
	}
	issuer, err := a.verifyCurrentForRenew(ctx, peer, current, bundle)
	if err != nil {
		return Issued{}, err
	}
	if err := a.checkRenewPolicy(ctx, peer, current, issuer, bundle[0]); err != nil {
		return Issued{}, err
	}
	return a.issue(ctx, csrDER, peer)
}

func (a *Authority) renewWithoutCurrent(ctx context.Context, peer pki.Identity, bundle []*x509.Certificate, csrDER []byte) (Issued, error) {
	if len(bundle) > 1 {
		return Issued{}, ErrUntrustedLeaf
	}
	level, err := a.State.CommandLevel(ctx)
	if err != nil {
		return Issued{}, fmt.Errorf("read command level: %w", err)
	}
	if level >= cluster.HardeningCommandLevel {
		return Issued{}, ErrUntrustedLeaf
	}
	return a.issue(ctx, csrDER, peer)
}

func (a *Authority) verifyCurrentForRenew(ctx context.Context, peer pki.Identity, current *x509.Certificate, bundle []*x509.Certificate) (*x509.Certificate, error) {
	if id, err := pki.IdentityOf(current); err != nil || id != peer {
		return nil, ErrUntrustedLeaf
	}
	issuer := pki.IssuerOf(current, bundle)
	if issuer == nil {
		return nil, ErrUntrustedLeaf
	}
	if err := a.AcceptLeaf(ctx, current); err != nil {
		return nil, err
	}
	return issuer, nil
}

// checkRenewPolicy prevents forging an unrecorded leaf into a recorded one
// outside emergency rotation (audit #52), refuses repeated renewals of legacy
// fingerprint-less records, and caps premature active-CA renewals (audit #58).
func (a *Authority) checkRenewPolicy(ctx context.Context, peer pki.Identity, current, issuer, active *x509.Certificate) error {
	now := a.now()
	notDue := now.Before(pki.RenewAt(current)) && issuer.Equal(active)
	rec, getErr := a.State.GetIssuedCert(ctx, pki.SerialString(current))
	unrecorded := errors.Is(getErr, store.ErrNotFound)
	if getErr != nil && !unrecorded {
		return fmt.Errorf("read issued certificate: %w", getErr)
	}
	// A forged certificate that copies a recorded serial gets no real one.
	if getErr == nil {
		if err := matchRecord(rec, current); err != nil {
			return err
		}
	}
	// A record without a fingerprint does not prove the certificate either. It
	// is good for the renewal that replaces it, not for another one later.
	level, err := a.State.CommandLevel(ctx)
	if err != nil {
		return fmt.Errorf("read command level: %w", err)
	}
	unproven := !unrecorded && level >= cluster.HardeningCommandLevel && rec.CertFingerprint == ""
	if !unrecorded && !unproven && !notDue {
		return nil
	}
	return a.checkNodeIssuedCerts(ctx, renewCheck{
		nodeID:     peer.NodeID,
		nowMs:      now.UnixMilli(),
		issuerFP:   pki.Fingerprint(issuer),
		activeFP:   pki.Fingerprint(active),
		unrecorded: unrecorded,
		unproven:   unproven,
		notDue:     notDue,
	})
}

type renewCheck struct {
	nodeID     string
	nowMs      int64
	issuerFP   string
	activeFP   string
	unrecorded bool
	unproven   bool
	notDue     bool
}

func (a *Authority) checkNodeIssuedCerts(ctx context.Context, rc renewCheck) error {
	all, listErr := a.State.ListIssuedCerts(ctx)
	if listErr != nil {
		return fmt.Errorf("read issued certificates: %w", listErr)
	}
	activeCount := 0
	for _, c := range all {
		if c.NodeID != rc.nodeID || c.NotAfterMs <= rc.nowMs {
			continue
		}
		if err := checkIssuedCertForRenew(c, rc); err != nil {
			return err
		}
		if c.CAFingerprint == rc.activeFP {
			activeCount++
		}
	}
	if rc.notDue && activeCount >= maxActiveUnexpiredCertsPerNode {
		return ErrRenewalLimitExceeded
	}
	return nil
}

func checkIssuedCertForRenew(c store.IssuedCert, rc renewCheck) error {
	if rc.unrecorded && c.CAFingerprint == rc.issuerFP {
		return ErrUntrustedLeaf
	}
	if rc.unproven && c.CertFingerprint != "" && c.IssuedMs <= rc.nowMs-renewalRetryWindow.Milliseconds() {
		return ErrUntrustedLeaf
	}
	return nil
}

// Revoke adds a certificate to the revocation list (FA-PKI-04).
func (a *Authority) Revoke(ctx context.Context, cert *x509.Certificate) error {
	id, err := pki.IdentityOf(cert)
	if err != nil {
		return err
	}
	res, err := a.Cluster.Apply(ctx, cluster.NewRevokeCertificate(uuid.NewString(), pki.SerialString(cert), id.NodeID, cert.NotAfter.UnixMilli()))
	if err == nil {
		err = res.Err
	}
	if err != nil {
		return fmt.Errorf("revoke certificate: %w", err)
	}
	return nil
}

func pinned(bundle []*x509.Certificate, fingerprint string) bool {
	for _, c := range bundle {
		if pki.Fingerprint(c) == fingerprint {
			return true
		}
	}
	return false
}

// checkCSR checks a certificate request against the active CA.
func checkCSR(ca *x509.Certificate, der []byte) error {
	csr, err := x509.ParseCertificateRequest(der)
	if err != nil {
		return fmt.Errorf("invalid certificate request: %w", err)
	}
	if err := csr.CheckSignature(); err != nil {
		return fmt.Errorf("invalid certificate request: %w", err)
	}
	if err := pki.CheckLeafKey(ca, csr.PublicKey); err != nil {
		return fmt.Errorf("invalid certificate request: %w", err)
	}
	return nil
}
