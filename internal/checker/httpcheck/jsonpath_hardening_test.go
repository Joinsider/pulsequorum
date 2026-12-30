// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package httpcheck

import (
	"strings"
	"testing"
)

func TestStreamingJSONPathBounds(t *testing.T) {
	t.Parallel()
	// Large skipped array followed by target key must resolve cleanly.
	doc := `{"skip":[` + strings.Repeat(`{"a":1,"b":"xxxxxx"},`, 5000) + `1],"target":"ok"}`
	got, err := lookup([]byte(doc), "$.target")
	if err != nil || got != "ok" {
		t.Fatalf("lookup large doc = (%q, %v), want ('ok', nil)", got, err)
	}

	// Nesting depth > maxJSONDepth is rejected.
	deep := strings.Repeat(`{"a":`, maxJSONDepth+5) + `1` + strings.Repeat(`}`, maxJSONDepth+5)
	if _, err := lookup([]byte(deep), "$.missing"); err == nil || !strings.Contains(err.Error(), "depth") {
		t.Fatalf("deep JSON err = %v, want depth error", err)
	}

	// Matched object larger than maxFormattedJSONBytes is rejected.
	hugeObj := `{"big":{"k":"` + strings.Repeat("x", maxFormattedJSONBytes+100) + `"}}`
	if _, err := lookup([]byte(hugeObj), "$.big"); err == nil || !strings.Contains(err.Error(), "maximum size") {
		t.Fatalf("huge matched object err = %v, want maximum size error", err)
	}

	// Giant single string value or key exceeding maxFormattedJSONBytes is rejected.
	hugeStr := `{"big":"` + strings.Repeat("y", maxFormattedJSONBytes+100) + `"}`
	if _, err := lookup([]byte(hugeStr), "$.big"); err == nil || !strings.Contains(err.Error(), "maximum size") {
		t.Fatalf("huge matched string err = %v, want maximum size error", err)
	}
	hugeKey := `{"big":{"` + strings.Repeat("k", maxFormattedJSONBytes+100) + `":1}}`
	if _, err := lookup([]byte(hugeKey), "$.big"); err == nil || !strings.Contains(err.Error(), "maximum size") {
		t.Fatalf("huge matched key err = %v, want maximum size error", err)
	}
}
