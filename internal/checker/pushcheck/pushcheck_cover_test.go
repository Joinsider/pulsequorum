// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package pushcheck

import (
	"encoding/json"
	"testing"
)

// TestCapabilityDeclarations: the push checker names its name and the
// capability it needs from the node and from the cluster.
func TestCapabilityDeclarations(t *testing.T) {
	t.Parallel()
	c := Checker{}
	if c.Name() != "Push" {
		t.Errorf("Name() = %q, want Push", c.Name())
	}
	if c.RequiredCapability() != Capability {
		t.Errorf("RequiredCapability() = %q, want %q", c.RequiredCapability(), Capability)
	}
	caps := c.RequiredClusterCapabilities(json.RawMessage(`{}`))
	if len(caps) != 1 || caps[0] != Capability {
		t.Errorf("RequiredClusterCapabilities() = %v, want [%s]", caps, Capability)
	}
}
