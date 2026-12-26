// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package backup

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"filippo.io/age"

	"github.com/joinsider/pulsequorum/internal/cluster"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/store/sqlite"
)

// fakeExportNode is an ExportNode that records the commands it applies. The
// fields set the outcome of the read index wait and of Apply.
type fakeExportNode struct {
	readIndex    uint64
	readIndexErr error
	applyErr     error
	applyResErr  error

	mu        sync.Mutex
	waitCalls int
	timeouts  []time.Duration
	applied   []*pb.Command
}

func (f *fakeExportNode) ID() string { return "n1" }

func (f *fakeExportNode) WaitReadIndex(ctx context.Context, timeout time.Duration) (uint64, error) {
	f.mu.Lock()
	f.waitCalls++
	f.timeouts = append(f.timeouts, timeout)
	f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return f.readIndex, f.readIndexErr
}

func (f *fakeExportNode) Apply(_ context.Context, cmd *pb.Command) (cluster.ApplyResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.applied = append(f.applied, cmd)
	if f.applyErr != nil {
		return cluster.ApplyResult{}, f.applyErr
	}
	return cluster.ApplyResult{Err: f.applyResErr}, nil
}

func (f *fakeExportNode) appliedCommands() []*pb.Command {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*pb.Command(nil), f.applied...)
}

// svcRecipients returns recipients for n fresh X25519 identities and the
// identities themselves.
func svcRecipients(t *testing.T, n int) (Recipients, []*age.X25519Identity) {
	t.Helper()
	ids := make([]*age.X25519Identity, 0, n)
	lines := make([]string, 0, n)
	for range n {
		id, err := age.GenerateX25519Identity()
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
		lines = append(lines, id.Recipient().String())
	}
	recips, err := ParseRecipients(strings.Join(lines, "\n"))
	if err != nil {
		t.Fatal(err)
	}
	return recips, ids
}

// svcExporter returns an Exporter over st with a fixed clock and a silent log.
func svcExporter(t *testing.T, node ExportNode, st *sqlite.StateStore, dataDir string) *Exporter {
	t.Helper()
	return &Exporter{
		Node:           node,
		State:          st,
		KEK:            expKEK(t),
		DataDir:        dataDir,
		ProgramVersion: "test",
		AuthMode:       "local",
		Now:            func() time.Time { return time.UnixMilli(expCreatedMs) },
		Log:            slog.New(slog.DiscardHandler),
	}
}

func TestExporterBeginRejectsMissingActor(t *testing.T) {
	t.Parallel()
	recips, _ := svcRecipients(t, 1)
	node := &fakeExportNode{}
	e := svcExporter(t, node, nil, "")
	if _, err := e.Begin(t.Context(), ExportRequest{Recipients: recips}); err == nil {
		t.Fatal("Begin without actor succeeded")
	}
	if node.waitCalls != 0 {
		t.Fatalf("read index waited %d times for a rejected request", node.waitCalls)
	}
}

func TestExporterBeginRejectsBadRecipients(t *testing.T) {
	t.Parallel()
	e := svcExporter(t, &fakeExportNode{}, nil, "")
	_, err := e.Begin(t.Context(), ExportRequest{ActorUserID: "u-1"})
	if !errors.Is(err, ErrNoRecipients) {
		t.Fatalf("err = %v, want ErrNoRecipients", err)
	}
}

func TestExporterBeginRejectsTooManyRecipients(t *testing.T) {
	t.Parallel()
	recips, _ := svcRecipients(t, cluster.MaxBackupRecipients+1)
	node := &fakeExportNode{}
	e := svcExporter(t, node, nil, "")
	_, err := e.Begin(t.Context(), ExportRequest{Recipients: recips, ActorUserID: "u-1"})
	if err == nil || !strings.Contains(err.Error(), "at most") {
		t.Fatalf("err = %v, want recipient limit error", err)
	}
	if node.waitCalls != 0 {
		t.Fatal("read index waited for a request with too many recipients")
	}
}

