// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package cluster

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"strings"

	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/secrets"
	"github.com/joinsider/pulsequorum/internal/store"
)

// Local authentication in the replicated state (ADR 0008). The FSM never sees
// a plaintext password, refresh token or private key: it stores Argon2id
// hashes, token hashes and encrypted keys only, and rejects anything else.

// UserDocument is the JSON document of a local user inside PutEntity.
type UserDocument struct {
	Username     string `json:"username"`
	DisplayName  string `json:"displayName,omitempty"`
	PasswordHash string `json:"passwordHash"`
	Role         string `json:"role"`
	Disabled     bool   `json:"disabled,omitempty"`
	// Setup creates the first user; it is rejected once any user exists.
	Setup bool `json:"setup,omitempty"`
}

// SigningKeyDocument is an access token signing key (FA-AUTH-02).
type SigningKeyDocument struct {
	Alg           string `json:"alg"`
	PublicKey     []byte `json:"publicKey"`
	PrivateKeyEnc string `json:"privateKeyEnc"`
	RetiredMs     int64  `json:"retiredMs,omitempty"`
}

// Access token signing algorithms of a SigningKeyDocument (ADR 0050).
const (
	SigningAlgEdDSA = "EdDSA" // PublicKey is the Ed25519 public key
	SigningAlgHS256 = "HS256" // PublicKey is empty
)

// Session command results.
const (
	SessionRotated = "rotated"
	SessionReused  = "reused"
	SessionRevoked = "revoked"
	SessionExpired = "expired"
)

// SessionResult is the result of RotateSession. Only SessionRotated means the
// new token is valid.
type SessionResult struct {
	Status   string `json:"status"`
	UserID   string `json:"userId,omitempty"`
	TenantID string `json:"tenantId,omitempty"`
}

const tenantAdmin = "tenant-admin"

var validRoles = []string{platformAdmin, tenantAdmin, "tenant-editor", "tenant-viewer"}

// NewPutUser builds a command that creates (expectedRevision 0) or replaces a user.
func NewPutUser(requestID, tenantID, userID string, doc UserDocument, expectedRevision uint64) (*pb.Command, error) {
	return newPut(requestID, tenantID, pb.EntityKind_ENTITY_KIND_USER, userID, doc, expectedRevision)
}

// NewDeleteUser builds a command that deletes a user and its sessions.
func NewDeleteUser(requestID, tenantID, userID string) *pb.Command {
	return NewDeleteUserAtRevision(requestID, tenantID, userID, 0)
}

// NewDeleteUserAtRevision builds a user delete command guarded by expectedRevision (ADR 0049).
func NewDeleteUserAtRevision(requestID, tenantID, userID string, expectedRevision uint64) *pb.Command {
	return stamp(&pb.Command{
		RequestId: requestID, TenantId: tenantID,
		Payload: &pb.Command_DeleteEntity{DeleteEntity: &pb.DeleteEntity{
			Kind: pb.EntityKind_ENTITY_KIND_USER, Id: userID, ExpectedRevision: expectedRevision,
		}},
	})
}

// NewPutSigningKey builds a platform-level command that stores or retires a signing key.
func NewPutSigningKey(requestID, kid string, doc SigningKeyDocument) (*pb.Command, error) {
	return newPut(requestID, "", pb.EntityKind_ENTITY_KIND_SIGNING_KEY, kid, doc, 0)
}

// SessionCheck pins a new session to the user revision and password hash
// verified during login (ADR 0049, Level 17).
type SessionCheck struct {
	ExpectedUserRevision uint64
	ExpectedPasswordHash string
}

// NewCreateSession builds the command that starts a token family.
func NewCreateSession(requestID, tenantID, userID, tokenHash, familyID string, expiresMs int64) *pb.Command {
	return NewCreateSessionChecked(requestID, tenantID, userID, tokenHash, familyID, expiresMs, SessionCheck{})
}

// NewCreateSessionChecked builds a session creation command pinned to the
// verified user revision and password hash (ADR 0049, Level 17).
func NewCreateSessionChecked(requestID, tenantID, userID, tokenHash, familyID string, expiresMs int64, check SessionCheck) *pb.Command {
	return stamp(&pb.Command{
		RequestId: requestID, TenantId: tenantID,
		Actor: &pb.Actor{Kind: pb.Actor_KIND_USER, Id: userID},
		Payload: &pb.Command_CreateSession{CreateSession: &pb.CreateSession{
			UserId: userID, TokenHash: tokenHash, FamilyId: familyID, ExpiresMs: expiresMs,
			ExpectedUserRevision: check.ExpectedUserRevision, ExpectedPasswordHash: check.ExpectedPasswordHash,
		}},
	})
}

