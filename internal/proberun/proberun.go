// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

// Package proberun runs the probe role of a Pulsequorum node. It is shared by
// the pulsequorum and pulsequorum-probe binaries and must not import voter-only
// packages (ADR 0043).
package proberun

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/joinsider/pulsequorum/internal/checker"
	_ "github.com/joinsider/pulsequorum/internal/checker/builtin" // registers all monitor types
	"github.com/joinsider/pulsequorum/internal/checker/dnscheck"
	"github.com/joinsider/pulsequorum/internal/checker/httpcheck"
	"github.com/joinsider/pulsequorum/internal/checker/icmpcheck"
	"github.com/joinsider/pulsequorum/internal/config"
	"github.com/joinsider/pulsequorum/internal/diskstat"
	ucmetrics "github.com/joinsider/pulsequorum/internal/metrics"
	"github.com/joinsider/pulsequorum/internal/node"
	"github.com/joinsider/pulsequorum/internal/pki"
	"github.com/joinsider/pulsequorum/internal/probe"
	"github.com/joinsider/pulsequorum/internal/probepolicy"
	"github.com/joinsider/pulsequorum/internal/scheduler"
	"github.com/joinsider/pulsequorum/internal/store/sqlite"
	"github.com/joinsider/pulsequorum/internal/version"
)

