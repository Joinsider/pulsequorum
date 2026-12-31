// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package webfront

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
	"unicode"

	"github.com/joinsider/pulsequorum/internal/publicorigin"
)

// Config is the runtime configuration served as /config.json next to the SPA.
type Config struct {
	// Nodes lists the backend origins the SPA may use; empty means "same
	// origin as the page" without failover (ADR 0036).
	Nodes []string   `json:"nodes"`
	Auth  AuthConfig `json:"auth"`
}

// AuthConfig tells the SPA how to authenticate.
type AuthConfig struct {
	Mode string `json:"mode"`
	// Issuer, ClientID and Scopes are set in oidc mode only (ADR 0027).
	Issuer   string   `json:"issuer,omitempty"`
	ClientID string   `json:"clientId,omitempty"`
	Scopes   []string `json:"scopes,omitempty"`
	// Resource is sent as the resource parameter of the authorization request
	// (RFC 8707, ADR 0050); empty sends none.
	Resource string `json:"resource,omitempty"`
}

// ValidResource reports whether raw can be used as a resource indicator: an
// absolute URI without fragment (RFC 8707, section 2).
func ValidResource(raw string) bool {
	if strings.ContainsFunc(raw, unicode.IsSpace) || strings.Contains(raw, "#") {
		return false
	}
	u, err := url.Parse(raw)
	return err == nil && u.IsAbs() && (u.Host != "" || u.Opaque != "")
}

// ParseNodes reads a comma-separated list of node URLs (FRONTEND_NODES) for
// an external frontend. Every entry must pass publicorigin.Normalize;
// unlike the registry, an invalid entry is an error, because the operator
// wrote it. Duplicates are dropped, the order is kept.
func ParseNodes(raw string) ([]string, error) {
	out := []string{}
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		o, err := publicorigin.Normalize(entry)
		if err != nil {
			return nil, fmt.Errorf("node %q: %w", entry, err)
		}
		if !slices.Contains(out, o) {
			out = append(out, o)
		}
	}
	return out, nil
}
