// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package configsecret

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// failKeyring wraps a working keyring and fails on demand, to reach the
// error paths of Split, Resolve and Reencrypt.
type failKeyring struct {
	Keyring
	encErr error
	decErr error
}

func (k failKeyring) Encrypt(plain []byte, aad string) (string, error) {
	if k.encErr != nil {
		return "", k.encErr
	}
	return k.Keyring.Encrypt(plain, aad)
}

func (k failKeyring) Decrypt(ctx context.Context, c, aad string) ([]byte, error) {
	if k.decErr != nil {
		return nil, k.decErr
	}
	return k.Keyring.Decrypt(ctx, c, aad)
}

func TestMaskErrorReportsPointer(t *testing.T) {
	err := error(&MaskError{Pointer: "/auth/password"})
	if !errors.Is(err, ErrMaskWithoutSecret) {
		t.Fatal("errors.Is(MaskError, ErrMaskWithoutSecret) = false")
	}
	if got := err.Error(); !strings.HasSuffix(got, ": /auth/password") {
		t.Fatalf("Error() = %q", got)
	}
}

func TestPathsOfSchemaShapes(t *testing.T) {
	tests := []struct {
		name         string
		schema       string
		want         Paths
		wantParseErr bool
		wantErr      error
	}{
		{name: "invalid JSON", schema: `{`, wantParseErr: true},
		{
			name:   "boolean subschema is ignored",
			schema: `{"properties":{"a":true}}`,
			want:   nil,
		},
		{
			name:   "combinators keep the path",
			schema: `{"allOf":[{"properties":{"a":{"writeOnly":true}}}],"anyOf":[{"properties":{"b":{"writeOnly":true}}}],"oneOf":[{"properties":{"c":{"writeOnly":true}}}]}`,
			want:   Paths{{"a"}, {"b"}, {"c"}},
		},
		{
			name:   "items and additionalProperties use wildcards",
			schema: `{"properties":{"list":{"items":{"writeOnly":true}},"map":{"additionalProperties":{"properties":{"k":{"writeOnly":true}}}}}}`,
			want:   Paths{{"list", "*"}, {"map", "*", "k"}},
		},
		{
			name:   "writeOnly root has an empty path",
			schema: `{"writeOnly":true}`,
			want:   Paths{{}},
		},
		{
			name:    "nested $ref inside a combinator is rejected",
			schema:  `{"oneOf":[{"$ref":"#/x"}]}`,
			wantErr: ErrUnsupportedSchema,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := PathsOf(json.RawMessage(tc.schema))
			if tc.wantParseErr {
				if err == nil {
					t.Fatal("want parse error")
				}
				return
			}
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("paths = %v, want %v", got, tc.want)
			}
			for i := range got {
				if strings.Join(got[i], "/") != strings.Join(tc.want[i], "/") {
					t.Fatalf("paths = %v, want %v", got, tc.want)
				}
			}
		})
	}
}

