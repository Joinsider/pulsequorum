// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package configsecret

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/joinsider/pulsequorum/internal/store"
)

func TestSchemasPaths(t *testing.T) {
	s := newSchemas(t, fakeChecker{typ: "fake", schema: json.RawMessage(migrateSchema)})

	p, err := s.Paths("fake")
	if err != nil {
		t.Fatal(err)
	}
	if len(p) != 1 || strings.Join(p[0], "/") != "auth/password" {
		t.Fatalf("paths = %v, want [[auth password]]", p)
	}
	// Second call is served from the cache and returns the same paths.
	if again, _ := s.Paths("fake"); len(again) != 1 {
		t.Fatalf("cached paths = %v", again)
	}

	if p, err := s.Paths("unknown"); p != nil || err != nil {
		t.Fatalf("unknown type: paths=%v err=%v, want nil, nil", p, err)
	}
}

func TestSchemasPathsUnsupportedSchema(t *testing.T) {
	s := newSchemas(t, fakeChecker{typ: "refs", schema: json.RawMessage(`{"$defs":{"x":{"type":"string"}},
		"properties":{"a":{"$ref":"#/$defs/x"}}}`)})
	if _, err := s.Paths("refs"); !errors.Is(err, ErrUnsupportedSchema) {
		t.Fatalf("err = %v, want ErrUnsupportedSchema", err)
	}
}

func TestResolveMonitor(t *testing.T) {
	ctx := context.Background()
	kr := testKeyring(t)
	paths := paths(t)

	t.Run("without secrets the config is returned as stored", func(t *testing.T) {
		raw := json.RawMessage(`{"url":"https://x"}`)
		got, err := ResolveMonitor(ctx, kr, store.Monitor{ID: "m1", Config: raw})
		if err != nil || string(got) != string(raw) {
			t.Fatalf("got %s, %v", got, err)
		}
	})

	t.Run("secrets are decrypted for the monitor", func(t *testing.T) {
		masked, sec, err := Split(kr, paths, "m1", json.RawMessage(`{"auth":{"type":"basic","password":"pw-9"}}`), nil)
		if err != nil {
			t.Fatal(err)
		}
		got, err := ResolveMonitor(ctx, kr, store.Monitor{ID: "m1", Config: masked, Secrets: sec})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(got), "pw-9") {
			t.Fatalf("secret not restored: %s", got)
		}
	})

	t.Run("secrets of another monitor are rejected", func(t *testing.T) {
		masked, sec, err := Split(kr, paths, "m1", authConfig("pw-9"), nil)
		if err != nil {
			t.Fatal(err)
		}
		_, err = ResolveMonitor(ctx, kr, store.Monitor{ID: "m2", Config: masked, Secrets: sec})
		if err == nil || strings.Contains(err.Error(), "pw-9") {
			t.Fatalf("err = %v, want a decrypt error without the secret", err)
		}
	})
}
