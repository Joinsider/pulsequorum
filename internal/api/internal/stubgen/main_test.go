// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package main

import (
	"bytes"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// testBinary is the test executable, which the fatal tests run again as their child.
var testBinary = os.Args[0]

const (
	genFile         = "../../gen/api.gen.go"
	committedStubs  = "../../unimplemented.go"
	childArgsEnv    = "STUBGEN_TEST_ARGS"
	childRunPattern = "^TestMainFatalChild$"
)

// operationCount counts the methods of gen.StrictServerInterface in a Go file.
func operationCount(t *testing.T, path string) int {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	n := -1
	ast.Inspect(file, func(node ast.Node) bool {
		ts, ok := node.(*ast.TypeSpec)
		if !ok || ts.Name.Name != "StrictServerInterface" {
			return true
		}
		n = len(ts.Type.(*ast.InterfaceType).Methods.List)
		return false
	})
	if n < 0 {
		t.Fatalf("%s has no StrictServerInterface", path)
	}
	return n
}

// TestMainWritesOneStubPerOperation: the stubs are written for every operation
// of the generated interface, and the output is the committed unimplemented.go.
func TestMainWritesOneStubPerOperation(t *testing.T) {
	out := filepath.Join(t.TempDir(), "unimplemented.go")
	args := os.Args
	t.Cleanup(func() { os.Args = args })
	os.Args = []string{"stubgen", genFile, out}
	main()

	got, err := os.ReadFile(out) //nolint:gosec // G304: test file in a temporary directory
	if err != nil {
		t.Fatal(err)
	}
	stubs := strings.Count(string(got), "func (Unimplemented) ")
	if ops := operationCount(t, genFile); stubs != ops {
		t.Fatalf("stubs = %d, operations = %d", stubs, ops)
	}
	want, err := os.ReadFile(committedStubs)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("stubgen output differs from %s; run make generate", committedStubs)
	}
}

// TestMainFatalChild is not a test of its own: it runs main with the arguments
// of the environment, so that log.Fatal can be observed from the parent test.
func TestMainFatalChild(t *testing.T) {
	raw, ok := os.LookupEnv(childArgsEnv)
	if !ok {
		t.Skip("runs only as the child of TestMainFatal")
	}
	os.Args = append([]string{"stubgen"}, strings.Split(raw, "\n")...)
	main()
}

// TestMainFatal: bad input stops the generator with exit status 1 and a message.
func TestMainFatal(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	noInterface := filepath.Join(dir, "empty.go")
	if err := os.WriteFile(noInterface, []byte("package gen\n\ntype Other interface{ Do() }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	broken := filepath.Join(dir, "broken.go")
	if err := os.WriteFile(broken, []byte("package gen\n\nfunc (\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"no arguments", nil, "usage: stubgen"},
		{"one argument", []string{genFile}, "usage: stubgen"},
		{"missing file", []string{filepath.Join(dir, "missing.go"), filepath.Join(dir, "out.go")}, "no such file"},
		{"syntax error", []string{broken, filepath.Join(dir, "out.go")}, "expected"},
		{"no interface", []string{noInterface, filepath.Join(dir, "out.go")}, "StrictServerInterface not found"},
		{"unwritable output", []string{genFile, filepath.Join(dir, "no-such-dir", "out.go")}, "no such file or directory"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cmd := exec.CommandContext(t.Context(), testBinary, "-test.run="+childRunPattern)
			cmd.Env = append(os.Environ(), childArgsEnv+"="+strings.Join(tt.args, "\n"))
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			err := cmd.Run()
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
				t.Fatalf("exit = %v, want status 1; stderr: %s", err, stderr.String())
			}
			if !strings.Contains(stderr.String(), tt.want) {
				t.Errorf("stderr = %q, want it to contain %q", stderr.String(), tt.want)
			}
		})
	}
}
