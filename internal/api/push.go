// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"

	"github.com/joinsider/pulsequorum/internal/api/gen"
	"github.com/joinsider/pulsequorum/internal/auth"
	"github.com/joinsider/pulsequorum/internal/cluster"
	"github.com/joinsider/pulsequorum/internal/store"
)

// PushPathPrefix is the path below which senders report to push monitors. The
// rest of the path is a secret: never log it (ADR 0045, section 6).
const PushPathPrefix = BaseURL + "/push/"

// pushAcceptTimeout bounds how long a sender waits for the cluster.
const pushAcceptTimeout = 8 * time.Second

// PushReceiver queues pushes until the cluster has stored them.
type PushReceiver interface {
	// Accept reports whether the push is stored; otherwise it stays queued.
	Accept(ctx context.Context, p store.Push) bool
}

// servePush receives a push (ADR 0045, section 4). It is not part of the
// generated API: the token in the path is the only credential, and errors of
// the generated handlers would log the path.
func (h *Handlers) servePush(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	q := r.URL.Query()
	var down bool
	switch q.Get("status") {
	case "", "up":
	case "down":
		down = true
	default:
		WriteProblem(w, http.StatusBadRequest, problemTitleBadRequest, "status must be up or down")
		return
	}
	pm, err := h.pushTarget(r.Context(), r.PathValue("token"))
	if errors.Is(err, store.ErrNotFound) {
		WriteProblem(w, http.StatusNotFound, "Not Found", "unknown push token")
		return
	}
	if err != nil {
		h.log.Error("looking up a push monitor failed", "err", err)
		WriteProblem(w, http.StatusInternalServerError, "Internal Server Error", "")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), pushAcceptTimeout)
	defer cancel()
	stored := h.deps.Pushes.Accept(ctx, store.Push{
		TenantID: pm.TenantID, MonitorID: pm.MonitorID, ReceivedMs: h.deps.Now().UnixMilli(),
		Down: down, Message: cleanPushMessage(q.Get("msg")), TokenHash: pm.TokenHash,
	})
	if stored {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

// pushTarget returns the push monitor of a token. Every reason to refuse is
// ErrNotFound, so a sender cannot tell a wrong token from a suspended tenant.
func (h *Handlers) pushTarget(ctx context.Context, token string) (store.PushMonitor, error) {
	hash, ok := auth.PushTokenHash(token)
	if !ok || h.deps.Pushes == nil {
		return store.PushMonitor{}, store.ErrNotFound
	}
	pm, err := h.deps.State.GetPushMonitorByToken(ctx, hash)
	if err != nil {
		return store.PushMonitor{}, err
	}
	t, err := h.deps.State.GetTenant(ctx, pm.TenantID)
	if err != nil {
		return store.PushMonitor{}, err
	}
	m, err := h.deps.State.GetMonitor(ctx, pm.TenantID, pm.MonitorID)
	if err != nil {
		return store.PushMonitor{}, err
	}
	if t.Suspended || m.Type != cluster.PushMonitorType {
		return store.PushMonitor{}, store.ErrNotFound
	}
	return pm, nil
}

// cleanPushMessage makes a sender's message acceptable to the FSM: valid UTF-8
// without control characters, cut to the maximum length.
func cleanPushMessage(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(s, "\uFFFD"))
	return truncateRunes(strings.TrimSpace(s), cluster.MaxPushMessageRunes)
}

// pushMonitor returns the push monitor of the caller's tenant.
func (h *Handlers) pushMonitor(ctx context.Context, p auth.Principal, id uuid.UUID) (store.Monitor, error) {
	m, err := h.monitor(ctx, p, id)
	if err != nil {
		return store.Monitor{}, err
	}
	if m.Type != cluster.PushMonitorType {
		return store.Monitor{}, notFound("push monitor")
	}
	return m, nil
}

// GetMonitorPush returns the token state and the last push of a push monitor.
func (h *Handlers) GetMonitorPush(ctx context.Context, req gen.GetMonitorPushRequestObject) (gen.GetMonitorPushResponseObject, error) {
	p, err := principal(ctx, readAccess)
	if err != nil {
		return nil, err
	}
	m, err := h.pushMonitor(ctx, p, req.MonitorId)
	if err != nil {
		return nil, err
	}
	pm, err := h.deps.State.GetPushMonitor(ctx, m.TenantID, m.ID)
	if errors.Is(err, store.ErrNotFound) {
		return gen.GetMonitorPush200JSONResponse{HasToken: false}, nil
	}
	if err != nil {
		return nil, err
	}
	created := time.UnixMilli(pm.TokenMs).UTC()
	out := gen.GetMonitorPush200JSONResponse{HasToken: true, TokenCreatedAt: &created}
	if pm.LastMs > 0 {
		last, status := time.UnixMilli(pm.LastMs).UTC(), gen.PushStatusUp
		if pm.LastDown {
			status = gen.PushStatusDown
		}
		out.LastPushAt, out.LastStatus = &last, &status
		if pm.LastMessage != "" {
			out.LastMessage = &pm.LastMessage
		}
	}
	return out, nil
}

// CreatePushToken creates or replaces the push token of a push monitor and
// returns it once. Like API tokens it has no Idempotency-Key: a replay could
// not return the token.
func (h *Handlers) CreatePushToken(ctx context.Context, req gen.CreatePushTokenRequestObject) (gen.CreatePushTokenResponseObject, error) {
	p, err := principal(ctx, editAccess)
	if err != nil {
		return nil, err
	}
	m, err := h.pushMonitor(ctx, p, req.MonitorId)
	if err != nil {
		return nil, err
	}
	token, hash, err := auth.NewPushToken()
	if err != nil {
		return nil, err
	}
	if _, err := h.apply(ctx, cluster.NewSetPushToken(uuid.NewString(), m.TenantID, m.ID, hash)); err != nil {
		return nil, err
	}
	h.log.Info("push token created", "tenant", m.TenantID, "monitor", m.ID)
	noStore := "no-store"
	return gen.CreatePushToken201JSONResponse{
		Body:    gen.PushToken{Token: token},
		Headers: gen.CreatePushToken201ResponseHeaders{CacheControl: &noStore},
	}, nil
}
