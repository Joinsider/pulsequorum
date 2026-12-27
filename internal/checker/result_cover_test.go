// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package checker

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"testing"
)

func TestStatusString(t *testing.T) {
	t.Parallel()
	tests := []struct {
		status Status
		want   string
	}{
		{StatusUp, "UP"},
		{StatusDown, "DOWN"},
		{StatusDegraded, "DEGRADED"},
		{StatusNone, "UNKNOWN"},
		{Status(42), "UNKNOWN"},
	}
	for _, tc := range tests {
		if got := tc.status.String(); got != tc.want {
			t.Errorf("Status(%d).String() = %q, want %q", tc.status, got, tc.want)
		}
	}
}

// TestDownKeepsLatencyDetailsAndClass: Down fills every field of the result
// from the error and the arguments.
func TestDownKeepsLatencyDetailsAndClass(t *testing.T) {
	t.Parallel()
	details := map[string]any{"status_code": 503}
	res := Down(&StatusCodeError{Code: 503, Expected: "200"}, 37, details)
	if res.Status != StatusDown || res.LatencyMs != 37 {
		t.Errorf("status/latency = %v/%d, want DOWN/37", res.Status, res.LatencyMs)
	}
	if res.ErrorClass != ClassHTTPStatus {
		t.Errorf("class = %q, want %q", res.ErrorClass, ClassHTTPStatus)
	}
	if res.Message != "unexpected status code 503 (expected 200)" {
		t.Errorf("message = %q", res.Message)
	}
	if res.Details["status_code"] != 503 {
		t.Errorf("details lost: %v", res.Details)
	}
}

// TestDownTruncatesLongMessages: messages are capped at 1 KB including the
// marker, and shorter ones pass unchanged (Pflichtenheft 11.2).
func TestDownTruncatesLongMessages(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		msgLen  int
		wantLen int
		suffix  string
	}{
		{"exactly the limit", maxMessageLen, maxMessageLen, ""},
		{"one byte over", maxMessageLen + 1, maxMessageLen, "..."},
		{"far over", 10 * maxMessageLen, maxMessageLen, "..."},
		{"short", 12, 12, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			msg := strings.Repeat("x", tc.msgLen)
			res := Down(errors.New(msg), 0, nil)
			if len(res.Message) != tc.wantLen {
				t.Fatalf("message length = %d, want %d", len(res.Message), tc.wantLen)
			}
			if !strings.HasSuffix(res.Message, tc.suffix) || (tc.suffix == "" && res.Message != msg) {
				t.Errorf("message ends with %q, want suffix %q", res.Message[len(res.Message)-3:], tc.suffix)
			}
		})
	}
}

// TestErrorTypesMessages: the checker error types render their text and wrap
// the error they carry.
func TestErrorTypesMessages(t *testing.T) {
	t.Parallel()
	cause := errors.New("bad chain")
	tlsErr := &TLSError{Err: cause}
	if tlsErr.Error() != "tls: bad chain" || !errors.Is(tlsErr, cause) {
		t.Errorf("TLSError = %q, unwrap %v", tlsErr.Error(), errors.Unwrap(tlsErr))
	}
	assertErr := &AssertionError{Msg: "keyword missing"}
	if assertErr.Error() != "keyword missing" {
		t.Errorf("AssertionError = %q", assertErr.Error())
	}
	statusErr := &StatusCodeError{Code: 404, Expected: "2xx"}
	if statusErr.Error() != "unexpected status code 404 (expected 2xx)" {
		t.Errorf("StatusCodeError = %q", statusErr.Error())
	}
}

// TestDialerAllowChecksAddresses: Allow applies the policy to a plain address
// (for ICMP, which cannot use DialContext) and allows everything without one.
func TestDialerAllowChecksAddresses(t *testing.T) {
	t.Parallel()
	var nilDialer *Dialer
	open := &Dialer{}
	guarded := &Dialer{Policy: BlockPrivate{}}
	tests := []struct {
		name    string
		d       *Dialer
		addr    string
		blocked bool
	}{
		{"nil dialer allows", nilDialer, "127.0.0.1", false},
		{"no policy allows", open, "127.0.0.1", false},
		{"loopback blocked", guarded, "127.0.0.1", true},
		{"mapped loopback blocked", guarded, "::ffff:127.0.0.1", true},
		{"zoned loopback blocked", guarded, "::1%lo0", true},
		{"public address allowed", guarded, "93.184.216.34", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := tc.d.Allow(netip.MustParseAddr(tc.addr))
			if tc.blocked != errors.Is(err, ErrSSRFBlocked) {
				t.Errorf("Allow(%s) = %v, want blocked=%v", tc.addr, err, tc.blocked)
			}
			if !tc.blocked && err != nil {
				t.Errorf("Allow(%s) = %v, want nil", tc.addr, err)
			}
		})
	}
}

// TestMonitorContext: a monitor set by WithMonitor is read back; a context
// without one reports none.
func TestMonitorContext(t *testing.T) {
	t.Parallel()
	if _, _, ok := MonitorFrom(context.Background()); ok {
		t.Fatal("MonitorFrom on a plain context reported a monitor")
	}
	ctx := WithMonitor(context.Background(), "tenant-1", "monitor-9")
	tenant, monitor, ok := MonitorFrom(ctx)
	if !ok || tenant != "tenant-1" || monitor != "monitor-9" {
		t.Errorf("MonitorFrom = %q, %q, %v", tenant, monitor, ok)
	}
}
