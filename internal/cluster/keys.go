// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package cluster

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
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
	return RotateSecretKey(ctx, n, state, kek, bootstrapSecretKeyRequestID)
}

// RotateSecretKey generates a new data key on the leader, wraps it with the
// master key and stores it through Raft. It becomes the active key; older keys
// stay available for decryption.
func RotateSecretKey(ctx context.Context, n Coordinator, state store.State, kek *secrets.KEK, requestID string) error {
	keys, err := state.ListSecretKeys(ctx)
	if err != nil {
		return err
	}
	cmd, _, err := NewSecretKey(requestID, kek, keys)
	if err != nil {
		return err
	}
	if _, err := n.Apply(ctx, cmd); err != nil {
		return fmt.Errorf("store data key: %w", err)
	}
	return nil
}

// NewSecretKey generates a data key and returns the command that stores it,
// with its ID. It is wrapped with the master key the stored keys use.
func NewSecretKey(requestID string, kek *secrets.KEK, stored []store.SecretKey) (*pb.Command, string, error) {
	used, err := kek.InUse(stored)
	if err != nil {
		return nil, "", err
	}
	id, err := uuid.NewV7()
	if err != nil {
		return nil, "", fmt.Errorf("data key ID: %w", err)
	}
	dek, err := secrets.NewDEK()
	if err != nil {
		return nil, "", err
	}
	defer clear(dek)
	wrapped, err := used.Wrap(id.String(), dek)
	if err != nil {
		return nil, "", err
	}
	cmd, err := NewPutSecretKey(requestID, id.String(), SecretKeyDocument{WrappedDEK: wrapped, KEKFingerprint: used.Fingerprint})
	return cmd, id.String(), err
}

