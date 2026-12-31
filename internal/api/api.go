// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

// Package api implements the REST API defined in api/openapi.yaml on top of the
// generated strict server (ADR 0003).
package api

// Generated code (gen/, unimplemented.go) is refreshed with `make generate`.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/joinsider/pulsequorum/internal/alert"
	"github.com/joinsider/pulsequorum/internal/api/gen"
	"github.com/joinsider/pulsequorum/internal/auth"
	"github.com/joinsider/pulsequorum/internal/checker"
	"github.com/joinsider/pulsequorum/internal/cluster"
	"github.com/joinsider/pulsequorum/internal/config"
	"github.com/joinsider/pulsequorum/internal/configsecret"
	"github.com/joinsider/pulsequorum/internal/degraded"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/publicnodes"
	"github.com/joinsider/pulsequorum/internal/ratelimit"
	"github.com/joinsider/pulsequorum/internal/replication"
	"github.com/joinsider/pulsequorum/internal/statuspage"
	"github.com/joinsider/pulsequorum/internal/store"
	"github.com/joinsider/pulsequorum/internal/stream"
	"github.com/joinsider/pulsequorum/internal/uptime"
	"github.com/joinsider/pulsequorum/internal/version"
)

// BaseURL is the path prefix of all REST endpoints.
const BaseURL = "/api/v1"

// ErrNotImplemented marks operations that exist in the contract but not yet in code.
var ErrNotImplemented = errors.New("not implemented")

// Applier proposes commands to the Raft cluster.
type Applier interface {
	Apply(ctx context.Context, cmd *pb.Command) (cluster.ApplyResult, error)
}

// ProbeSessionView describes a live probe session for the cluster and probe listings (ADR 0034, 0035).
type ProbeSessionView struct {
	ConnectedVoterID string
	LastMessageMs    int64
	Buffer           *pb.ProbeBufferStatus
}

// Deps are the services the handlers use. Fields may be nil in tests that do
// not exercise the corresponding endpoints.
type Deps struct {
	State   store.State
	Metrics store.Metrics
	Cluster Applier
	// ClusterAdmin serves the cluster administration (FA-CLU-08); nil answers 503.
	ClusterAdmin ClusterAdmin
	// Backups runs backup exports (ADR 0038, 3); nil answers 503.
	Backups BackupExporter
	// Replication reports the state of the heartbeat replication to the other
	// voters for the cluster listing (FA-REP-05); nil omits the lag.
	Replication interface {
		Status() []replication.PeerStatus
	}
	// ClockOffsets returns the fresh clock offsets of the peers in
	// milliseconds, by node ID (ADR 0020); nil omits them.
	ClockOffsets func() map[string]int64
	// SSRFProtectionByNode returns whether SSRF protection is on for each node
	// that answered recently, including this node (ADR 0030). Nil means unknown.
	SSRFProtectionByNode func() map[string]bool
	// MetricsImportPendingByNode returns, by node ID, whether the node has not
	// imported the metrics of the backup the cluster was restored from (ADR
	// 0038, point 5); a node absent from it reads as unknown. Nil means unknown.
	MetricsImportPendingByNode func() map[string]bool
	// ProbeSessions returns merged active probe sessions by probe ID (ADR 0034).
	ProbeSessions func() map[string]ProbeSessionView
	Registry      *checker.Registry
	// SSRFPolicy checks the destination hosts of saved monitors; nil when
	// SSRF protection is off (ADR 0030).
	SSRFPolicy checker.AddressPolicy
	// DNSPublicResolver reports whether DNS_PUBLIC_RESOLVER is set (ADR 0049).
	DNSPublicResolver bool
	// CheckEnv runs on-demand checks (POST /monitors/{id}/test).
	CheckEnv *checker.Env
	NodeID   string
	// Authenticator verifies bearer credentials; nil denies every protected
	// operation (auth.DenyAll).
	Authenticator auth.Authenticator
	// Now is the clock for uptime ranges; nil = time.Now.
	Now func() time.Time
	// Keyring encrypts and decrypts channel secrets (ADR 0011, 0014).
	Keyring alert.Keyring
	// Alerts validates channels and sends test messages.
	Alerts *alert.Sender
	// Local is the local authentication (AUTH_MODE=local); nil otherwise.
	Local *auth.Local
	// Stream and Tickets serve the live WebSocket stream; nil disables it.
	Stream  *stream.Hub
	Tickets *auth.Tickets
	// StreamClosing is closed when the server shuts down; open streams end then.
	StreamClosing <-chan struct{}
	// Degraded reports the degraded state of this voter (ADR 0024) for the
	// health endpoint; nil omits it.
	Degraded interface{ State() degraded.State }
	// PublicNodes lists the public origins of the voters (ADR 0036) for
	// /cluster/nodes, config.json, CORS and CSP; nil lists none.
	PublicNodes *publicnodes.Source
	// Stale reports whether this voter lags too far behind the leader, so
	// reads may be outdated (ADR 0012 A9, ADR 0036). Nil omits the health field.
	Stale func() bool
	// Pushes receives the reports of push monitors (ADR 0045); nil refuses them.
	Pushes PushReceiver
}