func TestSplitInputAndKeyringErrors(t *testing.T) {
	kr := testKeyring(t)
	p := paths(t)
	const plain = "very-secret-pw"

	t.Run("invalid JSON configuration", func(t *testing.T) {
		if _, _, err := Split(kr, p, "m1", json.RawMessage(`{"auth":`), nil); err == nil {
			t.Fatal("want parse error")
		}
	})

	t.Run("encrypt failure names the pointer, not the value", func(t *testing.T) {
		bad := failKeyring{Keyring: kr, encErr: errors.New("hsm offline")}
		masked, sec, err := Split(bad, p, "m1", authConfig(plain), nil)
		if err == nil || !strings.Contains(err.Error(), "encrypt /auth/password") || !strings.Contains(err.Error(), "hsm offline") {
			t.Fatalf("err = %v", err)
		}
		if strings.Contains(err.Error(), plain) || masked != nil || sec != nil {
			t.Fatalf("partial state or secret leaked: masked=%s sec=%v err=%v", masked, sec, err)
		}
	})

	t.Run("empty input is an empty document", func(t *testing.T) {
		masked, sec, err := Split(kr, p, "m1", json.RawMessage(`   `), nil)
		if err != nil || string(masked) != "{}" || sec != nil {
			t.Fatalf("masked=%s sec=%v err=%v", masked, sec, err)
		}
	})

	t.Run("empty string at a secret position deletes the field", func(t *testing.T) {
		masked, sec, err := Split(kr, p, "m1", json.RawMessage(`{"auth":{"type":"x","password":""}}`), nil)
		if err != nil {
			t.Fatal(err)
		}
		if sec != nil {
			t.Fatalf("secrets = %v, want none", sec)
		}
		if strings.Contains(string(masked), "password") {
			t.Fatalf("field not removed: %s", masked)
		}
	})

	t.Run("empty string in a list is blanked and keeps no secret", func(t *testing.T) {
		list := Paths{{"tags", "*"}}
		masked, sec, err := Split(kr, list, "m1", json.RawMessage(`{"tags":["",""]}`), nil)
		if err != nil {
			t.Fatal(err)
		}
		if sec != nil || string(masked) != `{"tags":["",""]}` {
			t.Fatalf("masked=%s sec=%v", masked, sec)
		}
	})
}

func TestResolveErrors(t *testing.T) {
	ctx := context.Background()
	kr := testKeyring(t)
	const doc = `{"auth":{"password":"***"}}`
	valid, err := kr.Encrypt([]byte(`"pw"`), AAD("m1", "/auth/password"))
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		kr      Keyring
		config  string
		secrets Secrets
		wantSub string
	}{
		{name: "invalid configuration", kr: kr, config: `{`, secrets: Secrets{"/auth/password": valid}, wantSub: "parse config"},
		{name: "pointer without slash", kr: kr, config: doc, secrets: Secrets{"auth": valid}, wantSub: "invalid"},
		{name: "empty pointer", kr: kr, config: doc, secrets: Secrets{"": valid}, wantSub: "invalid"},
		{name: "decrypt failure", kr: failKeyring{Keyring: kr, decErr: errors.New("key gone")}, config: doc,
			secrets: Secrets{"/auth/password": valid}, wantSub: "decrypt /auth/password"},
		{name: "decrypted value is not JSON", kr: kr, config: doc,
			secrets: Secrets{"/auth/password": mustEncrypt(t, kr, []byte("{broken"), AAD("m1", "/auth/password"))},
			wantSub: "decrypt /auth/password"},
		{name: "secret has no place in the document", kr: kr, config: `{"other":1}`,
			secrets: Secrets{"/auth/password": valid}, wantSub: "has no place"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Resolve(ctx, tc.kr, "m1", json.RawMessage(tc.config), tc.secrets)
			if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.wantSub)
			}
			if strings.Contains(err.Error(), "\"pw\"") {
				t.Fatalf("error leaks a value: %v", err)
			}
		})
	}

	t.Run("no secrets returns the input unchanged", func(t *testing.T) {
		got, err := Resolve(ctx, kr, "m1", json.RawMessage(`{"a":1}`), nil)
		if err != nil || string(got) != `{"a":1}` {
			t.Fatalf("got %s, %v", got, err)
		}
	})
}

