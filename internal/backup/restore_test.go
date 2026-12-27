// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package backup

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/cluster"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/store/sqlite"
	"github.com/joinsider/pulsequorum/internal/tenant"
)

// fakeRestoreNode is a RestoreNode that records what the restore asks of it.
// RestoreState calls onRestore if set, so a test can check the file or block.
type fakeRestoreNode struct {
	id        string
	leader    bool
	members   []cluster.Member
	onRestore func(path string) error

	mu       sync.Mutex
	restored []string
	minIndex []uint64
	applied  []*pb.Command
}

func (f *fakeRestoreNode) ID() string     { return f.id }
func (f *fakeRestoreNode) IsLeader() bool { return f.leader }

func (f *fakeRestoreNode) Members() ([]cluster.Member, uint64, error) {
	return f.members, 1, nil
}

func (f *fakeRestoreNode) RestoreState(_ context.Context, path string, minIndex uint64, _ time.Duration) error {
	f.mu.Lock()
	f.restored = append(f.restored, path)
	f.minIndex = append(f.minIndex, minIndex)
	f.mu.Unlock()
	if f.onRestore != nil {
		return f.onRestore(path)
	}
	return nil
}

func (f *fakeRestoreNode) Apply(_ context.Context, cmd *pb.Command) (cluster.ApplyResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.applied = append(f.applied, cmd)
	return cluster.ApplyResult{}, nil
}

func (f *fakeRestoreNode) calls() (restored []string, applied []*pb.Command) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.restored...), append([]*pb.Command(nil), f.applied...)
}

// rstSelf returns the single-member configuration of a node named "n1".
func rstSelf() []cluster.Member {
	return []cluster.Member{{ID: "n1", Address: "10.0.0.1:8443", Voter: true}}
}

// rstLiveStore returns a fresh live store with the given command level and
// the directory it lives in. extra seeds more rows before the store opens.
func rstLiveStore(t *testing.T, level int, extra ...string) (*sqlite.StateStore, string) {
	t.Helper()
	dir := t.TempDir()
	st := tgtNewStore(t, dir, func(db *sql.DB) {
		expExec(t, db, `INSERT OR REPLACE INTO fsm_meta (key, value) VALUES ('command_level', ?)`, level)
		for _, s := range extra {
			expExec(t, db, s)
		}
	})
	return st, dir
}

// rstBackup exports a source store with a monitor and returns the encrypted
// backup, sealed for id, and the source KEK the backup was written with.
func rstBackup(t *testing.T) (data []byte, o Opener) {
	t.Helper()
	kekA := expKEK(t)
	id, _ := expIdentity(t)
	src, _, _ := tgtSeedA(t, kekA)
	return tgtExport(t, src, kekA, id), tgtOpener(t, id)
}

func TestRestoreNotLeader(t *testing.T) {
	st, dir := rstLiveStore(t, 12)
	node := &fakeRestoreNode{id: "n1", leader: false, members: rstSelf()}
	data, o := rstBackup(t)
	r := &Restorer{Node: node, State: st, KEK: expKEK(t), Log: slog.New(slog.DiscardHandler)}

	_, err := r.Restore(t.Context(), bytes.NewReader(data), o)
	if !errors.Is(err, ErrRestoreNotLeader) {
		t.Fatalf("err = %v, want ErrRestoreNotLeader", err)
	}
	if restored, applied := node.calls(); len(restored) != 0 || len(applied) != 0 {
		t.Errorf("RestoreState or Apply called on a non-leader")
	}
	expNoCopies(t, dir)
}

func TestRestoreNeedsSingleVoter(t *testing.T) {
	tests := []struct {
		name    string
		members []cluster.Member
	}{
		{"second voter", []cluster.Member{
			{ID: "n1", Voter: true}, {ID: "n2", Voter: true},
		}},
		{"nonvoter joins", []cluster.Member{
			{ID: "n1", Voter: true}, {ID: "n2", Voter: false},
		}},
		{"only nonvoter besides self", []cluster.Member{
			{ID: "n1", Voter: false}, {ID: "n2", Voter: true},
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			st, dir := rstLiveStore(t, 12)
			node := &fakeRestoreNode{id: "n1", leader: true, members: tc.members}
			data, o := rstBackup(t)
			r := &Restorer{Node: node, State: st, KEK: expKEK(t), Log: slog.New(slog.DiscardHandler)}

			_, err := r.Restore(t.Context(), bytes.NewReader(data), o)
			if !errors.Is(err, ErrRestoreVoters) {
				t.Fatalf("err = %v, want ErrRestoreVoters", err)
			}
			if restored, _ := node.calls(); len(restored) != 0 {
				t.Error("RestoreState called")
			}
			expNoCopies(t, dir)
		})
	}
}

