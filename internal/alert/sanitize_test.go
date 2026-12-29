// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package alert

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"testing"
	"unicode/utf8"

	"google.golang.org/protobuf/proto"

	"github.com/joinsider/pulsequorum/internal/checker"
	"github.com/joinsider/pulsequorum/internal/cluster"
	"github.com/joinsider/pulsequorum/internal/store"
)

func TestWebhookInvalidUTF8StatusAndTruncate(t *testing.T) {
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
		_, _ = fmt.Fprintf(conn, "HTTP/1.1 500 \xff\xfeBoom\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
	}()

	s := NewSender(&checker.Dialer{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	err = s.Send(context.Background(), Target{Kind: store.ChannelWebhook, URL: "http://" + ln.Addr().String() + "/notify"}, cluster.AlertPayload{})
	if err == nil {
		t.Fatal("expected delivery error")
	}
	if err.Error() != "webhook answered 500 Internal Server Error" || !utf8.ValidString(err.Error()) {
		t.Fatalf("error = %q, want 'webhook answered 500 Internal Server Error'", err.Error())
	}

	ack := cluster.NewAckAlertDelivery(store.AlertDelivery{TenantID: "t1", AlertKey: "k1", ChannelID: "c1"}, 1, cluster.DeliveryOutcome{
		Error: "HTTP/1.1 500 \xff\xfe",
	})
	if _, err := proto.Marshal(ack); err != nil {
		t.Fatalf("proto.Marshal(NewAckAlertDelivery) failed on dirty error: %v", err)
	}
	if got := truncate("a"+strings.Repeat("é", 60), 100); !utf8.ValidString(got) || !strings.HasSuffix(got, "…") {
		t.Fatalf("truncate returned %q", got)
	}
}
