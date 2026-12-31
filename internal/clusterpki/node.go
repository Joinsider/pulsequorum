// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package clusterpki

import (
	"context"
	"crypto"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/joinsider/pulsequorum/internal/pki"
	"github.com/joinsider/pulsequorum/internal/store"
)

// Revocations caches the revocation list for TLS handshakes (FA-PKI-04):
// revoked serials and removed nodes. Both lists are small.
type Revocations struct {
	list atomic.Pointer[revocationList]
}

type revocationList struct {
	serials map[string]struct{}
	nodes   map[string]time.Time
}

// Revoked reports whether a serial is revoked. Before the first load
// nothing is revoked.
func (r *Revocations) Revoked(serial string) bool {
	l := r.list.Load()
	if l == nil {
		return false
	}
	_, ok := l.serials[serial]
	return ok
}

// RevokedNode returns when a node was revoked (pki.Verifier.RevokedNode).
func (r *Revocations) RevokedNode(nodeID string) (time.Time, bool) {
	l := r.list.Load()
	if l == nil {
		return time.Time{}, false
	}
	at, ok := l.nodes[nodeID]
	return at, ok
}

// IsLeafRevoked reports whether leaf is revoked by serial or by node
// revocation (using the same backdate rule as pki.Verifier.Verify).
func (r *Revocations) IsLeafRevoked(leaf *x509.Certificate) bool {
	if r == nil || leaf == nil {
		return false
	}
	if r.Revoked(pki.SerialString(leaf)) {
		return true
	}
	id, err := pki.IdentityOf(leaf)
	if err != nil {
		return false
	}
	if at, ok := r.RevokedNode(id.NodeID); ok && !leaf.NotBefore.Add(pki.Backdate).After(at) {
		return true
	}
	return false
}

// Reload reads the lists from the state.
func (r *Revocations) Reload(ctx context.Context, state store.State) error {
	certs, err := state.ListRevokedCerts(ctx)
	if err != nil {
		return err
	}
	nodes, err := state.ListRevokedNodes(ctx)
	if err != nil {
		return err
	}
	l := &revocationList{serials: make(map[string]struct{}, len(certs)), nodes: make(map[string]time.Time, len(nodes))}
	for _, c := range certs {
		l.serials[c.Serial] = struct{}{}
	}
	for _, n := range nodes {
		l.nodes[n.NodeID] = time.UnixMilli(n.RevokedMs)
	}
	r.list.Store(l)
	return nil
}

