// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package admincli

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/joinsider/pulsequorum/internal/backup"
	"github.com/joinsider/pulsequorum/internal/cluster"
	"github.com/joinsider/pulsequorum/internal/clusternet"
	"github.com/joinsider/pulsequorum/internal/config"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/secrets"
	"github.com/joinsider/pulsequorum/internal/store/sqlite"
	"github.com/joinsider/pulsequorum/internal/version"
)

// backupTimeout bounds a whole export: read index, copy, output and audit.
const backupTimeout = 30 * time.Minute

// stdoutOut is the --out value that writes the backup to stdout.
const stdoutOut = "-"

// flagMetricsSince is the name of the --metrics-since flag.
const flagMetricsSince = "metrics-since"

// partialSuffix is appended to --out while the backup is written. The file
// is renamed to --out only when it is complete.
const partialSuffix = ".partial"

// runBackup writes an encrypted backup of this node's data (ADR 0038, 3).
// Like reset-password it runs next to the running node: it takes the read
// index from the leader (3B), copies state.db with VACUUM INTO, exports from
// that copy, and records the export in the cluster audit log when the cluster
// supports RecordBackup. Messages go to stderr; with --out - the backup is the
// only thing on stdout.
func runBackup(ctx context.Context, cfg config.Config, args []string, env Env) error {
	f, err := parseBackupFlags(args, env)
	if err != nil || f == nil {
		return err
	}
	if err := validateBackupFlags(f.out, f.metrics, f.sinceGiven, f.metricsSince); err != nil {
		return err
	}
	if err := refuseExisting(f.out); err != nil {
		return err
	}
	// The encryption is built before the cluster is touched, so a bad
	// passphrase or recipient fails fast.
	choice, err := backupSealer(env, f.recipients, f.recipientsFile, f.passphraseFile)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, backupTimeout)
	defer cancel()
	logger := slog.New(slog.NewTextHandler(env.Stderr, nil))

	src, err := openBackupSource(ctx, cfg, logger)
	if err != nil {
		return err
	}
	defer src.close()
	kek, err := secrets.LoadKEK(cfg.DataDir, cfg.MasterKey, cfg.MasterKeyFile)
	if err != nil {
		return fmt.Errorf("master key: %w", err)
	}
	metricsDB, metricsFromMs, err := openMetricsForBackup(ctx, cfg, f)
	if err != nil {
		return err
	}
	if metricsDB != nil {
		defer func() { _ = metricsDB.Close() }()
	}

	backupID := uuid.Must(uuid.NewV7()).String()
	opts := backup.Options{
		Sealer:         choice.Sealer,
		KEK:            kek,
		ProgramVersion: version.Version,
		BackupID:       backupID,
		CreatedMs:      time.Now().UnixMilli(),
		SourceNode:     src.id,
		AuthMode:       string(cfg.AuthMode),
		Metrics:        f.metrics,
		MetricsFromMs:  metricsFromMs,
	}
	res, dest, err := exportBackup(ctx, src.state, metricsDB, f.out, env, opts)
	if err != nil {
		return err
	}

	rb := &pb.RecordBackup{
		BackupId:              backupID,
		Kind:                  pb.RecordBackup_KIND_EXPORT,
		RecipientFingerprints: choice.Fingerprints,
		Passphrase:            choice.Passphrase,
		Metrics:               f.metrics,
		MetricsFromMs:         metricsFromMs,
		SourceAppliedIndex:    res.Header.AppliedIndex,
		SourceNode:            src.id,
	}
	if err := auditBackup(ctx, src.state, cfg.ClusterAdvertise, src.sec, src.id, rb, logger); err != nil {
		_, _ = fmt.Fprintf(env.Stderr, "warning: backup %s was written to %s but is not in the cluster audit log\n", backupID, dest)
		return fmt.Errorf("backup file is complete but unaudited: %w", err)
	}

	printBackupSummary(env.Stderr, backupID, dest, res)
	return nil
}

// backupFlags are the flags of admin backup.
type backupFlags struct {
	out, recipientsFile, passphraseFile string
	recipients                          stringList
	metrics                             bool
	metricsSince                        time.Duration
	sinceGiven                          bool // --metrics-since was set
}

