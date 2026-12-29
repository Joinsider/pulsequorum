// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package oidc

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
)

// rewriteTransport answers requests with the wrapped transport unless
// respond returns a response for them.
type rewriteTransport struct {
	base    http.RoundTripper
	signal  chan struct{}
	respond func(req *http.Request) (*http.Response, error, bool)
}

func (r rewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if r.signal != nil {
		select {
		case r.signal <- struct{}{}:
		default:
		}
	}
	if r.respond != nil {
		if resp, err, handled := r.respond(req); handled {
			return resp, err
		}
	}
	return r.base.RoundTrip(req)
}

func clientWith(base *http.Client, rt rewriteTransport) *http.Client {
	rt.base = base.Transport
	return &http.Client{Transport: rt}
}

func response(status int, body string, header http.Header) *http.Response {
	if header == nil {
		header = http.Header{}
	}
	return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(body)),
		Request: &http.Request{}}
}

// newLoose returns a key set for the harness issuer, without loading it.
func newLoose(t *testing.T, h *harness, client *http.Client, cacheFile string) *KeySet {
	t.Helper()
	ks, err := NewKeySet(KeySetOptions{Issuer: h.idp.Issuer(), Algorithms: []string{AlgRS256, AlgES256, AlgEdDSA},
		Client: client, CacheFile: cacheFile, Now: h.clock.Now, Log: quiet, AllowHTTP: false})
	if err != nil {
		t.Fatal(err)
	}
	return ks
}

func TestNewKeySetOptions(t *testing.T) {
	base := KeySetOptions{Issuer: "https://idp.example", Algorithms: []string{AlgRS256}}
	if _, err := NewKeySet(KeySetOptions{Algorithms: []string{AlgRS256}}); err == nil {
		t.Error("issuer missing: accepted")
	}
	if _, err := NewKeySet(KeySetOptions{Issuer: base.Issuer}); err == nil {
		t.Error("no algorithms: accepted")
	}
	if _, err := NewKeySet(KeySetOptions{Issuer: base.Issuer, Algorithms: []string{"HS256"}}); err == nil {
		t.Error("HS256 accepted")
	}

	ks, err := NewKeySet(base)
	if err != nil {
		t.Fatal(err)
	}
	if ks.opts.RefreshInterval != defaultRefresh || ks.opts.MinRefetch != defaultMinRefetch || ks.opts.Now == nil || ks.opts.Log == nil {
		t.Fatalf("defaults not applied: %+v", ks.opts)
	}
	if ks.client.Timeout != defaultHTTPTimout {
		t.Errorf("timeout = %v", ks.client.Timeout)
	}
	if err := ks.client.CheckRedirect(nil, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Errorf("redirects are followed: %v", err)
	}

	// A caller's client without timeout gets the default; the caller's copy is untouched.
	mine := &http.Client{}
	ks, err = NewKeySet(KeySetOptions{Issuer: base.Issuer, Algorithms: []string{AlgRS256}, Client: mine})
	if err != nil {
		t.Fatal(err)
	}
	if ks.client.Timeout != defaultHTTPTimout || mine.Timeout != 0 || mine.CheckRedirect != nil {
		t.Errorf("caller client changed: %v %v", ks.client.Timeout, mine.CheckRedirect != nil)
	}
}

func TestKeySetRunRefreshesUntilCancelled(t *testing.T) {
	signal := make(chan struct{}, 1)
	h := newHarness(t, func(_ *Options, ko *KeySetOptions) {
		ko.RefreshInterval = time.Millisecond
		ko.MinRefetch = time.Millisecond
		ko.Client = clientWith(ko.Client, rewriteTransport{signal: signal})
	})
	// Loading the keys sent requests too; start from an empty signal.
	select {
	case <-signal:
	default:
	}
	// The refetch limit is measured on the injected clock: move past it, so
	// the first refresh of Run is not skipped as recent.
	h.clock.Advance(time.Hour)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		h.keys.Run(ctx)
		close(done)
	}()
	<-signal // a refresh started
	cancel()
	<-done
	if !h.keys.Ready() {
		t.Fatal("keys lost during refresh")
	}
}

