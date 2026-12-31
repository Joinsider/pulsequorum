// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package sqlite

import (
	"context"
	"database/sql"
	"errors"

	"github.com/joinsider/pulsequorum/internal/store"
	"github.com/joinsider/pulsequorum/internal/store/sqlite/statedb"
)

// ListClusterCAs returns the cluster CAs, the active one first, then by creation.
func (s *StateStore) ListClusterCAs(ctx context.Context) ([]store.ClusterCA, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.q.ListClusterCAs(ctx)
	if err != nil {
		return nil, mapErr(err)
	}
	out := make([]store.ClusterCA, 0, len(rows))
	for _, r := range rows {
		out = append(out, clusterCAFromRow(r))
	}
	return out, nil
}

// GetJoinToken returns the join token with the ID.
func (s *StateStore) GetJoinToken(ctx context.Context, id string) (store.JoinToken, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return getJoinToken(ctx, s.q, id)
}

// ListJoinTokens returns all join tokens ordered by creation and ID.
func (s *StateStore) ListJoinTokens(ctx context.Context) ([]store.JoinToken, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.q.ListJoinTokens(ctx)
	if err != nil {
		return nil, mapErr(err)
	}
	out := make([]store.JoinToken, 0, len(rows))
	for _, r := range rows {
		out = append(out, store.JoinToken{
			ID: r.ID, SecretHash: r.SecretHash, Role: r.Role, TenantID: r.TenantID,
			ExpiresMs: r.ExpiresMs, CreatedMs: r.CreatedMs, UsedMs: r.UsedMs, UsedBy: r.UsedBy,
			CreatedByUserID: r.CreatedByUserID,
		})
	}
	return out, nil
}

// ListRevokedCerts returns the revoked certificates ordered by serial.
func (s *StateStore) ListRevokedCerts(ctx context.Context) ([]store.RevokedCert, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.q.ListRevokedCerts(ctx)
	if err != nil {
		return nil, mapErr(err)
	}
	out := make([]store.RevokedCert, 0, len(rows))
	for _, r := range rows {
		out = append(out, store.RevokedCert{
			Serial: r.Serial, NodeID: r.NodeID, RevokedMs: r.RevokedMs, NotAfterMs: r.NotAfterMs,
		})
	}
	return out, nil
}

// ListRevokedNodes returns the revoked nodes ordered by node ID.
func (s *StateStore) ListRevokedNodes(ctx context.Context) ([]store.RevokedNode, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.q.ListRevokedNodes(ctx)
	if err != nil {
		return nil, mapErr(err)
	}
	out := make([]store.RevokedNode, 0, len(rows))
	for _, r := range rows {
		out = append(out, store.RevokedNode{
			NodeID: r.NodeID, RevokedMs: r.RevokedMs, NotAfterMs: r.NotAfterMs, Role: r.Role,
		})
	}
	return out, nil
}

func (t *stateTx) ListClusterCAs(ctx context.Context) ([]store.ClusterCA, error) {
	rows, err := t.q.ListClusterCAs(ctx)
	if err != nil {
		return nil, mapErr(err)
	}
	out := make([]store.ClusterCA, 0, len(rows))
	for _, r := range rows {
		out = append(out, clusterCAFromRow(r))
	}
	return out, nil
}

func (t *stateTx) GetJoinToken(ctx context.Context, id string) (store.JoinToken, error) {
	return getJoinToken(ctx, t.q, id)
}

func (t *stateTx) PutClusterCA(ctx context.Context, ca store.ClusterCA) error {
	if ca.Fingerprint == "" || ca.ClusterID == "" || len(ca.CertDER) == 0 || ca.KeyEnc == "" {
		return errors.New("put cluster CA: fingerprint, cluster ID, certificate and encrypted key are required")
	}
	state := ca.State
	if state == "" {
		state = store.CAStateActive
	}
	return mapErr(t.q.InsertClusterCA(ctx, statedb.InsertClusterCAParams{
		Fingerprint: ca.Fingerprint, ClusterID: ca.ClusterID, CertDer: ca.CertDER,
		KeyEnc: ca.KeyEnc, CreatedMs: ca.CreatedMs,
		State: string(state), ActivatedMs: nullMs(ca.ActivatedMs),
		Emergency: boolToInt(ca.Emergency), Manual: boolToInt(ca.Manual),
	}))
}

