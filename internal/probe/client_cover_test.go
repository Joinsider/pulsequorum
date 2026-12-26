// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package probe

import (
	"context"
	"errors"
	"testing"
)

// TestClientReadyFollowsSession: Ready reports an error until a voter session
// is established, and nil while one is.
func TestClientReadyFollowsSession(t *testing.T) {
	c := newUnitClient(t, nil)
	if err := c.Ready(); err == nil {
		t.Fatal("Ready() = nil before any voter session")
	}
	c.ready.Store(true)
	if err := c.Ready(); err != nil {
		t.Fatalf("Ready() = %v with a session", err)
	}
	c.ready.Store(false)
	if err := c.Ready(); err == nil {
		t.Fatal("Ready() = nil after the session ended")
	}
}

// TestClientRunStopsWhenCanceledWithoutVoters: with no voter to connect to,
// Run keeps backing off until its context ends and then returns that error.
func TestClientRunStopsWhenCanceledWithoutVoters(t *testing.T) {
	c := newUnitClient(t, func(o *ClientOptions) {
		o.Voters = newTestVoterList(t)
	})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := c.Run(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run(canceled) = %v, want context.Canceled", err)
	}
}
