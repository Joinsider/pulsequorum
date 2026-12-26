// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/cluster"
	"github.com/joinsider/pulsequorum/internal/config"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/store"
	"github.com/joinsider/pulsequorum/internal/store/sqlite"
)

// oidcStubTenants answers every tenant lookup with "not found".
type oidcStubTenants struct{}

func (oidcStubTenants) GetTenant(context.Context, string) (store.Tenant, error) {
	return store.Tenant{}, store.ErrNotFound
}

func (oidcStubTenants) GetTenantByOrg(context.Context, string) (store.Tenant, error) {
	return store.Tenant{}, store.ErrNotFound
}

// oidcCountingMetrics counts the callbacks of the authenticator.
type oidcCountingMetrics struct {
	mu                                  sync.Mutex
	jwks, userinfoCalls, userinfoFailed int
}

func (m *oidcCountingMetrics) JWKSFetchFailed() { m.mu.Lock(); m.jwks++; m.mu.Unlock() }
func (m *oidcCountingMetrics) UserInfoCalled()  { m.mu.Lock(); m.userinfoCalls++; m.mu.Unlock() }
func (m *oidcCountingMetrics) UserInfoFailed()  { m.mu.Lock(); m.userinfoFailed++; m.mu.Unlock() }

// oidcApplier records the commands of the automatic provisioning.
type oidcApplier struct {
	mu   sync.Mutex
	cmds []*pb.Command
}

func (a *oidcApplier) Apply(_ context.Context, cmd *pb.Command) (cluster.ApplyResult, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.cmds = append(a.cmds, cmd)
	return cluster.ApplyResult{}, nil
}

func oidcTestLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// oidcTestConfig is a valid generic OIDC configuration; tests change one field.
func oidcTestConfig(t *testing.T) config.Config {
	t.Helper()
	return config.Config{
		DataDir: t.TempDir(),
		OIDC: config.OIDCConfig{
			Profile:     config.ProfileGeneric,
			Issuer:      "https://issuer.example.test",
			Audience:    "pulsequorum",
			ClientIDs:   []string{"spa"},
			Algorithms:  []string{"ES256"},
			MaxTokenTTL: 15 * time.Minute,
			RolesSource: config.RolesSourceAccessToken,
			RoleMap:     map[string]string{"admins": "admin"},
		},
	}
}

// TestNewOIDCBuildsKeysAndAuthenticator: a valid configuration of each profile
// and roles source yields a key set and an authenticator, without any network
// access (keys are loaded in the background).
func TestNewOIDCBuildsKeysAndAuthenticator(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(c *config.Config)
	}{
		{"generic with access token roles", func(*config.Config) {}},
		{"generic with userinfo roles and default role", func(c *config.Config) {
			c.OIDC.RolesSource = config.RolesSourceUserInfo
			c.OIDC.DefaultRole = "viewer"
		}},
		{"generic with long token lifetime", func(c *config.Config) { c.OIDC.MaxTokenTTL = time.Hour }},
		{"zitadel single tenancy", func(c *config.Config) {
			c.OIDC.Profile = config.ProfileZitadel
			c.OIDC.Tenancy = config.TenancySingle
		}},
		{"zitadel multi tenancy with provisioning", func(c *config.Config) {
			c.OIDC.Profile = config.ProfileZitadel
			c.OIDC.Tenancy = config.TenancyMulti
			c.OIDC.AutoProvision = true
			c.OIDC.AutoProvisionPlan = "standard"
			c.OIDC.AutoProvisionMax = 10
		}},
		{"insecure http issuer for development", func(c *config.Config) {
			c.OIDC.Issuer = "http://127.0.0.1:9"
			c.OIDC.InsecureHTTP = true
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := oidcTestConfig(t)
			tc.mutate(&cfg)
			m := &oidcCountingMetrics{}
			keys, authn, err := newOIDC(cfg, oidcTestLog(), oidcStubTenants{}, time.Now, m, &oidcApplier{})
			if err != nil {
				t.Fatalf("newOIDC: %v", err)
			}
			if keys == nil || authn == nil {
				t.Fatalf("keys %v, authenticator %v; want both", keys, authn)
			}
			if keys.Ready() {
				t.Error("key set is ready before any key was loaded")
			}
		})
	}
}

