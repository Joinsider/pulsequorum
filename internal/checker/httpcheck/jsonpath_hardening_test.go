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

func TestStreamingJSONPathBranches(t *testing.T) {
	t.Parallel()
	doc := `{"flag":true,"off":false,"empty":null,"obj":{"a":1,"b":"x"},"items":[1,"two",true,null,{"k":"v"}],"a.b":"dot"}`
	for _, tc := range []struct {
		body, path, want string
	}{
		{doc, "$.flag", "true"},
		{doc, "$.off", "false"},
		{doc, "$.empty", "null"},
		{doc, "$.obj", `{"a":1,"b":"x"}`},
		{doc, "$.items", `[1,"two",true,null,{"k":"v"}]`},
		{doc, "$.items[4].k", "v"},
		{doc, `$["a.b"]`, "dot"},
		{doc, `$['a.b']`, "dot"},
		{doc, "obj.b", "x"},
	} {
		got, err := lookup([]byte(tc.body), tc.path)
		if err != nil || got != tc.want {
			t.Errorf("lookup(%q) = (%q, %v), want (%q, nil)", tc.path, got, err, tc.want)
		}
	}

	deepPath := "$" + strings.Repeat(".a", maxJSONDepth+3)
	for _, tc := range []struct {
		name, body, path, wantErr string
	}{
		{"empty path", doc, "", "empty path"},
		{"root only", doc, "$", "empty path"},
		{"empty key", doc, "$.", "empty key"},
		{"missing bracket", doc, "$[0", "missing ]"},
		{"unterminated quote", doc, "$['x]", "unterminated quoted key"},
		{"negative index", doc, "$[-1]", "invalid array index"},
		{"alpha index", doc, "$[abc]", "invalid array index"},
		{"path too deep", strings.Repeat(`{"a":`, maxJSONDepth+4) + "1" + strings.Repeat("}", maxJSONDepth+4), deepPath, "depth"},
		{"not json", "not-json", "$.a", "not JSON"},
		{"below scalar", `{"a":1}`, "$.a.b", "scalar"},
		{"index on object", `{"a":1}`, "$[0]", "object"},
		{"key on array", `[1,2]`, "$.a", "array"},
		{"key missing", `{"a":1}`, "$.z", "not found"},
		{"index out of range", `[1,2]`, "$[5]", "out of range"},
		{"huge number", `{"n":` + strings.Repeat("9", maxFormattedJSONBytes+10) + `}`, "$.n", "maximum size"},
		{"huge nested number", `{"o":{"n":` + strings.Repeat("9", maxFormattedJSONBytes+10) + `}}`, "$.o", "maximum size"},
		{"huge array", `{"a":[` + strings.Repeat(`"item",`, 900) + `"end"]}`, "$.a", "maximum size"},
		{"deep matched object", `{"o":` + strings.Repeat(`{"a":`, maxJSONDepth+2) + "1" + strings.Repeat("}", maxJSONDepth+2) + `}`, "$.o", "depth"},
		{"truncated skip object", `{"skip":{"a":`, "$.target", "not JSON"},
		{"truncated skip array", `{"skip":[1,`, "$.target", "not JSON"},
		{"truncated format object", `{"target":{"a":`, "$.target", "not JSON"},
		{"truncated format array", `{"target":[1,`, "$.target", "not JSON"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := lookup([]byte(tc.body), tc.path); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("lookup(%q) err = %v, want containing %q", tc.path, err, tc.wantErr)
			}
		})
	}
}