// nullMs stores a zero time as NULL.
func nullMs(ms int64) sql.NullInt64 { return sql.NullInt64{Int64: ms, Valid: ms != 0} }

func (t *stateTx) SetClusterCAState(ctx context.Context, fingerprint string, state store.CAState, activatedMs int64) error {
	n, err := t.q.SetClusterCAState(ctx, statedb.SetClusterCAStateParams{
		State: string(state), ActivatedMs: nullMs(activatedMs), Fingerprint: fingerprint,
	})
	if err != nil {
		return mapErr(err)
	}
	if n == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (t *stateTx) DeleteClusterCA(ctx context.Context, fingerprint string) error {
	n, err := t.q.DeleteClusterCA(ctx, fingerprint)
	if err != nil {
		return mapErr(err)
	}
	if n == 0 {
		return store.ErrNotFound
	}
	return mapErr(t.q.DeleteIssuedCertsByCA(ctx, fingerprint))
}

func (t *stateTx) PutIssuedCert(ctx context.Context, c store.IssuedCert) error {
	if c.Serial == "" || c.NodeID == "" || c.CAFingerprint == "" {
		return errors.New("put issued certificate: serial, node ID and CA are required")
	}
	return mapErr(t.q.PutIssuedCert(ctx, statedb.PutIssuedCertParams{
		Serial: c.Serial, NodeID: c.NodeID, CaFingerprint: c.CAFingerprint,
		NotAfterMs: c.NotAfterMs, IssuedMs: c.IssuedMs, CertFingerprint: c.CertFingerprint,
	}))
}

func (t *stateTx) PruneIssuedCerts(ctx context.Context, beforeMs int64) error {
	return mapErr(t.q.PruneIssuedCerts(ctx, beforeMs))
}

func (t *stateTx) PruneIssuedCertsByCAExcept(ctx context.Context, caFingerprint string, keepSerials []string) error {
	if len(keepSerials) == 0 {
		return mapErr(t.q.DeleteIssuedCertsByCA(ctx, caFingerprint))
	}
	return mapErr(t.q.PruneIssuedCertsByCAExcept(ctx, statedb.PruneIssuedCertsByCAExceptParams{
		CaFingerprint: caFingerprint,
		KeepSerials:   keepSerials,
	}))
}

func (t *stateTx) MaxIssuedCertNotAfter(ctx context.Context, nodeID string) (int64, error) {
	n, err := t.q.MaxIssuedCertNotAfter(ctx, nodeID)
	if err != nil {
		return 0, mapErr(err)
	}
	return n, nil
}

func (t *stateTx) DeleteUnusedJoinTokens(ctx context.Context) error {
	return mapErr(t.q.DeleteUnusedJoinTokens(ctx))
}

func (t *stateTx) DeleteOpenJoinTokensByCreator(ctx context.Context, userID string) error {
	return mapErr(t.q.DeleteOpenJoinTokensByCreator(ctx, userID))
}

// GetIssuedCert returns the recorded certificate with the serial.
func (s *StateStore) GetIssuedCert(ctx context.Context, serial string) (store.IssuedCert, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	r, err := s.q.GetIssuedCert(ctx, serial)
	if err != nil {
		return store.IssuedCert{}, mapErr(err)
	}
	return issuedCertFromRow(r), nil
}

// ListIssuedCerts returns the recorded certificates ordered by issue time.
func (s *StateStore) ListIssuedCerts(ctx context.Context) ([]store.IssuedCert, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.q.ListIssuedCerts(ctx)
	if err != nil {
		return nil, mapErr(err)
	}
	out := make([]store.IssuedCert, 0, len(rows))
	for _, r := range rows {
		out = append(out, issuedCertFromRow(r))
	}
	return out, nil
}

func issuedCertFromRow(r statedb.IssuedCert) store.IssuedCert {
	return store.IssuedCert{
		Serial: r.Serial, NodeID: r.NodeID, CAFingerprint: r.CaFingerprint,
		NotAfterMs: r.NotAfterMs, IssuedMs: r.IssuedMs, CertFingerprint: r.CertFingerprint,
	}
}

func (t *stateTx) InsertJoinToken(ctx context.Context, jt store.JoinToken) error {
	if jt.ID == "" || jt.SecretHash == "" || jt.Role == "" {
		return errors.New("insert join token: ID, secret hash and role are required")
	}
	return mapErr(t.q.InsertJoinToken(ctx, statedb.InsertJoinTokenParams{
		ID: jt.ID, SecretHash: jt.SecretHash, Role: jt.Role, TenantID: jt.TenantID,
		ExpiresMs: jt.ExpiresMs, CreatedMs: jt.CreatedMs, CreatedByUserID: jt.CreatedByUserID,
	}))
}

func (t *stateTx) MarkJoinTokenUsed(ctx context.Context, id string, usedMs int64, usedBy string) error {
	n, err := t.q.MarkJoinTokenUsed(ctx, statedb.MarkJoinTokenUsedParams{UsedMs: sql.NullInt64{Int64: usedMs, Valid: true}, UsedBy: usedBy, ID: id})
	if err != nil {
		return mapErr(err)
	}
	if n > 0 {
		return nil
	}
	// Either the token is missing or it was used before (the first use is kept).
	if _, err := getJoinToken(ctx, t.q, id); err != nil {
		return err
	}
	return store.ErrConflict
}

func (t *stateTx) DeleteJoinToken(ctx context.Context, id string) error {
	n, err := t.q.DeleteJoinToken(ctx, id)
	if err != nil {
		return mapErr(err)
	}
	if n == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (t *stateTx) PruneJoinTokens(ctx context.Context, beforeMs int64) error {
	return mapErr(t.q.PruneJoinTokens(ctx, beforeMs))
}

func (t *stateTx) PutRevokedCert(ctx context.Context, c store.RevokedCert) error {
	if c.Serial == "" || c.NodeID == "" {
		return errors.New("put revoked certificate: serial and node ID are required")
	}
	return mapErr(t.q.PutRevokedCert(ctx, statedb.PutRevokedCertParams{
		Serial: c.Serial, NodeID: c.NodeID, RevokedMs: c.RevokedMs, NotAfterMs: c.NotAfterMs,
	}))
}

func (t *stateTx) PruneRevokedCerts(ctx context.Context, beforeMs int64) error {
	return mapErr(t.q.PruneRevokedCerts(ctx, beforeMs))
}

// GetRevokedNode returns a revocation entry or store.ErrNotFound. Inside a
// transaction the revocation list can be read this way (ADR 0017).
func (t *stateTx) GetRevokedNode(ctx context.Context, nodeID string) (store.RevokedNode, error) {
	r, err := t.q.GetRevokedNode(ctx, nodeID)
	if err != nil {
		return store.RevokedNode{}, mapErr(err)
	}
	return store.RevokedNode{
		NodeID: r.NodeID, RevokedMs: r.RevokedMs, NotAfterMs: r.NotAfterMs, Role: r.Role,
	}, nil
}

func (t *stateTx) PutRevokedNode(ctx context.Context, n store.RevokedNode) error {
	if n.NodeID == "" {
		return errors.New("put revoked node: node ID is required")
	}
	return mapErr(t.q.PutRevokedNode(ctx, statedb.PutRevokedNodeParams{
		NodeID: n.NodeID, RevokedMs: n.RevokedMs, NotAfterMs: n.NotAfterMs, Role: n.Role,
	}))
}

func (t *stateTx) PruneRevokedNodes(ctx context.Context, beforeMs int64) error {
	return mapErr(t.q.PruneRevokedNodes(ctx, beforeMs))
}

func getJoinToken(ctx context.Context, q *statedb.Queries, id string) (store.JoinToken, error) {
	r, err := q.GetJoinToken(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return store.JoinToken{}, store.ErrNotFound
	}
	if err != nil {
		return store.JoinToken{}, mapErr(err)
	}
	return store.JoinToken{
		ID: r.ID, SecretHash: r.SecretHash, Role: r.Role, TenantID: r.TenantID,
		ExpiresMs: r.ExpiresMs, CreatedMs: r.CreatedMs, UsedMs: r.UsedMs, UsedBy: r.UsedBy,
		CreatedByUserID: r.CreatedByUserID,
	}, nil
}

func clusterCAFromRow(r statedb.ClusterCa) store.ClusterCA {
	return store.ClusterCA{
		Fingerprint: r.Fingerprint, ClusterID: r.ClusterID, CertDER: r.CertDer,
		KeyEnc: r.KeyEnc, CreatedMs: r.CreatedMs, State: store.CAState(r.State),
		ActivatedMs: r.ActivatedMs.Int64, Emergency: r.Emergency != 0, Manual: r.Manual != 0,
	}
}