func TestVerifySignatureFailures(t *testing.T) {
	h := newHarness(t)
	kid := h.idp.AddKey(AlgRS256)
	valid := h.idp.SignWith(kid, nil, h.claims())

	t.Run("not a compact JWS", func(t *testing.T) {
		if _, err := h.keys.VerifySignature(t.Context(), "garbage"); err == nil || !strings.Contains(err.Error(), "parse token") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("no key ID", func(t *testing.T) {
		priv, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: priv}, nil)
		if err != nil {
			t.Fatal(err)
		}
		obj, err := signer.Sign([]byte(`{"sub":"x"}`))
		if err != nil {
			t.Fatal(err)
		}
		compact, err := obj.CompactSerialize()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.keys.VerifySignature(t.Context(), compact); err == nil || !strings.Contains(err.Error(), "no key ID") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("key set never loaded", func(t *testing.T) {
		ks := newLoose(t, h, h.idp.Client(), "")
		if _, err := ks.VerifySignature(t.Context(), valid); !errors.Is(err, ErrNoKeys) {
			t.Fatalf("err = %v, want ErrNoKeys", err)
		}
	})

	t.Run("unknown key with provider down", func(t *testing.T) {
		unpublished := h.idp.AddKey(AlgRS256)
		h.idp.Unpublish(unpublished)
		token := h.idp.SignWith(unpublished, nil, h.claims())
		h.clock.Advance(time.Hour)
		h.idp.SetDown(true)
		defer h.idp.SetDown(false)
		if _, err := h.keys.VerifySignature(t.Context(), token); !errors.Is(err, errUnknownKey) {
			t.Fatalf("err = %v, want errUnknownKey", err)
		}
	})

	t.Run("signature does not match the payload", func(t *testing.T) {
		// The key was published after the first load: the refetch limit has to pass first.
		h.clock.Advance(time.Hour)
		parts := strings.Split(valid, ".")
		other, _ := json.Marshal(map[string]any{"sub": "mallory"})
		parts[1] = base64.RawURLEncoding.EncodeToString(other)
		if _, err := h.keys.VerifySignature(t.Context(), strings.Join(parts, ".")); err == nil || !strings.Contains(err.Error(), "verify signature") {
			t.Fatalf("tampered payload: err = %v", err)
		}
	})
}

func TestKeyMatchesAlgorithm(t *testing.T) {
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p256, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	p384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	edPub, _, _ := ed25519.GenerateKey(rand.Reader)

	tests := []struct {
		name string
		key  jose.JSONWebKey
		alg  string
		want bool
	}{
		{"RSA with RS256", jose.JSONWebKey{Key: &rsaKey.PublicKey}, AlgRS256, true},
		{"RSA with ES256", jose.JSONWebKey{Key: &rsaKey.PublicKey}, AlgES256, false},
		{"P-256 with ES256", jose.JSONWebKey{Key: &p256.PublicKey}, AlgES256, true},
		{"P-384 with ES256", jose.JSONWebKey{Key: &p384.PublicKey}, AlgES256, false},
		{"Ed25519 with EdDSA", jose.JSONWebKey{Key: edPub}, AlgEdDSA, true},
		{"Ed25519 with RS256", jose.JSONWebKey{Key: edPub}, AlgRS256, false},
		{"key names another algorithm", jose.JSONWebKey{Key: &rsaKey.PublicKey, Algorithm: AlgRS256}, AlgES256, false},
		{"unsupported key type", jose.JSONWebKey{Key: []byte("secret")}, AlgRS256, false},
	}
	for _, tc := range tests {
		if got := keyMatchesAlg(tc.key, tc.alg); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}

	ks := &KeySet{keys: []jose.JSONWebKey{{Key: &rsaKey.PublicKey, KeyID: "a"}}}
	if _, ok := ks.find("a", AlgES256); ok {
		t.Error("find matched a key of the wrong type")
	}
	if _, ok := ks.find("missing", AlgRS256); ok {
		t.Error("find matched an unknown kid")
	}
	if _, ok := ks.find("a", AlgRS256); !ok {
		t.Error("find missed a matching key")
	}
}

func TestFetchSingleFlightAndRecentSkip(t *testing.T) {
	h := newHarness(t)

	t.Run("a recent fetch is not repeated", func(t *testing.T) {
		jwks, disc := h.idp.JWKSRequests(), h.idp.DiscoveryRequests()
		if err := h.keys.fetch(t.Context()); err != nil {
			t.Fatal(err)
		}
		if h.idp.JWKSRequests() != jwks || h.idp.DiscoveryRequests() != disc {
			t.Fatal("fetch within the refetch interval reached the provider")
		}
	})

	t.Run("waiting for a running fetch honours cancellation", func(t *testing.T) {
		ks := newLoose(t, h, h.idp.Client(), "")
		ks.fetching <- struct{}{} // another fetch is running
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := ks.fetch(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		<-ks.fetching
	})

	t.Run("canceled unknown-kid fetch completes detached and forced fetch ignores cooldown", func(t *testing.T) {
		entered := make(chan struct{}, 1)
		var gate atomic.Pointer[chan struct{}]
		open := make(chan struct{})
		close(open)
		gate.Store(&open)
		client := clientWith(h.idp.Client(), rewriteTransport{respond: func(req *http.Request) (*http.Response, error, bool) {
			select {
			case entered <- struct{}{}:
			default:
			}
			<-*gate.Load()
			return nil, nil, false
		}})
		ks := newLoose(t, h, client, "")
		// Seed initial keys so ks is loaded and outside cooldown.
		if err := ks.Load(t.Context()); err != nil {
			t.Fatal(err)
		}
		h.clock.Advance(time.Hour)
		// Drain signal from Load.
		select {
		case <-entered:
		default:
		}
		// New key published; caller cancels while the fetch is in flight.
		blocked := make(chan struct{})
		gate.Store(&blocked)
		newKID := h.idp.AddKey(AlgRS256)
		tok := h.idp.SignWith(newKID, nil, h.claims())
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			_, err := ks.VerifySignature(ctx, tok)
			done <- err
		}()
		<-entered
		cancel()
		if err := <-done; err == nil {
			t.Fatal("expected canceled VerifySignature to fail")
		}
		close(blocked)
		// Wait for the detached fetch to release k.fetching and install newKID.
		ks.fetching <- struct{}{}
		<-ks.fetching
		if _, ok := ks.find(newKID, AlgRS256); !ok {
			t.Fatal("detached fetch did not install rotated key after caller cancellation")
		}
		// Forced fetch ignores the recent lastTry cooldown.
		before := h.idp.JWKSRequests()
		if err := ks.fetchWithForce(t.Context(), true); err != nil {
			t.Fatalf("forced fetch failed: %v", err)
		}
		if h.idp.JWKSRequests() <= before {
			t.Fatal("forced fetch was suppressed by MinRefetch cooldown")
		}
	})
}

func TestDiscoveryAndJWKSRules(t *testing.T) {
	h := newHarness(t)
	discovery := func(jwks, userinfo string, issuer string) string {
		doc := map[string]any{"issuer": issuer, "jwks_uri": jwks, "userinfo_endpoint": userinfo}
		b, _ := json.Marshal(doc)
		return string(b)
	}
	good := h.idp.Issuer()
	jwksURL := good + "/jwks"

	tests := []struct {
		name    string
		respond func(req *http.Request) (*http.Response, error, bool)
		wantErr string
	}{
		{
			name: "jwks_uri over plain HTTP",
			respond: func(req *http.Request) (*http.Response, error, bool) {
				if strings.HasSuffix(req.URL.Path, "openid-configuration") {
					return response(200, discovery("http://idp.example/jwks", "", good), nil), nil, true
				}
				return nil, nil, false
			},
			wantErr: "must use https",
		},
		{
			name: "jwks_uri not a URL",
			respond: func(req *http.Request) (*http.Response, error, bool) {
				if strings.HasSuffix(req.URL.Path, "openid-configuration") {
					return response(200, discovery("%zz", "", good), nil), nil, true
				}
				return nil, nil, false
			},
			wantErr: "discovery jwks_uri",
		},
		{
			name: "discovery is not JSON",
			respond: func(req *http.Request) (*http.Response, error, bool) {
				if strings.HasSuffix(req.URL.Path, "openid-configuration") {
					return response(200, "<html>", nil), nil, true
				}
				return nil, nil, false
			},
			wantErr: "discovery document",
		},
		{
			name: "discovery answers 500",
			respond: func(req *http.Request) (*http.Response, error, bool) {
				if strings.HasSuffix(req.URL.Path, "openid-configuration") {
					return response(500, "", nil), nil, true
				}
				return nil, nil, false
			},
			wantErr: "fetch discovery document",
		},
		{
			name: "transport failure",
			respond: func(*http.Request) (*http.Response, error, bool) {
				return nil, errors.New("connection reset"), true
			},
			wantErr: "connection reset",
		},
		{
			name: "JWKS is not JSON",
			respond: func(req *http.Request) (*http.Response, error, bool) {
				if strings.HasSuffix(req.URL.Path, "openid-configuration") {
					return response(200, discovery(jwksURL, "", good), nil), nil, true
				}
				return response(200, "{", nil), nil, true
			},
			wantErr: "JWKS",
		},
		{
			name: "JWKS larger than the limit",
			respond: func(req *http.Request) (*http.Response, error, bool) {
				if strings.HasSuffix(req.URL.Path, "openid-configuration") {
					return response(200, discovery(jwksURL, "", good), nil), nil, true
				}
				return response(200, strings.Repeat(" ", maxDocumentSize+1), nil), nil, true
			},
			wantErr: "more than",
		},
		{
			name: "JWKS body cannot be read",
			respond: func(req *http.Request) (*http.Response, error, bool) {
				if strings.HasSuffix(req.URL.Path, "openid-configuration") {
					return response(200, discovery(jwksURL, "", good), nil), nil, true
				}
				r := response(200, "", nil)
				r.Body = io.NopCloser(failingReader{})
				return r, nil, true
			},
			wantErr: "read failed",
		},
		{
			name: "JWKS answers 500",
			respond: func(req *http.Request) (*http.Response, error, bool) {
				if strings.HasSuffix(req.URL.Path, "openid-configuration") {
					return response(200, discovery(jwksURL, "", good), nil), nil, true
				}
				return response(500, "", nil), nil, true
			},
			wantErr: "fetch JWKS",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ks := newLoose(t, h, clientWith(h.idp.Client(), rewriteTransport{respond: tc.respond}), "")
			err := ks.Load(t.Context())
			if !errors.Is(err, ErrNoKeys) || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want ErrNoKeys with %q", err, tc.wantErr)
			}
			if ks.Ready() {
				t.Fatal("ready without keys")
			}
		})
	}

	t.Run("unusable userinfo endpoint is dropped", func(t *testing.T) {
		ks := newLoose(t, h, clientWith(h.idp.Client(), rewriteTransport{respond: func(req *http.Request) (*http.Response, error, bool) {
			if !strings.HasSuffix(req.URL.Path, "openid-configuration") {
				return nil, nil, false
			}
			// The real discovery document, with an unusable userinfo endpoint.
			live, err := h.idp.Client().Transport.RoundTrip(req)
			if err != nil {
				return nil, err, true
			}
			var doc map[string]any
			if err := json.NewDecoder(live.Body).Decode(&doc); err != nil {
				t.Fatal(err)
			}
			_ = live.Body.Close()
			doc["userinfo_endpoint"] = "ftp://idp.example/userinfo"
			b, _ := json.Marshal(doc)
			return response(200, string(b), nil), nil, true
		}}), "")
		if err := ks.Load(t.Context()); err != nil {
			t.Fatal(err)
		}
		if ks.UserInfoEndpoint() != "" {
			t.Fatalf("userinfo = %q, want dropped", ks.UserInfoEndpoint())
		}
	})

	t.Run("discovery failure after a good load keeps the known endpoints", func(t *testing.T) {
		var failDiscovery atomic.Bool
		ks := newLoose(t, h, clientWith(h.idp.Client(), rewriteTransport{respond: func(req *http.Request) (*http.Response, error, bool) {
			if failDiscovery.Load() && strings.HasSuffix(req.URL.Path, "openid-configuration") {
				return nil, errors.New("discovery down"), true
			}
			return nil, nil, false
		}}), "")
		if err := ks.Load(t.Context()); err != nil {
			t.Fatal(err)
		}
		failDiscovery.Store(true)
		h.clock.Advance(time.Hour)
		if err := ks.fetch(t.Context()); err != nil {
			t.Fatalf("refresh with known endpoints: %v", err)
		}
		if !ks.Ready() {
			t.Fatal("keys lost")
		}
	})

	t.Run("discovery failure is fatal without known endpoints", func(t *testing.T) {
		ks := newLoose(t, h, clientWith(h.idp.Client(), rewriteTransport{respond: func(*http.Request) (*http.Response, error, bool) {
			return nil, errors.New("discovery down"), true
		}}), "")
		if err := ks.doFetch(t.Context()); err == nil || !strings.Contains(err.Error(), "discovery down") {
			t.Fatalf("err = %v", err)
		}
	})
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("read failed") }