// Run starts the probe role and blocks until ctx is done or the probe fails.
func Run(ctx context.Context, cfg config.Config, log *slog.Logger) error {
	if err := os.MkdirAll(cfg.DataDir, 0o750); err != nil {
		return fmt.Errorf("create data directory: %w", err)
	}
	clock := time.Now
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)

	nodeID, err := node.LoadOrCreateID(cfg.DataDir)
	if err != nil {
		return err
	}
	metrics, err := sqlite.OpenMetrics(ctx, cfg.DataDir, sqlite.MetricsOptions{
		ReadConns:    1,
		CacheSizeKiB: sqlite.ProbeMetricsCacheKiB,
	})
	if err != nil {
		return err
	}
	defer func() { _ = metrics.Close() }()
	log.Info("probe storage ready", "data_dir", cfg.DataDir, "node_id", nodeID, "incarnation", metrics.Incarnation())

	icmpMode, capabilities := detectProbeCapabilities(ctx, cfg, log)
	if cfg.ProbeAllowTargets != nil && !cfg.ProbeAllowTargets.Any() {
		// Display only: the cluster neither relaxes nor tightens anything on it (ADR 0044, section 5).
		capabilities = append(capabilities, probe.TargetPolicyCapability)
	}
	joinToken, err := ReadJoinToken(cfg)
	if err != nil {
		return err
	}
	metricsToken, err := cfg.ResolveMetricsToken()
	if err != nil {
		return err
	}

	// Derive private/public mode from local PROBE_MODE before joining so the
	// cluster cannot weaken defaults by issuing a tenantless certificate (ADR 0049).
	isPrivate := cfg.ProbeMode == config.ProbeModePrivate
	learnedFilter, learnedPolicy := voterPolicy(cfg, isPrivate)

	cert, voters, err := probe.Prepare(ctx, probe.PrepareOptions{
		DataDir:       cfg.DataDir,
		NodeID:        nodeID,
		Name:          cfg.NodeName,
		Seeds:         cfg.ClusterSeeds,
		Token:         joinToken,
		Region:        cfg.NodeRegion,
		Labels:        cfg.NodeLabels,
		Capabilities:  capabilities,
		Version:       version.Version,
		Incarnation:   metrics.Incarnation(),
		Log:           log,
		Clock:         clock,
		ExpectPrivate: &isPrivate,
		LearnedFilter: learnedFilter,
	})
	if err != nil {
		return err
	}

	id, err := pinProbeIdentity(cfg.DataDir, cert.Leaf())
	if err != nil {
		return err
	}
	if (id.TenantID != "") != isPrivate {
		return fmt.Errorf("probe certificate tenant binding (private=%t) does not match PROBE_MODE=%s", id.TenantID != "", cfg.ProbeMode)
	}
	// ADR 0044: a private probe runs in the customer's network and must be
	// told locally what it may reach there.
	if isPrivate && cfg.ProbeAllowTargets == nil {
		return errors.New(`PROBE_ALLOW_TARGETS is required for a private probe: list the networks it may reach, or set "any" on purpose (docs/operations/probe.md); the probe has joined and keeps its certificate`)
	}
	methods := cfg.ProbeAllowMethods
	if methods == nil && isPrivate {
		if methods, err = probepolicy.ParseMethods(probepolicy.DefaultPrivateMethods); err != nil {
			return err
		}
	}
	nodeMetrics := ucmetrics.New(ucmetrics.Sources{
		DBSizes: func() map[string]struct{ Size, WAL int64 } {
			return map[string]struct{ Size, WAL int64 }{
				"metrics": DBFileSizes(metrics.DB()),
			}
		},
		DiskFree: func() (float64, error) { return diskstat.FreeRatio(cfg.DataDir) },
		Version:  version.Version,
	})

	registry, err := probe.GuardRegistry(checker.Default, probe.GuardOptions{
		Types:       cfg.ProbeAllowTypes,
		Methods:     methods,
		Detail:      cfg.ProbeResultDetail,
		HideTargets: isPrivate,
		OnBlocked:   nodeMetrics.ProbePolicyBlocked,
	})
	if err != nil {
		return err
	}
	log.Info("probe local policy",
		"private", isPrivate,
		"targets", policyString(cfg.ProbeAllowTargets.String()),
		"http_methods", policyString(methods.String()),
		"monitor_types", policyString(strings.Join(cfg.ProbeAllowTypes, ",")),
		"result_detail", cfg.ProbeResultDetail)

	// ADR 0035 section 4: for private probes auto=off; for public probes
	// remote ProbeMonitor.ssrf_protection enables protection dynamically.
	// ADR 0044: the local target policy narrows both.
	policy := probe.NewPolicy(cfg.SSRFProtection == "on", isPrivate).WithTargets(cfg.ProbeAllowTargets)
	if !isPrivate || cfg.SSRFProtection == "on" {
		if len(cfg.DNSPublicResolvers) == 0 {
			log.Warn("DNS_PUBLIC_RESOLVER is off: DNS monitors for records other than A and AAAA need their own resolver, see docs/operations/ssrf.md")
		} else {
			resolvers := make([]string, len(cfg.DNSPublicResolvers))
			for i, r := range cfg.DNSPublicResolvers {
				resolvers[i] = r.String()
			}
			log.Info("DNS public resolvers", "resolvers", resolvers)
		}
	}
	checkEnv := &checker.Env{
		Dialer:    &checker.Dialer{Policy: policy},
		UserAgent: "Pulsequorum/" + version.Version,
		ICMPMode:  icmpMode,
		Now:       clock,

		DNSPublicResolvers: cfg.DNSPublicResolvers,
	}

	heartbeats, err := scheduler.NewHeartbeatWriter(ctx, metrics, nodeID, log)
	if err != nil {
		return err
	}
	ackRetain := cfg.ProbeAckRetain
	if ackRetain == 0 {
		ackRetain = time.Nanosecond
	}
	buf, err := probe.NewBuffer(ctx, probe.BufferOptions{
		Store:     metrics,
		NodeID:    nodeID,
		AckRetain: ackRetain,
		MaxAge:    cfg.ProbeBufferMaxAge,
		MaxBytes:  cfg.ProbeBufferMaxBytes,
		Now:       clock,
		Log:       log,
	})
	if err != nil {
		return err
	}

	sched := scheduler.New(scheduler.Options{
		Registry: registry,
		Env:      checkEnv,
		Sink:     heartbeats,
		Logger:   log,
		Observer: nodeMetrics,
		Now:      clock,
	})

	revoked, err := probe.NewRevokedVoters(cfg.DataDir)
	if err != nil {
		return err
	}
	client, err := probe.NewClient(probe.ClientOptions{
		NodeID:         nodeID,
		Name:           cfg.NodeName,
		Region:         cfg.NodeRegion,
		Labels:         cfg.NodeLabels,
		Capabilities:   capabilities,
		Version:        version.Version,
		Cert:           cert,
		Voters:         voters,
		Revoked:        revoked,
		Buffer:         buf,
		Metrics:        metrics,
		Sync:           sched,
		Policy:         policy,
		LearnedPolicy:  learnedPolicy,
		SessionTimeout: cfg.ProbeSessionTimeout,
		Clock:          clock,
		Log:            log,
	})
	if err != nil {
		return err
	}
	heartbeats.SetOnStored(client.NotifyNewHeartbeats)

	var bg sync.WaitGroup
	defer func() {
		stop(nil)
		bg.Wait()
	}()

	bg.Go(func() { metrics.DB().RunCheckpointer(ctx, CheckpointInterval, log) })
	bg.Go(func() { heartbeats.Run(ctx) })
	bg.Go(func() { sched.Run(ctx) })
	bg.Go(func() { buf.RunCleanup(ctx, time.Minute) })
	if cfg.MetricsAddr != "" {
		bg.Go(func() {
			if err := nodeMetrics.Serve(ctx, cfg.MetricsAddr, metricsToken, log); err != nil {
				log.Error("probe metrics endpoint failed", "addr", cfg.MetricsAddr, "err", err)
			}
		})
	}
	bg.Go(func() {
		if err := serveProbeHTTP(ctx, cfg, client.Ready, log); err != nil && ctx.Err() == nil {
			log.Error("probe HTTP health server failed", "addr", cfg.HTTPAddr, "err", err)
			stop(err)
		}
	})

	err = client.Run(ctx)
	if cause := context.Cause(ctx); cause != nil && !errors.Is(cause, context.Canceled) {
		return cause
	}
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

