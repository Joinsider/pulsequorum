// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package api

import (
	"errors"
	"io"
	"net/http"
	"reflect"
	"testing"

	"github.com/google/uuid"

	"github.com/joinsider/pulsequorum/internal/api/gen"
)

// TestUnimplementedAnswersErrNotImplemented: every operation of the strict
// interface has a stub that answers ErrNotImplemented, so a new operation
// compiles before its handler exists (the 501 answer of the router).
func TestUnimplementedAnswersErrNotImplemented(t *testing.T) {
	t.Parallel()
	ops := reflect.TypeOf((*gen.StrictServerInterface)(nil)).Elem()
	stubs := reflect.TypeOf(Unimplemented{})
	if stubs.NumMethod() != ops.NumMethod() {
		t.Fatalf("stubs = %d methods, operations = %d", stubs.NumMethod(), ops.NumMethod())
	}
	ctx := t.Context()
	for i := range stubs.NumMethod() {
		m := stubs.Method(i)
		t.Run(m.Name, func(t *testing.T) {
			req := reflect.New(m.Type.In(2)).Elem()
			out := m.Func.Call([]reflect.Value{reflect.ValueOf(Unimplemented{}), reflect.ValueOf(ctx), req})
			if err, _ := out[1].Interface().(error); !errors.Is(err, ErrNotImplemented) {
				t.Errorf("%s error = %v, want ErrNotImplemented", m.Name, err)
			}
			if out[0].IsNil() != true {
				t.Errorf("%s response = %v, want nil", m.Name, out[0])
			}
		})
	}
}

// closedStoreEnv returns an env whose state database is closed, so every
// store read and write fails.
func closedStoreEnv(t *testing.T) *env {
	t.Helper()
	e := newEnv(t)
	closer, ok := e.state.(io.Closer)
	if !ok {
		t.Fatalf("state %T cannot be closed", e.state)
	}
	if err := closer.Close(); err != nil {
		t.Fatal(err)
	}
	return e
}

// TestStoreFailuresAnswerInternalError: when the state store fails, every
// operation answers 500 with no details and does not claim success.
func TestStoreFailuresAnswerInternalError(t *testing.T) {
	t.Parallel()
	id := uuid.NewString()
	tests := []struct {
		name, method, path, principal string
		body                          any
	}{
		{"list monitors", "GET", "/api/v1/monitors", editor, nil},
		{"get monitor", "GET", "/api/v1/monitors/" + id, editor, nil},
		{"list heartbeats", "GET", "/api/v1/monitors/" + id + "/heartbeats", editor, nil},
		{"list incidents", "GET", "/api/v1/incidents", editor, nil},
		{"list channels", "GET", channelsPath, admin, nil},
		{"list maintenance", "GET", maintenancePath, editor, nil},
		{"get maintenance", "GET", maintenancePath + "/" + id, editor, nil},
		{"list status pages", "GET", statusPagesPath, editor, nil},
		{"list api tokens", "GET", apiTokensPath, admin, nil},
		{"list audit", "GET", auditPath, admin, nil},
		{"list users", "GET", "/api/v1/users", admin, nil},
		{"own tenant", "GET", ownTenantPath, admin, nil},
		{"list tenants", "GET", tenantsPath, platformAdmin, nil},
		{"list plans", "GET", plansPath, platformAdmin, nil},
		{"create monitor", "POST", "/api/v1/monitors", editor, httpMonitor("x", "https://example.com")},
		{"create channel", "POST", channelsPath, admin, webhookBody("x", "https://example.com/hook", nil)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := closedStoreEnv(t)
			res := e.do(tt.method, tt.path, tt.principal, tt.body)
			if res.code != http.StatusInternalServerError {
				t.Fatalf("%s %s = %d %s, want 500", tt.method, tt.path, res.code, res.body)
			}
			if got := decode[gen.Problem](t, res); got.Title != "Internal Server Error" || (got.Detail != nil && *got.Detail != "") {
				t.Errorf("problem = %+v, want an empty internal error", got)
			}
		})
	}
}
