// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"filippo.io/age"

	"github.com/joinsider/pulsequorum/internal/api/gen"
	"github.com/joinsider/pulsequorum/internal/auth"
	"github.com/joinsider/pulsequorum/internal/backup"
	"github.com/joinsider/pulsequorum/internal/cluster"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/secrets"
	"github.com/joinsider/pulsequorum/internal/store/sqlite"
)

const backupsPath = "/api/v1/admin/backups"

// fakeExportNode is an ExportNode that reads at index 1 and records every
// command it is asked to apply.
type fakeExportNode struct {
	mu      sync.Mutex
	applied []*pb.Command
}

func (*fakeExportNode) ID() string { return "n1" }

func (*fakeExportNode) WaitReadIndex(context.Context, time.Duration) (uint64, error) {
	return 1, nil
}

func (f *fakeExportNode) Apply(_ context.Context, cmd *pb.Command) (cluster.ApplyResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.applied = append(f.applied, cmd)
	return cluster.ApplyResult{}, nil
}

func (f *fakeExportNode) commands() []*pb.Command {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*pb.Command(nil), f.applied...)
}

// backupEnv is an env with a real Exporter over a fake node. The command level
// is set to level before the test runs.
type backupEnv struct {
	*env
	node *fakeExportNode
	exp  *backup.Exporter
}

func newBackupEnv(t *testing.T, level uint32, tweak ...func(*Deps)) backupEnv {
	t.Helper()
	node := &fakeExportNode{}
	var exp *backup.Exporter
	e := newEnvTweaked(t, false, func(d *Deps) {
		state, ok := d.State.(*sqlite.StateStore)
		if !ok {
			t.Fatalf("state is %T, want *sqlite.StateStore", d.State)
		}
		dataDir := t.TempDir()
		kek, err := secrets.LoadKEK(dataDir, "", "")
		if err != nil {
			t.Fatal(err)
		}
		exp = &backup.Exporter{Node: node, State: state, KEK: kek, DataDir: dataDir,
			ProgramVersion: "test", AuthMode: "local", Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
		d.Backups = exp
		for _, f := range tweak {
			f(d)
		}
	})
	raiseCommandLevel(t, e, level)
	return backupEnv{env: e, node: node, exp: exp}
}

// newRecipient returns a fresh X25519 identity, its public recipient string
// and the identity's secret text.
func newRecipient(t *testing.T) (id *age.X25519Identity, recipient string) {
	t.Helper()
	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	return id, id.Recipient().String()
}

func backupBody(recipients ...string) map[string]any {
	return map[string]any{"recipients": recipients}
}

func TestCreateBackupRequiresPlatformAdmin(t *testing.T) {
	t.Parallel()
	b := newBackupEnv(t, 12)
	_, recipient := newRecipient(t)
	for _, p := range []string{tenantAdmin, tenantEditor, tenantViewer} {
		res := b.do("POST", backupsPath, p, backupBody(recipient))
		if res.code != http.StatusForbidden {
			t.Errorf("as %s = %d, want 403: %s", p, res.code, res.body)
		}
	}
	if n := len(b.node.commands()); n != 0 {
		t.Errorf("forbidden callers recorded %d commands", n)
	}
}

func TestCreateBackupRefusesAPITokens(t *testing.T) {
	t.Parallel()
	b := newBackupEnv(t, 12, func(d *Deps) { d.Authenticator = viaTokenAuth{} })
	_, recipient := newRecipient(t)
	res := b.do("POST", backupsPath, platformAdmin, backupBody(recipient))
	if res.code != http.StatusForbidden {
		t.Fatalf("via token = %d, want 403: %s", res.code, res.body)
	}
	if n := len(b.node.commands()); n != 0 {
		t.Errorf("API token recorded %d commands", n)
	}
}

func TestCreateBackupWithoutExporterIsUnavailable(t *testing.T) {
	t.Parallel()
	e := newEnvWith(t, false)
	_, recipient := newRecipient(t)
	res := e.do("POST", backupsPath, platformAdmin, backupBody(recipient))
	if res.code != http.StatusServiceUnavailable {
		t.Fatalf("= %d, want 503: %s", res.code, res.body)
	}
}

func TestCreateBackupRejectsBadRecipients(t *testing.T) {
	t.Parallel()
	b := newBackupEnv(t, 12)
	id, _ := newRecipient(t)
	secret := id.String()
	const sshKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl"
	cases := []struct {
		name string
		body map[string]any
	}{
		{"not a recipient", backupBody("age1notarecipient")},
		{"ssh key", backupBody(sshKey)},
		{"identity instead of recipient", backupBody(secret)},
		{"no recipients", backupBody()},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			res := b.do("POST", backupsPath, platformAdmin, c.body)
			if res.code != http.StatusUnprocessableEntity {
				t.Fatalf("= %d, want 422: %s", res.code, res.body)
			}
			p := decode[gen.Problem](t, res)
			if p.Errors == nil || !hasFieldError(*p.Errors, "recipients") {
				t.Errorf("no field error on recipients: %s", res.body)
			}
			if bytes.Contains(res.body, []byte(secret)) {
				t.Errorf("response echoes the identity: %s", res.body)
			}
		})
	}
	if n := len(b.node.commands()); n != 0 {
		t.Errorf("invalid requests recorded %d commands", n)
	}
}

