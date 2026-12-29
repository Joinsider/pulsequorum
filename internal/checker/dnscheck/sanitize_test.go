// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package dnscheck

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/miekg/dns"

	"github.com/joinsider/pulsequorum/internal/checker"
)

func TestRenderSanitizesCAAAndBoundedAnswers(t *testing.T) {
	t.Parallel()
	rr := &dns.CAA{
		Hdr:   dns.RR_Header{Name: "example.com.", Rrtype: dns.TypeCAA, Class: dns.ClassINET, Ttl: 60},
		Flag:  0,
		Tag:   "issue",
		Value: "ca.example\xff\xfe",
	}
	got := render(dns.TypeCAA, []dns.RR{rr})
	if len(got) != 1 || !utf8.ValidString(got[0]) {
		t.Fatalf("render CAA = %q, want valid UTF-8", got)
	}
	if !strings.Contains(got[0], "\uFFFD") {
		t.Fatalf("render CAA = %q, want replacement rune", got[0])
	}

	// Build 80 long TXT entries: boundedAnswers caps entries and byte lengths,
	// while match still succeeds against the full sanitized list.
	answers := make([]string, 80)
	for i := range answers {
		answers[i] = strings.Repeat("t", 600) + string(rune('a'+(i%26)))
	}
	answers[79] = "needle-record"
	cfg := &Config{Expected: []string{"needle-record"}, MatchMode: "contains"}
	if err := match(dns.TypeTXT, cfg, answers); err != nil {
		t.Fatalf("match against full answers failed: %v", err)
	}
	stored, trimmed := boundedAnswers(answers)
	if !trimmed {
		t.Fatal("expected trimmed=true")
	}
	if len(stored) > maxAnswerEntries {
		t.Fatalf("stored entries = %d, want <= %d", len(stored), maxAnswerEntries)
	}
	total := 0
	for _, s := range stored {
		if len(s) > maxAnswerEntryBytes {
			t.Fatalf("entry len = %d, want <= %d", len(s), maxAnswerEntryBytes)
		}
		total += len(s)
	}
	if total > maxAnswersTotalBytes {
		t.Fatalf("total bytes = %d, want <= %d", total, maxAnswersTotalBytes)
	}
	if msg := checker.SanitizeMessage(summarize(answers)); len(msg) > checker.MaxMessageBytes || !utf8.ValidString(msg) {
		t.Fatalf("summary len=%d valid=%v", len(msg), utf8.ValidString(msg))
	}
}
