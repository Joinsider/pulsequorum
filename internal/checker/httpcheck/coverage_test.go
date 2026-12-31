// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package httpcheck

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/joinsider/pulsequorum/internal/checker"
)

func TestJSONPathAndCompactCoverage(t *testing.T) {
	t.Parallel()

	// Oversized string and number scalar values.
	bigStr := `{"s":"` + strings.Repeat("a", maxFormattedJSONBytes+1) + `"}`
	if _, err := lookup([]byte(bigStr), "$.s"); err == nil {
		t.Fatal("expected oversized string error")
	}
	bigNum := `{"n":` + strings.Repeat("9", maxFormattedJSONBytes+1) + `}`
	if _, err := lookup([]byte(bigNum), "$.n"); err == nil {
		t.Fatal("expected oversized number error")
	}

	// Null, bool, and unexpected errors in stream traversal.
	if got, err := lookup([]byte(`{"v":null}`), "$.v"); err != nil || got != "null" {
		t.Fatalf("null lookup = %q %v", got, err)
	}
	if got, err := lookup([]byte(`{"v":true}`), "$.v"); err != nil || got != "true" {
		t.Fatalf("bool lookup = %q %v", got, err)
	}
	if _, err := lookup([]byte(`{"v":1}`), "$.v.sub"); err == nil {
		t.Fatal("expected scalar continuation error")
	}
	if _, err := lookup([]byte(`{"a":1}`), "$[0]"); err == nil {
		t.Fatal("expected index on object error")
	}
	if _, err := lookup([]byte(`[1,2]`), "$.a"); err == nil {
		t.Fatal("expected key on array error")
	}
	if _, err := lookup([]byte(`[1]`), "$[5]"); err == nil {
		t.Fatal("expected index out of range error")
	}
	if _, err := lookup([]byte(`{bad`), "$.a"); err == nil {
		t.Fatal("expected invalid object key error")
	}
	if _, err := lookup([]byte(`{"a":{bad`), "$.b"); err == nil {
		t.Fatal("expected skipJSONValue error")
	}
	if _, err := lookup([]byte(`{"a":`), "$.a"); err == nil {
		t.Fatal("expected EOF nextJSONToken error")
	}

	// Deep nesting beyond maxJSONDepth while skipping and compacting.
	deep := strings.Repeat("[", maxJSONDepth+5) + "1" + strings.Repeat("]", maxJSONDepth+5)
	if _, err := lookup([]byte(`{"skip":`+deep+`,"x":1}`), "$.x"); err == nil {
		t.Fatal("expected skip depth error")
	}
	if _, err := lookup([]byte(`{"val":`+deep+`}`), "$.val"); err == nil {
		t.Fatal("expected compact depth error")
	}

	// formatStreamedValue / writeCompactJSON edge cases.
	dec := json.NewDecoder(strings.NewReader(``))
	if _, err := formatStreamedValue(dec, json.Delim(']'), 1); err == nil {
		t.Fatal("expected unexpected delim error")
	}
	if _, err := formatStreamedValue(dec, struct{}{}, 1); err == nil {
		t.Fatal("expected unsupported token error")
	}
	var buf bytes.Buffer
	buf.Write(make([]byte, maxFormattedJSONBytes+1))
	if err := writeCompactJSON(&buf, json.NewDecoder(strings.NewReader("1")), json.Number("1"), 1); err == nil {
		t.Fatal("expected pre-check oversized buffer error")
	}
	buf.Reset()
	if err := writeCompactContainer(&buf, json.NewDecoder(strings.NewReader("}")), '}', 1); err == nil {
		t.Fatal("expected bad open delim error")
	}
	buf.Reset()
	if err := writeCompactContainer(&buf, json.NewDecoder(strings.NewReader(`"a":1`)), '{', 1); err == nil {
		t.Fatal("expected missing close delim error")
	}
	buf.Reset()
	buf.Write(make([]byte, maxFormattedJSONBytes-1))
	if err := writeBoundedRaw(&buf, "12345"); err == nil {
		t.Fatal("expected bounded raw error")
	}
	buf.Reset()
	buf.Write(make([]byte, maxFormattedJSONBytes-1))
	if err := writeCompactToken(&buf, nil, "12345", 1); err == nil {
		t.Fatal("expected string overflow error")
	}
	buf.Reset()
	buf.Write(make([]byte, maxFormattedJSONBytes-1))
	if err := writeCompactObjectKey(&buf, json.NewDecoder(strings.NewReader(`"longkey":1`))); err == nil {
		t.Fatal("expected key overflow error")
	}
}

