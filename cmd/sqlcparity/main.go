// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

// Command sqlcparity checks that the sqlc query names of the SQLite and the
// PostgreSQL store match (ADR 0037). A query that exists in one engine only is
// reported, unless it is listed in the exceptions file.
//
// It reads every "-- name: <Name> :<kind>" line of the .sql files in both
// query directories. If the PostgreSQL directory does not exist yet, it skips
// the check, so the target works before the PostgreSQL backend lands.
package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// queryName matches the sqlc header of a query: "-- name: GetTenant :one".
var queryName = regexp.MustCompile(`^--\s*name:\s*(\w+)\s+:\w+`)

// names maps every query name to the file that declares it.
type names map[string]string

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

// run returns the exit code: 0 if the engines match or PostgreSQL has no
// queries yet, 1 on a difference or an error, 2 on wrong flags.
func run(args []string, stdout, stderr io.Writer) int {
	fl := flag.NewFlagSet("sqlcparity", flag.ContinueOnError)
	fl.SetOutput(stderr)
	sqliteDir := fl.String("sqlite", "internal/store/sqlite/queries", "SQLite sqlc query directory")
	postgresDir := fl.String("postgres", "internal/store/postgres/queries", "PostgreSQL sqlc query directory")
	exceptionsFile := fl.String("exceptions", "cmd/sqlcparity/exceptions.txt", "file with query names allowed to differ")
	if err := fl.Parse(args); err != nil {
		return 2
	}

	if _, err := os.Stat(*postgresDir); errors.Is(err, fs.ErrNotExist) {
		_, _ = fmt.Fprintln(stdout, "postgres queries not present, skipping")
		return 0
	}
	sqliteNames, err := loadNames(*sqliteDir)
	if err != nil {
		return fail(stderr, err)
	}
	postgresNames, err := loadNames(*postgresDir)
	if err != nil {
		return fail(stderr, err)
	}
	exceptions, err := loadExceptions(*exceptionsFile)
	if err != nil {
		return fail(stderr, err)
	}

	diffs := compare(sqliteNames, postgresNames, exceptions)
	if len(diffs) == 0 {
		_, _ = fmt.Fprintf(stdout, "sqlcparity: %d sqlite and %d postgres queries match\n", len(sqliteNames), len(postgresNames))
		return 0
	}
	_, _ = fmt.Fprintf(stderr, "sqlcparity: %d query name(s) differ between the engines:\n", len(diffs))
	for _, d := range diffs {
		_, _ = fmt.Fprintln(stderr, "  "+d)
	}
	_, _ = fmt.Fprintf(stderr, "add a name to %s only if the difference is intended\n", *exceptionsFile)
	return 1
}

func fail(stderr io.Writer, err error) int {
	_, _ = fmt.Fprintln(stderr, "sqlcparity:", err)
	return 1
}

// loadNames reads the query names of all .sql files in dir.
func loadNames(dir string) (names, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.sql"))
	if err != nil {
		return nil, fmt.Errorf("glob %s: %w", dir, err)
	}
	out := make(names)
	for _, file := range files {
		f, err := os.Open(file) //nolint:gosec // G304: the developer tool reads the repository query files it is pointed at
		if err != nil {
			return nil, fmt.Errorf("open %s: %w", file, err)
		}
		err = parseNames(f, file, out)
		_ = f.Close()
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// parseNames adds the query names found in r to out, recording file as their origin.
func parseNames(r io.Reader, file string, out names) error {
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		m := queryName.FindStringSubmatch(strings.TrimSpace(sc.Text()))
		if m == nil {
			continue
		}
		if prev, dup := out[m[1]]; dup {
			return fmt.Errorf("query %s is declared twice (%s and %s)", m[1], prev, file)
		}
		out[m[1]] = file
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("read %s: %w", file, err)
	}
	return nil
}

// loadExceptions reads the allowed names, one per line; "#" starts a comment.
func loadExceptions(path string) (map[string]bool, error) {
	f, err := os.Open(path) //nolint:gosec // G304: the developer tool reads the exceptions file it is pointed at
	if err != nil {
		return nil, fmt.Errorf("open exceptions: %w", err)
	}
	defer func() { _ = f.Close() }()
	out := make(map[string]bool)
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		out[line] = true
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("read exceptions: %w", err)
	}
	return out, nil
}

// compare returns one message per query name that exists in only one engine and
// is not an exception, sorted by name.
func compare(sqlite, postgres names, exceptions map[string]bool) []string {
	var diffs []string
	for name, file := range sqlite {
		if _, ok := postgres[name]; !ok && !exceptions[name] {
			diffs = append(diffs, fmt.Sprintf("%s: only in sqlite (%s)", name, file))
		}
	}
	for name, file := range postgres {
		if _, ok := sqlite[name]; !ok && !exceptions[name] {
			diffs = append(diffs, fmt.Sprintf("%s: only in postgres (%s)", name, file))
		}
	}
	slices.Sort(diffs)
	return diffs
}
