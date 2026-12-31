// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

// Package checker defines the monitor type plugins (concept 11.2, FA-CHK-01).
// Voters and probes run the same plugins. All network access goes through the
// Dialer in Env, so the SSRF policy applies to every check (FA-CHK-04).
package checker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"
)

// Status is the outcome of a single check on a single node.
type Status int

// Check outcomes; the values match store.CheckStatus and the protobuf enum.
const (
	// StatusNone means the check could not reach a verdict, e.g. because this
	// node does not know the current pushes (ADR 0045). The scheduler records
	// nothing then, so the run counts as missing and never as DOWN (FA-CON-05).
	StatusNone     Status = 0
	StatusUp       Status = 1
	StatusDown     Status = 2
	StatusDegraded Status = 3
)

func (s Status) String() string {
	switch s {
	case StatusUp:
		return "UP"
	case StatusDown:
		return "DOWN"
	case StatusDegraded:
		return "DEGRADED"
	}
	return "UNKNOWN"
}

// ErrorClass tells whether a failure came from the target or from the way to
// it (FA-CHK-03, PF-14).
type ErrorClass string

// Error classes; the values are part of the API and the protobuf contract.
const (
	ClassNone        ErrorClass = ""
	ClassDNS         ErrorClass = "dns"
	ClassConnect     ErrorClass = "connect"
	ClassTLS         ErrorClass = "tls"
	ClassTimeout     ErrorClass = "timeout"
	ClassHTTPStatus  ErrorClass = "http_status"
	ClassAssertion   ErrorClass = "assertion"
	ClassSSRFBlocked ErrorClass = "ssrf_blocked"
	ClassInternal    ErrorClass = "internal"
)

// Message and detail limits stored with heartbeats and replicated over gRPC.
const (
	MaxMessageBytes = 1024
	MaxDetailsBytes = 16 << 10
)

// maxMessageLen limits stored messages (requirements 11.2: max. 1 KB).
const maxMessageLen = MaxMessageBytes

// Result is the outcome of one check.
type Result struct {
	Status     Status
	LatencyMs  int
	Message    string
	ErrorClass ErrorClass
	// Details holds type-specific data such as the status code, the resolved
	// IP, phase timings or the TLS expiry.
	Details map[string]any
}

// Down returns a DOWN result for err, classified automatically. Internal
// target, local node, and resolver addresses are omitted from tenant-visible
// messages and SSRF-blocked details.
func Down(err error, latencyMs int, details map[string]any) Result {
	class := Classify(err)
	if class == ClassSSRFBlocked && details != nil {
		delete(details, "resolvedIp")
	}
	return Result{Status: StatusDown, LatencyMs: latencyMs, Message: truncate(formatDownMessage(err)), ErrorClass: class, Details: details}
}

func formatDownMessage(err error) string {
	if err == nil {
		return ""
	}
	switch e := err.(type) { //nolint:errorlint // wrapped errors are unwrapped step by step below
	case *url.Error:
		if e.Err != nil {
			return formatDownMessage(e.Err)
		}
		return e.Op + " failed"
	case *BlockedError:
		return fmt.Sprintf("blocked by SSRF protection (%s)", e.Reason)
	case *net.DNSError:
		reason := "dns lookup failed"
		switch {
		case e.IsNotFound:
			reason = "no such host"
		case e.IsTimeout:
			reason = "dns lookup timed out"
		case e.IsTemporary:
			reason = "temporary dns error"
		}
		if e.Name != "" {
			return fmt.Sprintf("lookup %s: %s", e.Name, reason)
		}
		return reason
	case *net.OpError:
		if e.Err == nil {
			return e.Op + " failed"
		}
		return e.Op + ": " + formatDownMessage(e.Err)
	}
	if inner := errors.Unwrap(err); inner != nil {
		rawInner := inner.Error()
		cleanInner := formatDownMessage(inner)
		if cleanInner != rawInner {
			msg := err.Error()
			if replaced := strings.Replace(msg, rawInner, cleanInner, 1); replaced != msg {
				return replaced
			}
			return cleanInner
		}
	}
	if errors.Is(err, ErrSSRFBlocked) {
		return ErrSSRFBlocked.Error()
	}
	return err.Error()
}