func detectProbeCapabilities(ctx context.Context, cfg config.Config, log *slog.Logger) (string, []string) {
	icmpMode, icmpErr := icmpcheck.DetectMode(ctx, cfg.ICMPMode)
	if icmpMode == icmpcheck.ModeOff && cfg.ICMPMode != icmpcheck.ModeOff {
		log.Warn("ICMP checks are unavailable on this probe; see docs/operations/icmp.md", "configured", cfg.ICMPMode, "err", icmpErr)
	} else {
		log.Info("ICMP mode", "mode", icmpMode)
	}
	capabilities := []string{httpcheck.ClientCertCapability, httpcheck.BodySecretsCapability, dnscheck.Capability}
	if icmpMode != icmpcheck.ModeOff {
		capabilities = append(capabilities, icmpcheck.Capability)
	}
	return icmpMode, capabilities
}

func serveProbeHTTP(ctx context.Context, cfg config.Config, ready func() error, log *slog.Logger) error {
	ln, err := net.Listen("tcp", cfg.HTTPAddr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", cfg.HTTPAddr, err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeProbeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		if err := ready(); err != nil {
			writeProbeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "not ready", "error": err.Error()})
			return
		}
		writeProbeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
	})

	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(ln) }()
	log.Info("probe health endpoint listening", "addr", ln.Addr().String())

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}

	// ctx is already cancelled here; keep its values but not its cancellation.
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cfg.ShutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return err
	}
	if err := <-errCh; !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func writeProbeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// voterPolicy selects the pre-join learned-voter filter and dial-time address
// policy for addresses outside CLUSTER_SEEDS (ADR 0049, F-85949ac199).
func voterPolicy(cfg config.Config, isPrivate bool) (func(string) bool, checker.AddressPolicy) {
	if cfg.ProbeAllowVotersSeeds {
		return probe.DenyAllLearnedFilter(), probe.DenyAllAddressPolicy()
	}
	if cfg.ProbeAllowVoters != nil {
		return probe.TargetsLearnedFilter(cfg.ProbeAllowVoters), probe.TargetsAddressPolicy(cfg.ProbeAllowVoters)
	}
	if isPrivate {
		if probe.AllSeedsPublic(cfg.ClusterSeeds) {
			return probe.PublicSeedLearnedFilter(cfg.ClusterSeeds), checker.BlockPrivate{}
		}
		return probe.DenyAllLearnedFilter(), probe.DenyAllAddressPolicy()
	}
	return nil, nil
}

// policyString shows an unset local policy setting as "unrestricted".
func policyString(s string) string {
	if s == "" {
		return "unrestricted"
	}
	return s
}

type pinnedProbeIdentity struct {
	NodeID   string `json:"nodeId"`
	Role     string `json:"role"`
	TenantID string `json:"tenantId"`
}

// pinProbeIdentity records the probe's role and tenant binding on first join
// and refuses to start if a later certificate changes it (audit #63).
func pinProbeIdentity(dataDir string, leaf *x509.Certificate) (pki.Identity, error) {
	if leaf == nil {
		return pki.Identity{}, errors.New("probe certificate is missing")
	}
	id, err := pki.IdentityOf(leaf)
	if err != nil || id.Role != pki.RoleProbe {
		return pki.Identity{}, errors.New("probe certificate does not carry a valid probe identity")
	}
	path := filepath.Join(dataDir, "probe", "identity.json")
	raw, err := os.ReadFile(path) //nolint:gosec // G304: path is under configured DataDir/probe/identity.json
	if err == nil {
		var saved pinnedProbeIdentity
		if err := json.Unmarshal(raw, &saved); err != nil {
			return pki.Identity{}, fmt.Errorf("parse pinned probe identity %s: %w", path, err)
		}
		if saved.NodeID != id.NodeID || saved.Role != string(id.Role) || saved.TenantID != id.TenantID {
			return pki.Identity{}, fmt.Errorf("probe certificate identity changed (pinned role=%q tenant=%q, got role=%q tenant=%q)",
				saved.Role, saved.TenantID, id.Role, id.TenantID)
		}
		return id, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return pki.Identity{}, fmt.Errorf("read pinned probe identity %s: %w", path, err)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return pki.Identity{}, fmt.Errorf("create %s: %w", dir, err)
	}
	data, err := json.MarshalIndent(pinnedProbeIdentity{
		NodeID:   id.NodeID,
		Role:     string(id.Role),
		TenantID: id.TenantID,
	}, "", "  ")
	if err != nil {
		return pki.Identity{}, fmt.Errorf("marshal probe identity: %w", err)
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(dir, "identity-*.tmp")
	if err != nil {
		return pki.Identity{}, fmt.Errorf("create temp probe identity file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return pki.Identity{}, err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return pki.Identity{}, err
	}
	if err := tmp.Close(); err != nil {
		return pki.Identity{}, err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return pki.Identity{}, err
	}
	cleanup = false
	return id, nil
}
