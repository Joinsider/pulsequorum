// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

// Package server provides the HTTP server of a voter: REST API, health endpoints,
// runtime frontend configuration and the embedded SPA.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/joinsider/pulsequorum/internal/api"
	"github.com/joinsider/pulsequorum/internal/config"
)

// Server is the HTTP server of a voter node.
type Server struct {
	cfg   config.Config
	log   *slog.Logger
	ui    http.Handler
	ready atomic.Bool
	// readiness, if set, is consulted by /readyz in addition to the listener state.
	readiness func() error
	api       api.Deps
	limits    *limits
	// closing is closed when shutdown starts, so WebSocket streams end;
	// http.Server.Shutdown does not wait for hijacked connections.
	closing     chan struct{}
	closingOnce sync.Once
}

// New creates a server. ui serves the single-page application for all
// non-API paths.
func New(cfg config.Config, log *slog.Logger, ui http.Handler) *Server {
	return &Server{cfg: cfg, log: log, ui: ui, limits: newLimits(cfg.TrustedProxies), closing: make(chan struct{})}
}

// WithAPI provides the services behind the REST API. It must be called before Run.
// The clock of the API (deps.Now) also drives the rate limits (ADR 0020).
func (s *Server) WithAPI(deps api.Deps) *Server {
	s.api = deps
	s.limits.setClock(deps.Now)
	return s
}

// WithReadiness adds a check to /readyz, e.g. the health of the Raft node.
// It must be called before Run.
func (s *Server) WithReadiness(check func() error) *Server {
	s.readiness = check
	return s
}

// Handler returns the root handler with all routes and middleware.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleLiveness)
	mux.HandleFunc("GET /readyz", s.handleReadiness)
	mux.HandleFunc("GET /config.json", s.handleFrontendConfig)
	deps := s.api
	deps.StreamClosing = s.closing
	api.Register(mux, s.cfg, s.log, deps)
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		api.WriteProblem(w, http.StatusNotFound, "Not Found", "no API endpoint "+r.Method+" "+logPath(r))
	})
	mux.Handle("/", s.ui)

	issuer := ""
	if s.cfg.AuthMode == config.AuthOIDC {
		issuer = s.cfg.OIDC.Issuer
	}
	h := securityHeaders(cors(s.cfg.CORSOrigins, s.api.PublicNodes, s.limits.middleware(mux)), issuer, s.api.PublicNodes)
	if s.cfg.AccessLog {
		h = s.accessLog(h)
	}
	// maxRequestBody stays outside: it needs the original ResponseWriter.
	return s.recoverPanics(maxRequestBody(maxRequestBodyBytes, h))
}

const maxRequestBodyBytes = 1 << 20

func maxRequestBody(limit int64, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, limit)
		}
		next.ServeHTTP(w, r)
	})
}

// Run serves HTTP on cfg.HTTPAddr until ctx is cancelled, then shuts down
// gracefully within cfg.ShutdownTimeout.
func (s *Server) Run(ctx context.Context) error {
	ln, err := net.Listen("tcp", s.cfg.HTTPAddr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", s.cfg.HTTPAddr, err)
	}
	return s.Serve(ctx, ln)
}

// Serve is like Run but uses an existing listener.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	srv := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		// The stream handler lifts the deadlines of WebSocket connections.
		WriteTimeout: 30 * time.Second,
		IdleTimeout:  120 * time.Second,
		ErrorLog:     slog.NewLogLogger(s.log.Handler(), slog.LevelWarn),
	}

	srv.RegisterOnShutdown(s.closeStreams)
	warnCrossSiteOrigins(s.cfg, s.log)

	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(ln) }()
	s.ready.Store(true)
	s.log.Info("http server listening", "addr", ln.Addr().String())

	select {
	case err := <-errCh:
		s.ready.Store(false)
		return fmt.Errorf("http server: %w", err)
	case <-ctx.Done():
	}

	s.ready.Store(false)
	s.log.Info("shutting down http server", "timeout", s.cfg.ShutdownTimeout)
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.cfg.ShutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("http server shutdown: %w", err)
	}
	if err := <-errCh; !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("http server: %w", err)
	}
	return nil
}

func (s *Server) closeStreams() {
	s.closingOnce.Do(func() { close(s.closing) })
}

func (s *Server) recoverPanics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				if err, ok := rec.(error); ok && errors.Is(err, http.ErrAbortHandler) {
					panic(rec)
				}
				s.log.Error("panic in http handler", "panic", rec, "method", r.Method, "path", logPath(r))
				api.WriteProblem(w, http.StatusInternalServerError, "Internal Server Error", "")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// logPath is the request path for logs and error messages, without the push
// token it may contain (ADR 0045).
func logPath(r *http.Request) string {
	if strings.HasPrefix(r.URL.Path, api.PushPathPrefix) {
		return api.PushPathPrefix + "***"
	}
	return r.URL.Path
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