func TestMaxAgeHeader(t *testing.T) {
	tests := map[string]time.Duration{
		"":                     0,
		"max-age=0":            0,
		"max-age=abc":          0,
		"public, max-age=120":  120 * time.Second,
		"Max-Age=30, no-store": 30 * time.Second,
		"no-store":             0,
		"private, MAX-AGE=5":   5 * time.Second,
	}
	for in, want := range tests {
		if got := maxAge(in); got != want {
			t.Errorf("maxAge(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestGetRejectsUnsafeURL(t *testing.T) {
	h := newHarness(t)
	ks := newLoose(t, h, h.idp.Client(), "")
	if _, _, err := ks.get(t.Context(), "http://idp.example/jwks"); err == nil {
		t.Error("plain HTTP fetched without AllowHTTP")
	}
	if _, _, err := ks.get(t.Context(), "https://[::1"); err == nil {
		t.Error("malformed URL fetched")
	}
}

func TestParseJWKSSkipsUnusableKeys(t *testing.T) {
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	// Only the public part is parsed: a 1024-bit modulus is enough to test the rule.
	small := &rsa.PublicKey{N: new(big.Int).Lsh(big.NewInt(1), 1023), E: 65537}
	edPub, _, _ := ed25519.GenerateKey(rand.Reader)
	jwk := func(k jose.JSONWebKey) json.RawMessage {
		b, err := k.MarshalJSON()
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	good := jwk(jose.JSONWebKey{Key: &rsaKey.PublicKey, KeyID: "good", Algorithm: AlgRS256, Use: "sig"})
	mk := func(keys ...json.RawMessage) []byte {
		b, _ := json.Marshal(map[string]any{"keys": keys})
		return b
	}

	ks, err := NewKeySet(KeySetOptions{Issuer: "https://idp.example", Algorithms: []string{AlgRS256}, Log: quiet})
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name    string
		body    []byte
		wantN   int
		wantErr bool
	}{
		{name: "invalid JSON", body: []byte("{"), wantErr: true},
		{name: "no keys", body: []byte(`{"keys":[]}`), wantErr: true},
		{name: "malformed entry is skipped", body: mk(json.RawMessage(`"x"`), good), wantN: 1},
		{name: "no key ID", body: mk(jwk(jose.JSONWebKey{Key: &rsaKey.PublicKey, Use: "sig"})), wantErr: true},
		{name: "encryption key", body: mk(jwk(jose.JSONWebKey{Key: &rsaKey.PublicKey, KeyID: "e", Use: "enc"})), wantErr: true},
		{name: "private key", body: mk(jwk(jose.JSONWebKey{Key: rsaKey, KeyID: "p", Use: "sig"})), wantErr: true},
		{name: "RSA shorter than 2048 bits", body: mk(jwk(jose.JSONWebKey{Key: small, KeyID: "s", Use: "sig"})), wantErr: true},
		{name: "algorithm not allowed", body: mk(jwk(jose.JSONWebKey{Key: edPub, KeyID: "ed", Use: "sig"})), wantErr: true},
		{name: "good key kept next to unusable ones", body: mk(
			jwk(jose.JSONWebKey{Key: small, KeyID: "s", Use: "sig"}), good), wantN: 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			keys, err := ks.parseJWKS(tc.body)
			if tc.wantErr {
				if err == nil || keys != nil {
					t.Fatalf("keys=%d err=%v, want error", len(keys), err)
				}
				return
			}
			if err != nil || len(keys) != tc.wantN {
				t.Fatalf("keys=%d err=%v, want %d keys", len(keys), err, tc.wantN)
			}
		})
	}
}

func TestCacheFileRules(t *testing.T) {
	h := newHarness(t)
	dir := t.TempDir()
	cache := filepath.Join(dir, "jwks.json")

	t.Run("no cache file configured", func(t *testing.T) {
		ks := newLoose(t, h, h.idp.Client(), "")
		if err := ks.readCache(); err != nil {
			t.Fatal(err)
		}
		if err := ks.writeCache(cacheDocument{}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("missing cache is not an error", func(t *testing.T) {
		ks := newLoose(t, h, h.idp.Client(), filepath.Join(dir, "absent.json"))
		if err := ks.readCache(); err != nil || ks.Ready() {
			t.Fatalf("err=%v ready=%v", err, ks.Ready())
		}
	})

	t.Run("corrupt cache", func(t *testing.T) {
		if err := os.WriteFile(cache, []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		ks := newLoose(t, h, h.idp.Client(), cache)
		if err := ks.readCache(); err == nil || !strings.Contains(err.Error(), "parse") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("cache of another issuer", func(t *testing.T) {
		doc, _ := json.Marshal(cacheDocument{Issuer: "https://other.example", JWKS: json.RawMessage(`{"keys":[]}`)})
		if err := os.WriteFile(cache, doc, 0o600); err != nil {
			t.Fatal(err)
		}
		ks := newLoose(t, h, h.idp.Client(), cache)
		if err := ks.readCache(); err == nil || !strings.Contains(err.Error(), "cache is for issuer") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("cache with no usable key", func(t *testing.T) {
		doc, _ := json.Marshal(cacheDocument{Issuer: h.idp.Issuer(), JWKS: json.RawMessage(`{"keys":[]}`)})
		if err := os.WriteFile(cache, doc, 0o600); err != nil {
			t.Fatal(err)
		}
		ks := newLoose(t, h, h.idp.Client(), cache)
		if err := ks.readCache(); err == nil || ks.Ready() {
			t.Fatalf("err = %v, ready = %v", err, ks.Ready())
		}
	})

	t.Run("cache path is a directory", func(t *testing.T) {
		sub := filepath.Join(dir, "as-dir")
		if err := os.Mkdir(sub, 0o700); err != nil {
			t.Fatal(err)
		}
		ks := newLoose(t, h, h.idp.Client(), sub)
		if err := ks.readCache(); err == nil {
			t.Fatal("directory read as cache")
		}
	})

	t.Run("write into a missing directory fails", func(t *testing.T) {
		ks := newLoose(t, h, h.idp.Client(), filepath.Join(dir, "missing", "jwks.json"))
		if err := ks.writeCache(cacheDocument{Issuer: h.idp.Issuer()}); err == nil {
			t.Fatal("cache written into a missing directory")
		}
	})

	t.Run("rename onto a directory fails and leaves no temp file", func(t *testing.T) {
		target := filepath.Join(dir, "target-dir")
		if err := os.Mkdir(target, 0o700); err != nil {
			t.Fatal(err)
		}
		ks := newLoose(t, h, h.idp.Client(), target)
		if err := ks.writeCache(cacheDocument{Issuer: h.idp.Issuer()}); err == nil {
			t.Fatal("cache replaced a directory")
		}
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".oidc-jwks-") {
				t.Fatalf("temporary file left behind: %s", e.Name())
			}
		}
	})

	t.Run("a written cache is read back", func(t *testing.T) {
		ks := newLoose(t, h, h.idp.Client(), cache)
		if err := ks.Load(t.Context()); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(cache) //nolint:gosec // G304: test directory
		if err != nil || !bytes.Contains(raw, []byte(h.idp.Issuer())) {
			t.Fatalf("cache does not name its issuer: %v", err)
		}
		fresh := newLoose(t, h, h.idp.Client(), cache)
		if err := fresh.readCache(); err != nil || !fresh.Ready() {
			t.Fatalf("read back: err=%v ready=%v", err, fresh.Ready())
		}
	})
}
