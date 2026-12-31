// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package clusternet

import (
	"context"
	"crypto/x509"
	"net"
	"sync"
	"time"

	"google.golang.org/grpc/credentials"
)

// ConnTracker knows the open connections of the cluster port and the
// certificate of each peer (ADR 0039, 3). Certificates are verified in the
// handshake only, so without it a connection would keep the trust in a removed
// CA for up to MaxConnectionAge. A nil tracker tracks nothing.
type ConnTracker struct {
	mu    sync.Mutex
	conns map[*trackedConn]*x509.Certificate
}

// trackedConn is the raw connection below TLS: gRPC needs the *tls.Conn itself,
// and closing the raw connection does not wait for a TLS alert.
type trackedConn struct {
	net.Conn
	tracker *ConnTracker

	closeOnce sync.Once
	mu        sync.Mutex
	closed    bool
	onClose   func()
	timer     *time.Timer
}

func (c *trackedConn) setOnClose(fn func()) {
	c.mu.Lock()
	alreadyClosed := c.closed
	if !alreadyClosed {
		c.onClose = fn
	}
	c.mu.Unlock()
	if alreadyClosed && fn != nil {
		fn()
	}
}

func (c *trackedConn) setMaxAge(d time.Duration) {
	c.mu.Lock()
	if !c.closed {
		if c.timer != nil {
			c.timer.Stop()
		}
		c.timer = time.AfterFunc(d, func() { _ = c.Close() })
	}
	c.mu.Unlock()
}

func (c *trackedConn) Close() error {
	var err error
	c.closeOnce.Do(func() {
		c.mu.Lock()
		c.closed = true
		onClose := c.onClose
		c.onClose = nil
		timer := c.timer
		c.timer = nil
		c.mu.Unlock()
		if timer != nil {
			timer.Stop()
		}
		c.tracker.remove(c)
		err = c.Conn.Close()
		if onClose != nil {
			onClose()
		}
	})
	return err
}

// wrap returns the connection to run TLS on.
func (t *ConnTracker) wrap(c net.Conn) *trackedConn { return &trackedConn{Conn: c, tracker: t} }

// add registers a connection after its handshake. A peer without certificate
// (Join) has no trust to lose and is not tracked.
func (t *ConnTracker) add(c *trackedConn, peer []*x509.Certificate) {
	if t == nil || len(peer) == 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.conns == nil {
		t.conns = map[*trackedConn]*x509.Certificate{}
	}
	t.conns[c] = peer[0]
}

func (t *ConnTracker) remove(c *trackedConn) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.conns, c)
}

// CloseUntrusted closes every connection whose peer certificate is not
// trusted any more and returns their number. Raft and gRPC dial again and the
// new handshake uses the current trust.
func (t *ConnTracker) CloseUntrusted(trusted func(leaf *x509.Certificate) bool) int {
	if t == nil {
		return 0
	}
	t.mu.Lock()
	open := make(map[*trackedConn]*x509.Certificate, len(t.conns))
	for c, leaf := range t.conns {
		open[c] = leaf
	}
	t.mu.Unlock()
	closed := 0
	for c, leaf := range open {
		if !trusted(leaf) {
			_ = c.Close()
			closed++
		}
	}
	return closed
}

// trackedCreds registers the client connections of gRPC.
type trackedCreds struct {
	credentials.TransportCredentials
	tracker *ConnTracker
}

func (c trackedCreds) ClientHandshake(ctx context.Context, authority string, raw net.Conn) (net.Conn, credentials.AuthInfo, error) {
	tracked := c.tracker.wrap(raw)
	conn, info, err := c.TransportCredentials.ClientHandshake(ctx, authority, tracked)
	if err != nil {
		return nil, nil, err
	}
	if tlsInfo, ok := info.(credentials.TLSInfo); ok {
		c.tracker.add(tracked, tlsInfo.State.PeerCertificates)
	}
	return conn, info, nil
}

func (c trackedCreds) Clone() credentials.TransportCredentials {
	return trackedCreds{TransportCredentials: c.TransportCredentials.Clone(), tracker: c.tracker}
}
