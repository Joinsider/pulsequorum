// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package httpcheck

import (
	"crypto/tls"
	"encoding/json"
	"errors"
	"net"
	"testing"

	"github.com/joinsider/pulsequorum/internal/checker"
)

// TestValidationFieldPointers: each rule reports the JSON pointer of the field
// it is about, so the UI can mark the right input.
func TestValidationFieldPointers(t *testing.T) {
	reg := checker.NewRegistry()
	reg.Register(&Checker{})
	tests := []struct {
		name  string
		cfg   string
		field string
	}{
		{"basic auth without user", `{"url":"https://a.test","auth":{"type":"basic","password":"p"}}`, "/auth/username"},
		{"bearer auth without token", `{"url":"https://a.test","auth":{"type":"bearer"}}`, "/auth/token"},
		{"header name with a space", `{"url":"https://a.test","headers":{"Bad Name":"v"}}`, "/headers/Bad Name"},
		{"header value with a line break", `{"url":"https://a.test","headers":{"X-A":"x\r\nInjected: 1"}}`, "/headers/X-A"},
		{"GET with a body", `{"url":"https://a.test","method":"GET","body":"x"}`, "/body"},
		{"HEAD with a keyword", `{"url":"https://a.test","method":"HEAD","keyword":{"value":"ok"}}`, "/method"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := reg.Validate(Type, json.RawMessage(tc.cfg))
			var verr *checker.ValidationError
			if !errors.As(err, &verr) {
				t.Fatalf("Validate = %v, want a ValidationError", err)
			}
			found := false
			for _, f := range verr.Fields {
				found = found || f.Field == tc.field
			}
			if !found {
				t.Errorf("fields = %+v, want %s", verr.Fields, tc.field)
			}
		})
	}
}

func TestValidHeaderName(t *testing.T) {
	t.Parallel()
	tests := map[string]bool{
		"X-Request-Id": true,
		"accept":       true,
		"":             false,
		"Has Space":    false,
		"Tab\tName":    false,
		"Quo\"te":      false,
		"Sep/arator":   false,
		"Brace{":       false,
		"Ünicode":      false,
	}
	for name, want := range tests {
		if got := validHeaderName(name); got != want {
			t.Errorf("validHeaderName(%q) = %v, want %v", name, got, want)
		}
	}
}

// TestParseStatusRanges: single codes and ranges are accepted within 100-599
// and lo <= hi; anything else is refused with the offending part named.
func TestParseStatusRanges(t *testing.T) {
	t.Parallel()
	good, err := parseStatusRanges("200-299, 301")
	if err != nil || len(good) != 2 || good[0] != (statusRange{200, 299}) || good[1] != (statusRange{301, 301}) {
		t.Fatalf("parseStatusRanges = %+v, %v", good, err)
	}
	bad := []string{"abc", "x-200", "200-y", "99", "600", "300-200", "100-600"}
	for _, s := range bad {
		if _, err := parseStatusRanges(s); err == nil {
			t.Errorf("parseStatusRanges(%q) accepted", s)
		}
	}
}

// TestRemoteAlertText: a TLS alert from the server is reported by its text
// without the "tls: " prefix; other errors give no alert.
func TestRemoteAlertText(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"alert value", tls.AlertError(116), "certificate required"},
		{"wrapped alert", errors.Join(errors.New("handshake"), tls.AlertError(40)), "handshake failure"},
		{"remote error operation", &net.OpError{Op: "remote error", Err: errors.New("tls: unknown certificate authority")}, "unknown certificate authority"},
		{"local error", &net.OpError{Op: "dial", Err: errors.New("refused")}, ""},
		{"plain error", errors.New("boom"), ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := remoteAlert(tc.err); got != tc.want {
				t.Errorf("remoteAlert = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestURLHost(t *testing.T) {
	t.Parallel()
	if got := urlHost("https://a.test:8443/health?x=1"); got != "a.test" {
		t.Errorf("urlHost = %q, want a.test", got)
	}
	if got := urlHost("https://[2001:db8::1]:8443/"); got != "2001:db8::1" {
		t.Errorf("urlHost IPv6 = %q", got)
	}
	if got := urlHost("https://%zz/"); got != "" {
		t.Errorf("urlHost of a broken URL = %q, want empty", got)
	}
}
