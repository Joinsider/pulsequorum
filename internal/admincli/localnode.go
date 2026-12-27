// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package admincli

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"time"

	"google.golang.org/grpc"

	"github.com/joinsider/pulsequorum/internal/clusternet"
	"github.com/joinsider/pulsequorum/internal/config"
)

// localDialTimeout bounds the check whether the node listens on this host.
const localDialTimeout = 2 * time.Second

// localNode is the running node whose data directory the command uses.
type localNode struct {
	id string
	// addr is where the command reaches the node, advertise where the other
	// nodes do. The leader is known by its advertised address.
	addr, advertise string
	sec             clusternet.Security
}

// findLocalNode prefers the listen address of the node on this host. The
// advertised address is meant for the other nodes: a container often cannot
// reach itself through the address of its host. It remains the fallback for a
// command that runs in a container of its own.
func findLocalNode(ctx context.Context, cfg config.Config, id string, sec clusternet.Security) localNode {
	n := localNode{id: id, addr: cfg.ClusterAdvertise, advertise: cfg.ClusterAdvertise, sec: sec}
	addr := listenAddress(cfg.ClusterAddr)
	if addr == "" {
		return n
	}
	d := net.Dialer{Timeout: localDialTimeout}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return n
	}
	_ = conn.Close()
	n.addr = addr
	return n
}

// listenAddress returns the address to reach a listener on listen from the
// same host, or "" if listen is not host:port.
func listenAddress(listen string) string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil || port == "" {
		return ""
	}
	if ip, err := netip.ParseAddr(host); host == "" || (err == nil && ip.IsUnspecified()) {
		// Go listens on IPv4 and IPv6 for an unspecified address.
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, port)
}

// dial connects to the node and accepts no other node at its address.
func (n localNode) dial() (*grpc.ClientConn, error) {
	conn, err := clusternet.DialVoterNode(n.addr, n.id, n.sec)
	if err != nil {
		return nil, fmt.Errorf("connect to this node at %s: %w", n.addr, err)
	}
	return conn, nil
}

// is reports whether address belongs to this node.
func (n localNode) is(address string) bool { return address == n.addr || address == n.advertise }
