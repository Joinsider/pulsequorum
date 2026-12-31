// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package secrets

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadKEKsErrorCoverage(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	if _, err := LoadKEKs(dir, MasterKeys{Previous: "a", PreviousFile: "b"}); err == nil {
		t.Fatal("expected error when both Previous and PreviousFile are set")
	}
	if _, err := LoadKEKs(dir, MasterKeys{Previous: "not-base64!"}); err == nil {
		t.Fatal("expected error for invalid Previous")
	}
	if _, err := LoadKEKs(dir, MasterKeys{PreviousFile: filepath.Join(dir, "missing")}); err == nil {
		t.Fatal("expected error for missing PreviousFile")
	}
	badFile := filepath.Join(dir, "bad.key")
	if err := os.WriteFile(badFile, []byte("not-a-valid-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadKEKs(dir, MasterKeys{PreviousFile: badFile}); err == nil {
		t.Fatal("expected error for invalid PreviousFile content")
	}
	// Previous set without new key and without GeneratedKEKFile.
	prevRaw := make([]byte, 32)
	prevRaw[0] = 7
	prevEnc := encodeKeyForTest(prevRaw)
	if _, err := LoadKEKs(dir, MasterKeys{Previous: prevEnc}); err == nil {
		t.Fatal("expected error when Previous is set without new key")
	}
}

func encodeKeyForTest(b []byte) string {
	const hexChars = "0123456789abcdef"
	out := make([]byte, len(b)*2)
	for i, v := range b {
		out[i*2] = hexChars[v>>4]
		out[i*2+1] = hexChars[v&0x0f]
	}
	return string(out)
}