// Handlers implements gen.StrictServerInterface.
type Handlers struct {
	Unimplemented
	cfg    config.Config
	deps   Deps
	log    *slog.Logger
	uptime *uptime.Service
	// statusPages builds the public status pages (ADR 0046).
	statusPages *statuspage.Service
	// schemas caches the secret paths of each monitor type (ADR 0015).
	schemas *configsecret.Schemas
	// testChannelLimiter and testChannelSem guard synchronous channel tests.
	testChannelLimiter *ratelimit.Limiter
	testChannelSem     chan struct{}
	// testMonitorLimiter, testMonitorSem, and testMonitorActive guard on-demand monitor tests.
	testMonitorLimiter    *ratelimit.Limiter
	testMonitorSem        chan struct{}
	testMonitorMu         sync.Mutex
	testMonitorActive     map[string]int
	writePrincipalLimiter *ratelimit.Limiter
	writeTenantLimiter    *ratelimit.Limiter
}

var _ gen.StrictServerInterface = (*Handlers)(nil)

// Problem is an error that is sent as RFC 9457 problem details.
type Problem struct {
	Status     int
	Title      string
	Detail     string
	Fields     []checker.FieldError
	RetryAfter int // seconds; 0 = no header
}

const (
	problemTitleBadRequest          = "Bad Request"
	problemTitleValidationFailed    = "Validation Failed"
	problemTitleUnprocessableEntity = "Unprocessable Entity"
	problemTitleServiceUnavailable  = "Service Unavailable"
)

// statusTrackingWriter records whether response headers or body bytes have
// already been written, so ResponseErrorHandlerFunc can abort broken streams
// instead of appending a JSON problem document to a 200 download.
type statusTrackingWriter struct {
	http.ResponseWriter
	wroteHeader bool
}

func (w *statusTrackingWriter) WriteHeader(code int) {
	w.wroteHeader = true
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusTrackingWriter) Write(p []byte) (int, error) {
	w.wroteHeader = true
	return w.ResponseWriter.Write(p)
}

func (w *statusTrackingWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *statusTrackingWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// sanitizeLogValue removes line breaks from request-derived values before logging (CWE-117).
func sanitizeLogValue(s string) string {
	s = strings.ReplaceAll(s, "\n", "")
	s = strings.ReplaceAll(s, "\r", "")
	return s
}

func trackResponseStarted(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(&statusTrackingWriter{ResponseWriter: w}, r)
	})
}

func (p *Problem) Error() string { return fmt.Sprintf("%d %s: %s", p.Status, p.Title, p.Detail) }

