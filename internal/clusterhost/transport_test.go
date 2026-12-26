// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package clusterhost

import (
	"errors"
	"net"
	"testing"
	"time"

	"github.com/hashicorp/raft"
)

// idleLayer is a stream layer that only listens.
type idleLayer struct{ net.Listener }

func (idleLayer) Dial(raft.ServerAddress, time.Duration) (net.Conn, error) {
	return nil, errors.New("unexpected dial")
}

// TestRaftTransportDoesNotPipeline guards the workaround for the replication
// deadlock hashicorp/raft#612: without pipelining the sender cannot block for
// ever, so a leader always shuts down and followers keep receiving the log.
func TestRaftTransportDoesNotPipeline(t *testing.T) {
	t.Parallel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	transport := newRaftTransport(idleLayer{ln})
	defer func() { _ = transport.Close() }()
	if _, err := transport.AppendEntriesPipeline("n2", "127.0.0.1:1"); !errors.Is(err, raft.ErrPipelineReplicationNotSupported) {
		t.Fatalf("AppendEntriesPipeline = %v, want ErrPipelineReplicationNotSupported", err)
	}
}