// Run reloads the list every interval, so revocations replicated through
// Raft reach the handshakes of every node within that time.
func (r *Revocations) Run(ctx context.Context, state store.State, interval time.Duration, log *slog.Logger) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := r.Reload(ctx, state); err != nil && ctx.Err() == nil {
			log.Warn("reloading the certificate revocation list failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// File names in DATA_DIR/tls. The key never leaves this node (FA-PKI-01).
const (
	tlsDir  = "tls"
	keyFile = "node-key.pem"
	// nextKeyFile holds the key of a certificate that is being installed; see
	// writePair.
	nextKeyFile = "node-key.next.pem"
	certFile    = "node-cert.pem"
	bundleFile  = "ca-bundle.pem"
)

// NodeCert manages this node's key and certificate and serves them through
// Holder; a renewed certificate applies from the next handshake (FA-PKI-03).
type NodeCert struct {
	DataDir string
	NodeID  string
	Holder  pki.Holder
	// Now is the wall clock for renewal decisions; nil uses time.Now. Tests
	// set it to simulate clock skew between nodes (ADR 0020).
	Now func() time.Time

	// renewMu serializes renewals, so two triggers do not install a key and a
	// certificate of different requests.
	renewMu sync.Mutex

	// mu guards key, leaf, ca and bundle: handshakes read them while renewal
	// replaces them.
	mu     sync.RWMutex
	key    crypto.Signer
	leaf   *x509.Certificate
	ca     *x509.Certificate
	bundle []*x509.Certificate
}

// Load reads the stored key and certificate, if any. A certificate whose key
// does not match is an error, not a reason to silently start over.
func (n *NodeCert) Load() error {
	key, chain, err := loadPair(filepath.Join(n.DataDir, tlsDir))
	if err != nil || key == nil {
		return err
	}
	id, err := pki.IdentityOf(chain[0])
	if err != nil {
		return err
	}
	if id.NodeID != n.NodeID {
		return fmt.Errorf("node certificate belongs to node %s, not %s", id.NodeID, n.NodeID)
	}
	var bundle []*x509.Certificate
	if bundlePEM, err := os.ReadFile(filepath.Join(n.DataDir, tlsDir, bundleFile)); err == nil {
		b, berr := parseBundle(bundlePEM)
		if berr != nil {
			return berr
		}
		bundle = b
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read CA bundle: %w", err)
	}
	n.set(key, chain, bundle)
	return nil
}

// loadPairAttempts and loadPairWait bound the retries of loadPair. The files are
// inconsistent only between two renames.
const (
	loadPairAttempts = 5
	loadPairWait     = 20 * time.Millisecond
)

// loadPair reads the certificate and the key that belongs to it, or a nil key
// if there is none yet. An admin command may read while the node replaces the
// files, so a mismatch counts only if it persists.
func loadPair(dir string) (crypto.Signer, []*x509.Certificate, error) {
	for attempt := 1; ; attempt++ {
		key, chain, err := readPair(dir)
		if !errors.Is(err, errKeyMismatch) || attempt == loadPairAttempts {
			return key, chain, err
		}
		time.Sleep(loadPairWait)
	}
}

var errKeyMismatch = errors.New("node key does not match the node certificate")

// readPair reads the files in the opposite order of writePair: a key that is no
// longer in the next file when that is read has already taken its place. Only
// two installations during one call can still lead to a mismatch. Parsing comes
// last, because it takes much longer than reading.
func readPair(dir string) (crypto.Signer, []*x509.Certificate, error) {
	certPEM, certErr := os.ReadFile(filepath.Join(dir, certFile)) //nolint:gosec // G304: fixed name in DATA_DIR
	nextPEM, nextErr := readKeyFile(filepath.Join(dir, nextKeyFile))
	keyPEM, err := readKeyFile(filepath.Join(dir, keyFile))
	if err != nil {
		return nil, nil, err
	}
	key, err := parseKey(keyPEM)
	if err != nil {
		return nil, nil, err
	}
	if errors.Is(certErr, os.ErrNotExist) {
		return nil, nil, nil
	}
	if certErr != nil {
		return nil, nil, fmt.Errorf("read node certificate: %w", certErr)
	}
	chain, err := parseChain(certPEM)
	if err != nil {
		return nil, nil, err
	}
	if key != nil && pki.SamePublicKey(key.Public(), chain[0].PublicKey) {
		return key, chain, nil
	}
	// The node stopped, or is right now, between the certificate and its key.
	if nextErr != nil {
		return nil, nil, nextErr
	}
	next, err := parseKey(nextPEM)
	if err != nil {
		return nil, nil, err
	}
	if next != nil && pki.SamePublicKey(next.Public(), chain[0].PublicKey) {
		return next, chain, nil
	}
	return nil, nil, errKeyMismatch
}

// readKeyFile returns the content of a key file, or nil if it does not exist.
func readKeyFile(path string) ([]byte, error) {
	data, err := os.ReadFile(path) //nolint:gosec // G304: fixed names in DATA_DIR
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read node key: %w", err)
	}
	return data, nil
}

// writePair replaces key and certificate so that the key of the stored
// certificate is on disk at every moment: the new key is written next to the
// old one, then the certificate is replaced, then the key takes its place.
// Without that a crash in between would leave a node that cannot start.
func writePair(dir string, keyPEM, certPEM []byte) error {
	next := filepath.Join(dir, nextKeyFile)
	if err := finishInstall(dir); err != nil {
		return err
	}
	if err := writeAtomic(next, keyPEM, 0o600); err != nil {
		return err
	}
	if err := writeAtomic(filepath.Join(dir, certFile), certPEM, 0o644); err != nil {
		return err
	}
	if err := os.Rename(next, filepath.Join(dir, keyFile)); err != nil {
		return fmt.Errorf("replace node key: %w", err)
	}
	return nil
}

// finishInstall completes an interrupted writePair: if the certificate already
// belongs to the next key, that key must not be overwritten.
func finishInstall(dir string) error {
	next := filepath.Join(dir, nextKeyFile)
	keyPEM, err := readKeyFile(next)
	if err != nil {
		return nil // nothing usable is lost by overwriting it
	}
	key, err := parseKey(keyPEM)
	if err != nil || key == nil {
		return nil // nothing usable is lost by overwriting it
	}
	certPEM, err := os.ReadFile(filepath.Join(dir, certFile)) //nolint:gosec // G304: fixed name in DATA_DIR
	if err != nil {
		return nil // no certificate that needs the key
	}
	chain, err := parseChain(certPEM)
	if err != nil || !pki.SamePublicKey(key.Public(), chain[0].PublicKey) {
		return nil
	}
	if err := os.Rename(next, filepath.Join(dir, keyFile)); err != nil {
		return fmt.Errorf("replace node key: %w", err)
	}
	return nil
}

// Leaf returns the current certificate, or nil.
func (n *NodeCert) Leaf() *x509.Certificate {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.leaf
}

// CA returns the CA certificate the node certificate was issued by, or nil.
// It is the trust anchor of a joined node until the replicated state with
// the CA bundle has arrived.
func (n *NodeCert) CA() *x509.Certificate {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.ca
}

// Bundle returns the trusted CA bundle from ca-bundle.pem, falling back to the
// issuing CA if no bundle was stored yet (ADR 0034, ADR 0039).
func (n *NodeCert) Bundle() []*x509.Certificate {
	n.mu.RLock()
	defer n.mu.RUnlock()
	if len(n.bundle) > 0 {
		return slices.Clone(n.bundle)
	}
	if n.ca != nil {
		return []*x509.Certificate{n.ca}
	}
	return nil
}

// IssuerFingerprint returns the SHA-256 fingerprint of the issuing CA, or "".
func (n *NodeCert) IssuerFingerprint() string {
	ca := n.CA()
	if ca == nil {
		return ""
	}
	return pki.Fingerprint(ca)
}

// BundleFingerprints returns the sorted SHA-256 fingerprints of the trusted CA bundle.
func (n *NodeCert) BundleFingerprints() []string {
	bundle := n.Bundle()
	if len(bundle) == 0 {
		return nil
	}
	fps := make([]string, 0, len(bundle))
	for _, c := range bundle {
		fps = append(fps, pki.Fingerprint(c))
	}
	slices.Sort(fps)
	return slices.Compact(fps)
}

// NeedsRenewal reports whether there is no certificate or it reached its
// renewal time.
func (n *NodeCert) NeedsRenewal(now time.Time) bool {
	leaf := n.Leaf()
	return leaf == nil || !now.Before(pki.RenewAt(leaf))
}

// NewCSR creates a fresh key for the next certificate and returns its CSR;
// Install activates key and certificate together. alg is the algorithm of the
// CA that will sign it; the CA rejects any other key (ADR 0048, 2).
func (n *NodeCert) NewCSR(alg pki.Algorithm) (crypto.Signer, []byte, error) {
	key, err := pki.NewKey(alg)
	if err != nil {
		return nil, nil, err
	}
	csr, err := pki.NewCSR(key)
	if err != nil {
		return nil, nil, err
	}
	return key, csr, nil
}

// Install stores key and certificate (key file 0600, written atomically) and
// makes them the active certificate.
func (n *NodeCert) Install(key crypto.Signer, issued Issued) error {
	chain := make([]*x509.Certificate, 0, len(issued.ChainDER))
	for _, der := range issued.ChainDER {
		c, err := x509.ParseCertificate(der)
		if err != nil {
			return fmt.Errorf("issued certificate: %w", err)
		}
		chain = append(chain, c)
	}
	if len(chain) < 2 || !pki.SamePublicKey(key.Public(), chain[0].PublicKey) {
		return errors.New("issued certificate does not match the node key")
	}
	if prev := n.Leaf(); prev != nil {
		prevID, prevErr := pki.IdentityOf(prev)
		nextID, nextErr := pki.IdentityOf(chain[0])
		if prevErr == nil && (nextErr != nil || nextID != prevID) {
			return errors.New("issued certificate changed node identity")
		}
	}
	bundle, bundlePEM, err := parseIssuedBundle(issued.BundleDER)
	if err != nil {
		return err
	}
	if err := n.checkTrust(chain, bundle); err != nil {
		return err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return fmt.Errorf("marshal node key: %w", err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	clear(keyDER)
	var certPEM []byte
	for _, c := range chain {
		certPEM = append(certPEM, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})...)
	}
	dir := filepath.Join(n.DataDir, tlsDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	if err := writePair(dir, keyPEM, certPEM); err != nil {
		return err
	}
	if len(bundlePEM) > 0 {
		if err := writeAtomic(filepath.Join(dir, bundleFile), bundlePEM, 0o644); err != nil {
			return err
		}
	}
	n.set(key, chain, bundle)
	return nil
}

func parseIssuedBundle(ders [][]byte) (bundle []*x509.Certificate, bundlePEM []byte, err error) {
	for _, der := range ders {
		c, err := x509.ParseCertificate(der)
		if err != nil {
			return nil, nil, fmt.Errorf("issued CA bundle certificate: %w", err)
		}
		if !c.IsCA {
			return nil, nil, errors.New("issued CA bundle contains non-CA certificate")
		}
		bundle = append(bundle, c)
		bundlePEM = append(bundlePEM, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})...)
	}
	return bundle, bundlePEM, nil
}

