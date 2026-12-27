// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestCompare(t *testing.T) {
	tests := []struct {
		name       string
		sqlite     names
		postgres   names
		exceptions map[string]bool
		want       []string
	}{
		{
			name:     "identical sets",
			sqlite:   names{"GetTenant": "state.sql", "LastSeq": "metrics.sql"},
			postgres: names{"GetTenant": "state.sql", "LastSeq": "metrics.sql"},
			want:     nil,
		},
		{
			name:     "name only in sqlite",
			sqlite:   names{"GetTenant": "state.sql", "Vacuum": "metrics.sql"},
			postgres: names{"GetTenant": "state.sql"},
			want:     []string{"Vacuum: only in sqlite (metrics.sql)"},
		},
		{
			name:     "name only in postgres",
			sqlite:   names{"GetTenant": "state.sql"},
			postgres: names{"GetTenant": "state.sql", "Partition": "metrics.sql"},
			want:     []string{"Partition: only in postgres (metrics.sql)"},
		},
		{
			name:       "exception is allowed on either side",
			sqlite:     names{"Vacuum": "metrics.sql", "Common": "state.sql"},
			postgres:   names{"Common": "state.sql", "Partition": "metrics.sql"},
			exceptions: map[string]bool{"Vacuum": true, "Partition": true},
			want:       nil,
		},
		{
			name:       "exception does not hide other differences",
			sqlite:     names{"Vacuum": "metrics.sql", "Extra": "state.sql"},
			postgres:   names{},
			exceptions: map[string]bool{"Vacuum": true},
			want:       []string{"Extra: only in sqlite (state.sql)"},
		},
		{
			name:     "both sides empty",
			sqlite:   names{},
			postgres: names{},
			want:     nil,
		},
		{
			name:     "differences sorted by name",
			sqlite:   names{"B": "a.sql", "A": "a.sql"},
			postgres: names{"C": "b.sql", "D": "b.sql"},
			want: []string{
				"A: only in sqlite (a.sql)",
				"B: only in sqlite (a.sql)",
				"C: only in postgres (b.sql)",
				"D: only in postgres (b.sql)",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := compare(tt.sqlite, tt.postgres, tt.exceptions)
			if !slices.Equal(got, tt.want) {
				t.Errorf("compare() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestParseNames(t *testing.T) {
	src := "-- comment\n-- name: GetTenant :one\nSELECT 1;\n  -- name: ListTenants :many\n-- name: Touch :exec\n"
	out := names{}
	if err := parseNames(strings.NewReader(src), "state.sql", out); err != nil {
		t.Fatal(err)
	}
	if len(out) != 3 || out["GetTenant"] != "state.sql" || out["ListTenants"] != "state.sql" || out["Touch"] != "state.sql" {
		t.Errorf("parseNames() = %v", out)
	}
	if err := parseNames(strings.NewReader("-- name: X :one\n-- name: X :one\n"), "b.sql", names{}); err == nil {
		t.Error("duplicate query name accepted")
	}
}

func TestRun(t *testing.T) {
	const tenant = "-- name: GetTenant :one\nSELECT 1;\n"
	tests := []struct {
		name       string
		postgres   string // "" = no directory
		exceptions string
		args       []string
		code       int
		output     string
	}{
		{name: "no postgres queries yet", code: 0, output: "skipping"},
		{name: "matching", postgres: tenant, exceptions: "Vacuum\n", code: 0, output: "2 sqlite and 1 postgres queries match"},
		{name: "difference", postgres: tenant, exceptions: "# none\n", code: 1, output: "Vacuum: only in sqlite"},
		{name: "duplicate name", postgres: tenant + tenant, exceptions: "\n", code: 1, output: "declared twice"},
		{name: "missing exceptions file", postgres: tenant, args: []string{"-exceptions", "does-not-exist"}, code: 1, output: "open exceptions"},
		{name: "unknown flag", args: []string{"-nope"}, code: 2, output: "not defined"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			write := func(name, content string) string {
				path := filepath.Join(dir, name)
				if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
				return path
			}
			write("sqlite/state.sql", tenant+"-- name: Vacuum :exec\nVACUUM;\n")
			if tt.postgres != "" {
				write("postgres/state.sql", tt.postgres)
			}
			args := append([]string{"-sqlite", filepath.Join(dir, "sqlite"), "-postgres", filepath.Join(dir, "postgres"),
				"-exceptions", write("exceptions.txt", tt.exceptions)}, tt.args...)
			var out bytes.Buffer
			if code := run(args, &out, &out); code != tt.code {
				t.Errorf("exit code = %d, want %d", code, tt.code)
			}
			if !strings.Contains(out.String(), tt.output) {
				t.Errorf("output %q does not contain %q", out.String(), tt.output)
			}
		})
	}
}
