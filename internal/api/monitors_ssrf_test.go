// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package api

import (
	"net/http"
	"testing"

	"github.com/joinsider/pulsequorum/internal/api/gen"
	"github.com/joinsider/pulsequorum/internal/checker"
)

// TestSSRFPolicyOnRejectsBlockedTarget checks that a monitor whose host is
// blocked by the address policy is refused when it is saved (ADR 0030).
func TestSSRFPolicyOnRejectsBlockedTarget(t *testing.T) {
	t.Parallel()
	e := newEnvTweaked(t, false, func(d *Deps) { d.SSRFPolicy = checker.BlockPrivate{} })

	res := e.do("POST", "/api/v1/monitors", editor, httpMonitor("x", "http://169.254.169.254/"))
	if res.code != http.StatusUnprocessableEntity {
		t.Fatalf("create = %d %s", res.code, res.body)
	}
	assertProblemField(t, decode[gen.Problem](t, res), "/config/url")

	if res := e.do("POST", "/api/v1/monitors", editor, httpMonitor("x", "https://example.com/")); res.code != http.StatusCreated {
		t.Errorf("public host: create = %d %s", res.code, res.body)
	}
}

// TestSSRFPolicyOffAcceptsBlockedTarget checks that without a policy the same
// host is accepted, while the notation rules still apply.
func TestSSRFPolicyOffAcceptsBlockedTarget(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	if res := e.do("POST", "/api/v1/monitors", editor, httpMonitor("x", "http://169.254.169.254/")); res.code != http.StatusCreated {
		t.Errorf("policy off: create = %d %s", res.code, res.body)
	}

	res := e.do("POST", "/api/v1/monitors", editor, httpMonitor("x", "http://0x7f.1/"))
	if res.code != http.StatusUnprocessableEntity {
		t.Fatalf("notation: create = %d %s", res.code, res.body)
	}
	assertProblemField(t, decode[gen.Problem](t, res), "/config/url")
}

// assertProblemField fails unless the problem lists field.
func assertProblemField(t *testing.T, p gen.Problem, field string) {
	t.Helper()
	if p.Errors == nil {
		t.Fatalf("problem has no field errors, want %s", field)
	}
	for _, f := range *p.Errors {
		if f.Field == field {
			return
		}
	}
	t.Errorf("errors = %+v, want field %s", *p.Errors, field)
}

// TestSSRFPolicyRequiresPublicResolver: with protection on, records other than
// A and AAAA are not looked up through the system resolver (ADR 0049).
func TestSSRFPolicyRequiresPublicResolver(t *testing.T) {
	t.Parallel()
	monitor := func(cfg map[string]any) map[string]any {
		cfg["hostname"] = "example.com"
		return map[string]any{"name": "dns", "type": "dns", "intervalSeconds": 60, "config": cfg}
	}
	for _, public := range []bool{false, true} {
		e := newEnvTweaked(t, false, func(d *Deps) {
			d.SSRFPolicy = checker.BlockPrivate{}
			d.DNSPublicResolver = public
		})
		want := http.StatusUnprocessableEntity
		if public {
			want = http.StatusCreated
		}
		res := e.do("POST", "/api/v1/monitors", editor, monitor(map[string]any{"recordType": "MX"}))
		if res.code != want {
			t.Errorf("MX, public resolver %v = %d %s", public, res.code, res.body)
		}
		for _, cfg := range []map[string]any{{"recordType": "A"}, {"recordType": "MX", "resolver": "9.9.9.9"}} {
			if res := e.do("POST", "/api/v1/monitors", editor, monitor(cfg)); res.code != http.StatusCreated {
				t.Errorf("%v = %d %s", cfg, res.code, res.body)
			}
		}
	}
}
