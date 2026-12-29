// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package cluster

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/secrets"
	"github.com/joinsider/pulsequorum/internal/store"
)

// DefaultKeyRotation is the automatic data key rotation period (ADR 0011).
const DefaultKeyRotation = 365 * 24 * time.Hour

const bootstrapSecretKeyRequestID = "bootstrap:secret-key"

// EnsureSecretKey creates the first data key if none is active. Only the
// leader proposes it; followers receive it through Raft.
func EnsureSecretKey(ctx context.Context, n Coordinator, state store.State, kek *secrets.KEK) error {
	if err := n.WaitLeader(ctx); err != nil {
		return err
	}
	if _, ok, err := activeKey(ctx, state); err != nil || ok {
		return err
	}
	if !n.IsLeader() {
		return nil
	}
	return RotateSecretKey(ctx, n, kek, bootstrapSecretKeyRequestID)
}

// RotateSecretKey generates a new data key on the leader, wraps it with the
// master key and stores it through Raft. It becomes the active key; older keys
// stay available for decryption.
func RotateSecretKey(ctx context.Context, n Coordinator, kek *secrets.KEK, requestID string) error {
	keyID, err := uuid.NewV7()
	if err != nil {
		return fmt.Errorf("data key ID: %w", err)
	}
	dek, err := secrets.NewDEK()
	if err != nil {
		return err
	}
	wrapped, err := kek.Wrap(keyID.String(), dek)
	if err != nil {
		return err
	}
	cmd, err := NewPutSecretKey(requestID, keyID.String(), SecretKeyDocument{WrappedDEK: wrapped, KEKFingerprint: kek.Fingerprint})
	if err != nil {
		return err
	}
	if _, err := n.Apply(ctx, cmd); err != nil {
		return fmt.Errorf("store data key: %w", err)
	}
	return nil
}

// RunKeyRotation rotates the data key on the leader once the active key is
// older than maxAge. It checks every interval until ctx ends.
func RunKeyRotation(ctx context.Context, n *Node, state store.State, kek *secrets.KEK, maxAge, interval time.Duration, log *slog.Logger) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if !n.IsLeader() {
			continue
		}
		key, ok, err := activeKey(ctx, state)
		if err != nil || !ok || n.now().Sub(time.UnixMilli(key.CreatedMs)) < maxAge {
			continue
		}
		if err := RotateSecretKey(ctx, n, kek, "rotate:"+key.KeyID); err != nil {
			log.Warn("data key rotation failed", "err", err)
			continue
		}
		log.Info("rotated data key", "previous_key", key.KeyID)
	}
}

func activeKey(ctx context.Context, state store.State) (store.SecretKey, bool, error) {
	keys, err := state.ListSecretKeys(ctx)
	if err != nil {
		return store.SecretKey{}, false, err
	}
	for i := len(keys) - 1; i >= 0; i-- {
		if keys[i].RetiredMs == 0 {
			return keys[i], true, nil
		}
	}
	return store.SecretKey{}, false, nil
}

// NewRotateSecretKeys builds the atomic KEK-rewrap command (ADR 0049, Level 17).
func NewRotateSecretKeys(requestID string, keys []*pb.RotateSecretKeys_Entry) *pb.Command {
	return stamp(&pb.Command{
		RequestId: requestID,
		Actor:     &pb.Actor{Kind: pb.Actor_KIND_SYSTEM, Id: "cli"},
		Payload:   &pb.Command_RotateSecretKeys{RotateSecretKeys: &pb.RotateSecretKeys{Keys: keys}},
	})
}

func applyRotateSecretKeys(ctx context.Context, tx store.StateTx, cmd *pb.Command, r *pb.RotateSecretKeys) (json.RawMessage, error) {
	if err := requireCommandLevel(ctx, tx, "rotating master keys", HardeningCommandLevel); err != nil {
		return nil, err
	}
	if cmd.GetActor().GetKind() != pb.Actor_KIND_SYSTEM {
		return nil, invalid("rotating master keys is only allowed for the system")
	}
	entries := r.GetKeys()
	if len(entries) == 0 {
		return nil, invalid("rotate secret keys requires at least one key")
	}
	existing, err := tx.ListSecretKeys(ctx)
	if err != nil {
		return nil, storeError(err)
	}
	existingByID := make(map[string]store.SecretKey, len(existing))
	for _, k := range existing {
		existingByID[k.KeyID] = k
	}
	if len(entries) != len(existingByID) {
		return nil, &CommandError{Code: CodeConflict, Message: "rotate secret keys must include every stored data key"}
	}
	seen := make(map[string]bool, len(entries))
	targetFP := entries[0].GetKekFingerprint()
	if targetFP == "" {
		return nil, invalid("rotate secret keys requires a non-empty KEK fingerprint")
	}
	for _, e := range entries {
		if e.GetKeyId() == "" || len(e.GetWrappedDek()) == 0 || e.GetKekFingerprint() != targetFP {
			return nil, invalid("rotate secret keys entry is invalid or has mismatched KEK fingerprint")
		}
		if _, ok := existingByID[e.GetKeyId()]; !ok || seen[e.GetKeyId()] {
			return nil, &CommandError{Code: CodeConflict, Message: "rotate secret keys does not match stored data keys"}
		}
		seen[e.GetKeyId()] = true
	}
	for _, e := range entries {
		cur := existingByID[e.GetKeyId()]
		retiredMs := e.GetRetiredMs()
		if cur.RetiredMs != 0 && retiredMs == 0 {
			retiredMs = cur.RetiredMs
		}
		if err := tx.PutSecretKey(ctx, store.SecretKey{
			KeyID: e.GetKeyId(), WrappedDEK: e.GetWrappedDek(), KEKFingerprint: e.GetKekFingerprint(),
			CreatedMs: cur.CreatedMs, RetiredMs: retiredMs,
		}); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil, &CommandError{Code: CodeConflict, Message: "data key missing"}
			}
			return nil, storeError(err)
		}
	}
	return json.Marshal(PutResult{ID: targetFP})
}