// NewRotateSession builds the refresh command. The request ID covers both
// hashes: retrying the same refresh is deduplicated, while presenting the old
// token again (with a new random successor) is applied and detected as reuse.
func NewRotateSession(oldHash, newHash string, expiresMs int64) *pb.Command {
	return stamp(&pb.Command{
		RequestId: "rotate:" + oldHash + ":" + newHash,
		Payload: &pb.Command_RotateSession{RotateSession: &pb.RotateSession{
			OldTokenHash: oldHash, NewTokenHash: newHash, ExpiresMs: expiresMs,
		}},
	})
}

// NewRevokeFamily builds the logout command.
func NewRevokeFamily(requestID, familyID string) *pb.Command {
	return stamp(&pb.Command{
		RequestId: requestID,
		Payload:   &pb.Command_RevokeSessions{RevokeSessions: &pb.RevokeSessions{FamilyId: familyID}},
	})
}

// NewRevokeUserSessions builds the command that ends all sessions of a user.
func NewRevokeUserSessions(requestID, tenantID, userID string) *pb.Command {
	return stamp(&pb.Command{
		RequestId: requestID, TenantId: tenantID,
		Payload: &pb.Command_RevokeSessions{RevokeSessions: &pb.RevokeSessions{UserId: userID}},
	})
}

func applyPutUser(ctx context.Context, tx store.StateTx, cmd *pb.Command, put *pb.PutEntity) (json.RawMessage, error) {
	tenantID, username, doc, err := parsePutUser(cmd, put)
	if err != nil {
		return nil, err
	}
	if err := checkSetupUser(ctx, tx, doc, put.GetExpectedRevision()); err != nil {
		return nil, err
	}
	revoke, dropJoinTokens, err := checkUserUpdate(ctx, tx, tenantID, put, doc)
	if err != nil {
		return nil, err
	}
	issuedAt := cmd.GetIssuedAtMs()
	err = tx.PutUser(ctx, store.User{
		TenantID: tenantID, ID: put.GetId(), Username: username, DisplayName: doc.DisplayName,
		PasswordHash: doc.PasswordHash, Role: doc.Role, Disabled: doc.Disabled, CreatedMs: issuedAt, UpdatedMs: issuedAt,
	}, put.GetExpectedRevision())
	if err != nil {
		return nil, storeError(err)
	}
	if err := applyUserSideEffects(ctx, tx, tenantID, put.GetId(), issuedAt, revoke, dropJoinTokens); err != nil {
		return nil, err
	}
	return json.Marshal(PutResult{ID: put.GetId(), Revision: put.GetExpectedRevision() + 1})
}

func parsePutUser(cmd *pb.Command, put *pb.PutEntity) (string, string, UserDocument, error) {
	var doc UserDocument
	if err := json.Unmarshal(put.GetDocumentJson(), &doc); err != nil {
		return "", "", UserDocument{}, invalid("user document: %v", err)
	}
	tenantID := cmd.GetTenantId()
	username := strings.TrimSpace(doc.Username)
	switch {
	case tenantID == "":
		return "", "", UserDocument{}, invalid("user command without tenant")
	case username == "" || len(username) > 64:
		return "", "", UserDocument{}, invalid("username must have 1 to 64 characters")
	case !strings.HasPrefix(doc.PasswordHash, "$argon2id$"):
		return "", "", UserDocument{}, invalid("password must be an Argon2id hash")
	}
	if !containsString(validRoles, doc.Role) {
		return "", "", UserDocument{}, invalid("role %q", doc.Role)
	}
	return tenantID, username, doc, nil
}

func checkSetupUser(ctx context.Context, tx store.StateTx, doc UserDocument, expectedRev uint64) error {
	if !doc.Setup {
		return nil
	}
	n, err := tx.CountUsers(ctx)
	if err != nil {
		return err
	}
	if n > 0 || expectedRev != 0 {
		return &CommandError{Code: CodeConflict, Message: "setup is already complete"}
	}
	return nil
}

func checkUserUpdate(ctx context.Context, tx store.StateTx, tenantID string, put *pb.PutEntity, doc UserDocument) (revoke, dropJoinTokens bool, err error) {
	if put.GetExpectedRevision() == 0 {
		return false, false, nil
	}
	cur, err := tx.GetUser(ctx, tenantID, put.GetId())
	if err != nil {
		return false, false, storeError(err)
	}
	// A new password or disabling ends every session of the user (FA-AUTH-03).
	revoke = doc.Disabled || cur.PasswordHash != doc.PasswordHash
	demoted := (cur.Role == platformAdmin && doc.Role != platformAdmin) ||
		(cur.Role == tenantAdmin && doc.Role != tenantAdmin && doc.Role != platformAdmin)
	dropJoinTokens = doc.Disabled || demoted
	if err := keepPlatformAdmin(ctx, tx, cur, doc.Role != platformAdmin || doc.Disabled); err != nil {
		return false, false, err
	}
	return revoke, dropJoinTokens, nil
}