func TestRestoreNotFresh(t *testing.T) {
	// A foreign tenant is business data: the restore must refuse it.
	st, dir := rstLiveStore(t, 12, `INSERT INTO tenants (id, name, zitadel_org_id, plan, limits_json, suspended, created_ms, updated_ms, source)
		VALUES ('t-x', 'Foreign', NULL, '`+tenant.DefaultPlanID+`', '{}', 0, 1, 1, 'bootstrap')`)
	node := &fakeRestoreNode{id: "n1", leader: true, members: rstSelf()}
	data, o := rstBackup(t)
	r := &Restorer{Node: node, State: st, KEK: expKEK(t), Log: slog.New(slog.DiscardHandler)}

	_, err := r.Restore(t.Context(), bytes.NewReader(data), o)
	if !errors.Is(err, sqlite.ErrNotFresh) {
		t.Fatalf("err = %v, want sqlite.ErrNotFresh", err)
	}
	if restored, applied := node.calls(); len(restored) != 0 || len(applied) != 0 {
		t.Error("RestoreState or Apply called on a non-fresh cluster")
	}
	expNoCopies(t, dir)
}

func TestRestoreHappyPath(t *testing.T) {
	const level = cluster.BackupCommandLevel
	st, dir := rstLiveStore(t, level)
	kekB := expKEK(t)
	data, o := rstBackup(t)

	var (
		seenMonitors int
		seenMode     os.FileMode
	)
	node := &fakeRestoreNode{id: "n1", leader: true, members: rstSelf()}
	node.onRestore = func(path string) error {
		fi, err := os.Stat(path)
		if err != nil {
			return err
		}
		seenMode = fi.Mode().Perm()
		cp, err := sqlite.OpenStateCopy(t.Context(), path)
		if err != nil {
			return err
		}
		defer func() { _ = cp.Close() }()
		return cp.ReadDB().QueryRowContext(t.Context(), "SELECT COUNT(*) FROM monitors").Scan(&seenMonitors)
	}
	r := &Restorer{Node: node, State: st, KEK: kekB, Log: slog.New(slog.DiscardHandler)}

	sum, err := r.Restore(t.Context(), bytes.NewReader(data), o)
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if sum.Header.BackupID != expBackupID {
		t.Errorf("summary backup id = %q", sum.Header.BackupID)
	}
	restored, applied := node.calls()
	if len(restored) != 1 {
		t.Fatalf("RestoreState called %d times, want 1", len(restored))
	}
	// The new raft index must lie above every index the restored rows carry
	// (audit_log.raft_index), so raft gets the source's applied index.
	node.mu.Lock()
	minIndex := node.minIndex[0]
	node.mu.Unlock()
	if minIndex == 0 || minIndex != sum.Header.AppliedIndex {
		t.Errorf("RestoreState minimum index = %d, want the source applied index %d", minIndex, sum.Header.AppliedIndex)
	}
	if seenMode != 0o600 {
		t.Errorf("restore file mode = %v, want 0600", seenMode)
	}
	if seenMonitors != 1 {
		t.Errorf("restore file holds %d monitors, want the 1 from the backup", seenMonitors)
	}
	if _, err := os.Stat(restored[0]); !os.IsNotExist(err) {
		t.Errorf("restore file %s still exists after Restore (err=%v)", restored[0], err)
	}
	expNoCopies(t, dir)

	if len(applied) != 1 {
		t.Fatalf("Apply called %d times, want 1", len(applied))
	}
	cmd := applied[0]
	rb := cmd.GetRecordBackup()
	if rb == nil {
		t.Fatalf("command carries no RecordBackup: %v", cmd)
	}
	if rb.GetKind() != pb.RecordBackup_KIND_RESTORE {
		t.Errorf("kind = %v, want KIND_RESTORE", rb.GetKind())
	}
	if rb.GetBackupId() != expBackupID || rb.GetSourceNode() != "n1" {
		t.Errorf("record = %+v", rb)
	}
	if len(rb.GetRecipientFingerprints()) != 0 || rb.GetPassphrase() {
		t.Errorf("restore record names recipients or a passphrase: %+v", rb)
	}
	if got, want := cmd.GetActor().GetId(), "cli:n1"; got != want {
		t.Errorf("actor = %q, want %q", got, want)
	}
}

