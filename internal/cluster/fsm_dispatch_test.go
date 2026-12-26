// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package cluster

import (
	"context"
	"errors"
	"strings"
	"testing"

	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/store"
)

// errDispatchRollback ends each dispatch transaction so that no write persists.
var errDispatchRollback = errors.New("rollback")

// TestEveryCommandPayloadIsDispatched sets each member of the payload oneof of
// pb.Command in turn and checks that applyPayload handles it. A command type
// missing from the dispatch ends in the "payload ... is not supported yet"
// error. The empty payloads are rejected by the handlers' own validation or
// applied, which is fine; only the unknown-command answer fails the test.
func TestEveryCommandPayloadIsDispatched(t *testing.T) {
	t.Parallel()
	oneof := (&pb.Command{}).ProtoReflect().Descriptor().Oneofs().ByName("payload")
	if oneof == nil {
		t.Fatal("pb.Command has no payload oneof")
	}
	fields := oneof.Fields()
	if fields.Len() == 0 {
		t.Fatal("payload oneof has no members")
	}

	st := openStore(t, t.TempDir())
	ctx := context.Background()
	for i := range fields.Len() {
		fd := fields.Get(i)
		t.Run(string(fd.Name()), func(t *testing.T) {
			cmd := &pb.Command{}
			msg := cmd.ProtoReflect()
			msg.Mutable(fd)
			if msg.WhichOneof(oneof) != fd {
				t.Fatalf("payload is not set to %s", fd.Name())
			}
			err := st.Update(ctx, func(tx store.StateTx) error {
				_, applyErr := applyPayload(ctx, tx, cmd)
				checkDispatched(t, applyErr)
				return errDispatchRollback
			})
			if !errors.Is(err, errDispatchRollback) {
				t.Fatalf("state transaction: %v", err)
			}
		})
	}
}

// checkDispatched fails the test if err is the unknown-command error of
// applyPayload.
func checkDispatched(t *testing.T, err error) {
	t.Helper()
	var cmdErr *CommandError
	if errors.As(err, &cmdErr) && cmdErr.Code == CodeUnsupported && strings.HasPrefix(cmdErr.Message, "payload ") {
		t.Fatalf("command type is not dispatched: %v", cmdErr)
	}
}
