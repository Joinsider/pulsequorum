// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package backup

import (
	"bytes"
	"errors"
	"io"
	"testing"
)

type zeroNoErrReader struct{}

func (zeroNoErrReader) Read([]byte) (int, error) { return 0, nil }

func TestBoundedReaderCoverage(t *testing.T) {
	t.Parallel()
	br := &boundedReader{r: bytes.NewReader([]byte("ab")), remaining: 2}
	if n, err := br.Read(nil); n != 0 || err != nil {
		t.Fatalf("empty buf = %d %v", n, err)
	}
	buf := make([]byte, 4)
	if n, err := br.Read(buf); n != 2 || err != nil {
		t.Fatalf("bounded read = %d %v", n, err)
	}
	if _, err := br.Read(buf); !errors.Is(err, io.EOF) {
		t.Fatalf("EOF read = %v", err)
	}
	brZero := &boundedReader{r: zeroNoErrReader{}, remaining: 0}
	if n, err := brZero.Read(buf); n != 0 || err != nil {
		t.Fatalf("zeroNoErrReader = %d %v", n, err)
	}
}
