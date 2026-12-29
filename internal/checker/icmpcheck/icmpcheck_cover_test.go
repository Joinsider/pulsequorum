// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package icmpcheck

import (
	"context"
	"encoding/json"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/checker"
)

func TestCheckerIdentity(t *testing.T) {
	c := &Checker{}
	if c.Name() != "ICMP (Ping)" || c.Type() != Type {
		t.Errorf("name/type = %q/%q", c.Name(), c.Type())
	}
}

// TestParseDefaults: a configuration without the optional fields gets the
// documented defaults; given values are kept.
func TestParseDefaults(t *testing.T) {
	t.Parallel()
	def, err := parse(json.RawMessage(`{"host":"192.0.2.1"}`))
	if err != nil {
		t.Fatal(err)
	}
	if def.Count != 3 || def.IntervalMs != 250 || def.MaxPacketLossPercent == nil || *def.MaxPacketLossPercent != 100 {
		t.Errorf("defaults = count %d, interval %d, loss %v", def.Count, def.IntervalMs, def.MaxPacketLossPercent)
	}
	given, err := parse(json.RawMessage(`{"host":"192.0.2.1","count":5,"intervalMs":400,"maxPacketLossPercent":0}`))
	if err != nil {
		t.Fatal(err)
	}
	if given.Count != 5 || given.IntervalMs != 400 || *given.MaxPacketLossPercent != 0 {
		t.Errorf("given = count %d, interval %d, loss %d", given.Count, given.IntervalMs, *given.MaxPacketLossPercent)
	}
}

// TestParseRejectsBrokenConfig: unknown fields and wrong types are decode
// errors, so a typo never silently falls back to a default.
func TestParseRejectsBrokenConfig(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{`{"host":"x","cuont":3}`, `{"host":5}`, `[]`, `{`} {
		if _, err := parse(json.RawMessage(raw)); err == nil {
			t.Errorf("parse(%s) accepted", raw)
		}
	}
}

func TestTargetsListsHost(t *testing.T) {
	t.Parallel()
	c := &Checker{}
	targets, err := c.Targets(json.RawMessage(`{"host":"192.0.2.7"}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(targets) != 1 || targets[0].Field != "/host" || targets[0].Host != "192.0.2.7" {
		t.Errorf("targets = %+v", targets)
	}
	if _, err := c.Targets(json.RawMessage(`{"host":"x","bogus":1}`)); err == nil {
		t.Error("targets of a broken configuration did not fail")
	}
}

// TestValidateNumericHosts: non-canonical IP notations are refused, canonical
// addresses and names pass.
func TestValidateNumericHosts(t *testing.T) {
	t.Parallel()
	c := &Checker{}
	tests := []struct {
		host string
		ok   bool
	}{
		{"192.0.2.1", true},
		{"2001:db8::1", true},
		{"example.test", true},
		{"0x7f.0.0.1", false},
		{"2852039166", false},
		{"1.2.3", false},
	}
	for _, tc := range tests {
		raw, _ := json.Marshal(map[string]any{"host": tc.host})
		err := c.Validate(raw)
		if (err == nil) != tc.ok {
			t.Errorf("Validate(%q) = %v, want ok=%v", tc.host, err, tc.ok)
		}
	}
}

// TestResolveLiteralsAndLocalhost: IP literals are returned unmapped without a
// lookup, and "localhost" resolves through the local hosts file only.
func TestResolveLiteralsAndLocalhost(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tests := []struct {
		name, host, family string
		want               string
	}{
		{"IPv4 literal", "192.0.2.9", "", "192.0.2.9"},
		{"mapped IPv6 literal", "::ffff:192.0.2.9", "", "192.0.2.9"},
		{"IPv6 literal", "2001:db8::5", "ipv6", "2001:db8::5"},
		{"localhost over IPv4", "localhost", "ipv4", "127.0.0.1"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolve(ctx, tc.host, tc.family)
			if err != nil {
				t.Skipf("local resolution unavailable: %v", err)
			}
			if got != netip.MustParseAddr(tc.want) {
				t.Errorf("resolve(%q) = %s, want %s", tc.host, got, tc.want)
			}
		})
	}
}

// TestCheckRefusesBrokenConfigAndMissingMode: the failures before any packet
// is sent are DOWN with a message that names the cause.
func TestCheckRefusesBrokenConfigAndMissingMode(t *testing.T) {
	t.Parallel()
	env := &checker.Env{Dialer: &checker.Dialer{}, ICMPMode: ModeUnprivileged}
	res := (&Checker{}).Check(context.Background(), env, json.RawMessage(`{"hots":"x"}`))
	if res.Status != checker.StatusDown || res.ErrorClass != checker.ClassInternal || res.Message == "" {
		t.Errorf("broken config = %s/%s %q", res.Status, res.ErrorClass, res.Message)
	}
	for _, mode := range []string{ModeOff, ""} {
		env := &checker.Env{Dialer: &checker.Dialer{}, ICMPMode: mode}
		res := (&Checker{}).Check(context.Background(), env, json.RawMessage(`{"host":"192.0.2.1"}`))
		if res.Status != checker.StatusDown || res.ErrorClass != checker.ClassInternal {
			t.Errorf("mode %q = %s/%s", mode, res.Status, res.ErrorClass)
		}
	}
}

// TestCheckBlocksPrivateLiteralBeforeSending: an address the policy refuses is
// reported as SSRF-blocked without leaking the resolved IP, with no packet sent.
func TestCheckBlocksPrivateLiteralBeforeSending(t *testing.T) {
	t.Parallel()
	env := &checker.Env{Dialer: &checker.Dialer{Policy: checker.BlockPrivate{}}, ICMPMode: ModeUnprivileged}
	res := (&Checker{}).Check(context.Background(), env, json.RawMessage(`{"host":"10.1.2.3"}`))
	if res.ErrorClass != checker.ClassSSRFBlocked {
		t.Fatalf("result = %s/%s %s", res.Status, res.ErrorClass, res.Message)
	}
	if _, leaked := res.Details["resolvedIp"]; leaked {
		t.Errorf("details = %v, resolvedIp must not be exposed on SSRF block", res.Details)
	}
	if strings.Contains(res.Message, "10.1.2.3") {
		t.Errorf("message leaked blocked IP: %q", res.Message)
	}
}

// TestDetectModeConfigured: a fixed mode is either usable (and returned) or
// reported as unavailable with an error; never both nothing and no error.
func TestDetectModeConfigured(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{ModePrivileged, ModeUnprivileged} {
		got, err := DetectMode(context.Background(), mode)
		switch {
		case got == ModeOff && err == nil:
			t.Errorf("%s: ModeOff without an error", mode)
		case got != ModeOff && (err != nil || got != mode):
			t.Errorf("%s: got %s, %v", mode, got, err)
		}
	}
}
