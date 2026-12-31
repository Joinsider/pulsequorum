// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package stream

import (
	"errors"
	"testing"
)

func TestHubSubscribeLimitsCoverage(t *testing.T) {
	t.Parallel()

	// Zero-value Hub initializes maps lazily and enforces all limits.
	h := &Hub{MaxTotal: 2, MaxPerTenant: 2, MaxPerPrincipal: 1}
	empty := h.Subscribe("")
	select {
	case <-empty.Done():
	default:
		t.Fatal("empty tenant subscription should be closed")
	}

	s1, err := h.SubscribePrincipal("t1", "u1")
	if err != nil {
		t.Fatalf("s1: %v", err)
	}
	defer s1.Close()

	// Per-principal limit.
	if _, err := h.SubscribePrincipal("t1", "u1"); !errors.Is(err, ErrTooManySubscriptions) {
		t.Fatalf("principal limit err = %v", err)
	}
	// Subscribe wrapper returns already-closed subscription on limit.
	hPerTenant := &Hub{MaxPerTenant: 1}
	first := hPerTenant.Subscribe("t1")
	defer first.Close()
	blocked := hPerTenant.Subscribe("t1")
	select {
	case <-blocked.Done():
	default:
		t.Fatal("blocked Subscribe should be closed")
	}

	s2, err := h.SubscribePrincipal("t1", "u2")
	if err != nil {
		t.Fatalf("s2: %v", err)
	}
	defer s2.Close()

	// MaxTotal limit.
	if _, err := h.SubscribePrincipal("t2", "u3"); !errors.Is(err, ErrTooManySubscriptions) {
		t.Fatalf("total limit err = %v", err)
	}
}