func TestConfigSecretOriginCoverage(t *testing.T) {
	t.Parallel()
	c := &Checker{}
	cases := []struct {
		raw  string
		want string
		ok   bool
	}{
		{`{"url":"http://Example.COM/path"}`, "http://example.com:80", true},
		{`{"url":"https://Example.COM/path"}`, "https://example.com:443", true},
		{`{"url":"https://Example.COM:8443/path"}`, "https://example.com:8443", true},
		{`{"url":"relative/path"}`, "", false},
		{`{invalid`, "", false},
	}
	for _, tc := range cases {
		got, err := c.SecretOrigin(json.RawMessage(tc.raw))
		if tc.ok && (err != nil || got != tc.want) {
			t.Fatalf("%s => %q %v, want %q", tc.raw, got, err, tc.want)
		}
		if !tc.ok && err == nil {
			t.Fatalf("%s => expected error, got %q", tc.raw, got)
		}
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("boom") }

func TestHTTPCheckHelperCoverage(t *testing.T) {
	t.Parallel()
	c := &Checker{now: func() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) }}

	if res := c.Check(context.Background(), &checker.Env{}, json.RawMessage(`{invalid`)); res.ErrorClass != checker.ClassInternal {
		t.Fatalf("invalid config class = %s", res.ErrorClass)
	}
	cfg := &Config{URL: "http://example.com", Method: "GET", ExpectedStatus: "999"}
	if res := c.check(context.Background(), &checker.Env{Dialer: &checker.Dialer{}}, cfg); res.ErrorClass != checker.ClassInternal {
		t.Fatalf("invalid status range class = %s", res.ErrorClass)
	}
	warnDays := 14
	badCertCfg := &Config{
		URL:                  "https://example.com",
		Method:               "GET",
		ExpectedStatus:       "200",
		TLSExpiryWarningDays: &warnDays,
		ClientCertificate:    &ClientCertificate{Certificate: "bad", PrivateKey: "bad"},
	}
	if res := c.check(context.Background(), &checker.Env{Dialer: &checker.Dialer{}}, badCertCfg); res.ErrorClass != checker.ClassInternal {
		t.Fatalf("bad client cert class = %s", res.ErrorClass)
	}
	badURLCfg := &Config{URL: "http://[::1", Method: "GET", ExpectedStatus: "200"}
	if res := c.check(context.Background(), &checker.Env{Dialer: &checker.Dialer{}}, badURLCfg); res.ErrorClass != checker.ClassInternal {
		t.Fatalf("bad url class = %s", res.ErrorClass)
	}

	// acquireBodyBudget cancellation when budget is full.
	release, err := acquireBodyBudget(context.Background(), maxTotalBodyBytes)
	if err != nil {
		t.Fatalf("reserve full budget: %v", err)
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := acquireBodyBudget(canceled, 1); !errors.Is(err, context.Canceled) {
		release()
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	release()

	if _, _, err := readBody(errReader{}, 10); err == nil {
		t.Fatal("expected readBody error")
	}
	if got := formatHTTPStatus(599); got != "599" {
		t.Fatalf("formatHTTPStatus(599) = %q", got)
	}
	if got := truncate("äöü", 3); got != "ä…" {
		t.Fatalf("truncate utf8 = %q", got)
	}
	if got := effectivePort(&url.URL{Scheme: "ftp", Host: "example.com"}); got != "" {
		t.Fatalf("effectivePort(ftp) = %q", got)
	}
	uHTTP, _ := url.Parse("http://example.com/a")
	uHTTPS, _ := url.Parse("https://example.com/b")
	if sameRedirectOrigin(nil, uHTTP) || sameRedirectOrigin(uHTTPS, uHTTP) {
		t.Fatal("expected different redirect origin")
	}
	if !sameRedirectOrigin(uHTTP, uHTTPS) {
		t.Fatal("expected http:80 -> https:443 same origin")
	}

	// applyExpiryWarnings with both server and client cert warning.
	obs := &observer{now: c.now}
	obs.setTLS(&tlsInfo{notAfter: c.now().Add(24 * time.Hour)}, nil)
	res := checker.Result{Status: checker.StatusUp, Message: "200 OK"}
	c.applyExpiryWarnings(&res, &checker.Env{}, &Config{TLSExpiryWarningDays: &warnDays}, obs, "client cert expiring")
	if res.Status != checker.StatusDegraded || !strings.Contains(res.Message, "client cert expiring") {
		t.Fatalf("combined warning = %+v", res)
	}
	res = checker.Result{Status: checker.StatusUp, Message: "200 OK"}
	c.applyExpiryWarnings(&res, &checker.Env{}, &Config{TLSExpiryWarningDays: &warnDays}, &observer{now: c.now}, "client only")
	if res.Status != checker.StatusDegraded || res.Message != "client only" {
		t.Fatalf("client only warning = %+v", res)
	}

	// stripOrRefuseRedirect removes Host header and refuses body secrets.
	req, _ := http.NewRequest(http.MethodGet, "https://other.example/x", nil)
	req.Host = "orig.example"
	if err := stripOrRefuseRedirect(req, &Config{Headers: map[string]string{"Host": "orig.example"}}); err != nil || req.Host != "" {
		t.Fatalf("strip Host = %q %v", req.Host, err)
	}
	if err := stripOrRefuseRedirect(req, &Config{BodySecrets: map[string]string{"k": "v"}}); err == nil {
		t.Fatal("expected body secrets redirect refusal")
	}
}