func TestExporterBeginSlotIsExclusive(t *testing.T) {
	t.Parallel()
	recips, _ := svcRecipients(t, 1)
	st, dir := rstLiveStore(t, 11)
	e := svcExporter(t, &fakeExportNode{}, st, dir)
	req := ExportRequest{Recipients: recips, ActorUserID: "u-1"}

	first, err := e.Begin(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Begin(t.Context(), req); !errors.Is(err, ErrExportBusy) {
		t.Fatalf("second Begin err = %v, want ErrExportBusy", err)
	}
	first.Abort()
	second, err := e.Begin(t.Context(), req)
	if err != nil {
		t.Fatalf("Begin after Abort: %v", err)
	}
	second.Abort()
}

func TestExporterBeginReleasesSlotOnFailure(t *testing.T) {
	t.Parallel()
	recips, _ := svcRecipients(t, 1)
	tests := []struct {
		name    string
		node    *fakeExportNode
		level   int
		wantErr string
	}{
		{
			name:    "read index fails",
			node:    &fakeExportNode{readIndexErr: errors.New("no leader")},
			level:   12,
			wantErr: "wait for the read index",
		},
		{
			name:    "apply fails",
			node:    &fakeExportNode{applyErr: errors.New("raft down")},
			level:   12,
			wantErr: "record export",
		},
		{
			name:    "apply result carries an error",
			node:    &fakeExportNode{applyResErr: errors.New("invalid")},
			level:   12,
			wantErr: "record export",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			st, dir := rstLiveStore(t, tt.level)
			e := svcExporter(t, tt.node, st, dir)
			req := ExportRequest{Recipients: recips, ActorUserID: "u-1"}

			_, err := e.Begin(t.Context(), req)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Begin err = %v, want it to contain %q", err, tt.wantErr)
			}
			// The failed attempt must not keep the export slot.
			tt.node.applyErr = nil
			tt.node.readIndexErr = nil
			tt.node.applyResErr = nil
			p, err := e.Begin(t.Context(), req)
			if err != nil {
				t.Fatalf("Begin after failure: %v", err)
			}
			p.Abort()
		})
	}
}

func TestExporterBeginRecordsExportCommand(t *testing.T) {
	t.Parallel()
	recips, _ := svcRecipients(t, 2)
	st, dir := rstLiveStore(t, cluster.BackupCommandLevel)
	node := &fakeExportNode{readIndex: 77}
	e := svcExporter(t, node, st, dir)

	p, err := e.Begin(t.Context(), ExportRequest{
		Recipients:   recips,
		Metrics:      true,
		MetricsSince: time.Hour,
		ActorUserID:  "u-9",
		ActorName:    "Admin",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Abort()

	cmds := node.appliedCommands()
	if len(cmds) != 1 {
		t.Fatalf("applied %d commands, want 1", len(cmds))
	}
	cmd := cmds[0]
	if cmd.GetActor().GetKind() != pb.Actor_KIND_USER || cmd.GetActor().GetId() != "u-9" ||
		cmd.GetActor().GetName() != "Admin" {
		t.Fatalf("actor = %v, want user u-9 named Admin", cmd.GetActor())
	}
	rb := cmd.GetRecordBackup()
	if rb == nil {
		t.Fatal("command is not a RecordBackup")
	}
	if rb.GetKind() != pb.RecordBackup_KIND_EXPORT {
		t.Errorf("kind = %v, want export", rb.GetKind())
	}
	if rb.GetBackupId() != p.BackupID {
		t.Errorf("backup id = %q, want %q", rb.GetBackupId(), p.BackupID)
	}
	if got := rb.GetRecipientFingerprints(); len(got) != 2 {
		t.Errorf("recipient fingerprints = %v, want 2", got)
	}
	if !rb.GetMetrics() {
		t.Error("metrics flag not recorded")
	}
	wantFrom := expCreatedMs - time.Hour.Milliseconds()
	if rb.GetMetricsFromMs() != wantFrom {
		t.Errorf("metrics_from_ms = %d, want %d", rb.GetMetricsFromMs(), wantFrom)
	}
	if rb.GetSourceAppliedIndex() != 77 {
		t.Errorf("source applied index = %d, want 77", rb.GetSourceAppliedIndex())
	}
	if rb.GetSourceNode() != "n1" {
		t.Errorf("source node = %q, want n1", rb.GetSourceNode())
	}
	if node.timeouts[0] != readIndexTimeout {
		t.Errorf("read index timeout = %v, want %v", node.timeouts[0], readIndexTimeout)
	}
}

func TestExporterBeginMetricsWindowOnlyWithSince(t *testing.T) {
	t.Parallel()
	recips, _ := svcRecipients(t, 1)
	tests := []struct {
		name    string
		metrics bool
		since   time.Duration
		want    int64
	}{
		{name: "no metrics", metrics: false, since: time.Hour, want: 0},
		{name: "metrics without window", metrics: true, since: 0, want: 0},
		{name: "metrics with window", metrics: true, since: time.Minute, want: expCreatedMs - 60000},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			st, dir := rstLiveStore(t, cluster.BackupCommandLevel)
			e := svcExporter(t, &fakeExportNode{}, st, dir)
			p, err := e.Begin(t.Context(), ExportRequest{
				Recipients: recips, Metrics: tt.metrics, MetricsSince: tt.since, ActorUserID: "u-1",
			})
			if err != nil {
				t.Fatal(err)
			}
			defer p.Abort()
			if p.opts.MetricsFromMs != tt.want {
				t.Errorf("MetricsFromMs = %d, want %d", p.opts.MetricsFromMs, tt.want)
			}
		})
	}
}