// checkTrust checks a new certificate against the CAs it comes with and the
// ones this node trusts now (ADR 0049). The bundle may hold at most two CAs of
// the same cluster (active plus next/previous during a rotation), and a new
// certificate must be signed by a CA this node already trusts.
func (n *NodeCert) checkTrust(chain, bundle []*x509.Certificate) error {
	leaf, ca := chain[0], chain[1]
	if !ca.IsCA {
		return errors.New("issued certificate chain does not contain the CA")
	}
	if err := leaf.CheckSignatureFrom(ca); err != nil {
		return fmt.Errorf("issued certificate is not signed by its CA: %w", err)
	}
	if len(bundle) > 2 {
		return errors.New("issued CA bundle has more than 2 certificates")
	}
	if len(bundle) > 0 && !slices.ContainsFunc(bundle, ca.Equal) {
		return errors.New("issued CA bundle does not contain the CA of the certificate")
	}
	checkBundle := bundle
	if len(checkBundle) == 0 {
		checkBundle = []*x509.Certificate{ca}
	}
	if prev := n.Leaf(); prev != nil {
		if prevID, err := pki.IdentityOf(prev); err == nil {
			for _, c := range checkBundle {
				if pki.ClusterIDOfCA(c) != prevID.ClusterID {
					return errors.New("issued CA bundle contains a CA from another cluster")
				}
				if err := c.CheckSignature(c.SignatureAlgorithm, c.RawTBSCertificate, c.Signature); err != nil {
					return fmt.Errorf("issued CA bundle contains a CA without a valid self-signature: %w", err)
				}
			}
		}
	}
	trusted := n.Bundle()
	if len(trusted) == 0 {
		return nil
	}
	if !slices.ContainsFunc(trusted, ca.Equal) {
		return errors.New("issued certificate is not signed by a currently trusted CA; the node has to join again")
	}
	return nil
}

