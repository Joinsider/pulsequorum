// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package membership

import (
	"bytes"
	"errors"
	"io"
	"os"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/joinsider/pulsequorum/internal/backup"
	"github.com/joinsider/pulsequorum/internal/clusternet"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/store/sqlite"
)

// maxIdentityBytes bounds the age identity file in the start message.
const maxIdentityBytes = 64 << 10

// RestoreBackup restores a backup into this fresh cluster (ADR 0038, 4). The
// interceptor admits voter certificates only; this handler further requires
// the caller to be this node itself, i.e. the admin CLI holding this node's
// private key. A restore needs host access anyway (ADR 0038, 7C), and no
// other voter can trigger it. The decryption key is used in memory only and
// never logged.
func (s *Service) RestoreBackup(stream pb.ClusterService_RestoreBackupServer) error {
	ctx := stream.Context()
	peer, ok := clusternet.Peer(ctx)
	if !ok || peer.NodeID == "" || peer.NodeID != s.Node.ID() {
		return status.Error(codes.PermissionDenied, "a restore can only be started by the local node's admin CLI")
	}
	if s.Restore == nil || s.RestoreSpoolDir == "" {
		return status.Error(codes.Unimplemented, "restore is not available on this node")
	}

	first, err := stream.Recv()
	if err != nil {
		return status.Error(codes.InvalidArgument, "restore stream ended before the start message")
	}
	start := first.GetStart()
	if start == nil {
		return status.Error(codes.InvalidArgument, "the first restore message must carry the key")
	}
	opener, err := restoreOpener(start)
	if err != nil {
		return status.Error(codes.InvalidArgument, err.Error())
	}

	spool, err := backup.Spool(s.RestoreSpoolDir, func() ([]byte, error) {
		msg, err := stream.Recv()
		if err != nil {
			return nil, err
		}
		if msg.GetStart() != nil {
			return nil, errors.New("backup: only the first restore message may carry the key")
		}
		return msg.GetChunk(), nil
	})
	if err != nil {
		if errors.Is(err, backup.ErrSpoolTooLarge) {
			return status.Error(codes.ResourceExhausted, err.Error())
		}
		return status.Error(codes.InvalidArgument, err.Error())
	}
	defer func() {
		_ = spool.Close()
		_ = os.Remove(spool.Name())
	}()

	sum, err := s.Restore(ctx, spool, opener)
	if err != nil {
		s.Log.Error("restore failed", "error", err)
		return status.Error(restoreCode(err), err.Error())
	}
	return stream.SendAndClose(&pb.RestoreBackupResponse{
		BackupId:     sum.Header.BackupID,
		Counts:       sum.Counts,
		AppliedIndex: sum.Header.AppliedIndex,
		SourceNode:   sum.Header.SourceNode,
	})
}

func restoreOpener(start *pb.RestoreBackupStart) (backup.Opener, error) {
	switch k := start.GetKey().(type) {
	case *pb.RestoreBackupStart_Identity:
		if len(k.Identity) == 0 || len(k.Identity) > maxIdentityBytes {
			return backup.Opener{}, errors.New("invalid identity")
		}
		return backup.ParseIdentities(bytes.NewReader(k.Identity))
	case *pb.RestoreBackupStart_Passphrase:
		return backup.WithPassphrase(k.Passphrase)
	}
	return backup.Opener{}, errors.New("the start message carries no key")
}

func restoreCode(err error) codes.Code {
	switch {
	case errors.Is(err, backup.ErrRestoreBusy):
		return codes.Aborted
	case errors.Is(err, backup.ErrRestoreNotLeader), errors.Is(err, backup.ErrRestoreVoters),
		errors.Is(err, sqlite.ErrNotFresh):
		return codes.FailedPrecondition
	case errors.Is(err, backup.ErrDecrypt):
		return codes.PermissionDenied
	case errors.Is(err, io.ErrUnexpectedEOF):
		return codes.InvalidArgument
	}
	return codes.Internal
}
