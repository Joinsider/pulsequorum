// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package cluster

import (
	"context"
	"errors"

	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/store"
)

// CommandOutcome is the result of one command applied inside a state transaction.
type CommandOutcome struct {
	Result ApplyResult
	// Events are the status changes to emit after the commit; nil for duplicates.
	Events []StateEvent
}

// ApplyCommand applies cmd at index inside tx. It is shared by the Raft FSM
// and the PostgreSQL coordinator (ADR 0037), so that both backends apply a
// command identically: deduplication, audit, issued-at bookkeeping and the
// applied index. The caller owns the transaction. A deterministic rejection
// is returned as a *CommandError with the transaction in an unspecified
// state; the caller must roll it back and then call RecordRejection in a new
// transaction. Any other error is an infrastructure failure.
func ApplyCommand(ctx context.Context, tx store.StateTx, index uint64, cmd *pb.Command) (CommandOutcome, error) {
	var collected stateEventCollector
	txCtx := withStateEvents(ctx, &collected)
	if id := cmd.GetRequestId(); id != "" {
		e, err := tx.GetDedup(ctx, id)
		switch {
		case err == nil:
			return CommandOutcome{Result: resultFromDedup(index, e)}, tx.SetAppliedIndex(ctx, index)
		case !errors.Is(err, store.ErrNotFound):
			return CommandOutcome{}, err
		}
	}
	// The level is read before the command runs, so a command that raises
	// it is audited only from the next command on (ADR 0031, section 4).
	level, err := currentCommandLevel(ctx, tx)
	if err != nil {
		return CommandOutcome{}, err
	}
	result, err := applyPayload(txCtx, tx, cmd)
	if err != nil {
		return CommandOutcome{}, err
	}
	if level >= AuditCommandLevel {
		if err := writeAudit(ctx, tx, index, cmd); err != nil {
			return CommandOutcome{}, err
		}
	}
	if err := recordIssuedAt(ctx, tx, cmd); err != nil {
		return CommandOutcome{}, err
	}
	if err := finish(ctx, tx, index, cmd, store.DedupEntry{Result: result}); err != nil {
		return CommandOutcome{}, err
	}
	return CommandOutcome{Result: ApplyResult{Index: index, Result: result}, Events: collected.events}, nil
}

// RecordRejection stores a deterministic *CommandError for cmd at index (dedup
// entry + applied index), so that a retry gets the same error. cmd is nil if
// the command could not be decoded.
func RecordRejection(ctx context.Context, tx store.StateTx, index uint64, cmd *pb.Command, cmdErr *CommandError) error {
	return finish(ctx, tx, index, cmd, store.DedupEntry{ErrorCode: cmdErr.Code, ErrorMessage: cmdErr.Message})
}

// finish writes the dedup entry, prunes old ones and stores the applied index
// in the same transaction as the data (ADR 0012 A1).
func finish(ctx context.Context, tx store.StateTx, index uint64, cmd *pb.Command, e store.DedupEntry) error {
	if cmd != nil && cmd.GetRequestId() != "" {
		e.RequestID = cmd.GetRequestId()
		e.AppliedIndex = index
		e.IssuedAtMs = cmd.GetIssuedAtMs()
		if err := tx.PutDedup(ctx, e); err != nil {
			return err
		}
		if err := tx.PruneDedup(ctx, cmd.GetIssuedAtMs()-dedupRetention.Milliseconds()); err != nil {
			return err
		}
	}
	return tx.SetAppliedIndex(ctx, index)
}

func resultFromDedup(index uint64, e store.DedupEntry) ApplyResult {
	res := ApplyResult{Index: index, Result: e.Result, Duplicate: true}
	if e.ErrorCode != "" {
		res.Err = &CommandError{Code: e.ErrorCode, Message: e.ErrorMessage}
	}
	return res
}