func mustEncrypt(t *testing.T, kr Keyring, plain []byte, aad string) string {
	t.Helper()
	c, err := kr.Encrypt(plain, aad)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestReencryptErrors(t *testing.T) {
	ctx := context.Background()
	kr := testKeyring(t)
	valid := mustEncrypt(t, kr, []byte(`"pw"`), AAD("m1", "/auth/password"))
	sec := Secrets{"/auth/password": valid}

	if got, err := Reencrypt(ctx, kr, "m1", "m2", nil); got != nil || err != nil {
		t.Fatalf("empty input: got %v, %v", got, err)
	}
	if _, err := Reencrypt(ctx, failKeyring{Keyring: kr, decErr: errors.New("no key")}, "m1", "m2", sec); err == nil ||
		!strings.Contains(err.Error(), "decrypt /auth/password") {
		t.Fatalf("decrypt failure: err = %v", err)
	}
	out, err := Reencrypt(ctx, failKeyring{Keyring: kr, encErr: errors.New("no key")}, "m1", "m2", sec)
	if err == nil || !strings.Contains(err.Error(), "encrypt /auth/password") || out != nil {
		t.Fatalf("encrypt failure: out=%v err=%v", out, err)
	}
}

func TestMaskAndPlaintextRejectInvalidJSON(t *testing.T) {
	if _, err := MaskConfig(paths(t), json.RawMessage(`[`)); err == nil {
		t.Error("MaskConfig: want parse error")
	}
	if _, err := HasPlaintext(paths(t), json.RawMessage(`[`)); err == nil {
		t.Error("HasPlaintext: want parse error")
	}
}

func TestMaskConfigWithWriteOnlyRoot(t *testing.T) {
	// A root writeOnly schema has no addressable field: nothing is masked
	// and nothing is reported as plaintext.
	p, err := PathsOf(json.RawMessage(`{"writeOnly":true}`))
	if err != nil {
		t.Fatal(err)
	}
	in := json.RawMessage(`{"a":"b"}`)
	masked, err := MaskConfig(p, in)
	if err != nil || string(masked) != `{"a":"b"}` {
		t.Fatalf("masked=%s err=%v", masked, err)
	}
	if plain, err := HasPlaintext(p, in); err != nil || plain {
		t.Fatalf("HasPlaintext = %v, %v", plain, err)
	}
}

func TestPointerAndLookupEdges(t *testing.T) {
	doc, err := decode([]byte(`{"list":["a","b"],"s":"str","k/~":{"x":1}}`))
	if err != nil {
		t.Fatal(err)
	}
	// Index out of range, non-numeric index and traversal through a scalar.
	if lookup(doc, []string{"list", "9"}) != nil || lookup(doc, []string{"list", "x"}) != nil || lookup(doc, []string{"s", "t"}) != nil {
		t.Error("lookup found a value where none exists")
	}
	if got := lookup(doc, []string{"list", "1"}); got != "b" {
		t.Errorf("lookup index = %v", got)
	}
	// Escaped keys round-trip through pointer and parsePointer.
	ptr := pointer([]string{"k/~", "x"})
	if ptr != "/k~1~0/x" {
		t.Fatalf("pointer = %q", ptr)
	}
	segs, err := parsePointer(ptr)
	if err != nil || strings.Join(segs, "|") != "k/~|x" {
		t.Fatalf("parsePointer = %v, %v", segs, err)
	}
	if _, err := parsePointer("no-slash"); err == nil {
		t.Error("parsePointer accepted a pointer without leading slash")
	}
}

func TestSetAtFailures(t *testing.T) {
	doc, err := decode([]byte(`{"list":["a"],"s":"str"}`))
	if err != nil {
		t.Fatal(err)
	}
	if setAt(doc, []string{"list", "5"}, "x") {
		t.Error("setAt wrote past the end of a list")
	}
	if setAt(doc, []string{"list", "nope"}, "x") {
		t.Error("setAt accepted a non-numeric list index")
	}
	if setAt(doc, []string{"s", "child"}, "x") {
		t.Error("setAt wrote into a scalar")
	}
	if !setAt(doc, []string{"list", "0"}, "z") || doc.(map[string]any)["list"].([]any)[0] != "z" {
		t.Error("setAt failed on a valid list index")
	}
}

func TestFindOnListWithFixedSegmentMatchesNothing(t *testing.T) {
	doc, err := decode([]byte(`{"list":[{"k":"v"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if locs := locate(doc, Paths{{"list", "k"}}); len(locs) != 0 {
		t.Fatalf("fixed name matched a list element: %v", locs)
	}
}
