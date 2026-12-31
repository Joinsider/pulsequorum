// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package config

import (
	"testing"
)

func TestMasterKeysConflictCoverage(t *testing.T) {
	t.Parallel()
	var cfg Config
	errs := loadSecurity(
		func(k, d string) string {
			if k == "MASTER_KEY_FILE" || k == "MASTER_KEY_PREVIOUS_FILE" {
				return "/tmp/key"
			}
			return d
		},
		func(k string) string {
			if k == "MASTER_KEY" || k == "MASTER_KEY_PREVIOUS" {
				return "abc"
			}
			return ""
		},
		&cfg,
	)
	if len(errs) < 2 {
		t.Fatalf("expected conflict errors for both master key pairs, got %v", errs)
	}
	mk := cfg.MasterKeys()
	if mk.Key != "abc" || mk.KeyFile != "/tmp/key" || mk.Previous != "abc" || mk.PreviousFile != "/tmp/key" {
		t.Fatalf("MasterKeys() = %+v", mk)
	}
}