func hasFieldError(errs []gen.FieldError, field string) bool {
	for _, f := range errs {
		if f.Field == field {
			return true
		}
	}
	return false
}

func TestCreateBackupValidatesMetricsSince(t *testing.T) {
	t.Parallel()
	b := newBackupEnv(t, 12)
	_, recipient := newRecipient(t)
	cases := []struct {
		name string
		body map[string]any
	}{
		{"without includeMetrics", map[string]any{"recipients": []string{recipient}, "metricsSince": "720h"}},
		{"negative", map[string]any{"recipients": []string{recipient}, "includeMetrics": true, "metricsSince": "-1h"}},
		{"not a duration", map[string]any{"recipients": []string{recipient}, "includeMetrics": true, "metricsSince": "abc"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			res := b.do("POST", backupsPath, platformAdmin, c.body)
			if res.code != http.StatusUnprocessableEntity {
				t.Fatalf("= %d, want 422: %s", res.code, res.body)
			}
			if p := decode[gen.Problem](t, res); p.Errors == nil || !hasFieldError(*p.Errors, "metricsSince") {
				t.Errorf("no field error on metricsSince: %s", res.body)
			}
		})
	}
}

func TestCreateBackupStreamsEncryptedFile(t *testing.T) {
	t.Parallel()
	b := newBackupEnv(t, 12)
	id, recipient := newRecipient(t)
	res := b.do("POST", backupsPath, platformAdmin, backupBody(recipient))
	if res.code != http.StatusOK {
		t.Fatalf("= %d, want 200: %s", res.code, res.body)
	}
	backupID := res.hdr.Get("X-Backup-Id")
	if backupID == "" {
		t.Fatal("no X-Backup-Id header")
	}
	if cd := res.hdr.Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment;") || !strings.Contains(cd, backupID) {
		t.Errorf("Content-Disposition = %q, want an attachment named after %s", cd, backupID)
	}
	if cc := res.hdr.Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", cc)
	}
	if ct := res.hdr.Get("Content-Type"); ct != "application/octet-stream" {
		t.Errorf("Content-Type = %q", ct)
	}

	ids, err := backup.ParseIdentities(strings.NewReader(id.String()))
	if err != nil {
		t.Fatal(err)
	}
	sum, err := backup.Verify(context.Background(), bytes.NewReader(res.body), ids)
	if err != nil {
		t.Fatalf("the body does not decrypt and verify: %v", err)
	}
	if sum.Header.BackupID != backupID {
		t.Errorf("file backup_id = %q, header X-Backup-Id = %q", sum.Header.BackupID, backupID)
	}

	cmds := b.node.commands()
	if len(cmds) != 1 {
		t.Fatalf("recorded %d commands, want 1", len(cmds))
	}
	rb := cmds[0].GetRecordBackup()
	if rb == nil {
		t.Fatal("command is not RecordBackup")
	}
	if rb.GetKind() != pb.RecordBackup_KIND_EXPORT || rb.GetBackupId() != backupID {
		t.Errorf("record kind=%v id=%q, want KIND_EXPORT and %s", rb.GetKind(), rb.GetBackupId(), backupID)
	}
	rs, err := backup.ParseRecipients(recipient)
	if err != nil {
		t.Fatal(err)
	}
	if got := rb.GetRecipientFingerprints(); !reflect.DeepEqual(got, rs.Fingerprints()) {
		t.Errorf("fingerprints = %v, want %v", got, rs.Fingerprints())
	}
	actor := cmds[0].GetActor()
	if actor.GetKind() != pb.Actor_KIND_USER || actor.GetId() != "u-platform-admin" {
		t.Errorf("actor = %v, want USER u-platform-admin", actor)
	}
}

