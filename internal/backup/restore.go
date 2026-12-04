// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/joinsider/pulsequorum/internal/cluster"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/secrets"
	"github.com/joinsider/pulsequorum/internal/store/sqlite"
)

// restoreTimeout bounds raft.Restore.
const restoreTimeout = 5 * time.Minute

// Errors of a restore. They are safe to show to the operator.
var (
	ErrRestoreBusy      = errors.New("backup: a restore is already running on this node")
	ErrRestoreNotLeader = errors.New("backup: this node is not the leader")
	ErrRestoreVoters    = errors.New("backup: restore needs a cluster whose only member is this node")
)

// RestoreNode is the part of the Raft node a restore needs.
type RestoreNode interface {
	ID() string
	IsLeader() bool
	Members() ([]cluster.Member, uint64, error)
	RestoreState(ctx context.Context, path string, minIndex uint64, timeout time.Duration) error
	Apply(ctx context.Context, cmd *pb.Command) (cluster.ApplyResult, error)
}

// Restorer restores a backup into this fresh cluster on the leader (ADR 0038,
// 4 steps 3-5 and 5B). The caller has authenticated the operator: the RPC
// accepts only this node's own voter certificate.
type Restorer struct {
	Node  RestoreNode
	State *sqlite.StateStore
	KEK   *secrets.KEK
	Log   *slog.Logger
	// DataDir holds this node's metrics.db; the leader imports the backup's
	// metrics there right after the restore (ADR 0038, 4 step 6).
	DataDir string

	mu sync.Mutex
}

// Restore checks the fresh-cluster conditions, builds the new state from the
// encrypted backup in src, installs it with raft.Restore and records the
// restore in the audit log. Nothing changes unless the whole file verifies.
func (r *Restorer) Restore(ctx context.Context, src io.ReadSeeker, o Opener) (Summary, error) {
	if !r.mu.TryLock() {
		return Summary{}, ErrRestoreBusy
	}
	defer r.mu.Unlock()
	log := r.Log
	if log == nil {
		log = slog.Default()
	}
	self := r.Node.ID()

	if err := r.checkFresh(ctx, self); err != nil {
		return Summary{}, err
	}
	path, sum, err := BuildState(ctx, r.State, src, o, r.KEK)
	if err != nil {
		return Summary{}, err
	}
	defer func() {
		if err := removeCopy(path); err != nil {
			log.Error("remove restore file", "path", path, "error", err)
		}
	}()
	// Leadership or membership may have changed while the file was built.
	if err := r.checkFresh(ctx, self); err != nil {
		return Summary{}, err
	}
	if err := r.Node.RestoreState(ctx, path, sum.Header.AppliedIndex, restoreTimeout); err != nil {
		return Summary{}, fmt.Errorf("backup: install restored state: %w", err)
	}
	log.Warn("backup restored", "backup_id", sum.Header.BackupID,
		"source_node", sum.Header.SourceNode, "source_applied_index", sum.Header.AppliedIndex)

	// The audit entry also moves the applied index past the restored snapshot
	// (ADR 0038, 4 step 5).
	if err := r.record(ctx, log, self, sum); err != nil {
		return sum, fmt.Errorf("backup: restored, but the audit entry failed: %w", err)
	}
	if sum.Header.Scope.Metrics {
		if err := r.importMetrics(ctx, src, o, sum); err != nil {
			return sum, fmt.Errorf("backup: restored, but the metrics import failed (retry with \"pulsequorum admin restore-metrics\"): %w", err)
		}
	}
	return sum, nil
}

// importMetrics imports the backup's metrics into this node's metrics.db.
// The state is already restored; the metrics are local and need no Raft.
func (r *Restorer) importMetrics(ctx context.Context, src io.ReadSeeker, o Opener, sum Summary) error {
	if r.DataDir == "" {
		return errors.New("backup: no data directory for metrics")
	}
	if _, err := src.Seek(0, io.SeekStart); err != nil {
		return err
	}
	_, err := RestoreMetrics(ctx, r.DataDir, sum.Header.BackupID, src, o)
	return err
}

// checkFresh enforces ADR 0038 5B: this node leads a cluster whose only voter
// it is, and the state holds no business data and no earlier restore.
func (r *Restorer) checkFresh(ctx context.Context, self string) error {
	if !r.Node.IsLeader() {
		return ErrRestoreNotLeader
	}
	members, _, err := r.Node.Members()
	if err != nil {
		return fmt.Errorf("backup: read raft configuration: %w", err)
	}
	var voters []string
	for _, m := range members {
		if m.Voter {
			voters = append(voters, m.ID)
		}
	}
	// Nonvoters count too: a joining node would miss the restore.
	if len(members) != 1 || len(voters) != 1 || !slices.Contains(voters, self) {
		return fmt.Errorf("%w (%d members, %d voters)", ErrRestoreVoters, len(members), len(voters))
	}
	return r.State.CheckRestorable(ctx, self)
}

func (r *Restorer) record(ctx context.Context, log *slog.Logger, self string, sum Summary) error {
	level, err := r.State.CommandLevel(ctx)
	if err != nil {
		return err
	}
	rb := &pb.RecordBackup{
		BackupId:           sum.Header.BackupID,
		Kind:               pb.RecordBackup_KIND_RESTORE,
		Metrics:            sum.Header.Scope.Metrics,
		MetricsFromMs:      sum.Header.Scope.MetricsFromMs,
		SourceAppliedIndex: sum.Header.AppliedIndex,
		SourceNode:         sum.Header.SourceNode,
	}
	if level < cluster.BackupCommandLevel {
		// Without the command the applied index catches up with the next
		// command the cluster applies.
		log.Warn("backup restore recorded locally only", "backup_id", rb.GetBackupId(), "command_level", level)
		return nil
	}
	cmd, err := cluster.NewRecordBackup(uuid.NewString(), rb)
	if err != nil {
		return err
	}
	cmd.Actor = &pb.Actor{Kind: pb.Actor_KIND_SYSTEM, Id: "cli:" + self}
	res, err := r.Node.Apply(ctx, cmd)
	if err != nil {
		return err
	}
	return res.Err
}

// spoolLimit bounds the encrypted backup a node accepts for a restore.
const spoolLimit = 8 << 30

// ErrSpoolTooLarge reports a backup above spoolLimit.
var ErrSpoolTooLarge = fmt.Errorf("backup: file exceeds %d bytes", int64(spoolLimit))

// Spool stores an incoming encrypted backup in a temporary file (0600) in dir,
// so it can be read after the stream ends. The caller removes the file.
func Spool(dir string, next func() ([]byte, error)) (*os.File, error) {
	return spoolWithLimit(dir, spoolLimit, next)
}

func spoolWithLimit(dir string, limit int64, next func() ([]byte, error)) (*os.File, error) {
	f, err := os.CreateTemp(dir, ".restore-*.ucbak")
	if err != nil {
		return nil, fmt.Errorf("backup: spool: %w", err)
	}
	fail := func(err error) (*os.File, error) {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return nil, err
	}
	var n int64
	for {
		chunk, err := next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fail(err)
		}
		n += int64(len(chunk))
		if n > limit {
			return fail(ErrSpoolTooLarge)
		}
		if _, err := f.Write(chunk); err != nil {
			return fail(fmt.Errorf("backup: spool: %w", err))
		}
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return fail(fmt.Errorf("backup: spool: %w", err))
	}
	return f, nil
}
