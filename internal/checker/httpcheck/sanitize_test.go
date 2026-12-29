// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package httpcheck

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/joinsider/pulsequorum/internal/checker"
)

func TestInvalidUTF8ReasonPhraseAndTruncate(t *testing.T) {
	t.Parallel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = bufio.NewReader(conn).ReadString('\n')
		// Drain remaining headers until blank line.
		br := bufio.NewReader(conn)
		_, _ = br.Peek(0)
		_, _ = fmt.Fprintf(conn, "HTTP/1.1 200 \xff\xfeBad\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok")
	}()

	env := &checker.Env{Dialer: &checker.Dialer{}, UserAgent: "test"}
	cfg, _ := json.Marshal(map[string]any{"url": "http://" + ln.Addr().String() + "/"})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	res := (&Checker{}).Check(ctx, env, cfg)
	if res.Status != checker.StatusUp {
		t.Fatalf("status = %s (%s), want UP", res.Status, res.Message)
	}
	if res.Message != "200 OK" || !utf8.ValidString(res.Message) {
		t.Fatalf("message = %q, want '200 OK'", res.Message)
	}

	got := truncate("a"+strings.Repeat("é", 60), 100)
	if !utf8.ValidString(got) || !strings.HasSuffix(got, "…") {
		t.Fatalf("truncate returned %q", got)
	}
	if got := truncate("bad\xffx", 10); !utf8.ValidString(got) {
		t.Fatalf("truncate invalid utf8 returned %q", got)
	}
}
