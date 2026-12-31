// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package admincli

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/joinsider/pulsequorum/internal/backup"
	"github.com/joinsider/pulsequorum/internal/config"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/store/sqlite"
)

// restoreTimeout bounds a whole restore: verification, upload and import.
const restoreTimeout = 30 * time.Minute

// restoreChunkBytes is the size of the file chunks sent to the cluster.
const restoreChunkBytes = 256 << 10

// maxIdentityFileBytes bounds an age identity file read for a restore.
const maxIdentityFileBytes = 64 << 10

// runRestore restores a backup into this fresh cluster (ADR 0038, 4). The
// file is decrypted and verified completely before the cluster is touched; a
// dry run prints what it contains. With --yes the local node streams the file
// to the leader, which checks the fresh-cluster conditions and imports it.
func runRestore(ctx context.Context, cfg config.Config, args []string, env Env) error {
	opts, err := parseRestoreFlags(args, env)
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, restoreTimeout)
	defer cancel()
	logger := slog.New(slog.NewTextHandler(env.Stderr, nil))

	f, err := os.Open(opts.in)
	if err != nil {
		return fmt.Errorf("open backup: %w", err)
	}
	defer func() { _ = f.Close() }()

	// The key is read once; the start message for the cluster and the opener
	// for the dry run come from the same bytes.
	start, opener, err := restoreKey(env, opts.identityFile, opts.passphraseFile)
	if err != nil {
		return err
	}
	summary, err := backup.Verify(ctx, f, opener)
	if err != nil {
		return fmt.Errorf("verify %s: %w", opts.in, err)
	}
	printRestorePlan(env.Stdout, summary)
	if summary.Header.AuthMode != string(cfg.AuthMode) {
		_, _ = fmt.Fprintf(env.Stderr, "warning: the backup was made with AUTH_MODE=%q, this node runs with AUTH_MODE=%s; "+
			"restore keeps the tenant-organisation bindings, so the new cluster must use the same AUTH_MODE and issuer\n",
			summary.Header.AuthMode, cfg.AuthMode)
	}
	if !opts.yes {
		_, _ = fmt.Fprintln(env.Stdout, "dry run only; rerun with --yes to restore into this fresh cluster")
		return nil
	}

	if cfg.ClusterAdvertise == "" {
		return errors.New("CLUSTER_ADVERTISE is not set; the restore needs the address of this node")
	}
	id, err := nodeID(cfg.DataDir)
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(cfg.DataDir, sqlite.StateFile)); err != nil {
		return fmt.Errorf("no state in %s: %w", cfg.DataDir, err)
	}
	state, err := sqlite.OpenState(ctx, cfg.DataDir)
	if err != nil {
		return err
	}
	defer func() { _ = state.Close() }()
	sec, err := voterSecurity(ctx, cfg.DataDir, id, state)
	if err != nil {
		return err
	}
	// The stream goes to the local node, never to the leader: the server only
	// accepts the voter certificate of the node it runs on.
	conn, err := findLocalNode(ctx, cfg, id, sec).dial()
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	stream, err := pb.NewClusterServiceClient(conn).RestoreBackup(ctx)
	if err != nil {
		return mapRestoreError(err)
	}
	if err := stream.Send(&pb.RestoreBackupRequest{Part: &pb.RestoreBackupRequest_Start{Start: start}}); err != nil {
		return sendRestoreError(stream, err)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("rewind backup: %w", err)
	}
	if err := sendBackup(stream, f); err != nil {
		return err
	}
	resp, err := stream.CloseAndRecv()
	if err != nil {
		return mapRestoreError(err)
	}
	logger.Info("restore applied", "backup_id", resp.GetBackupId(), "applied_index", resp.GetAppliedIndex())
	printRestoreResult(env.Stdout, resp, summary.Header.Scope.Metrics, summary.PublishedStatusPages, opts.in)
	return nil
}

// restoreOptions are the flags of admin restore.
type restoreOptions struct {
	in, identityFile, passphraseFile string
	yes                              bool
}

