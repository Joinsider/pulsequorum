// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package backup

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestCryptOpenersRejectBadInput(t *testing.T) {
	t.Parallel()
	if _, err := WithPassphrase(""); !errors.Is(err, ErrNoIdentities) {
		t.Errorf("WithPassphrase(\"\") err = %v, want ErrNoIdentities", err)
	}
	if _, err := ParseIdentities(strings.NewReader("not an identity file\n")); err == nil {
		t.Error("ParseIdentities accepted garbage")
	} else if strings.Contains(err.Error(), "not an identity") {
		t.Errorf("error echoes the input: %v", err)
	}
}

func TestOpenerEnforcesDecompressedLimit(t *testing.T) {
	prev := maxDecompressedBytes
	maxDecompressedBytes = 128
	t.Cleanup(func() { maxDecompressedBytes = prev })

	id, sealer := expIdentity(t)
	var buf bytes.Buffer
	w, err := sealer.Seal(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(bytes.Repeat([]byte("a"), 129)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	r, err := tgtOpener(t, id).Open(bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(r); !errors.Is(err, ErrDecompressedTooLarge) {
		t.Fatalf("err = %v, want ErrDecompressedTooLarge", err)
	}
}