// parseBackupFlags parses the arguments of admin backup. For --help it returns
// nil flags and no error.
func parseBackupFlags(args []string, env Env) (*backupFlags, error) {
	f := &backupFlags{}
	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	fs.SetOutput(env.Stderr)
	fs.StringVar(&f.out, "out", "", "write the backup to this file; \"-\" for stdout (required)")
	fs.Var(&f.recipients, "recipient", "age recipient of the backup (age1..., X25519), repeatable")
	fs.StringVar(&f.recipientsFile, "recipients-file", "", "read age recipients from this file, one per line")
	fs.StringVar(&f.passphraseFile, "passphrase-file", "", "read the passphrase from this file instead of stdin")
	fs.BoolVar(&f.metrics, "metrics", false, "also export the metrics data (metrics.db)")
	fs.DurationVar(&f.metricsSince, flagMetricsSince, 0, "with --metrics: only metrics of this duration before now (0 = all)")
	fs.Usage = func() {
		_, _ = fmt.Fprint(env.Stderr, "usage: pulsequorum admin backup --out <file> (--recipient <age1…> | --recipients-file <file> | --passphrase-file <file> | passphrase on stdin) [--metrics [--metrics-since <duration>]]\n\n"+
			"Writes an encrypted backup of the cluster state, and optionally the metrics, from this node.\n"+
			"The node must be running and the cluster must have a leader. The file is created with mode 0600\n"+
			"and is never overwritten; \"-\" writes to stdout. Without a recipient the passphrase is read from\n"+
			"stdin (twice, without echo, on a terminal). Progress is printed to stderr.\n\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil, nil
		}
		return nil, usageError("%v", err)
	}
	if fs.NArg() > 0 {
		return nil, usageError("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	fs.Visit(func(fl *flag.Flag) {
		if fl.Name == flagMetricsSince {
			f.sinceGiven = true
		}
	})
	return f, nil
}

// backupSource is this node's state, read as of a read index of the cluster.
type backupSource struct {
	id        string
	state     *sqlite.StateStore
	sec       clusternet.Security
	closeConn func()
}

// close releases the connection to the cluster and the state.
func (s *backupSource) close() {
	s.closeConn()
	_ = s.state.Close()
}