func applyUserSideEffects(ctx context.Context, tx store.StateTx, tenantID, userID string, issuedAt int64, revoke, dropJoinTokens bool) error {
	if revoke {
		if err := tx.RevokeUserSessions(ctx, tenantID, userID, issuedAt); err != nil {
			return err
		}
	}
	if !dropJoinTokens {
		return nil
	}
	level, err := currentCommandLevel(ctx, tx)
	if err != nil || level < HardeningCommandLevel {
		return err
	}
	return tx.DeleteOpenJoinTokensByCreator(ctx, userID)
}

const platformAdmin = "platform-admin"

// keepPlatformAdmin rejects removing the last enabled platform admin of a
// tenant (demoting, disabling or deleting it). Checked at apply time, so
// concurrent requests cannot both pass (FA-AUTH-09).
func keepPlatformAdmin(ctx context.Context, tx store.StateTx, cur store.User, removes bool) error {
	if !removes || cur.Role != platformAdmin || cur.Disabled {
		return nil
	}
	n, err := tx.CountEnabledUsersWithRole(ctx, cur.TenantID, platformAdmin, cur.ID)
	if err != nil {
		return err
	}
	if n == 0 {
		return &CommandError{Code: CodeConflict, Message: "the last platform admin cannot be removed"}
	}
	return nil
}

// applyDeleteUser deletes a user and its sessions, keeping a platform admin.
func applyDeleteUser(ctx context.Context, tx store.StateTx, cmd *pb.Command, id string, expectedRevision uint64) (json.RawMessage, error) {
	cur, err := tx.GetUser(ctx, cmd.GetTenantId(), id)
	if err != nil {
		return nil, storeError(err)
	}
	if expectedRevision > 0 && cur.Revision != expectedRevision {
		return nil, &CommandError{Code: CodeConflict, Message: "user changed concurrently; reload and retry"}
	}
	if err := keepPlatformAdmin(ctx, tx, cur, true); err != nil {
		return nil, err
	}
	level, err := currentCommandLevel(ctx, tx)
	if err != nil {
		return nil, err
	}
	if expectedRevision > 0 && level >= HardeningCommandLevel {
		if err := tx.DeleteUserAtRevision(ctx, cur.TenantID, cur.ID, expectedRevision); err != nil {
			return nil, storeError(err)
		}
	} else {
		if err := tx.DeleteUser(ctx, cur.TenantID, cur.ID); err != nil {
			return nil, storeError(err)
		}
	}
	if level >= HardeningCommandLevel {
		if err := tx.DeleteOpenJoinTokensByCreator(ctx, cur.ID); err != nil {
			return nil, err
		}
	}
	return json.Marshal(PutResult{ID: id})
}

func validSigningKey(doc SigningKeyDocument) bool {
	switch doc.Alg {
	case SigningAlgEdDSA:
		return len(doc.PublicKey) == 32
	case SigningAlgHS256:
		return len(doc.PublicKey) == 0
	}
	return false
}

func applyPutSigningKey(ctx context.Context, tx store.StateTx, cmd *pb.Command, put *pb.PutEntity) (json.RawMessage, error) {
	var doc SigningKeyDocument
	if err := json.Unmarshal(put.GetDocumentJson(), &doc); err != nil {
		return nil, invalid("signing key document: %v", err)
	}
	switch {
	case put.GetId() == "":
		return nil, invalid("signing key without ID")
	case !validSigningKey(doc):
		return nil, invalid("signing key must be an Ed25519 public key or an HS256 key without one")
	case !secrets.IsEncrypted(doc.PrivateKeyEnc):
		return nil, invalid("signing key private part must be encrypted")
	}
	if doc.Alg == SigningAlgHS256 {
		if err := requireCommandLevel(ctx, tx, "HS256 signing keys", SymmetricTokenCommandLevel); err != nil {
			return nil, err
		}
		doc.PublicKey = []byte{} // the column is NOT NULL
	}
	err := tx.PutSigningKey(ctx, store.SigningKey{
		KID: put.GetId(), Alg: doc.Alg, PublicKey: doc.PublicKey, PrivateKeyEnc: doc.PrivateKeyEnc,
		CreatedMs: cmd.GetIssuedAtMs(), RetiredMs: doc.RetiredMs,
	})
	if err != nil {
		return nil, storeError(err)
	}
	return json.Marshal(PutResult{ID: put.GetId()})
}

