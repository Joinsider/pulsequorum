// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package backup

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// TestSecretKeyGoStringHidesDEK: %#v output names the key but never shows the
// data encryption key, like %v and %s.
func TestSecretKeyGoStringHidesDEK(t *testing.T) {
	rec := keysValid(t, "key-gostring")
	got := fmt.Sprintf("%#v", rec)
	if got != "secret_key(key-gostring)" {
		t.Errorf("%%#v = %q, want the redacted form", got)
	}
	if strings.Contains(got, string(rec.DEK)) {
		t.Errorf("%%#v contains the raw DEK")
	}
	if rec.GoString() != rec.String() {
		t.Errorf("GoString %q differs from String %q", rec.GoString(), rec.String())
	}
}

// failingWriter accepts limit bytes and then fails every write.
type failingWriter struct {
	limit int
	n     int
}

var errDisk = errors.New("disk full")

func (w *failingWriter) Write(p []byte) (int, error) {
	if w.n+len(p) > w.limit {
		return 0, errDisk
	}
	w.n += len(p)
	return len(p), nil
}

// TestSealCloseReportsDestinationFailure: a destination that stops accepting
// bytes makes the sealed write fail, and the failure is reported as a backup
// error rather than as a complete file.
func TestSealCloseReportsDestinationFailure(t *testing.T) {
	s, err := ForPassphrase("correct horse battery staple")
	if err != nil {
		t.Fatalf("ForPassphrase: %v", err)
	}
	dst := &failingWriter{limit: 512}
	w, err := s.Seal(dst)
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	payload := make([]byte, 1<<20)
	for i := range payload {
		payload[i] = byte(i * 7)
	}
	_, werr := w.Write(payload)
	cerr := w.Close()
	if werr == nil && cerr == nil {
		t.Fatal("neither Write nor Close reported the failing destination")
	}
	for _, err := range []error{werr, cerr} {
		if err != nil && !errors.Is(err, errDisk) && !strings.HasPrefix(err.Error(), "backup:") {
			t.Errorf("unexpected error %v", err)
		}
	}
}
