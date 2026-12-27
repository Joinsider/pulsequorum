// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package membership

import (
	"bytes"
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"filippo.io/age"
	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/joinsider/pulsequorum/internal/backup"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/pki"
	"github.com/joinsider/pulsequorum/internal/store/sqlite"
)

// restoreStream is a client-streaming server stream that replays msgs.
type restoreStream struct {
	grpc.ServerStream
	ctx  context.Context
	msgs []*pb.RestoreBackupRequest
	sent *pb.RestoreBackupResponse
}

func (s *restoreStream) Context() context.Context { return s.ctx }

func (s *restoreStream) Recv() (*pb.RestoreBackupRequest, error) {
	if len(s.msgs) == 0 {
		return nil, io.EOF
	}
	m := s.msgs[0]
	s.msgs = s.msgs[1:]
	return m, nil
}

func (s *restoreStream) SendAndClose(r *pb.RestoreBackupResponse) error {
	s.sent = r
	return nil
}

// restoreCertCtx returns a context whose peer presents a voter certificate
// issued for nodeID by the cluster authority.
func restoreCertCtx(t *testing.T, e *probeJoinEnv, nodeID string) context.Context {
	t.Helper()
	key, err := pki.NewKey(pki.DefaultAlgorithm)
	if err != nil {
		t.Fatal(err)
	}
	csr, err := pki.NewCSR(key)
	if err != nil {
		t.Fatal(err)
	}
	issued, err := e.auth.IssueSelf(e.ctx, nodeID, csr)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(issued.ChainDER[0])
	if err != nil {
		t.Fatal(err)
	}
	return peerCtxWithCert(e.ctx, leaf)
}

// restoreIdentity returns an age identity file for a fresh X25519 key.
func restoreIdentity(t *testing.T) []byte {
	t.Helper()
	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	return []byte(id.String())
}

// startMsg is the first message of a restore with an identity key.
func startMsg(identity []byte) *pb.RestoreBackupRequest {
	return &pb.RestoreBackupRequest{Part: &pb.RestoreBackupRequest_Start{Start: &pb.RestoreBackupStart{
		Key: &pb.RestoreBackupStart_Identity{Identity: identity},
	}}}
}

func chunkMsg(b []byte) *pb.RestoreBackupRequest {
	return &pb.RestoreBackupRequest{Part: &pb.RestoreBackupRequest_Chunk{Chunk: b}}
}

// restoreEnv returns a probe-join environment (a real cluster of one voter)
// with a spool directory and a logger that discards.
func restoreEnv(t *testing.T) (*probeJoinEnv, string) {
	t.Helper()
	e := newProbeJoinEnv(t)
	dir := t.TempDir()
	e.svc.RestoreSpoolDir = dir
	return e, dir
}

// expectEmptyDir fails the test if dir holds any file.
func expectEmptyDir(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("spool dir holds %v after the call, want empty", names)
	}
}

func TestRestoreBackupCallerChecks(t *testing.T) {
	e, _ := restoreEnv(t)
	identity := restoreIdentity(t)
	other := uuid.NewString()

	tests := []struct {
		name     string
		ctx      func() context.Context
		restore  bool
		msgs     []*pb.RestoreBackupRequest
		wantCode codes.Code
	}{
		{
			name:     "other voter is denied",
			ctx:      func() context.Context { return restoreCertCtx(t, e, other) },
			restore:  true,
			msgs:     []*pb.RestoreBackupRequest{startMsg(identity)},
			wantCode: codes.PermissionDenied,
		},
		{
			name:     "no certificate is denied",
			ctx:      func() context.Context { return e.ctx },
			restore:  true,
			msgs:     []*pb.RestoreBackupRequest{startMsg(identity)},
			wantCode: codes.PermissionDenied,
		},
		{
			name:     "no restore function is unimplemented",
			ctx:      func() context.Context { return restoreCertCtx(t, e, e.node.ID()) },
			restore:  false,
			msgs:     []*pb.RestoreBackupRequest{startMsg(identity)},
			wantCode: codes.Unimplemented,
		},
		{
			name:     "empty stream is invalid",
			ctx:      func() context.Context { return restoreCertCtx(t, e, e.node.ID()) },
			restore:  true,
			msgs:     nil,
			wantCode: codes.InvalidArgument,
		},
		{
			name:     "first message is a chunk",
			ctx:      func() context.Context { return restoreCertCtx(t, e, e.node.ID()) },
			restore:  true,
			msgs:     []*pb.RestoreBackupRequest{chunkMsg([]byte("data"))},
			wantCode: codes.InvalidArgument,
		},
		{
			name:     "start without key",
			ctx:      func() context.Context { return restoreCertCtx(t, e, e.node.ID()) },
			restore:  true,
			msgs:     []*pb.RestoreBackupRequest{{Part: &pb.RestoreBackupRequest_Start{Start: &pb.RestoreBackupStart{}}}},
			wantCode: codes.InvalidArgument,
		},
		{
			name:    "second start mid-stream",
			ctx:     func() context.Context { return restoreCertCtx(t, e, e.node.ID()) },
			restore: true,
			msgs: []*pb.RestoreBackupRequest{
				startMsg(identity), chunkMsg([]byte("part")), startMsg(identity),
			},
			wantCode: codes.InvalidArgument,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			svc := *e.svc
			svc.Restore = nil
			if tc.restore {
				svc.Restore = func(context.Context, io.ReadSeeker, backup.Opener) (backup.Summary, error) {
					t.Error("Restore called, want the request rejected before")
					return backup.Summary{}, nil
				}
			}
			stream := &restoreStream{ctx: tc.ctx(), msgs: tc.msgs}
			err := svc.RestoreBackup(stream)
			if got := status.Code(err); got != tc.wantCode {
				t.Fatalf("code = %v (%v), want %v", got, err, tc.wantCode)
			}
		})
	}
}