// TestNewOIDCRefusesInvalidConfiguration: each broken setting stops the start
// with an error that names the problem; nothing is built.
func TestNewOIDCRefusesInvalidConfiguration(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(c *config.Config)
		wantErr string
	}{
		{"no issuer", func(c *config.Config) { c.OIDC.Issuer = "" }, "issuer is required"},
		{"unknown signature algorithm", func(c *config.Config) { c.OIDC.Algorithms = []string{"HS256"} }, "HS256"},
		{"no audience", func(c *config.Config) { c.OIDC.Audience = "" }, "issuer, audience and client IDs are required"},
		{"no client IDs", func(c *config.Config) { c.OIDC.ClientIDs = nil }, "client IDs are required"},
		{"no token lifetime", func(c *config.Config) { c.OIDC.MaxTokenTTL = 0 }, "maximum token lifetime is required"},
		{"automatic provisioning without a plan", func(c *config.Config) {
			c.OIDC.Profile = config.ProfileZitadel
			c.OIDC.Tenancy = config.TenancyMulti
			c.OIDC.AutoProvision = true
			c.OIDC.AutoProvisionMax = 1
		}, "invalid plan"},
		{"automatic provisioning without a maximum", func(c *config.Config) {
			c.OIDC.Profile = config.ProfileZitadel
			c.OIDC.Tenancy = config.TenancyMulti
			c.OIDC.AutoProvision = true
			c.OIDC.AutoProvisionPlan = "standard"
		}, "at least 1"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := oidcTestConfig(t)
			tc.mutate(&cfg)
			keys, authn, err := newOIDC(cfg, oidcTestLog(), oidcStubTenants{}, time.Now, &oidcCountingMetrics{}, &oidcApplier{})
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("newOIDC = %v, %v, %v; want an error containing %q", keys, authn, err, tc.wantErr)
			}
		})
	}
}

// TestRunOIDCKeysStopsWithContext: a context that is already done ends the key
// loading and refresh without reporting a key error.
func TestRunOIDCKeysStopsWithContext(t *testing.T) {
	cfg := oidcTestConfig(t)
	keys, _, err := newOIDC(cfg, oidcTestLog(), oidcStubTenants{}, time.Now, &oidcCountingMetrics{}, &oidcApplier{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := make(chan struct{})
	go func() {
		runOIDCKeys(ctx, keys, oidcTestLog())
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("runOIDCKeys did not return for a done context")
	}
}

// TestOIDCReadinessNeedsKeys: without loaded keys the node is not ready, and
// the wrapped check is not consulted.
func TestOIDCReadinessNeedsKeys(t *testing.T) {
	cfg := oidcTestConfig(t)
	keys, _, err := newOIDC(cfg, oidcTestLog(), oidcStubTenants{}, time.Now, &oidcCountingMetrics{}, &oidcApplier{})
	if err != nil {
		t.Fatal(err)
	}
	called := false
	ready := oidcReadiness(func() error { called = true; return nil }, keys)
	if err := ready(); err == nil {
		t.Fatal("readiness without keys = nil, want ErrNoKeys")
	}
	if called {
		t.Error("the wrapped readiness check ran without keys")
	}
}

// TestWatchProvisionPlanReturnsWhenPlanExists: an existing plan ends the watch
// at once, and an absent plan ends it when the context is done.
func TestWatchProvisionPlanReturnsWhenPlanExists(t *testing.T) {
	ctx := context.Background()
	state, err := sqlite.OpenState(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	limits, _ := json.Marshal(map[string]int{"monitors": 10})
	if err := state.Update(ctx, func(tx store.StateTx) error {
		return tx.PutPlan(ctx, store.Plan{ID: "standard", Name: "Standard", Limits: limits})
	}); err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})
	go func() {
		watchProvisionPlan(ctx, oidcTestLog(), state, "standard")
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("watchProvisionPlan did not return for an existing plan")
	}

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	watchProvisionPlan(cancelled, oidcTestLog(), state, "missing-plan")
}
