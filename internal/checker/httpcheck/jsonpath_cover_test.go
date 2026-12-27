// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package httpcheck

import (
	"strings"
	"testing"
)

func TestParsePathSegments(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		path string
		want []segment
	}{
		{"dotted with index", "$.a.b[0].c", []segment{{key: "a"}, {key: "b"}, {index: 0, isIdx: true}, {key: "c"}}},
		{"without leading dollar", "a.b", []segment{{key: "a"}, {key: "b"}}},
		{"quoted double", `$["key.with.dots"]`, []segment{{key: "key.with.dots"}}},
		{"quoted single", `$['k']`, []segment{{key: "k"}}},
		{"surrounding spaces", "  $.a  ", []segment{{key: "a"}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parsePath(tc.path)
			if err != nil {
				t.Fatalf("parsePath(%q): %v", tc.path, err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("segments = %+v, want %+v", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Errorf("segment %d = %+v, want %+v", i, got[i], tc.want[i])
				}
			}
		})
	}
}

func TestParsePathErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		path string
	}{
		{"empty", ""},
		{"only the root", "$"},
		{"empty key after dot", "$..a"},
		{"trailing dot", "$.a."},
		{"missing closing bracket", "$[1"},
		{"non numeric index", "$[abc]"},
		{"negative index", "$[-1]"},
		{"unterminated quoted key", `$["abc]`},
		{"quote mismatch", `$['abc"]`},
		{"lone quote", `$["]`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if segs, err := parsePath(tc.path); err == nil {
				t.Errorf("parsePath(%q) = %+v, want an error", tc.path, segs)
			}
		})
	}
}

// TestLookupValues: each JSON kind is rendered as the check compares it.
func TestLookupValues(t *testing.T) {
	t.Parallel()
	body := []byte(`{"s":"text","n":12.5,"i":7,"t":true,"f":false,"z":null,` +
		`"o":{"k":[1,"two",{"x":true}]},"arr":[10,20]}`)
	tests := []struct {
		path string
		want string
	}{
		{"$.s", "text"},
		{"$.n", "12.5"},
		{"$.i", "7"},
		{"$.t", "true"},
		{"$.f", "false"},
		{"$.z", "null"},
		{"$.o.k[2].x", "true"},
		{"$.o.k[1]", "two"},
		{"$.o", `{"k":[1,"two",{"x":true}]}`},
		{"$.arr", "[10,20]"},
		{"$.arr[1]", "20"},
	}
	for _, tc := range tests {
		t.Run(tc.path, func(t *testing.T) {
			got, err := lookup(body, tc.path)
			if err != nil || got != tc.want {
				t.Errorf("lookup(%s) = %q, %v; want %q", tc.path, got, err, tc.want)
			}
		})
	}
}

// TestLookupFailures: a path that does not fit the document fails with the
// reason, so the assertion message tells the operator what is wrong.
func TestLookupFailures(t *testing.T) {
	t.Parallel()
	body := []byte(`{"a":{"b":"scalar"},"list":[1]}`)
	tests := []struct {
		name    string
		body    []byte
		path    string
		wantErr string
	}{
		{"not JSON", []byte("<html>"), "$.a", "response is not JSON"},
		{"empty body", nil, "$.a", "response is not JSON"},
		{"missing key", body, "$.nope", `key "nope" not found`},
		{"index on object", body, "$.a[0]", "index [0] used on an object"},
		{"key on array", body, "$.list.first", `key "first" used on an array`},
		{"index out of range", body, "$.list[3]", "index [3] out of range (length 1)"},
		{"below a scalar", body, "$.a.b.c", "path continues below a scalar value"},
		{"invalid path", body, "$[x]", "invalid array index"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := lookup(tc.body, tc.path)
			if err == nil {
				t.Fatalf("lookup(%s) succeeded", tc.path)
			}
			if got := err.Error(); !strings.Contains(got, tc.wantErr) {
				t.Errorf("err = %q, want it to contain %q", got, tc.wantErr)
			}
		})
	}
}