func TestRestoreBelowBackupCommandLevel(t *testing.T) {
	st, dir := rstLiveStore(t, cluster.BackupCommandLevel-1)
	node := &fakeRestoreNode{id: "n1", leader: true, members: rstSelf()}
	data, o := rstBackup(t)
	r := &Restorer{Node: node, State: st, KEK: expKEK(t), Log: slog.New(slog.DiscardHandler)}

	if _, err := r.Restore(t.Context(), bytes.NewReader(data), o); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	restored, applied := node.calls()
	if len(restored) != 1 {
		t.Errorf("RestoreState called %d times, want 1", len(restored))
	}
	if len(applied) != 0 {
		t.Errorf("Apply called %d times below the command level, want 0", len(applied))
	}
	expNoCopies(t, dir)
}

func TestRestoreBusy(t *testing.T) {
	st, dir := rstLiveStore(t, cluster.BackupCommandLevel)
	data, o := rstBackup(t)
	started := make(chan struct{})
	release := make(chan struct{})
	node := &fakeRestoreNode{id: "n1", leader: true, members: rstSelf()}
	var once sync.Once
	node.onRestore = func(string) error {
		once.Do(func() { close(started) })
		<-release
		return nil
	}
	r := &Restorer{Node: node, State: st, KEK: expKEK(t), Log: slog.New(slog.DiscardHandler)}

	done := make(chan error, 1)
	go func() {
		_, err := r.Restore(t.Context(), bytes.NewReader(data), o)
		done <- err
	}()
	<-started

	_, err := r.Restore(t.Context(), bytes.NewReader(data), o)
	if !errors.Is(err, ErrRestoreBusy) {
		t.Errorf("second Restore: err = %v, want ErrRestoreBusy", err)
	}

	close(release)
	if err := <-done; err != nil {
		t.Fatalf("first Restore: %v", err)
	}
	if restored, _ := node.calls(); len(restored) != 1 {
		t.Errorf("RestoreState called %d times, want 1", len(restored))
	}
	expNoCopies(t, dir)
}

func TestSpoolWritesFile(t *testing.T) {
	dir := t.TempDir()
	chunks := [][]byte{[]byte("abc"), []byte("def"), nil, []byte("g")}
	next := func() ([]byte, error) {
		if len(chunks) == 0 {
			return nil, io.EOF
		}
		c := chunks[0]
		chunks = chunks[1:]
		return c, nil
	}
	f, err := Spool(dir, next)
	if err != nil {
		t.Fatalf("Spool: %v", err)
	}
	defer func() { _ = f.Close() }()

	if filepath.Dir(f.Name()) != dir || !strings.HasPrefix(filepath.Base(f.Name()), ".restore-") {
		t.Errorf("spool file %s, want a .restore-* file in %s", f.Name(), dir)
	}
	fi, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("spool mode = %v, want 0600", fi.Mode().Perm())
	}
	// Reading from the current position returns the whole content only if the
	// file was rewound.
	got, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "abcdefg" {
		t.Errorf("content = %q, want %q", got, "abcdefg")
	}
}

func TestSpoolReadErrorLeavesNoFile(t *testing.T) {
	dir := t.TempDir()
	calls := 0
	next := func() ([]byte, error) {
		calls++
		if calls == 1 {
			return []byte("partial"), nil
		}
		return nil, errors.New("stream broke")
	}
	if _, err := Spool(dir, next); err == nil {
		t.Fatal("Spool succeeded, want an error")
	}
	expNoSpools(t, dir)
}

func TestRemoveStaleSpools(t *testing.T) {
	dir := t.TempDir()
	stale := []string{".restore-1.ucbak", ".restore-2.ucbak"}
	kept := []string{"state.db", ".restore-3.db", ".backup-4.db"}
	for _, name := range append(append([]string{}, stale...), kept...) {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := RemoveStaleSpools(dir); err != nil {
		t.Fatalf("RemoveStaleSpools: %v", err)
	}
	for _, name := range stale {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Errorf("%s still exists; want removed", name)
		}
	}
	for _, name := range kept {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("%s: %v; want kept", name, err)
		}
	}
	if err := RemoveStaleSpools(dir); err != nil {
		t.Errorf("second RemoveStaleSpools: %v", err)
	}
}

// expNoSpools fails the test if dir holds a restore spool file.
func expNoSpools(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".restore-") {
			t.Errorf("spool file %s left behind", e.Name())
		}
	}
}

func TestSpoolLimitRemovesFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	chunks := [][]byte{make([]byte, 8), make([]byte, 8)}
	next := func() ([]byte, error) {
		if len(chunks) == 0 {
			return nil, io.EOF
		}
		c := chunks[0]
		chunks = chunks[1:]
		return c, nil
	}
	if _, err := spoolWithLimit(dir, 10, next); !errors.Is(err, ErrSpoolTooLarge) {
		t.Fatalf("err = %v, want ErrSpoolTooLarge", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("spool dir not empty: %v", entries)
	}
}