func truncate(s string) string {
	return SanitizeMessage(s)
}

// SanitizeString replaces invalid UTF-8 sequences with the replacement
// character and cuts s on a rune boundary so the result is at most maxBytes
// long (including "..." when maxBytes > 3 and truncation happens).
func SanitizeString(s string, maxBytes int) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	suffix := ""
	limit := maxBytes
	if maxBytes > 3 {
		suffix = "..."
		limit = maxBytes - len(suffix)
	}
	cut := 0
	for i, r := range s {
		next := i + utf8.RuneLen(r)
		if next > limit {
			break
		}
		cut = next
	}
	return s[:cut] + suffix
}

// SanitizeMessage ensures a check message is valid UTF-8 and fits within
// MaxMessageBytes.
func SanitizeMessage(s string) string {
	return SanitizeString(s, MaxMessageBytes)
}

// SanitizeDetailsJSON returns a copy of raw if it is valid UTF-8 JSON within
// MaxDetailsBytes, "{}" when empty, or {"truncated":true} otherwise.
func SanitizeDetailsJSON(raw []byte) json.RawMessage {
	if len(raw) == 0 {
		return json.RawMessage("{}")
	}
	if len(raw) > MaxDetailsBytes || !utf8.Valid(raw) || !json.Valid(raw) {
		return json.RawMessage(`{"truncated":true}`)
	}
	return json.RawMessage(bytes.Clone(raw))
}

// Env carries the dependencies of a check.
type Env struct {
	// Dialer is the only way a checker may open network connections.
	Dialer *Dialer
	// UserAgent identifies the monitor, e.g. "Pulsequorum/1.2.0" (FA-CHK-13).
	UserAgent string
	// ICMPMode is the ICMP socket mode detected at startup: "privileged",
	// "unprivileged" or "off" (FA-CHK-31).
	ICMPMode string
	// Now is the wall clock of the node, used for certificate validity and
	// expiry decisions; nil means time.Now. Latencies stay monotonic (ADR 0020).
	Now func() time.Time
	// DNSPublicResolvers answer DNS checks that must not use the system resolver
	// while SSRF protection is on (DNS_PUBLIC_RESOLVER, ADR 0049).
	DNSPublicResolvers []DNSResolver
	// Pushes is the push state of the cluster for push monitors (ADR 0045); nil
	// on probes, which never run them.
	Pushes PushSource
}

// Checker is a monitor type plugin.
type Checker interface {
	// Type is the stable key, e.g. "http".
	Type() string
	// Name is the display name, e.g. "HTTP(S)".
	Name() string
	// ConfigSchema is the JSON Schema (draft 2020-12) of the configuration; the
	// UI renders its form from it (concept 11.2).
	ConfigSchema() json.RawMessage
	// Validate checks semantic rules the schema cannot express. It runs after
	// schema validation.
	Validate(cfg json.RawMessage) error
	// Check runs once. ctx carries the monitor timeout; when it ends, the check
	// must return and leave no goroutines behind (FA-CHK-02).
	Check(ctx context.Context, env *Env, cfg json.RawMessage) Result
}

// CapabilityRequirer is implemented by checkers that need a node capability,
// e.g. ICMP (FA-CHK-31).
type CapabilityRequirer interface {
	RequiredCapability() string
}

// ClusterCapabilityRequirer is implemented by checkers whose configuration
// may use fields that older binaries reject. The API accepts such a
// configuration only when every voter announces the returned capabilities
// (ADR 0042, section 10).
type ClusterCapabilityRequirer interface {
	RequiredClusterCapabilities(cfg json.RawMessage) []string
}

// SecretOriginLister is implemented by checkers whose writeOnly secrets
// are bound to a destination origin (scheme, host, port). Changing the
// origin invalidates masked ("***") and omitted kept secrets on update.
type SecretOriginLister interface {
	SecretOrigin(cfg json.RawMessage) (string, error)
}
