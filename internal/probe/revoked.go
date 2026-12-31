// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package probe

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sync"
	"time"

	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"

	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/pki"
)

const (
	revokedFileName = "revoked-voters.json"
	// maxRevokedVoters and maxRevokedCerts bound the persisted lists without
	// evicting existing live revocations (ADR 0049, X-28deef2a8e).
	maxRevokedVoters   = 4096
	maxRevokedCerts    = 4096
	maxNodeIDBytes     = 128
	maxSerialBytes     = 40
	revokedExpiryGrace = 24 * time.Hour
)

type revokedFile struct {
	// Revoked maps node IDs to the time of the revocation in Unix milliseconds.
	Revoked map[string]int64 `json:"revoked"`
	// NodeNotAfter maps node IDs to their latest certificate expiry in Unix ms.
	NodeNotAfter map[string]int64 `json:"node_not_after,omitempty"`
	// Certs maps revoked certificate serials to their expiry in Unix ms.
	Certs map[string]int64 `json:"revoked_certs,omitempty"`
}

// RevokedVoters remembers removed voters and revoked certificate serials in
// DATA_DIR/probe/revoked-voters.json (ADR 0049). A probe has no replicated
// state: without the list, a removed voter that still holds its certificate
// could serve it. Existing non-expired entries are never evicted when the list
// reaches its cap. A voter that joined again has a certificate from after its
// revocation and is accepted. The zero value keeps the list in memory only.
type RevokedVoters struct {
	path string

	mu           sync.RWMutex
	nodes        map[string]int64
	nodeNotAfter map[string]int64
	certs        map[string]int64
}

// NewRevokedVoters loads the list from dataDir. A file that cannot be read is an
// error: starting without it would trust the removed voters again.
func NewRevokedVoters(dataDir string) (*RevokedVoters, error) {
	r := &RevokedVoters{path: filepath.Join(dataDir, "probe", revokedFileName)}
	data, err := os.ReadFile(r.path)
	if errors.Is(err, os.ErrNotExist) {
		return r, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", r.path, err)
	}
	var f revokedFile
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("parse %s: %w", r.path, err)
	}
	r.nodes = f.Revoked
	r.nodeNotAfter = f.NodeNotAfter
	r.certs = f.Certs
	return r, nil
}

// Add merges removed voters sent by a voter. Expired entries (past NotAfter +
// grace) are pruned, and existing entries are never evicted once the cap is
// reached. Times in the future count as now: a certificate issued later must
// stay valid.
func (r *RevokedVoters) Add(list []*pb.RevokedVoter, now time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	next := cloneOrEmpty(r.nodes)
	nextNotAfter := cloneOrEmpty(r.nodeNotAfter)
	nowMs := now.UnixMilli()
	cutoff := nowMs - revokedExpiryGrace.Milliseconds()
	pruneExpiredVoters(next, nextNotAfter, cutoff)
	mergeRevokedVoters(next, nextNotAfter, list, nowMs, cutoff)
	if maps.Equal(next, r.nodes) && maps.Equal(nextNotAfter, r.nodeNotAfter) {
		return nil
	}
	// The list applies even if it cannot be stored.
	r.nodes = next
	r.nodeNotAfter = nextNotAfter
	return r.persistLocked()
}

// AddCerts merges revoked certificate serials sent by a voter. Expired entries
// are pruned and existing entries are never evicted once the cap is reached.
func (r *RevokedVoters) AddCerts(list []*pb.RevokedCert, now time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	nextCerts := cloneOrEmpty(r.certs)
	cutoff := now.UnixMilli() - revokedExpiryGrace.Milliseconds()
	pruneExpiredEntries(nextCerts, cutoff)
	mergeRevokedCerts(nextCerts, list, cutoff)
	if maps.Equal(nextCerts, r.certs) {
		return nil
	}
	r.certs = nextCerts
	return r.persistLocked()
}

func cloneOrEmpty(src map[string]int64) map[string]int64 {
	if src == nil {
		return map[string]int64{}
	}
	return maps.Clone(src)
}

func pruneExpiredVoters(nodes, notAfter map[string]int64, cutoff int64) {
	for id, na := range notAfter {
		if na > 0 && na <= cutoff {
			delete(nodes, id)
			delete(notAfter, id)
		}
	}
}

func pruneExpiredEntries(entries map[string]int64, cutoff int64) {
	for k, na := range entries {
		if na > 0 && na <= cutoff {
			delete(entries, k)
		}
	}
}

func mergeRevokedVoters(next, nextNotAfter map[string]int64, list []*pb.RevokedVoter, nowMs, cutoff int64) {
	for _, v := range list {
		id, at, na := v.GetNodeId(), min(v.GetRevokedMs(), nowMs), v.GetNotAfterMs()
		if id == "" || len(id) > maxNodeIDBytes || at <= 0 || (na > 0 && na <= cutoff) {
			continue
		}
		if _, exists := next[id]; !exists && len(next) >= maxRevokedVoters {
			continue
		}
		if at > next[id] {
			next[id] = at
		}
		if na > nextNotAfter[id] {
			nextNotAfter[id] = na
		}
	}
}

func mergeRevokedCerts(nextCerts map[string]int64, list []*pb.RevokedCert, cutoff int64) {
	for _, v := range list {
		serial, na := v.GetSerial(), v.GetNotAfterMs()
		if serial == "" || len(serial) > maxSerialBytes || (na > 0 && na <= cutoff) {
			continue
		}
		cur, exists := nextCerts[serial]
		if !exists && len(nextCerts) >= maxRevokedCerts {
			continue
		}
		if !exists || na > cur {
			nextCerts[serial] = na
		}
	}
}

func (r *RevokedVoters) persistLocked() error {
	if r.path == "" {
		return nil
	}
	return writeJSONFile(r.path, revokedFile{
		Revoked:      r.nodes,
		NodeNotAfter: r.nodeNotAfter,
		Certs:        r.certs,
	})
}

// RevokedNode returns when a voter was removed (pki.Verifier.RevokedNode).
func (r *RevokedVoters) RevokedNode(nodeID string) (time.Time, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	at, ok := r.nodes[nodeID]
	return time.UnixMilli(at), ok
}

// RevokedSerial reports whether a certificate serial is revoked.
func (r *RevokedVoters) RevokedSerial(serial string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.certs[serial]
	return ok
}

// leafRevoked reports whether the voter certificate of an open session was revoked.
func (r *RevokedVoters) leafRevoked(leaf *x509.Certificate) bool {
	if leaf == nil {
		return false
	}
	if r.RevokedSerial(pki.SerialString(leaf)) {
		return true
	}
	id, err := pki.IdentityOf(leaf)
	if err != nil {
		return false
	}
	at, ok := r.RevokedNode(id.NodeID)
	return ok && !leaf.NotBefore.Add(pki.Backdate).After(at)
}

// peerLeaf returns the certificate of the server of a gRPC stream, or nil.
func peerLeaf(ctx context.Context) *x509.Certificate {
	p, ok := peer.FromContext(ctx)
	if !ok {
		return nil
	}
	info, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok || len(info.State.PeerCertificates) == 0 {
		return nil
	}
	return info.State.PeerCertificates[0]
}