// openBackupSource opens the state of this node and waits until the read index
// of the cluster is reached, so that the export is at least as new as the
// cluster's last commit. The caller closes the source.
func openBackupSource(ctx context.Context, cfg config.Config, logger *slog.Logger) (*backupSource, error) {
	id, err := nodeID(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(filepath.Join(cfg.DataDir, sqlite.StateFile)); err != nil {
		return nil, fmt.Errorf("no state in %s: %w", cfg.DataDir, err)
	}
	state, err := sqlite.OpenState(ctx, cfg.DataDir)
	if err != nil {
		return nil, err
	}
	src := &backupSource{id: id, state: state, closeConn: func() {
		// There is no connection yet; it is replaced below once one exists.
	}}
	src.sec, err = voterSecurity(ctx, cfg.DataDir, id, state)
	if err != nil {
		src.close()
		return nil, err
	}
	conn, closeConn, err := newReadIndexSource(cfg.ClusterAdvertise, src.sec, state)
	if err != nil {
		src.close()
		return nil, err
	}
	src.closeConn = closeConn
	readIdx, err := waitReadIndex(ctx, conn, readIndexTimeout)
	if err != nil {
		src.close()
		return nil, err
	}
	logger.Info("read index reached", "commit_index", readIdx)
	return src, nil
}

// openMetricsForBackup opens the metrics of the node read-only when they are
// exported. It returns no database when they are not, and the start of the
// exported window (0 = all).
func openMetricsForBackup(ctx context.Context, cfg config.Config, f *backupFlags) (*sql.DB, int64, error) {
	if !f.metrics {
		return nil, 0, nil
	}
	db, err := backup.OpenMetricsReadOnly(ctx, cfg.DataDir)
	if err != nil {
		return nil, 0, err
	}
	var fromMs int64
	if f.sinceGiven && f.metricsSince > 0 {
		fromMs = time.Now().Add(-f.metricsSince).UnixMilli()
	}
	return db, fromMs, nil
}

// exportBackup writes the backup to out, or to stdout for stdoutOut. It returns
// the result and the name of the destination.
func exportBackup(ctx context.Context, state *sqlite.StateStore, metricsDB *sql.DB, out string, env Env, opts backup.Options) (backup.Result, string, error) {
	if out == stdoutOut {
		res, err := backup.ExportLocal(ctx, state, metricsDB, env.Stdout, opts)
		return res, "stdout", err
	}
	var res backup.Result
	err := writeFileAtomic(out, func(w io.Writer) error {
		var werr error
		res, werr = backup.ExportLocal(ctx, state, metricsDB, w, opts)
		return werr
	})
	return res, out, err
}

// validateBackupFlags checks the flag combinations that need no cluster.
func validateBackupFlags(out string, metrics, sinceGiven bool, since time.Duration) error {
	if out == "" {
		return usageError("--out is required")
	}
	if sinceGiven && !metrics {
		return usageError("--metrics-since needs --metrics")
	}
	if since < 0 {
		return usageError("--metrics-since must not be negative")
	}
	return nil
}

// refuseExisting fails if path exists. Backups are never overwritten.
func refuseExisting(path string) error {
	if path == stdoutOut {
		return nil
	}
	_, err := os.Lstat(path)
	switch {
	case err == nil:
		return fmt.Errorf("%s exists; choose another --out, backups are never overwritten", path)
	case errors.Is(err, fs.ErrNotExist):
		return nil
	default:
		return fmt.Errorf("check %s: %w", path, err)
	}
}

// writeFileAtomic writes a new file at path with mode 0600. The content goes
// to path+".partial" in the same directory, which is synced and renamed to
// path only when write has succeeded. On any error the partial file is removed.
func writeFileAtomic(path string, write func(io.Writer) error) (err error) {
	if err := refuseExisting(path); err != nil {
		return err
	}
	partial := path + partialSuffix
	f, err := os.OpenFile(partial, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // G304: the operator names the file
	if err != nil {
		return fmt.Errorf("create %s: %w", partial, err)
	}
	defer func() {
		if err != nil {
			_ = f.Close()
			_ = os.Remove(partial)
		}
	}()
	bw := bufio.NewWriter(f)
	if err = write(bw); err != nil {
		return err
	}
	if err = bw.Flush(); err != nil {
		return fmt.Errorf("write %s: %w", partial, err)
	}
	if err = f.Sync(); err != nil {
		return fmt.Errorf("sync %s: %w", partial, err)
	}
	if err = f.Close(); err != nil {
		return fmt.Errorf("close %s: %w", partial, err)
	}
	if err = refuseExisting(path); err != nil {
		return err
	}
	if err = os.Rename(partial, path); err != nil {
		return fmt.Errorf("rename %s to %s: %w", partial, path, err)
	}
	if d, derr := os.Open(filepath.Dir(path)); derr == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// auditBackup records the export in the cluster audit log (ADR 0038, 3). Below
// BackupCommandLevel the cluster cannot store the record yet, so it is only
// logged here.
func auditBackup(ctx context.Context, state *sqlite.StateStore, localAddr string, sec clusternet.Security, nodeID string, rb *pb.RecordBackup, logger *slog.Logger) error {
	level, err := state.CommandLevel(ctx)
	if err != nil {
		return fmt.Errorf("read command level: %w", err)
	}
	if level < cluster.BackupCommandLevel {
		logger.Warn("backup recorded locally only",
			"backup_id", rb.GetBackupId(),
			"recipient_fingerprints", rb.GetRecipientFingerprints(),
			"recipients", len(rb.GetRecipientFingerprints()), // 0: encrypted with a passphrase
			"command_level", level,
			"required_level", cluster.BackupCommandLevel)
		return nil
	}
	cmd, err := cluster.NewRecordBackup(uuid.NewString(), rb)
	if err != nil {
		return err
	}
	cmd.Actor = &pb.Actor{Kind: pb.Actor_KIND_SYSTEM, Id: "cli:" + nodeID}
	return applyOnLeader(ctx, localAddr, sec, cmd)
}

// printBackupSummary reports the export on stderr: ID, place, applied index
// of the copy and the number of records per type.
func printBackupSummary(w io.Writer, backupID, dest string, res backup.Result) {
	_, _ = fmt.Fprintf(w, "backup %s written to %s\napplied index %d, command level %d\n",
		backupID, dest, res.Header.AppliedIndex, res.Header.CommandLevel)
	types := make([]string, 0, len(res.Counts))
	for typ := range res.Counts {
		types = append(types, typ)
	}
	sort.Strings(types)
	for _, typ := range types {
		_, _ = fmt.Fprintf(w, "  %-28s %d\n", typ, res.Counts[typ])
	}
}
