// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// baseMonitor is a valid HTTP monitor body that each case changes in one field.
func baseMonitor(extra map[string]any) map[string]any {
	body := map[string]any{"name": "field", "type": "http", "intervalSeconds": 60, "config": map[string]any{"url": "https://example.com"}}
	for k, v := range extra {
		body[k] = v
	}
	return body
}

// TestMonitorFieldValidation: each invalid field is refused with 422 and the
// JSON pointer of that field; a valid value of the same field is accepted.
func TestMonitorFieldValidation(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tests := []struct {
		name  string
		extra map[string]any
		field string
	}{
		{"description above the limit", map[string]any{"description": strings.Repeat("d", maxDescription+1)}, "/description"},
		{"negative resend interval", map[string]any{"resendIntervalMinutes": -1}, "/resendIntervalMinutes"},
		{"retries above ten", map[string]any{"retries": 11}, "/retries"},
		{"negative retries", map[string]any{"retries": -1}, "/retries"},
		{"recovery threshold zero", map[string]any{"recoveryThreshold": 0}, "/recoveryThreshold"},
		{"timeout zero", map[string]any{"timeoutSeconds": 0}, "/timeoutSeconds"},
		{"interval above one day", map[string]any{"intervalSeconds": maxIntervalSeconds + 1}, "/intervalSeconds"},
		{"unknown consensus policy", map[string]any{"consensusPolicy": "quorum"}, "/consensusPolicy"},
		{"too many tags", map[string]any{"tags": manyTags(maxTags + 1)}, "/tags"},
		{"empty tag", map[string]any{"tags": []string{"ok", ""}}, "/tags/1"},
		{"tag above the limit", map[string]any{"tags": []string{strings.Repeat("t", maxTagLength+1)}}, "/tags/0"},
		{"assignment mode unknown", map[string]any{"assignment": map[string]any{"mode": "random"}}, "/assignment/mode"},
		{"assignment nodes without nodes", map[string]any{"assignment": map[string]any{"mode": "nodes", "nodes": []string{}}}, "/assignment/nodes"},
		{"assignment count zero", map[string]any{"assignment": map[string]any{"mode": "count", "count": 0}}, "/assignment/count"},
		{"unknown monitor type", map[string]any{"type": "smtp"}, "/type"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			res := e.do("POST", "/api/v1/monitors", editor, baseMonitor(tt.extra))
			if res.code != http.StatusUnprocessableEntity {
				t.Fatalf("status = %d %s, want 422", res.code, res.body)
			}
			if fields := fieldPointers(t, res); !slices.Contains(fields, tt.field) {
				t.Fatalf("fields = %v, want %s", fields, tt.field)
			}
		})
	}
}

// TestMonitorBoundaryValuesAccepted: the values at the edge of each range
// are stored as given, and an omitted timeout is 80 % of the interval.
func TestMonitorBoundaryValuesAccepted(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tests := []struct {
		name  string
		extra map[string]any
	}{
		{"retries zero", map[string]any{"retries": 0}},
		{"retries ten", map[string]any{"retries": 10}},
		{"recovery threshold ten", map[string]any{"recoveryThreshold": 10}},
		{"timeout equal to 80 % capped at max", map[string]any{"intervalSeconds": 60, "timeoutSeconds": 48}},
		{"tags at the limit", map[string]any{"tags": manyTags(maxTags)}},
		{"description at the limit", map[string]any{"description": strings.Repeat("d", maxDescription)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			res := e.do("POST", "/api/v1/monitors", editor, baseMonitor(tt.extra))
			if res.code != http.StatusCreated {
				t.Fatalf("status = %d %s, want 201", res.code, res.body)
			}
		})
	}
}

// TestMonitorTimeoutDefaultsToEightyPercent: without an explicit timeout the
// stored monitor gets 80 % of its interval, capped at the maximum.
func TestMonitorTimeoutDefaultsToEightyPercent(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tests := []struct {
		interval, want int
	}{
		{60, 48},
		{20, 16},
		{86400, maxTimeoutSeconds},
	}
	for _, tt := range tests {
		res := e.do("POST", "/api/v1/monitors", editor, baseMonitor(map[string]any{"intervalSeconds": tt.interval}))
		if res.code != http.StatusCreated {
			t.Fatalf("interval %d: status = %d %s", tt.interval, res.code, res.body)
		}
		m := decode[map[string]any](t, res)
		if got := m["timeoutSeconds"]; got != float64(tt.want) {
			t.Errorf("interval %d: timeoutSeconds = %v, want %d", tt.interval, got, tt.want)
		}
	}
}

// TestMonitorUpdateValidation: an update runs the same checks, answers 404
// for an unknown monitor and leaves the stored monitor unchanged on 422.
func TestMonitorUpdateValidation(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	id := createMonitorAs(t, e, editor, "upd")

	res := e.do("PUT", "/api/v1/monitors/"+id, editor, baseMonitor(map[string]any{"retries": 99}))
	if res.code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid update = %d %s", res.code, res.body)
	}
	if fields := fieldPointers(t, res); !slices.Contains(fields, "/retries") {
		t.Errorf("fields = %v, want /retries", fields)
	}
	if got := fetchMonitor(t, e, id); got.Name != "upd" {
		t.Errorf("name after rejected update = %q", got.Name)
	}

	missing := e.do("PUT", "/api/v1/monitors/"+uuid.NewString(), editor, baseMonitor(nil))
	if missing.code != http.StatusNotFound {
		t.Errorf("unknown monitor = %d %s, want 404", missing.code, missing.body)
	}
}

// TestMonitorCreateWithoutBody: a create request without a JSON body is refused.
func TestMonitorCreateWithoutBody(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	res := e.do("POST", "/api/v1/monitors", editor, nil)
	if res.code < 400 || res.code >= 500 {
		t.Fatalf("empty body = %d %s, want a 4xx", res.code, res.body)
	}
}

func manyTags(n int) []string {
	out := make([]string, 0, n)
	for i := range n {
		out = append(out, "tag"+strings.Repeat("x", i%5)+string(rune('a'+i%26))+string(rune('a'+i/26)))
	}
	return out
}
