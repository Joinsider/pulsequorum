// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package api

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/joinsider/pulsequorum/internal/auth"
)

func TestLogLogin(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"success", nil, `"msg":"login succeeded"`},
		{"wrong password", auth.ErrInvalidCredentials, `"reason":"invalid_credentials"`},
		{"throttled", &auth.ThrottledError{}, `"reason":"throttled"`},
		{"suspended", auth.ErrTenantSuspended, `"reason":"tenant_suspended"`},
		{"other", errors.New("disk"), `"reason":"error"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			h := &Handlers{log: slog.New(slog.NewJSONHandler(&buf, nil))}
			h.logLogin(" eve\n"+strings.Repeat("a", 200), "192.0.2.1", tt.err)
			line := buf.String()
			for _, want := range []string{tt.want, `"client_ip":"192.0.2.1"`, `"username":"eveaaa`} {
				if !strings.Contains(line, want) {
					t.Errorf("log lacks %s: %s", want, line)
				}
			}
			if strings.Contains(line, strings.Repeat("a", 65)) {
				t.Errorf("user name not bounded: %s", line)
			}
		})
	}
}

func TestNoteCaller(t *testing.T) {
	ctx, info := WithRequestInfo(context.Background())
	noteCaller(ctx, auth.Principal{Username: "eve"})
	if !info.Authenticated || info.Principal.Username != "eve" {
		t.Errorf("info = %+v", info)
	}
	noteCaller(context.Background(), auth.Principal{}) // without a record: no panic
}
