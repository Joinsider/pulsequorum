// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

// Package pushcheck implements the push monitor type (ADR 0045): the monitored
// system reports to the cluster, and a missing report is the failure. It opens
// no connection; it compares the newest replicated push with its deadline.
package pushcheck

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/joinsider/pulsequorum/internal/checker"
)

const (
	// Type is the monitor type key; it equals cluster.PushMonitorType.
	Type = "push"
	// Capability is announced by voters only: probes do not know the
	// replicated state. During a rolling update it also marks the voters that
	// know the type.
	Capability = "push-monitor"
)

const (
	defaultPeriodSeconds = 3600
	defaultGraceSeconds  = 300
	// After an outage a node waits before it judges, so that pushes queued on
	// other voters are stored first.
	minSettle = 15 * time.Second
	maxSettle = 60 * time.Second
)

// Config is the push monitor configuration.
type Config struct {
	PeriodSeconds int  `json:"periodSeconds"`
	GraceSeconds  *int `json:"graceSeconds,omitempty"`
}

const schemaJSON = `{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "title": "Push",
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "periodSeconds": {"type": "integer", "minimum": 30, "maximum": 2678400, "default": 3600, "description": "Expected time between two pushes in seconds"},
    "graceSeconds": {"type": "integer", "minimum": 0, "maximum": 86400, "default": 300, "description": "Extra time before a missing push counts as a failure"}
  }
}`

// Checker judges push monitors.
type Checker struct{}

var (
	_ checker.Checker                   = Checker{}
	_ checker.CapabilityRequirer        = Checker{}
	_ checker.ClusterCapabilityRequirer = Checker{}
)

func init() { checker.Default.Register(Checker{}) }

// Type implements checker.Checker.
func (Checker) Type() string { return Type }

// Name implements checker.Checker.
func (Checker) Name() string { return "Push" }

// ConfigSchema implements checker.Checker.
func (Checker) ConfigSchema() json.RawMessage { return json.RawMessage(schemaJSON) }

// RequiredCapability implements checker.CapabilityRequirer.
func (Checker) RequiredCapability() string { return Capability }

// RequiredClusterCapabilities implements checker.ClusterCapabilityRequirer.
func (Checker) RequiredClusterCapabilities(json.RawMessage) []string { return []string{Capability} }

// Validate implements checker.Checker; the schema covers all rules.
func (Checker) Validate(cfg json.RawMessage) error {
	_, _, err := parse(cfg)
	return err
}

func parse(raw json.RawMessage) (period, grace time.Duration, err error) {
	cfg := Config{PeriodSeconds: defaultPeriodSeconds}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return 0, 0, fmt.Errorf("push configuration: %w", err)
	}
	graceSeconds := defaultGraceSeconds
	if cfg.GraceSeconds != nil {
		graceSeconds = *cfg.GraceSeconds
	}
	return time.Duration(cfg.PeriodSeconds) * time.Second, time.Duration(graceSeconds) * time.Second, nil
}

// Check implements checker.Checker.
func (Checker) Check(ctx context.Context, env *checker.Env, raw json.RawMessage) checker.Result {
	period, grace, err := parse(raw)
	if err != nil {
		return checker.Result{Status: checker.StatusDown, ErrorClass: checker.ClassInternal, Message: err.Error()}
	}
	tenantID, monitorID, ok := checker.MonitorFrom(ctx)
	if !ok || env.Pushes == nil {
		return none("this node does not receive pushes")
	}
	st, err := env.Pushes.PushState(ctx, tenantID, monitorID)
	if err != nil {
		// A local read error says nothing about the sender.
		return none("the push state cannot be read")
	}
	if st.SyncedFor < min(max(grace, minSettle), maxSettle) {
		return none("this node is not in sync with the cluster yet")
	}
	if st.Last.IsZero() {
		return none("no push received yet")
	}
	details := map[string]any{"lastPushAt": st.Last.UTC().Format(time.RFC3339)}
	if st.Down {
		msg := checker.SanitizeMessage(st.Message)
		if msg == "" {
			msg = "the sender reported a failure"
		}
		return checker.Result{Status: checker.StatusDown, ErrorClass: checker.ClassAssertion, Message: msg, Details: details}
	}
	now := time.Now
	if env.Now != nil {
		now = env.Now
	}
	if age := now().Sub(st.Last); age > period+grace {
		return checker.Result{
			Status: checker.StatusDown, ErrorClass: checker.ClassTimeout, Details: details,
			Message: fmt.Sprintf("no push received for %s, expected every %s", age.Truncate(time.Second), period),
		}
	}
	return checker.Result{Status: checker.StatusUp, Message: checker.SanitizeMessage(st.Message), Details: details}
}

func none(msg string) checker.Result {
	return checker.Result{Status: checker.StatusNone, Message: msg}
}