// RewrapSecretKeys wraps every stored data key with kek for
// NewRotateSecretKeys. kek must also have the master key they use now.
func RewrapSecretKeys(kek *secrets.KEK, stored []store.SecretKey) ([]*pb.RotateSecretKeys_Entry, error) {
	out := make([]*pb.RotateSecretKeys_Entry, 0, len(stored))
	for _, k := range stored {
		dek, err := kek.UnwrapStored(k)
		if err != nil {
			return nil, err
		}
		wrapped, err := kek.Wrap(k.KeyID, dek)
		clear(dek)
		if err != nil {
			return nil, fmt.Errorf("wrap data key %s: %w", k.KeyID, err)
		}
		out = append(out, &pb.RotateSecretKeys_Entry{
			KeyId: k.KeyID, WrappedDek: wrapped, KekFingerprint: kek.Fingerprint, RetiredMs: k.RetiredMs,
		})
	}
	return out, nil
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
		if err := RotateSecretKey(ctx, n, state, kek, "rotate:"+key.KeyID); err != nil {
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
	existingByID, err := loadSecretKeysByID(ctx, tx)
	if err != nil {
		return nil, err
	}
	targetFP, err := validateRotateSecretKeysEntries(entries, existingByID)
	if err != nil {
		return nil, err
	}
	if err := writeRotatedSecretKeys(ctx, tx, entries, existingByID); err != nil {
		return nil, err
	}
	return json.Marshal(PutResult{ID: targetFP})
}

func loadSecretKeysByID(ctx context.Context, tx store.StateTx) (map[string]store.SecretKey, error) {
	existing, err := tx.ListSecretKeys(ctx)
	if err != nil {
		return nil, storeError(err)
	}
	existingByID := make(map[string]store.SecretKey, len(existing))
	for _, k := range existing {
		existingByID[k.KeyID] = k
	}
	return existingByID, nil
}

func validateRotateSecretKeysEntries(entries []*pb.RotateSecretKeys_Entry, existingByID map[string]store.SecretKey) (string, error) {
	if len(entries) != len(existingByID) {
		return "", &CommandError{Code: CodeConflict, Message: "rotate secret keys must include every stored data key"}
	}
	targetFP := entries[0].GetKekFingerprint()
	if targetFP == "" {
		return "", invalid("rotate secret keys requires a non-empty KEK fingerprint")
	}
	seen := make(map[string]bool, len(entries))
	hasActive := false
	for _, e := range entries {
		if e.GetKeyId() == "" || len(e.GetWrappedDek()) == 0 || e.GetKekFingerprint() != targetFP {
			return "", invalid("rotate secret keys entry is invalid or has mismatched KEK fingerprint")
		}
		cur, ok := existingByID[e.GetKeyId()]
		if !ok || seen[e.GetKeyId()] {
			return "", &CommandError{Code: CodeConflict, Message: "rotate secret keys does not match stored data keys"}
		}
		seen[e.GetKeyId()] = true
		if e.GetRetiredMs() == 0 && cur.RetiredMs == 0 {
			hasActive = true
		}
	}
	if !hasActive {
		return "", invalid("rotate secret keys must leave one data key active")
	}
	return targetFP, nil
}

func writeRotatedSecretKeys(ctx context.Context, tx store.StateTx, entries []*pb.RotateSecretKeys_Entry, existingByID map[string]store.SecretKey) error {
	for _, e := range entries {
		cur := existingByID[e.GetKeyId()]
		retiredMs := e.GetRetiredMs()
		if cur.RetiredMs != 0 && retiredMs == 0 {
			retiredMs = cur.RetiredMs
		}
		err := tx.PutSecretKey(ctx, store.SecretKey{
			KeyID: e.GetKeyId(), WrappedDEK: e.GetWrappedDek(), KEKFingerprint: e.GetKekFingerprint(),
			CreatedMs: cur.CreatedMs, RetiredMs: retiredMs,
		})
		if errors.Is(err, store.ErrNotFound) {
			return &CommandError{Code: CodeConflict, Message: "data key missing"}
		}
		if err != nil {
			return storeError(err)
		}
	}
	return nil
}

// checkMasterKey rejects a data key wrapped with another master key than the
// stored ones. Such a key comes from a node that has not seen a master key
// rotation yet, and the other voters could not read it (ADR 0049).
func checkMasterKey(ctx context.Context, tx store.StateTx, fingerprint string) error {
	level, err := currentCommandLevel(ctx, tx)
	if err != nil || level < HardeningCommandLevel {
		return err
	}
	keys, err := tx.ListSecretKeys(ctx)
	if err != nil {
		return storeError(err)
	}
	for _, k := range keys {
		if k.KEKFingerprint != fingerprint {
			return &CommandError{Code: CodeConflict, Message: "the data key is wrapped with another master key than the stored ones"}
		}
	}
	return nil
}

// ReencryptTarget is an object with encrypted values.
type ReencryptTarget struct {
	Kind     pb.ReencryptSecrets_Kind
	TenantID string // empty for signing keys
	ID       string
}

// NewReencryptSecrets builds the command that replaces encrypted values of one
// object by the same values under a newer data key. values maps the stored
// ciphertexts to the new ones.
func NewReencryptSecrets(requestID string, t ReencryptTarget, values map[string]string) *pb.Command {
	return stamp(&pb.Command{
		RequestId: requestID,
		TenantId:  t.TenantID,
		Actor:     &pb.Actor{Kind: pb.Actor_KIND_SYSTEM, Id: "cli"},
		Payload:   &pb.Command_ReencryptSecrets{ReencryptSecrets: &pb.ReencryptSecrets{Kind: t.Kind, Id: t.ID, Values: values}},
	})
}

// applyReencryptSecrets replaces ciphertexts only where the object still holds
// the old ones, so an edit made in the meantime is never undone.
func applyReencryptSecrets(ctx context.Context, tx store.StateTx, cmd *pb.Command, r *pb.ReencryptSecrets) (json.RawMessage, error) {
	if err := requireCommandLevel(ctx, tx, "re-encrypting secrets", HardeningCommandLevel); err != nil {
		return nil, err
	}
	if cmd.GetActor().GetKind() != pb.Actor_KIND_SYSTEM {
		return nil, invalid("re-encrypting secrets is only allowed for the system")
	}
	if r.GetId() == "" || len(r.GetValues()) == 0 {
		return nil, invalid("re-encrypting secrets needs an object and its values")
	}
	keys, err := tx.ListSecretKeys(ctx)
	if err != nil {
		return nil, storeError(err)
	}
	usable := map[string]bool{}
	for _, k := range keys {
		usable[k.KeyID] = k.RetiredMs == 0
	}
	for _, v := range r.GetValues() {
		if id, ok := secrets.KeyID(v); !ok || !usable[id] {
			return nil, invalid("a new value is not encrypted with an active data key")
		}
	}
	replaced := 0
	swap := func(v string) string {
		if n, ok := r.GetValues()[v]; ok {
			replaced++
			return n
		}
		return v
	}
	if err := reencryptObject(ctx, tx, cmd.GetTenantId(), r, swap); err != nil {
		return nil, storeError(err)
	}
	if replaced != len(r.GetValues()) {
		return nil, &CommandError{Code: CodeConflict, Message: "the secrets changed in the meantime"}
	}
	return json.Marshal(PutResult{ID: r.GetId()})
}

func reencryptObject(ctx context.Context, tx store.StateTx, tenantID string, r *pb.ReencryptSecrets, swap func(string) string) error {
	swapAll := func(m map[string]string) {
		for k, v := range m {
			m[k] = swap(v)
		}
	}
	switch r.GetKind() {
	case pb.ReencryptSecrets_KIND_MONITOR:
		m, err := tx.GetMonitor(ctx, tenantID, r.GetId())
		if err != nil {
			return err
		}
		swapAll(m.Secrets)
		return tx.PutMonitor(ctx, m, m.Revision)
	case pb.ReencryptSecrets_KIND_CHANNEL:
		c, err := tx.GetChannel(ctx, tenantID, r.GetId())
		if err != nil {
			return err
		}
		c.URLEnc = swap(c.URLEnc)
		swapAll(c.WebhookHeaders)
		swapAll(c.WebhookTemplateSecrets)
		return tx.PutChannel(ctx, c, c.Revision)
	case pb.ReencryptSecrets_KIND_SIGNING_KEY:
		keys, err := tx.ListSigningKeys(ctx)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(keys, func(k store.SigningKey) bool { return k.KID == r.GetId() })
		if i < 0 {
			return store.ErrNotFound
		}
		keys[i].PrivateKeyEnc = swap(keys[i].PrivateKeyEnc)
		return tx.PutSigningKey(ctx, keys[i])
	default:
		return invalid("unknown kind of secret")
	}
}