func TestCreateBackupBelowCommandLevelRecordsNothing(t *testing.T) {
	t.Parallel()
	b := newBackupEnv(t, 11)
	id, recipient := newRecipient(t)
	res := b.do("POST", backupsPath, platformAdmin, backupBody(recipient))
	if res.code != http.StatusOK {
		t.Fatalf("= %d, want 200: %s", res.code, res.body)
	}
	if n := len(b.node.commands()); n != 0 {
		t.Errorf("recorded %d commands below level 12, want 0", n)
	}
	ids, err := backup.ParseIdentities(strings.NewReader(id.String()))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := backup.Verify(context.Background(), bytes.NewReader(res.body), ids); err != nil {
		t.Errorf("the export still has to decrypt: %v", err)
	}
}

func TestCreateBackupBusyThenAvailable(t *testing.T) {
	t.Parallel()
	b := newBackupEnv(t, 12)
	_, recipient := newRecipient(t)
	rs, err := backup.ParseRecipients(recipient)
	if err != nil {
		t.Fatal(err)
	}
	// A running export holds the node's slot until it is finished or aborted.
	prep, err := b.exp.Begin(context.Background(), backup.ExportRequest{Recipients: rs, ActorUserID: "u-other"})
	if err != nil {
		t.Fatal(err)
	}
	res := b.do("POST", backupsPath, platformAdmin, backupBody(recipient))
	if res.code != http.StatusTooManyRequests {
		t.Fatalf("while busy = %d, want 429: %s", res.code, res.body)
	}
	if ra := res.hdr.Get("Retry-After"); ra != "30" {
		t.Errorf("Retry-After = %q, want 30", ra)
	}

	prep.Abort()
	res = b.do("POST", backupsPath, platformAdmin, backupBody(recipient))
	if res.code != http.StatusOK {
		t.Fatalf("after abort = %d, want 200: %s", res.code, res.body)
	}
}

// writeDeadlineWriter records the write deadline set through
// http.ResponseController.
type writeDeadlineWriter struct {
	http.ResponseWriter
	deadline time.Time
	set      bool
}

func (w *writeDeadlineWriter) SetWriteDeadline(t time.Time) error {
	w.deadline, w.set = t, true
	return nil
}

