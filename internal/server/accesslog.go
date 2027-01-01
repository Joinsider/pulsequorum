// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package server

import (
	"bufio"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/joinsider/pulsequorum/internal/api"
	"github.com/joinsider/pulsequorum/internal/ratelimit"
)

const healthPath = api.BaseURL + "/health"

// statusWriter remembers the status of a response.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	// Informational responses other than the upgrade precede the real status.
	if w.status == 0 && (code >= http.StatusOK || code == http.StatusSwitchingProtocols) {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(p)
}

func (w *statusWriter) Flush() {
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

// Hijack is needed by the WebSocket stream.
func (w *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return http.NewResponseController(w.ResponseWriter).Hijack()
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// accessLog writes one line per request. It logs neither the query string nor
// headers or bodies, and push tokens are masked (logPath).
func (s *Server) accessLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ctx, info := api.WithRequestInfo(r.Context())
		r = r.WithContext(ctx)
		sw := &statusWriter{ResponseWriter: w}
		completed := false
		// Deferred, so that a panicking or aborted request is logged too.
		defer func() {
			status := sw.status
			switch {
			case status == 0 && completed:
				status = http.StatusOK
			case status == 0:
				status = http.StatusInternalServerError
			}
			if skipAccessLog(r.URL.Path, status) {
				return
			}
			args := []any{
				"method", r.Method, "path", logPath(r), "status", status,
				"duration_ms", time.Since(start).Milliseconds(),
				"client_ip", ratelimit.ClientIP(r, s.cfg.TrustedProxies),
			}
			if info.Authenticated {
				p := info.Principal
				args = append(args, "username", p.Username, "user_id", p.UserID, "tenant", p.TenantID)
				if p.ViaToken {
					args = append(args, "api_token", true)
				}
			}
			s.log.Info("http request", args...)
		}()
		next.ServeHTTP(sw, r)
		completed = true
	})
}

// skipAccessLog drops the noise: successful health checks and successful
// requests for the files of the web application. Errors are always logged.
func skipAccessLog(path string, status int) bool {
	if status >= http.StatusBadRequest {
		return false
	}
	switch {
	case path == "/healthz", path == "/readyz", path == healthPath:
		return true
	case strings.HasPrefix(path, api.BaseURL+"/"), strings.HasPrefix(path, api.StatusPagePathPrefix):
		return false
	}
	return true
}
