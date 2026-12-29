// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package probe

import (
	"cmp"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"

	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/pki"
)

const (
	revokedFileName = "revoked-voters.json"
	// maxRevokedVoters bounds the list; the oldest entries are dropped first.
	maxRevokedVoters = 256
	maxNodeIDBytes   = 128
)

type revokedFile struct {
	// Revoked maps node IDs to the time of the revocation in Unix milliseconds.
	Revoked map[string]int64 `json:"revoked"`
}

// RevokedVoters remembers which voters were removed from the cluster, in
// DATA_DIR/probe/revoked-voters.json (ADR 0049). A probe has no replicated
// state: without the list, a removed voter that still holds its certificate
// could serve it. Entries are only added. A voter that joined again has a
// certificate from after its revocation and is accepted. The zero value keeps
// the list in memory only.
type RevokedVoters struct {
	path string

	mu    sync.RWMutex
	nodes map[string]int64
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
	return r, nil
}

// Add merges the list a voter sent. Times in the future count as now: a
// certificate issued later must stay valid.
func (r *RevokedVoters) Add(list []*pb.RevokedVoter, now time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	next := maps.Clone(r.nodes)
	if next == nil {
		next = map[string]int64{}
	}
	for _, v := range list {
		id, at := v.GetNodeId(), min(v.GetRevokedMs(), now.UnixMilli())
		if id == "" || len(id) > maxNodeIDBytes || at <= next[id] {
			continue
		}
		next[id] = at
	}
	if len(next) > maxRevokedVoters {
		ids := slices.SortedFunc(maps.Keys(next), func(a, b string) int {
			return cmp.Or(cmp.Compare(next[b], next[a]), cmp.Compare(a, b))
		})
		for _, id := range ids[maxRevokedVoters:] {
			delete(next, id)
		}
	}
	if maps.Equal(next, r.nodes) {
		return nil
	}
	// The list applies even if it cannot be stored.
	r.nodes = next
	if r.path == "" {
		return nil
	}
	return writeJSONFile(r.path, revokedFile{Revoked: next})
}

// RevokedNode returns when a voter was removed (pki.Verifier.RevokedNode).
func (r *RevokedVoters) RevokedNode(nodeID string) (time.Time, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	at, ok := r.nodes[nodeID]
	return time.UnixMilli(at), ok
}

// leafRevoked reports whether the voter of an open session was removed.
func (r *RevokedVoters) leafRevoked(leaf *x509.Certificate) bool {
	if leaf == nil {
		return false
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