func TestExporterBeginLocalOnlyBelowCommandLevel(t *testing.T) {
	t.Parallel()
	recips, _ := svcRecipients(t, 1)
	st, dir := rstLiveStore(t, cluster.BackupCommandLevel-1)
	node := &fakeExportNode{}
	e := svcExporter(t, node, st, dir)
	p, err := e.Begin(t.Context(), ExportRequest{Recipients: recips, ActorUserID: "u-1"})
	if err != nil {
		t.Fatalf("Begin below command level: %v", err)
	}
	defer p.Abort()
	if n := len(node.appliedCommands()); n != 0 {
		t.Fatalf("applied %d commands below the command level, want 0", n)
	}
}

func TestExporterBeginWaitCancelled(t *testing.T) {
	t.Parallel()
	recips, _ := svcRecipients(t, 1)
	st, dir := rstLiveStore(t, 11)
	e := svcExporter(t, &fakeExportNode{}, st, dir)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := e.Begin(ctx, ExportRequest{Recipients: recips, ActorUserID: "u-1"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestExporterWriteToRoundTrip(t *testing.T) {
	t.Parallel()
	kek := expKEK(t)
	id, _ := expIdentity(t)
	src, srcDir, _ := tgtSeedA(t, kek)
	recips, err := ParseRecipients(id.Recipient().String())
	if err != nil {
		t.Fatal(err)
	}
	e := &Exporter{
		Node:           &fakeExportNode{readIndex: 5},
		State:          src,
		KEK:            kek,
		DataDir:        srcDir,
		ProgramVersion: "test",
		AuthMode:       "local",
		Now:            func() time.Time { return time.UnixMilli(expCreatedMs) },
		Log:            slog.New(slog.DiscardHandler),
	}

	p, err := e.Begin(t.Context(), ExportRequest{Recipients: recips, ActorUserID: "u-1"})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	res, err := p.WriteTo(t.Context(), &buf)
	if err != nil {
		t.Fatalf("WriteTo: %v", err)
	}
	if res.Header.BackupID != p.BackupID {
		t.Errorf("header backup id = %q, want %q", res.Header.BackupID, p.BackupID)
	}

	sum, err := Verify(t.Context(), bytes.NewReader(buf.Bytes()), tgtOpener(t, id))
	if err != nil {
		t.Fatalf("Verify of exported backup: %v", err)
	}
	if sum.Header.BackupID != p.BackupID || sum.Header.SourceNode != "n1" {
		t.Errorf("verified header = %+v", sum.Header)
	}
	if sum.Counts[TypeTenant] != 1 || sum.Counts[TypeSecretKey] != 1 || sum.Counts[TypeAudit] != 1 {
		t.Errorf("counts = %v, want the seeded tenant, secret key and audit row", sum.Counts)
	}
	if sum.Header.AppliedIndex != 42 {
		t.Errorf("applied index = %d, want the seeded 42", sum.Header.AppliedIndex)
	}

	// The slot is free again after WriteTo.
	next, err := e.Begin(t.Context(), ExportRequest{Recipients: recips, ActorUserID: "u-1"})
	if err != nil {
		t.Fatalf("Begin after WriteTo: %v", err)
	}
	next.Abort()
}

func TestExporterWriteToWithMetrics(t *testing.T) {
	t.Parallel()
	kek := expKEK(t)
	id, _ := expIdentity(t)
	src, srcDir, _ := tgtSeedA(t, kek)
	expNewMetricsDB(t, srcDir)
	recips, err := ParseRecipients(id.Recipient().String())
	if err != nil {
		t.Fatal(err)
	}
	e := svcExporter(t, &fakeExportNode{}, src, srcDir)
	e.KEK = kek

	p, err := e.Begin(t.Context(), ExportRequest{Recipients: recips, Metrics: true, ActorUserID: "u-1"})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if _, err := p.WriteTo(t.Context(), &buf); err != nil {
		t.Fatalf("WriteTo with metrics: %v", err)
	}
	sum, err := Verify(t.Context(), bytes.NewReader(buf.Bytes()), tgtOpener(t, id))
	if err != nil {
		t.Fatal(err)
	}
	if !sum.Header.Scope.Metrics {
		t.Fatal("exported backup lacks the metrics scope")
	}
}

func TestExporterWriteToMetricsWithoutDB(t *testing.T) {
	t.Parallel()
	kek := expKEK(t)
	id, _ := expIdentity(t)
	src, srcDir, _ := tgtSeedA(t, kek)
	recips, err := ParseRecipients(id.Recipient().String())
	if err != nil {
		t.Fatal(err)
	}
	// No metrics.db in srcDir: the export must fail before it writes a byte.
	e := svcExporter(t, &fakeExportNode{}, src, srcDir)
	e.KEK = kek
	p, err := e.Begin(t.Context(), ExportRequest{Recipients: recips, Metrics: true, ActorUserID: "u-1"})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if _, err := p.WriteTo(t.Context(), &buf); err == nil {
		t.Fatal("WriteTo without metrics.db succeeded")
	}
	if buf.Len() != 0 {
		t.Fatalf("wrote %d bytes before failing", buf.Len())
	}
	next, err := e.Begin(t.Context(), ExportRequest{Recipients: recips, ActorUserID: "u-1"})
	if err != nil {
		t.Fatalf("slot not released after failed WriteTo: %v", err)
	}
	next.Abort()
}

// svcFailWriter fails after limit bytes.
type svcFailWriter struct {
	limit int
	n     int
}

func (w *svcFailWriter) Write(p []byte) (int, error) {
	if w.n+len(p) > w.limit {
		return 0, errors.New("disk full")
	}
	w.n += len(p)
	return len(p), nil
}

func TestExporterWriteToFailingWriter(t *testing.T) {
	t.Parallel()
	kek := expKEK(t)
	id, _ := expIdentity(t)
	src, srcDir, _ := tgtSeedA(t, kek)
	recips, err := ParseRecipients(id.Recipient().String())
	if err != nil {
		t.Fatal(err)
	}
	e := svcExporter(t, &fakeExportNode{}, src, srcDir)
	e.KEK = kek
	p, err := e.Begin(t.Context(), ExportRequest{Recipients: recips, ActorUserID: "u-1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.WriteTo(t.Context(), &svcFailWriter{limit: 16}); err == nil {
		t.Fatal("WriteTo to a failing writer succeeded")
	}
	next, err := e.Begin(t.Context(), ExportRequest{Recipients: recips, ActorUserID: "u-1"})
	if err != nil {
		t.Fatalf("slot not released after failed write: %v", err)
	}
	next.Abort()
}

func TestExporterAbortReleasesOnce(t *testing.T) {
	t.Parallel()
	recips, _ := svcRecipients(t, 1)
	st, dir := rstLiveStore(t, 11)
	e := svcExporter(t, &fakeExportNode{}, st, dir)
	req := ExportRequest{Recipients: recips, ActorUserID: "u-1"}

	p, err := e.Begin(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	p.Abort()
	p.Abort() // a second call must not free a slot that another export holds

	held, err := e.Begin(t.Context(), req)
	if err != nil {
		t.Fatalf("Begin after Abort: %v", err)
	}
	if _, err := e.Begin(t.Context(), req); !errors.Is(err, ErrExportBusy) {
		t.Fatalf("double Abort freed the slot of another export: err = %v", err)
	}
	held.Abort()
}

func TestExporterDefaults(t *testing.T) {
	t.Parallel()
	var e Exporter
	if e.now().IsZero() {
		t.Error("default clock returned the zero time")
	}
	if e.log() == nil {
		t.Error("default logger is nil")
	}
	fixed := time.UnixMilli(expCreatedMs)
	e.Now = func() time.Time { return fixed }
	if !e.now().Equal(fixed) {
		t.Errorf("now() = %v, want the configured clock", e.now())
	}
	custom := slog.New(slog.DiscardHandler)
	e.Log = custom
	if e.log() != custom {
		t.Error("log() ignored the configured logger")
	}
}

func TestExporterWriteToCancelledContext(t *testing.T) {
	t.Parallel()
	kek := expKEK(t)
	id, _ := expIdentity(t)
	src, srcDir, _ := tgtSeedA(t, kek)
	recips, err := ParseRecipients(id.Recipient().String())
	if err != nil {
		t.Fatal(err)
	}
	e := svcExporter(t, &fakeExportNode{}, src, srcDir)
	e.KEK = kek
	p, err := e.Begin(t.Context(), ExportRequest{Recipients: recips, ActorUserID: "u-1"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var buf bytes.Buffer
	if _, err := p.WriteTo(ctx, &buf); !errors.Is(err, context.Canceled) {
		t.Fatalf("WriteTo err = %v, want context.Canceled", err)
	}
	next, err := e.Begin(t.Context(), ExportRequest{Recipients: recips, ActorUserID: "u-1"})
	if err != nil {
		t.Fatalf("slot not released after cancelled WriteTo: %v", err)
	}
	next.Abort()
}
