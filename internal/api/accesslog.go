// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package api

import (
	"context"
	"errors"
	"strings"

	"github.com/joinsider/pulsequorum/internal/auth"
)

// RequestInfo collects what the access log needs and only the API learns while
// it handles a request.
type RequestInfo struct {
	Principal     auth.Principal
	Authenticated bool
}

type requestInfoKey struct{}

// WithRequestInfo returns a context that the authentication fills with the
// caller, and the record it writes into.
func WithRequestInfo(ctx context.Context) (context.Context, *RequestInfo) {
	info := &RequestInfo{}
	return context.WithValue(ctx, requestInfoKey{}, info), info
}

// noteCaller records the authenticated principal for the access log.
func noteCaller(ctx context.Context, p auth.Principal) {
	if info, ok := ctx.Value(requestInfoKey{}).(*RequestInfo); ok {
		info.Principal, info.Authenticated = p, true
	}
}

// maxLoggedUsername bounds a user name taken from a request (validUsername).
const maxLoggedUsername = 64

// logLogin records the outcome of a local login (FA-AUTH-04). It never gets the
// password or a token.
func (h *Handlers) logLogin(username, clientIP string, err error) {
	name := strings.TrimSpace(username)
	if len(name) > maxLoggedUsername {
		name = name[:maxLoggedUsername]
	}
	name = sanitizeLogValue(strings.ToValidUTF8(name, ""))
	if err == nil {
		h.log.Info("login succeeded", "username", name, "client_ip", clientIP)
		return
	}
	var throttled *auth.ThrottledError
	reason := "error"
	switch {
	case errors.As(err, &throttled):
		reason = "throttled"
	case errors.Is(err, auth.ErrInvalidCredentials):
		reason = "invalid_credentials"
	case errors.Is(err, auth.ErrTenantSuspended):
		reason = "tenant_suspended"
	}
	h.log.Warn("login failed", "username", name, "client_ip", clientIP, "reason", reason)
}