func (n *NodeCert) set(key crypto.Signer, chain, bundle []*x509.Certificate) {
	if len(bundle) == 0 {
		bundle = []*x509.Certificate{chain[1]}
	}
	n.mu.Lock()
	n.key, n.leaf, n.ca, n.bundle = key, chain[0], chain[1], bundle
	n.mu.Unlock()
	n.Holder.Set(pki.Leaf(chain[0], key, chain[1]))
}

func parseBundle(data []byte) ([]*x509.Certificate, error) {
	var bundle []*x509.Certificate
	for {
		var block *pem.Block
		block, data = pem.Decode(data)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			continue
		}
		c, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("ca bundle certificate: %w", err)
		}
		if !c.IsCA {
			return nil, errors.New("ca bundle contains non-CA certificate")
		}
		bundle = append(bundle, c)
	}
	if len(bundle) == 0 {
		return nil, errors.New("ca bundle: no certificates found")
	}
	return bundle, nil
}

func writeAtomic(path string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write %s: %w", path, err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

// parseKey parses the content of a key file; nil, a missing file, is no key.
func parseKey(data []byte) (crypto.Signer, error) {
	if data == nil {
		return nil, nil
	}
	block, _ := pem.Decode(data)
	if block == nil || block.Type != "PRIVATE KEY" {
		return nil, errors.New("node key: no PKCS#8 PEM block")
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("node key: %w", err)
	}
	key, ok := k.(crypto.Signer)
	if !ok {
		return nil, fmt.Errorf("node key: unsupported type %T", k)
	}
	if _, err := pki.AlgorithmOf(key.Public()); err != nil {
		return nil, fmt.Errorf("node key: %w", err)
	}
	return key, nil
}

func parseChain(data []byte) ([]*x509.Certificate, error) {
	var chain []*x509.Certificate
	for {
		var block *pem.Block
		block, data = pem.Decode(data)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			continue
		}
		c, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("node certificate: %w", err)
		}
		chain = append(chain, c)
	}
	if len(chain) < 2 {
		return nil, errors.New("node certificate: expected leaf and CA certificate")
	}
	return chain, nil
}