// parseRestoreFlags returns flag.ErrHelp if only the help was printed.
func parseRestoreFlags(args []string, env Env) (restoreOptions, error) {
	var o restoreOptions
	fs := flag.NewFlagSet("restore", flag.ContinueOnError)
	fs.SetOutput(env.Stderr)
	fs.StringVar(&o.in, "in", "", "backup file to restore (required)")
	fs.StringVar(&o.identityFile, "identity-file", "", "age identity file that opens the backup")
	fs.StringVar(&o.passphraseFile, "passphrase-file", "", "read the backup passphrase from this file instead of stdin")
	fs.BoolVar(&o.yes, "yes", false, "restore for real; without it only the dry run is printed")
	fs.Usage = func() {
		_, _ = fmt.Fprint(env.Stderr, "usage: pulsequorum admin restore --in <file> (--identity-file <file> | --passphrase-file <file> | passphrase on stdin) [--yes]\n\n"+
			"Restores a backup into a fresh cluster: exactly one voter and no data. Without --yes only the\n"+
			"dry run is printed. The node must be running. Refresh sessions and signing keys are not restored.\n\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return o, err
		}
		return o, usageError("%v", err)
	}
	if fs.NArg() > 0 {
		return o, usageError("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	return o, validateRestoreFlags(o.in, o.identityFile, o.passphraseFile)
}

// sendBackup streams the encrypted file to the node in chunks.
func sendBackup(stream pb.ClusterService_RestoreBackupClient, f io.Reader) error {
	buf := make([]byte, restoreChunkBytes)
	for {
		n, rerr := f.Read(buf)
		if n > 0 {
			if err := stream.Send(&pb.RestoreBackupRequest{Part: &pb.RestoreBackupRequest_Chunk{Chunk: buf[:n]}}); err != nil {
				return sendRestoreError(stream, err)
			}
		}
		if errors.Is(rerr, io.EOF) {
			return nil
		}
		if rerr != nil {
			return fmt.Errorf("read backup: %w", rerr)
		}
	}
}

// validateRestoreFlags checks the flag combinations that need no cluster.
func validateRestoreFlags(in, identityFile, passphraseFile string) error {
	if in == "" {
		return usageError("--in is required")
	}
	if identityFile != "" && passphraseFile != "" {
		return usageError("use either --identity-file or --passphrase-file, not both")
	}
	return nil
}

// restoreKey reads the decryption key of a restore once. It returns the start
// message for the cluster and the opener for the local verification. The key
// is never logged or printed.
func restoreKey(env Env, identityFile, passphraseFile string) (*pb.RestoreBackupStart, backup.Opener, error) {
	if identityFile != "" {
		raw, err := readLimitedFile(identityFile, maxIdentityFileBytes)
		if err != nil {
			return nil, backup.Opener{}, fmt.Errorf("read identity file: %w", err)
		}
		opener, err := backup.ParseIdentities(bytes.NewReader(raw))
		if err != nil {
			return nil, backup.Opener{}, err
		}
		return &pb.RestoreBackupStart{Key: &pb.RestoreBackupStart_Identity{Identity: raw}}, opener, nil
	}
	pass, err := readPassphrase(env, passphraseFile, false)
	if err != nil {
		return nil, backup.Opener{}, err
	}
	opener, err := backup.WithPassphrase(pass)
	if err != nil {
		return nil, backup.Opener{}, err
	}
	return &pb.RestoreBackupStart{Key: &pb.RestoreBackupStart_Passphrase{Passphrase: pass}}, opener, nil
}

// readLimitedFile reads path and fails if it is larger than limit bytes.
func readLimitedFile(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path) //nolint:gosec // G304: the operator names the file
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > limit {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, limit)
	}
	return raw, nil
}

