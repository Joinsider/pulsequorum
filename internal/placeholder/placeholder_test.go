// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package placeholder

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestExpand(t *testing.T) {
	t.Parallel()
	secrets := map[string]string{"A": "${{B}}", "B": "two", "with-dash_1": `q"\`}
	for in, want := range map[string]string{
		"":                                "",
		"plain":                           "plain",
		"${{A}} ${{B}}":                   "${{B}} two", // a value is never replaced again
		"${{ B }}${{\tB}}":                "twotwo",
		"${{with-dash_1}}":                `q"\`,
		"${{Unknown}} ${{b}}":             "${{Unknown}} ${{b}}",
		"$${{B}} {{B}} ${B} ${{B} ${{1}}": "$two {{B}} ${B} ${{B} ${{1}}",
		"${{${{B}}}}":                     "${{two}}",
		"ä${{B}}ö":                        "ätwoö",
	} {
		if got, err := Expand(in, secrets); err != nil || got != want {
			t.Errorf("Expand(%q) = %q %v, want %q", in, got, err, want)
		}
	}
	if got, _ := Expand("${{A}}", nil); got != "${{A}}" {
		t.Errorf("without secrets = %q", got)
	}
}

func TestExpandLimit(t *testing.T) {
	t.Parallel()
	secrets := map[string]string{"a": strings.Repeat("x", MaxValueBytes)}
	n := MaxExpandedBytes / MaxValueBytes
	if got, err := Expand(strings.Repeat("${{a}}", n), secrets); err != nil || len(got) != MaxExpandedBytes {
		t.Errorf("at the limit: %d bytes, %v", len(got), err)
	}
	for _, in := range []string{strings.Repeat("${{a}}", n+1), strings.Repeat("${{a}}", n) + "y"} {
		if _, err := Expand(in, secrets); !errors.Is(err, ErrTooLarge) {
			t.Errorf("above the limit = %v", err)
		}
	}
}

func TestMissing(t *testing.T) {
	t.Parallel()
	got := Missing("${{b}} ${{a}} ${{b}} ${{c}} {{d}}", map[string]string{"c": "x"})
	if !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("Missing = %v", got)
	}
}

func TestValidate(t *testing.T) {
	t.Parallel()
	many := map[string]string{}
	for i := range MaxSecrets {
		many[fmt.Sprintf("n%d", i)] = "v"
	}
	if err := Validate(many); err != nil {
		t.Errorf("%d secrets = %v", MaxSecrets, err)
	}
	many["more"] = "v"
	const value = "do-not-print"
	for name, in := range map[string]map[string]string{
		"too many": many, "empty": {"a": ""}, "digit first": {"1a": value}, "space": {"a b": value}, "no name": {"": value},
		"newline": {"a\n": value}, "long name": {strings.Repeat("a", 65): value}, "long value": {"a": strings.Repeat(value, 400)},
	} {
		if err := Validate(in); err == nil || strings.Contains(err.Error(), value) {
			t.Errorf("%s = %v", name, err)
		}
	}
	if err := Validate(map[string]string{strings.Repeat("a", 64): strings.Repeat("v", MaxValueBytes)}); err != nil {
		t.Errorf("at the limits = %v", err)
	}
}