func applyCreateSession(ctx context.Context, tx store.StateTx, cmd *pb.Command, c *pb.CreateSession) (json.RawMessage, error) {
	now := cmd.GetIssuedAtMs()
	switch {
	case cmd.GetTenantId() == "" || c.GetUserId() == "" || c.GetFamilyId() == "":
		return nil, invalid("session without tenant, user or family")
	case len(c.GetTokenHash()) != 64:
		return nil, invalid("session token must be a SHA-256 hash")
	case c.GetExpiresMs() <= now:
		return nil, invalid("session already expired")
	}
	u, err := tx.GetUser(ctx, cmd.GetTenantId(), c.GetUserId())
	if err != nil {
		return nil, storeError(err)
	}
	if u.Disabled {
		return nil, invalid("user is disabled")
	}
	level, err := currentCommandLevel(ctx, tx)
	if err != nil {
		return nil, err
	}
	if level >= HardeningCommandLevel {
		if c.GetExpectedUserRevision() > 0 && u.Revision != c.GetExpectedUserRevision() {
			return nil, &CommandError{Code: CodeConflict, Message: "user changed during login; retry"}
		}
		if c.GetExpectedPasswordHash() != "" && subtle.ConstantTimeCompare([]byte(u.PasswordHash), []byte(c.GetExpectedPasswordHash())) != 1 {
			return nil, &CommandError{Code: CodeConflict, Message: "user password changed during login; retry"}
		}
	}
	err = tx.InsertSession(ctx, store.Session{
		TokenHash: c.GetTokenHash(), FamilyID: c.GetFamilyId(), TenantID: u.TenantID, UserID: u.ID,
		CreatedMs: now, ExpiresMs: c.GetExpiresMs(),
	})
	if err != nil {
		return nil, storeError(err)
	}
	if err := tx.SetLastLogin(ctx, u.TenantID, u.ID, now); err != nil {
		return nil, err
	}
	if err := tx.PruneSessions(ctx, now); err != nil {
		return nil, err
	}
	return json.Marshal(SessionResult{Status: SessionRotated, UserID: u.ID, TenantID: u.TenantID})
}

// applyRotateSession implements refresh token rotation with reuse detection
// (FA-AUTH-03). Rejections that must persist (revoking a family) are results,
// not command errors, because command errors roll the transaction back.
func applyRotateSession(ctx context.Context, tx store.StateTx, cmd *pb.Command, r *pb.RotateSession) (json.RawMessage, error) {
	now := cmd.GetIssuedAtMs()
	if len(r.GetOldTokenHash()) != 64 || len(r.GetNewTokenHash()) != 64 || r.GetExpiresMs() <= now {
		return nil, invalid("invalid rotation")
	}
	old, err := tx.GetSession(ctx, r.GetOldTokenHash())
	if err != nil {
		return nil, storeError(err)
	}
	result := func(status string) (json.RawMessage, error) {
		return json.Marshal(SessionResult{Status: status, UserID: old.UserID, TenantID: old.TenantID})
	}
	switch {
	case old.RevokedMs != 0:
		return result(SessionRevoked)
	case old.UsedMs != 0:
		// A token was presented twice: someone else may hold it. End the family.
		if err := tx.RevokeSessionFamily(ctx, old.FamilyID, now); err != nil {
			return nil, err
		}
		return result(SessionReused)
	case old.ExpiresMs <= now:
		return result(SessionExpired)
	}
	u, err := tx.GetUser(ctx, old.TenantID, old.UserID)
	if err != nil {
		return nil, storeError(err)
	}
	if u.Disabled {
		if err := tx.RevokeSessionFamily(ctx, old.FamilyID, now); err != nil {
			return nil, err
		}
		return result(SessionRevoked)
	}
	if err := tx.MarkSessionUsed(ctx, old.TokenHash, now); err != nil {
		return nil, err
	}
	err = tx.InsertSession(ctx, store.Session{
		TokenHash: r.GetNewTokenHash(), FamilyID: old.FamilyID, TenantID: old.TenantID, UserID: old.UserID,
		CreatedMs: now, ExpiresMs: r.GetExpiresMs(),
	})
	if err != nil {
		return nil, storeError(err)
	}
	if err := tx.PruneSessions(ctx, now); err != nil {
		return nil, err
	}
	return result(SessionRotated)
}

func applyRevokeSessions(ctx context.Context, tx store.StateTx, cmd *pb.Command, r *pb.RevokeSessions) (json.RawMessage, error) {
	now := cmd.GetIssuedAtMs()
	switch {
	case r.GetFamilyId() != "" && r.GetUserId() == "":
		if err := tx.RevokeSessionFamily(ctx, r.GetFamilyId(), now); err != nil {
			return nil, err
		}
	case r.GetUserId() != "" && r.GetFamilyId() == "" && cmd.GetTenantId() != "":
		if err := tx.RevokeUserSessions(ctx, cmd.GetTenantId(), r.GetUserId(), now); err != nil {
			return nil, err
		}
	default:
		return nil, invalid("revoke needs either a family or a user of a tenant")
	}
	return json.Marshal(PutResult{ID: fmt.Sprint(r.GetFamilyId(), r.GetUserId())})
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