func TestBackupWriteDeadlineOnlyForCreateBackup(t *testing.T) {
	t.Parallel()
	called := 0
	f := func(context.Context, http.ResponseWriter, *http.Request, any) (any, error) {
		called++
		return "ok", nil
	}
	other := backupWriteDeadline(f, "ListMonitors")
	if reflect.ValueOf(other).Pointer() != reflect.ValueOf(f).Pointer() {
		t.Fatal("another operation got a wrapped handler, want f unchanged")
	}
	w := &writeDeadlineWriter{ResponseWriter: httptest.NewRecorder()}
	if got, err := other(context.Background(), w, httptest.NewRequest(http.MethodGet, "/", nil), nil); err != nil || got != "ok" {
		t.Fatalf("other = %v, %v", got, err)
	}
	if w.set {
		t.Error("another operation changed the write deadline")
	}

	wrapped := backupWriteDeadline(f, "CreateBackup")
	req := httptest.NewRequest(http.MethodPost, backupsPath, nil)
	// Neither an unauthenticated caller, a tenant admin nor an API token gets
	// the long deadline; the handler rejects them anyway.
	for name, ctx := range map[string]context.Context{
		"anonymous":    context.Background(),
		"tenant admin": auth.WithPrincipal(context.Background(), auth.Principal{UserID: "u-t", TenantID: "default", Roles: []auth.Role{auth.RoleTenantAdmin}}),
		"api token":    auth.WithPrincipal(context.Background(), auth.Principal{UserID: "tok", TenantID: "default", Roles: []auth.Role{auth.RolePlatformAdmin}, ViaToken: true}),
	} {
		nw := &writeDeadlineWriter{ResponseWriter: httptest.NewRecorder()}
		if _, err := wrapped(ctx, nw, req, nil); err != nil {
			t.Fatal(err)
		}
		if nw.set {
			t.Errorf("%s got the long write deadline", name)
		}
	}
	admin := auth.WithPrincipal(context.Background(), auth.Principal{UserID: "u-p", TenantID: "default", Roles: []auth.Role{auth.RolePlatformAdmin}})
	before := time.Now()
	if _, err := wrapped(admin, w, req, nil); err != nil {
		t.Fatal(err)
	}
	if called != 5 {
		t.Fatalf("f called %d times, want 5", called)
	}
	if !w.set {
		t.Fatal("CreateBackup did not set a write deadline")
	}
	if d := w.deadline.Sub(before); d < backupDownloadTimeout-time.Minute || d > backupDownloadTimeout+time.Minute {
		t.Errorf("write deadline in %s, want about %s", d, backupDownloadTimeout)
	}
}

// TestCreateBackupRejectsTooManyRecipients: more distinct recipients than the
// cluster accepts are a validation error on recipients, and nothing is recorded.
func TestCreateBackupRejectsTooManyRecipients(t *testing.T) {
	t.Parallel()
	b := newBackupEnv(t, 12)
	recipients := make([]string, cluster.MaxBackupRecipients+1)
	for i := range recipients {
		_, recipients[i] = newRecipient(t)
	}
	res := b.do("POST", backupsPath, platformAdmin, backupBody(recipients...))
	if res.code != http.StatusUnprocessableEntity {
		t.Fatalf("= %d, want 422: %s", res.code, res.body)
	}
	if p := decode[gen.Problem](t, res); p.Errors == nil || !hasFieldError(*p.Errors, "recipients") {
		t.Errorf("no field error on recipients: %s", res.body)
	}
	if n := len(b.node.commands()); n != 0 {
		t.Errorf("invalid request recorded %d commands", n)
	}
}

type failingBackupWriter struct {
	*httptest.ResponseRecorder
}

func (f *failingBackupWriter) Write([]byte) (int, error) {
	return 0, errors.New("simulated write failure")
}

func TestResponseErrorHandlerAbortsAfterHeaderWritten(t *testing.T) {
	t.Parallel()
	b := newBackupEnv(t, 12)
	_, recipient := newRecipient(t)
	body, err := json.Marshal(backupBody(recipient))
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, backupsPath, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Test-Principal", platformAdmin)
	w := &failingBackupWriter{ResponseRecorder: httptest.NewRecorder()}

	var panicked any
	func() {
		defer func() { panicked = recover() }()
		b.handler.ServeHTTP(w, req)
	}()
	perr, ok := panicked.(error)
	if !ok || !errors.Is(perr, http.ErrAbortHandler) {
		t.Fatalf("panic = %v, want http.ErrAbortHandler", panicked)
	}
}
