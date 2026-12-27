// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package backup

import (
	"errors"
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