// printRestorePlan prints the verified content of a backup (the dry run).
func printRestorePlan(w io.Writer, s backup.Summary) {
	h := s.Header
	_, _ = fmt.Fprintf(w, "backup_id:       %q\n", h.BackupID)
	_, _ = fmt.Fprintf(w, "created:         %s\n", time.UnixMilli(h.CreatedMs).UTC().Format(time.RFC3339))
	_, _ = fmt.Fprintf(w, "source node:     %q\n", h.SourceNode)
	_, _ = fmt.Fprintf(w, "applied index:   %d\n", h.AppliedIndex)
	_, _ = fmt.Fprintf(w, "command level:   %d\n", h.CommandLevel)
	_, _ = fmt.Fprintf(w, "auth mode:       %q\n", h.AuthMode)
	_, _ = fmt.Fprintf(w, "program version: %q\n", h.ProgramVersion)
	if h.Scope.Metrics {
		from := "all"
		if h.Scope.MetricsFromMs > 0 {
			from = time.UnixMilli(h.Scope.MetricsFromMs).UTC().Format(time.RFC3339)
		}
		_, _ = fmt.Fprintf(w, "scope:           metrics from %s\n", from)
	} else {
		_, _ = fmt.Fprintln(w, "scope:           state only")
	}
	_, _ = fmt.Fprintf(w, "cutoff:          %s\n", time.UnixMilli(h.Scope.CutoffMs).UTC().Format(time.RFC3339))
	_, _ = fmt.Fprintln(w, "records:")
	printCounts(w, s.Counts)
	if s.PublishedStatusPages > 0 {
		_, _ = fmt.Fprintf(w, "warning: %d status page(s) in this backup are published and will become public after restore\n", s.PublishedStatusPages)
	}
}

// printRestoreResult reports the restore and the steps that follow it.
func printRestoreResult(w io.Writer, resp *pb.RestoreBackupResponse, metrics bool, publishedStatusPages int64, file string) {
	_, _ = fmt.Fprintf(w, "restored backup %q from %q (source node %q, applied index %d)\n",
		resp.GetBackupId(), file, resp.GetSourceNode(), resp.GetAppliedIndex())
	printCounts(w, resp.GetCounts())
	_, _ = fmt.Fprintln(w, "\nnext steps:")
	_, _ = fmt.Fprintln(w, "  - join the other voters to this cluster with a new join token")
	if metrics {
		_, _ = fmt.Fprintf(w, "  - on each voter run: pulsequorum admin restore-metrics --in %q\n", file)
	}
	if publishedStatusPages > 0 {
		_, _ = fmt.Fprintf(w, "  - %d restored status page(s) are published publicly; review or unpublish any withdrawn after the backup\n", publishedStatusPages)
	}
	_, _ = fmt.Fprintln(w, "  - all users must sign in again: refresh sessions and signing keys are not restored")
	_, _ = fmt.Fprintln(w, "  - API tokens stay valid")
}

// printCounts prints the number of records per type in TypeOrder.
func printCounts(w io.Writer, counts map[string]int64) {
	for _, typ := range backup.TypeOrder {
		n, ok := counts[typ]
		if !ok {
			continue
		}
		_, _ = fmt.Fprintf(w, "  %-28s %d\n", typ, n)
	}
}

// sendRestoreError returns the status the server sent when a Send failed. A
// Send that returns io.EOF means the stream ended; its status comes from
// CloseAndRecv.
func sendRestoreError(stream pb.ClusterService_RestoreBackupClient, sendErr error) error {
	if _, err := stream.CloseAndRecv(); err != nil {
		return mapRestoreError(err)
	}
	return fmt.Errorf("send backup: %w", sendErr)
}

// mapRestoreError turns a gRPC error of RestoreBackup into a clear message.
func mapRestoreError(err error) error {
	st, ok := status.FromError(err)
	if !ok {
		return fmt.Errorf("restore: %w", err)
	}
	switch st.Code() {
	case codes.FailedPrecondition:
		return fmt.Errorf("this cluster is not fresh or this node is not its only member: %s", st.Message())
	case codes.PermissionDenied:
		return errors.New(st.Message())
	case codes.Unimplemented:
		return errors.New("this node does not support restore")
	default:
		return fmt.Errorf("restore: %w", err)
	}
}
