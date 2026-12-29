// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package checker

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSanitizeString(t *testing.T) {
	t.Parallel()
	// 1 ASCII byte + 600 two-byte runes ("é") = 1201 bytes; cutting on bytes
	// would split a multi-byte rune at byte 1021.
	multi := "a" + strings.Repeat("é", 600)
	got := SanitizeMessage(multi)
	if !utf8.ValidString(got) {
		t.Fatalf("SanitizeMessage returned invalid UTF-8: %q", got)
	}
	if len(got) > MaxMessageBytes || !strings.HasSuffix(got, "...") {
		t.Fatalf("SanitizeMessage len=%d suffix=%q, want <=%d with '...'", len(got), got[max(len(got)-3, 0):], MaxMessageBytes)
	}
	if got := SanitizeString("bad\xff\xfeutf8", 64); !utf8.ValidString(got) || got != "bad\uFFFDutf8" {
		t.Fatalf("invalid UTF-8 sanitize = %q", got)
	}
	if got := SanitizeString("abcdef", 3); got != "abc" {
		t.Fatalf("maxBytes=3 = %q, want abc", got)
	}
	if got := SanitizeString("éé", 3); !utf8.ValidString(got) || len(got) > 3 {
		t.Fatalf("maxBytes=3 multibyte = %q", got)
	}
}

func TestSanitizeDetailsJSON(t *testing.T) {
	t.Parallel()
	if got := string(SanitizeDetailsJSON(nil)); got != "{}" {
		t.Fatalf("nil = %q, want {}", got)
	}
	if got := string(SanitizeDetailsJSON([]byte(`{"ok":true}`))); got != `{"ok":true}` {
		t.Fatalf("valid = %q", got)
	}
	if got := string(SanitizeDetailsJSON([]byte(`{"bad":`))); got != `{"truncated":true}` {
		t.Fatalf("invalid json = %q", got)
	}
	if got := string(SanitizeDetailsJSON([]byte("{\"k\":\"\xff\"}"))); got != `{"truncated":true}` {
		t.Fatalf("invalid utf8 json = %q", got)
	}
	big, _ := json.Marshal(map[string]string{"k": strings.Repeat("x", MaxDetailsBytes)})
	if got := string(SanitizeDetailsJSON(big)); got != `{"truncated":true}` {
		t.Fatalf("oversized json = %q", got)
	}
}