// IssueFunc obtains a certificate for a CSR: from the CA on the leader,
// through RenewCertificate on the leader for followers.
type IssueFunc func(ctx context.Context, csrDER []byte) (Issued, error)

// AlgorithmFunc returns the algorithm of the active CA, which the next node key
// has to use (ADR 0048, 2).
type AlgorithmFunc func(ctx context.Context) (pki.Algorithm, error)

// Renew loads the stored certificate if needed and, when there is none or it
// is due (FA-PKI-03), obtains a new one with a fresh key through issue. A nil
// issue only loads.
func (n *NodeCert) Renew(ctx context.Context, now time.Time, alg AlgorithmFunc, issue IssueFunc) error {
	n.renewMu.Lock()
	defer n.renewMu.Unlock()
	if n.Leaf() == nil {
		if err := n.Load(); err != nil {
			return err
		}
	}
	if !n.NeedsRenewal(now) || issue == nil {
		return nil
	}
	return n.reissue(ctx, alg, issue)
}

// Reissue obtains a new certificate although the current one is not due: the
// CA or the trust bundle changed (ADR 0039, 3).
func (n *NodeCert) Reissue(ctx context.Context, alg AlgorithmFunc, issue IssueFunc) error {
	n.renewMu.Lock()
	defer n.renewMu.Unlock()
	return n.reissue(ctx, alg, issue)
}

// StoreBundle keeps the trust bundle on disk in step with the replicated
// state. It is the trust anchor of this node before it can read the state
// (ADR 0039, 3). Without a certificate, or if nothing changed, it does nothing.
func (n *NodeCert) StoreBundle(bundle []*x509.Certificate) error {
	n.renewMu.Lock()
	defer n.renewMu.Unlock()
	if n.Leaf() == nil || len(bundle) == 0 {
		return nil
	}
	n.mu.RLock()
	same := slices.EqualFunc(n.bundle, bundle, (*x509.Certificate).Equal)
	n.mu.RUnlock()
	path := filepath.Join(n.DataDir, tlsDir, bundleFile)
	if same {
		if _, err := os.Stat(path); err == nil {
			return nil
		}
	}
	var out []byte
	for _, c := range bundle {
		out = append(out, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})...)
	}
	if err := writeAtomic(path, out, 0o644); err != nil {
		return err
	}
	n.mu.Lock()
	n.bundle = slices.Clone(bundle)
	n.mu.Unlock()
	return nil
}

func (n *NodeCert) reissue(ctx context.Context, alg AlgorithmFunc, issue IssueFunc) error {
	a, err := alg(ctx)
	if err != nil {
		return fmt.Errorf("algorithm of the cluster CA: %w", err)
	}
	key, csr, err := n.NewCSR(a)
	if err != nil {
		return err
	}
	issued, err := issue(ctx, csr)
	if err != nil {
		return err
	}
	return n.Install(key, issued)
}

// EnsureSelf gives the leader a valid certificate issued directly by the CA
// (bootstrap node, leader renewing its own); on followers it only loads.
func (n *NodeCert) EnsureSelf(ctx context.Context, a *Authority, isLeader bool, now time.Time) error {
	var issue IssueFunc
	if isLeader {
		issue = func(ctx context.Context, csr []byte) (Issued, error) { return a.IssueSelf(ctx, n.NodeID, csr) }
	}
	return n.Renew(ctx, now, a.Algorithm, issue)
}

func (n *NodeCert) now() time.Time {
	if n.Now != nil {
		return n.Now()
	}
	return time.Now()
}

// RunRenewal checks every interval whether the certificate is due and
// renews it through the issuer chosen at that moment (FA-PKI-03).
func (n *NodeCert) RunRenewal(ctx context.Context, alg AlgorithmFunc, issuer func() IssueFunc, interval time.Duration, log *slog.Logger) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if err := n.Renew(ctx, n.now(), alg, issuer()); err != nil && ctx.Err() == nil {
			log.Warn("renewing the node certificate failed", "err", err)
		}
	}
}
