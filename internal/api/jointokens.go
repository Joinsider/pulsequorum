// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package api

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/joinsider/pulsequorum/internal/api/gen"
	"github.com/joinsider/pulsequorum/internal/cluster"
	"github.com/joinsider/pulsequorum/internal/store"
)

// openJoinTokens returns the tokens that can still be redeemed. With tenantID
// set, it returns only those of the tenant.
func (h *Handlers) openJoinTokens(ctx context.Context, tenantID string) ([]store.JoinToken, error) {
	all, err := h.deps.State.ListJoinTokens(ctx)
	if err != nil {
		return nil, err
	}
	now := h.deps.Now().UnixMilli()
	out := make([]store.JoinToken, 0, len(all))
	for _, t := range all {
		if t.Open(now) && (tenantID == "" || t.TenantID == tenantID) {
			out = append(out, t)
		}
	}
	return out, nil
}

// revokeOpenJoinToken deletes an open token. The state machine checks again
// that it was not used in the meantime.
func (h *Handlers) revokeOpenJoinToken(ctx context.Context, tenantID, id string) error {
	open, err := h.openJoinTokens(ctx, tenantID)
	if err != nil {
		return err
	}
	for _, t := range open {
		if t.ID != id {
			continue
		}
		if _, err := h.apply(ctx, cluster.NewDeleteJoinToken(uuid.NewString(), t.TenantID, t.ID)); err != nil {
			return err
		}
		h.log.Info("join token revoked", "token_id", t.ID, "role", t.Role, "tenant", t.TenantID)
		return nil
	}
	return notFound("join token")
}

func openJoinTokenViews(tokens []store.JoinToken) []gen.OpenJoinToken {
	out := make([]gen.OpenJoinToken, 0, len(tokens))
	for _, t := range tokens {
		v := gen.OpenJoinToken{
			Id: t.ID, Role: gen.OpenJoinTokenRole(t.Role),
			CreatedAt: time.UnixMilli(t.CreatedMs).UTC(), ExpiresAt: time.UnixMilli(t.ExpiresMs).UTC(),
		}
		if t.TenantID != "" {
			v.TenantId = &t.TenantID
		}
		if t.CreatedByUserID != "" {
			v.CreatedBy = &t.CreatedByUserID
		}
		out = append(out, v)
	}
	return out
}

// ListJoinTokens returns the open join tokens of the cluster and all tenants
// (ADR 0049).
func (h *Handlers) ListJoinTokens(ctx context.Context, _ gen.ListJoinTokensRequestObject) (gen.ListJoinTokensResponseObject, error) {
	if _, err := principal(ctx, platformAccess); err != nil {
		return nil, err
	}
	tokens, err := h.openJoinTokens(ctx, "")
	if err != nil {
		return nil, err
	}
	return gen.ListJoinTokens200JSONResponse(openJoinTokenViews(tokens)), nil
}

// RevokeJoinToken revokes any open join token (ADR 0049).
func (h *Handlers) RevokeJoinToken(ctx context.Context, req gen.RevokeJoinTokenRequestObject) (gen.RevokeJoinTokenResponseObject, error) {
	if _, err := principal(ctx, platformAccess); err != nil {
		return nil, err
	}
	if err := h.revokeOpenJoinToken(ctx, "", req.TokenId); err != nil {
		return nil, err
	}
	return gen.RevokeJoinToken204Response{}, nil
}

// ListPrivateProbeJoinTokens returns the open join tokens of the caller's
// tenant (ADR 0049).
func (h *Handlers) ListPrivateProbeJoinTokens(ctx context.Context, _ gen.ListPrivateProbeJoinTokensRequestObject) (gen.ListPrivateProbeJoinTokensResponseObject, error) {
	p, err := principal(ctx, adminAccess)
	if err != nil {
		return nil, err
	}
	if p.TenantID == "" {
		return nil, notFound("tenant")
	}
	tokens, err := h.openJoinTokens(ctx, p.TenantID)
	if err != nil {
		return nil, err
	}
	return gen.ListPrivateProbeJoinTokens200JSONResponse(openJoinTokenViews(tokens)), nil
}

// RevokePrivateProbeJoinToken revokes an open join token of the caller's
// tenant. Tokens of others answer 404 (ADR 0049).
func (h *Handlers) RevokePrivateProbeJoinToken(ctx context.Context, req gen.RevokePrivateProbeJoinTokenRequestObject) (gen.RevokePrivateProbeJoinTokenResponseObject, error) {
	p, err := principal(ctx, adminAccess)
	if err != nil {
		return nil, err
	}
	if p.TenantID == "" {
		return nil, notFound("tenant")
	}
	if err := h.revokeOpenJoinToken(ctx, p.TenantID, req.TokenId); err != nil {
		return nil, err
	}
	return gen.RevokePrivateProbeJoinToken204Response{}, nil
}
