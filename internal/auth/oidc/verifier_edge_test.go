// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package oidc

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/auth"
	"github.com/joinsider/pulsequorum/internal/store"
)

// brokenTenants fails every lookup, as a store outage would.
type brokenTenants struct{}

func (brokenTenants) GetTenant(context.Context, string) (store.Tenant, error) {
	return store.Tenant{}, errors.New("store unavailable")
}

func (brokenTenants) GetTenantByOrg(context.Context, string) (store.Tenant, error) {
	return store.Tenant{}, errors.New("store unavailable")
}

func TestNewAuthenticatorRequiresEveryOption(t *testing.T) {
	h := newHarness(t)
	valid := func() Options {
		return Options{
			Issuer: h.idp.Issuer(), Audience: "project-1", ClientIDs: []string{"spa"},
			Algorithms: []string{AlgRS256}, MaxTokenTTL: time.Hour, Keys: h.keys,
			Profile: Generic{TenantID: "default", RolesClaim: "roles"}, Tenants: fakeTenants{},
		}
	}
	if _, err := NewAuthenticator(valid()); err != nil {
		t.Fatalf("valid options rejected: %v", err)
	}
	tests := map[string]func(o *Options){
		"issuer":      func(o *Options) { o.Issuer = "" },
		"audience":    func(o *Options) { o.Audience = "" },
		"client IDs":  func(o *Options) { o.ClientIDs = nil },
		"token TTL":   func(o *Options) { o.MaxTokenTTL = 0 },
		"profile":     func(o *Options) { o.Profile = nil },
		"tenants":     func(o *Options) { o.Tenants = nil },
		"keys":        func(o *Options) { o.Keys = nil },
		"algorithms":  func(o *Options) { o.Algorithms = nil },
		"unsupported": func(o *Options) { o.Algorithms = []string{"HS256"} },
	}
	for name, mut := range tests {
		o := valid()
		mut(&o)
		if _, err := NewAuthenticator(o); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestTenantChecksFailClosed(t *testing.T) {
	h := newHarness(t)
	token := h.idp.Sign(h.claims())

	// A store outage is 503, not 403: the user may be fine.
	h.authn.opts.Tenants = brokenTenants{}
	if _, err := h.authenticate(token); !errors.Is(err, auth.ErrAuthUnavailable) {
		t.Fatalf("tenant lookup outage: err = %v, want ErrAuthUnavailable", err)
	}

	// A tenant that does not exist is 403.
	h.authn.opts.Tenants = fakeTenants{}
	if _, err := h.authenticate(token); !errors.Is(err, auth.ErrForbidden) {
		t.Fatalf("unknown tenant: err = %v, want ErrForbidden", err)
	}

	// The reserved system tenant and a missing tenant claim are 403 too.
	for _, tenantID := range []string{store.SystemTenantID, ""} {
		if err := h.authn.checkTenant(t.Context(), tenantID); !errors.Is(err, auth.ErrForbidden) {
			t.Errorf("tenant %q: err = %v, want ErrForbidden", tenantID, err)
		}
	}
}

func TestDenyKeepsUnavailableAndForbiddenErrors(t *testing.T) {
	h := newHarness(t)
	a := h.authn
	if _, err := a.deny("u", auth.ErrAuthUnavailable); !errors.Is(err, auth.ErrAuthUnavailable) {
		t.Errorf("unavailable: %v", err)
	}
	if _, err := a.deny("u", auth.ErrForbidden); !errors.Is(err, auth.ErrForbidden) {
		t.Errorf("forbidden: %v", err)
	}
	if _, err := a.deny("u", errors.New("other")); !errors.Is(err, auth.ErrForbidden) {
		t.Errorf("other error must map to forbidden: %v", err)
	}
}