func TestRestoreBackupGarbageIdentity(t *testing.T) {
	e, dir := restoreEnv(t)
	const garbage = "AGE-SECRET-KEY-1GARBAGEGARBAGEGARBAGEGARBAGEGARBAGEGARBAGE"
	e.svc.Restore = func(context.Context, io.ReadSeeker, backup.Opener) (backup.Summary, error) {
		t.Error("Restore called with a garbage identity")
		return backup.Summary{}, nil
	}
	stream := &restoreStream{
		ctx:  restoreCertCtx(t, e, e.node.ID()),
		msgs: []*pb.RestoreBackupRequest{startMsg([]byte(garbage)), chunkMsg([]byte("data"))},
	}
	err := e.svc.RestoreBackup(stream)
	if got := status.Code(err); got != codes.InvalidArgument {
		t.Fatalf("code = %v (%v), want InvalidArgument", got, err)
	}
	if strings.Contains(err.Error(), "GARBAGE") {
		t.Errorf("error %q echoes the identity", err)
	}
	expectEmptyDir(t, dir)
}

func TestRestoreBackupHappyPath(t *testing.T) {
	e, dir := restoreEnv(t)
	identity := restoreIdentity(t)
	payload := bytes.Repeat([]byte("encrypted-backup-"), 20_000)
	var msgs []*pb.RestoreBackupRequest
	msgs = append(msgs, startMsg(identity))
	for rest := payload; len(rest) > 0; {
		n := min(len(rest), 64<<10)
		msgs = append(msgs, chunkMsg(rest[:n]))
		rest = rest[n:]
	}

	var (
		called   bool
		gotBytes []byte
		spool    string
	)
	e.svc.Restore = func(_ context.Context, src io.ReadSeeker, _ backup.Opener) (backup.Summary, error) {
		called = true
		f, ok := src.(*os.File)
		if !ok {
			return backup.Summary{}, fmt.Errorf("src is %T, want *os.File", src)
		}
		spool = f.Name()
		fi, err := f.Stat()
		if err != nil {
			return backup.Summary{}, err
		}
		if fi.Mode().Perm() != 0o600 {
			t.Errorf("spool mode = %v, want 0600", fi.Mode().Perm())
		}
		gotBytes, err = io.ReadAll(src)
		if err != nil {
			return backup.Summary{}, err
		}
		return backup.Summary{
			Header: backup.Header{BackupID: "b-1", SourceNode: "n1", AppliedIndex: 42},
			Counts: map[string]int64{"monitors": 2},
		}, nil
	}
	stream := &restoreStream{ctx: restoreCertCtx(t, e, e.node.ID()), msgs: msgs}
	if err := e.svc.RestoreBackup(stream); err != nil {
		t.Fatalf("RestoreBackup: %v", err)
	}
	if !called {
		t.Fatal("Restore not called")
	}
	if !bytes.Equal(gotBytes, payload) {
		t.Errorf("Restore read %d bytes, want the %d streamed bytes", len(gotBytes), len(payload))
	}
	if filepath.Dir(spool) != dir {
		t.Errorf("spool in %s, want %s", filepath.Dir(spool), dir)
	}
	if stream.sent == nil {
		t.Fatal("no response sent")
	}
	if stream.sent.GetBackupId() != "b-1" || stream.sent.GetAppliedIndex() != 42 ||
		stream.sent.GetSourceNode() != "n1" || stream.sent.GetCounts()["monitors"] != 2 {
		t.Errorf("response = %+v", stream.sent)
	}
	expectEmptyDir(t, dir)
}

func TestRestoreBackupRemovesSpoolOnFailure(t *testing.T) {
	e, dir := restoreEnv(t)
	e.svc.Restore = func(context.Context, io.ReadSeeker, backup.Opener) (backup.Summary, error) {
		return backup.Summary{}, fmt.Errorf("wrapped: %w", sqlite.ErrNotFresh)
	}
	stream := &restoreStream{
		ctx:  restoreCertCtx(t, e, e.node.ID()),
		msgs: []*pb.RestoreBackupRequest{startMsg(restoreIdentity(t)), chunkMsg([]byte("data"))},
	}
	err := e.svc.RestoreBackup(stream)
	if got := status.Code(err); got != codes.FailedPrecondition {
		t.Fatalf("code = %v (%v), want FailedPrecondition", got, err)
	}
	expectEmptyDir(t, dir)
}

func TestRestoreCode(t *testing.T) {
	tests := []struct {
		err  error
		want codes.Code
	}{
		{backup.ErrRestoreBusy, codes.Aborted},
		{backup.ErrRestoreNotLeader, codes.FailedPrecondition},
		{backup.ErrRestoreVoters, codes.FailedPrecondition},
		{sqlite.ErrNotFresh, codes.FailedPrecondition},
		{backup.ErrDecrypt, codes.PermissionDenied},
		{io.ErrUnexpectedEOF, codes.InvalidArgument},
		{errors.New("disk on fire"), codes.Internal},
	}
	for _, tc := range tests {
		// Wrapped errors map like the sentinels themselves.
		for _, err := range []error{tc.err, fmt.Errorf("context: %w", tc.err)} {
			if got := status.Code(status.Error(restoreCode(err), err.Error())); got != tc.want {
				t.Errorf("restoreCode(%v) = %v, want %v", err, got, tc.want)
			}
		}
	}
}