// Register mounts all API operations on mux under BaseURL. It panics if the
// embedded OpenAPI spec cannot be read, which is a build defect.
func Register(mux *http.ServeMux, cfg config.Config, log *slog.Logger, deps Deps) {
	if deps.Authenticator == nil {
		deps.Authenticator = auth.DenyAll{}
	}
	if deps.Now == nil {
		deps.Now = time.Now
	}
	public, err := publicOperations()
	if err != nil {
		panic(err)
	}
	tokenOps, err := tokenOperations()
	if err != nil {
		panic(err)
	}
	h := &Handlers{cfg: cfg, deps: deps, log: log, uptime: &uptime.Service{State: deps.State, Metrics: deps.Metrics},
		statusPages:           &statuspage.Service{State: deps.State, Metrics: deps.Metrics, Stale: deps.Stale, Now: deps.Now},
		schemas:               &configsecret.Schemas{Registry: deps.Registry},
		testChannelLimiter:    &ratelimit.Limiter{Rate: 0.2, Burst: 5, Limit: 4096, Now: deps.Now},
		testChannelSem:        make(chan struct{}, 8),
		testMonitorLimiter:    &ratelimit.Limiter{Rate: 1.0, Burst: 10, Limit: 4096, Now: deps.Now},
		testMonitorSem:        make(chan struct{}, 8),
		testMonitorActive:     make(map[string]int),
		writePrincipalLimiter: &ratelimit.Limiter{Rate: 15, Burst: 300, Limit: 20_000, Now: deps.Now},
		writeTenantLimiter:    &ratelimit.Limiter{Rate: 30, Burst: 500, Limit: 20_000, Now: deps.Now}}
	writeRequestErr := func(w http.ResponseWriter, _ *http.Request, err error) {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			WriteProblem(w, http.StatusRequestEntityTooLarge, "Payload Too Large", "request body exceeds maximum allowed size")
			return
		}
		WriteProblem(w, http.StatusBadRequest, problemTitleBadRequest, err.Error())
	}
	strict := gen.NewStrictHandlerWithOptions(h, []gen.StrictMiddlewareFunc{h.rateLimitWrites, backupWriteDeadline, authenticate(public, tokenOps, deps.Authenticator)}, gen.StrictHTTPServerOptions{
		RequestErrorHandlerFunc: writeRequestErr,
		ResponseErrorHandlerFunc: func(w http.ResponseWriter, r *http.Request, err error) {
			if st, ok := w.(*statusTrackingWriter); ok && st.wroteHeader {
				log.Error("api streaming response failed after headers sent", "method", sanitizeLogValue(r.Method), "path", sanitizeLogValue(r.URL.Path), "err", err)
				panic(http.ErrAbortHandler)
			}
			var p *Problem
			switch {
			case errors.As(err, &p):
				writeProblem(w, p)
			case errors.Is(err, ErrNotImplemented):
				WriteProblem(w, http.StatusNotImplemented, "Not Implemented", r.Method+" "+r.URL.Path+" is not implemented yet")
			default:
				log.Error("api handler failed", "method", sanitizeLogValue(r.Method), "path", sanitizeLogValue(r.URL.Path), "err", err)
				WriteProblem(w, http.StatusInternalServerError, "Internal Server Error", "")
			}
		},
	})
	// The WebSocket upgrade is not part of the OpenAPI contract.
	mux.HandleFunc("GET "+streamPath, h.serveStream)
	// Senders authenticate with the token in the path (ADR 0045).
	mux.HandleFunc("GET "+PushPathPrefix+"{token}", h.servePush)
	mux.HandleFunc("POST "+PushPathPrefix+"{token}", h.servePush)
	mux.HandleFunc("GET "+StatusPagePathPrefix+"{slug}", h.serveStatusPage)
	gen.HandlerWithOptions(strict, gen.StdHTTPServerOptions{
		BaseURL:          BaseURL,
		BaseRouter:       mux,
		Middlewares:      []gen.MiddlewareFunc{trackResponseStarted},
		ErrorHandlerFunc: writeRequestErr,
	})
}

// GetHealth returns the public node status.
func (h *Handlers) GetHealth(context.Context, gen.GetHealthRequestObject) (gen.GetHealthResponseObject, error) {
	out := gen.GetHealth200JSONResponse{
		Status:   gen.HealthStatusOk,
		Role:     gen.HealthRole(h.cfg.Role),
		NodeName: h.cfg.NodeName,
		Version:  version.Version,
		Commit:   version.Commit,
	}
	if h.deps.Stale != nil {
		stale := h.deps.Stale()
		out.Stale = &stale
	}
	if h.deps.Degraded != nil {
		if st := h.deps.Degraded.State(); st.Degraded {
			since := st.Since.UTC()
			partition := st.Partition
			out.Degraded = true
			out.DegradedSince = &since
			out.Partition = &partition
		}
	}
	return out, nil
}

// WriteProblem writes an RFC 9457 problem details response.
func WriteProblem(w http.ResponseWriter, status int, title, detail string) {
	writeProblem(w, &Problem{Status: status, Title: title, Detail: detail})
}

func writeProblem(w http.ResponseWriter, p *Problem) {
	body := gen.Problem{Type: "about:blank", Title: p.Title, Status: p.Status}
	if p.Detail != "" {
		body.Detail = &p.Detail
	}
	if len(p.Fields) > 0 {
		fields := make([]gen.FieldError, 0, len(p.Fields))
		for _, f := range p.Fields {
			fields = append(fields, gen.FieldError{Field: f.Field, Message: f.Message})
		}
		body.Errors = &fields
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.Header().Set("Cache-Control", "no-store")
	if p.RetryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(p.RetryAfter))
	}
	w.WriteHeader(p.Status)
	_ = json.NewEncoder(w).Encode(body)
}
