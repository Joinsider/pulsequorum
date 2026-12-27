// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package statuspage

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"io"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	_ "time/tzdata" // zone rules for the tests, independent of the host

	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/joinsider/pulsequorum/internal/api/gen"
)

// payload is tenant text that tries to break out of the page.
const payload = `<script>alert(1)</script> " onmouseover="alert(1)`

// htmlTagHandler matches a start tag that has a style attribute or an event handler.
var htmlTagHandler = regexp.MustCompile(`(?i)<[a-z][^>]*\s(on[a-z]+|style)\s*=`)

// testPage is a page without groups in the given language and zone.
func testPage(lang, zone string) gen.PublicStatusPage {
	return gen.PublicStatusPage{
		Title: "Pulse", Language: gen.PublicStatusPageLanguage(lang), Timezone: zone, Status: gen.PublicOperational,
		UpdatedAt: time.Date(2026, time.June, 20, 12, 10, 0, 0, time.UTC),
		Groups:    []gen.PublicStatusGroup{}, Incidents: []gen.PublicStatusIncident{},
	}
}

// TestHTMLEscapesTenantText: tenant texts are escaped in every place they
// appear, and no script, style attribute or event handler reaches the page.
func TestHTMLEscapesTenantText(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, time.June, 20, 10, 0, 0, 0, time.UTC)
	resolved := since.Add(20 * time.Minute)
	p := testPage("en", "Europe/Berlin")
	p.Title = payload
	desc := payload
	p.Description = &desc
	p.Status = gen.PublicDown
	p.Groups = []gen.PublicStatusGroup{{Name: payload, Status: gen.PublicDown, Entries: []gen.PublicStatusEntry{{
		Name: payload, Status: gen.PublicDown, Since: &since,
		Days: []gen.PublicStatusDay{{Date: openapi_types.Date{Time: since}, Status: gen.PublicDown}},
	}}}}
	p.Incidents = []gen.PublicStatusIncident{{Name: payload, StartedAt: since, ResolvedAt: &resolved}}

	out, _, err := renderHTML(p)
	if err != nil {
		t.Fatal(err)
	}
	html := string(out)
	if strings.Contains(strings.ToLower(html), "<script") {
		t.Error("HTML contains <script")
	}
	if loc := htmlTagHandler.FindString(html); loc != "" {
		t.Errorf("HTML has an attribute that is not allowed: %q", loc)
	}
	if strings.Contains(html, " style=") {
		t.Error("HTML contains a style attribute")
	}
	if !strings.Contains(html, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Error("the escaped payload is missing: the text was dropped or not escaped")
	}
	if !strings.Contains(html, "&#34; onmouseover=") {
		t.Error("the quote of the payload is not escaped")
	}
	if n := strings.Count(html, "<script"); n != 0 {
		t.Errorf("%d script elements", n)
	}
}

// TestCSPHashMatchesStyle: the one inline style sheet is allowed by its hash,
// and nothing else of the policy allows scripts.
func TestCSPHashMatchesStyle(t *testing.T) {
	t.Parallel()
	out, _, err := renderHTML(testPage("en", "Europe/Berlin"))
	if err != nil {
		t.Fatal(err)
	}
	html := string(out)
	if n := strings.Count(html, "<style>"); n != 1 {
		t.Fatalf("%d <style> elements, want 1", n)
	}
	start := strings.Index(html, "<style>") + len("<style>")
	end := strings.Index(html, "</style>")
	if end < start {
		t.Fatal("no </style> after <style>")
	}
	inline := html[start:end]
	if inline != styleCSS {
		t.Error("the inline style sheet is not the style.css of this binary")
	}
	sum := sha256.Sum256([]byte(inline))
	want := "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
	if !strings.Contains(CSP, "style-src "+want) {
		t.Errorf("CSP %q does not allow the style sheet %s", CSP, want)
	}
	if !strings.Contains(CSP, "default-src 'none'") || strings.Contains(CSP, "script-src") {
		t.Errorf("CSP %q may allow scripts", CSP)
	}
}

// TestGzipHTMLDecompresses: the compressed form is the same HTML.
func TestGzipHTMLDecompresses(t *testing.T) {
	t.Parallel()
	html, zipped, err := renderHTML(testPage("de", "Europe/Berlin"))
	if err != nil {
		t.Fatal(err)
	}
	r, err := gzip.NewReader(bytes.NewReader(zipped))
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, html) {
		t.Error("decompressed GzipHTML differs from HTML")
	}
	if !strings.HasPrefix(string(got), "<!DOCTYPE html>") {
		t.Errorf("decompressed page starts with %q", got[:min(len(got), 20)])
	}
}

// TestTextsHaveSameKeysAndVerbs: both languages have the same keys, and each
// key has the same format verbs in both, in the same order.
func TestTextsHaveSameKeysAndVerbs(t *testing.T) {
	t.Parallel()
	verbs := regexp.MustCompile(`%[a-zA-Z]`)
	for k := range textsDE {
		if _, ok := textsEN[k]; !ok {
			t.Errorf("key %q exists only in German", k)
		}
	}
	for k, en := range textsEN {
		de, ok := textsDE[k]
		if !ok {
			t.Errorf("key %q exists only in English", k)
			continue
		}
		if got, want := verbs.FindAllString(de, -1), verbs.FindAllString(en, -1); !slices.Equal(got, want) {
			t.Errorf("key %q: German verbs %v, English verbs %v", k, got, want)
		}
	}
}

// TestTemplateKeysExist: every key the page template asks for, and every
// status name it shows, has a text in both languages.
func TestTemplateKeysExist(t *testing.T) {
	t.Parallel()
	keys := map[string]bool{}
	for _, m := range regexp.MustCompile(`\{\{t "([^"]+)"\}\}`).FindAllStringSubmatch(pageHTML, -1) {
		keys[m[1]] = true
	}
	// The template shows the status names through {{t (print .Status)}}.
	for _, s := range []gen.PublicStatus{gen.PublicOperational, gen.PublicDegraded, gen.PublicDown, gen.PublicMaintenance, gen.PublicUnknown} {
		keys[string(s)] = true
	}
	if len(keys) < 10 {
		t.Fatalf("found only %d keys in the template; the pattern is wrong", len(keys))
	}
	for k := range keys {
		if _, ok := textsDE[k]; !ok {
			t.Errorf("template key %q has no German text", k)
		}
		if _, ok := textsEN[k]; !ok {
			t.Errorf("template key %q has no English text", k)
		}
	}
}

// TestVerdictTexts covers the headline for one and for many entries.
func TestVerdictTexts(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		lang   string
		status gen.PublicStatus
		count  map[gen.PublicStatus]int
		want   string
	}{
		{"all operational", "en", gen.PublicOperational, map[gen.PublicStatus]int{gen.PublicOperational: 2}, "All services are operational"},
		{"all operational de", "de", gen.PublicOperational, map[gen.PublicStatus]int{gen.PublicOperational: 2}, "Alle Dienste sind betriebsbereit"},
		{"paused next to operational", "en", gen.PublicOperational, map[gen.PublicStatus]int{gen.PublicOperational: 1, gen.PublicUnknown: 1}, "No known disruption"},
		{"paused next to operational de", "de", gen.PublicOperational, map[gen.PublicStatus]int{gen.PublicOperational: 1, gen.PublicUnknown: 1}, "Keine Störung bekannt"},
		{"unknown", "en", gen.PublicUnknown, map[gen.PublicStatus]int{gen.PublicUnknown: 2}, "The current status is unknown"},
		{"one down", "en", gen.PublicDown, map[gen.PublicStatus]int{gen.PublicDown: 1, gen.PublicOperational: 2}, "One service is down"},
		{"one down de", "de", gen.PublicDown, map[gen.PublicStatus]int{gen.PublicDown: 1}, "Ein Dienst ist ausgefallen"},
		{"many down", "en", gen.PublicDown, map[gen.PublicStatus]int{gen.PublicDown: 3}, "3 services are down"},
		{"many down de", "de", gen.PublicDown, map[gen.PublicStatus]int{gen.PublicDown: 3}, "3 Dienste sind ausgefallen"},
		{"one degraded", "en", gen.PublicDegraded, map[gen.PublicStatus]int{gen.PublicDegraded: 1}, "One service is degraded"},
		{"many degraded de", "de", gen.PublicDegraded, map[gen.PublicStatus]int{gen.PublicDegraded: 2}, "2 Dienste sind eingeschränkt"},
		{"one maintenance", "en", gen.PublicMaintenance, map[gen.PublicStatus]int{gen.PublicMaintenance: 1}, "One service is under maintenance"},
		{"many maintenance de", "de", gen.PublicMaintenance, map[gen.PublicStatus]int{gen.PublicMaintenance: 4}, "4 Dienste werden gewartet"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			l := localeFor(gen.PublicStatusPageLanguage(tt.lang), time.UTC)
			if got := l.verdict(tt.status, tt.count); got != tt.want {
				t.Errorf("verdict = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestOperationalWithPausedMonitor: a paused monitor is unknown, so the page
// is operational but says that no disruption is known.
func TestOperationalWithPausedMonitor(t *testing.T) {
	t.Parallel()
	p := testPage("de", "Europe/Berlin")
	p.Status = gen.PublicOperational
	p.Groups = []gen.PublicStatusGroup{{Name: "G", Status: gen.PublicOperational, Entries: []gen.PublicStatusEntry{
		{Name: "Active", Status: gen.PublicOperational},
		{Name: "Paused", Status: gen.PublicUnknown},
	}}}
	out, _, err := renderHTML(p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "<h1>Keine Störung bekannt</h1>") {
		t.Error("verdict of the paused case is not “Keine Störung bekannt”")
	}
}

// TestPercent: 100 % means no recorded failure, so values are cut, not rounded.
func TestPercent(t *testing.T) {
	t.Parallel()
	f := func(v float64) *float64 { return &v }
	tests := []struct {
		name string
		v    *float64
		en   string
		de   string
	}{
		{"no data", nil, "–", "–"},
		{"full", f(100), "100%", "100\u00a0%"},
		{"cut, not rounded", f(99.999), "99.99%", "99,99\u00a0%"},
		{"two decimals", f(99.9), "99.90%", "99,90\u00a0%"},
		{"zero", f(0), "0%", "0\u00a0%"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := localeFor("en", time.UTC).percent(tt.v); got != tt.en {
				t.Errorf("en = %q, want %q", got, tt.en)
			}
			if got := localeFor("de", time.UTC).percent(tt.v); got != tt.de {
				t.Errorf("de = %q, want %q", got, tt.de)
			}
		})
	}
}

// TestDuration names the two largest units.
func TestDuration(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		d    time.Duration
		en   string
		de   string
	}{
		{"30 seconds", 30 * time.Second, "less than a minute", "unter einer Minute"},
		{"negative", -time.Minute, "less than a minute", "unter einer Minute"},
		{"1 minute", time.Minute, "1 minute", "1 Minute"},
		{"38 minutes", 38 * time.Minute, "38 minutes", "38 Minuten"},
		{"60 minutes", 60 * time.Minute, "1 hour", "1 Stunde"},
		{"167 minutes", 167 * time.Minute, "2 hours 47 minutes", "2 Stunden 47 Minuten"},
		{"1 day", 24 * time.Hour, "1 day", "1 Tag"},
		{"3 days 4 hours", 3*24*time.Hour + 4*time.Hour, "3 days 4 hours", "3 Tage 4 Stunden"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := localeFor("en", time.UTC).duration(tt.d); got != tt.en {
				t.Errorf("en = %q, want %q", got, tt.en)
			}
			if got := localeFor("de", time.UTC).duration(tt.d); got != tt.de {
				t.Errorf("de = %q, want %q", got, tt.de)
			}
		})
	}
}

// localeTestNow is 14:10 in Europe/Berlin on 20 June 2026 (summer time).
var localeTestNow = time.Date(2026, time.June, 20, 12, 10, 0, 0, time.UTC)

// TestMoment: the time of today has no date, a time of another day has one.
func TestMoment(t *testing.T) {
	t.Parallel()
	berlin := mustZone(t, "Europe/Berlin")
	tests := []struct {
		name string
		at   time.Time
		en   string
		de   string
	}{
		{"same day", time.Date(2026, time.June, 20, 9, 30, 0, 0, time.UTC), "11:30", "11:30 Uhr"},
		{"earlier day", time.Date(2026, time.June, 18, 10, 0, 0, 0, time.UTC), "18 June, 12:00", "18. Juni, 12:00 Uhr"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := localeFor("en", berlin).moment(tt.at, localeTestNow); got != tt.en {
				t.Errorf("en = %q, want %q", got, tt.en)
			}
			if got := localeFor("de", berlin).moment(tt.at, localeTestNow); got != tt.de {
				t.Errorf("de = %q, want %q", got, tt.de)
			}
		})
	}
}

// TestPeriod: a period within one day has the date once; one over midnight has both dates.
func TestPeriod(t *testing.T) {
	t.Parallel()
	berlin := mustZone(t, "Europe/Berlin")
	tests := []struct {
		name     string
		from, to time.Time
		en       string
		de       string
	}{
		{"same day",
			time.Date(2026, time.June, 20, 8, 0, 0, 0, time.UTC), time.Date(2026, time.June, 20, 9, 30, 0, 0, time.UTC),
			"20 June, 10:00 to 11:30", "20. Juni, 10:00 bis 11:30 Uhr"},
		{"over midnight",
			time.Date(2026, time.June, 19, 21, 30, 0, 0, time.UTC), time.Date(2026, time.June, 20, 0, 30, 0, 0, time.UTC),
			"19 June, 23:30 to 20 June, 02:30", "19. Juni, 23:30 Uhr bis 20. Juni, 02:30 Uhr"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := localeFor("en", berlin).period(tt.from, tt.to); got != tt.en {
				t.Errorf("en = %q, want %q", got, tt.en)
			}
			if got := localeFor("de", berlin).period(tt.from, tt.to); got != tt.de {
				t.Errorf("de = %q, want %q", got, tt.de)
			}
		})
	}
}

// TestZoneNames: the short names of Europe/Berlin, in winter and in summer.
func TestZoneNames(t *testing.T) {
	t.Parallel()
	berlin := mustZone(t, "Europe/Berlin")
	tests := []struct {
		name string
		at   time.Time
		lang string
		want string
	}{
		{"winter de", time.Date(2026, time.January, 15, 12, 0, 0, 0, time.UTC), "de", "MEZ"},
		{"winter en", time.Date(2026, time.January, 15, 12, 0, 0, 0, time.UTC), "en", "CET"},
		{"summer de", time.Date(2026, time.July, 15, 12, 0, 0, 0, time.UTC), "de", "MESZ"},
		{"summer en", time.Date(2026, time.July, 15, 12, 0, 0, 0, time.UTC), "en", "CEST"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := localeFor(gen.PublicStatusPageLanguage(tt.lang), berlin).zone(tt.at); got != tt.want {
				t.Errorf("zone = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestAsOfFooter: the footer names the time and the zone of the page.
func TestAsOfFooter(t *testing.T) {
	t.Parallel()
	tests := []struct {
		lang, want string
	}{
		{"de", "Stand: 20. Juni 2026, 14:10 Uhr MESZ. Die Seite lädt sich jede Minute neu."},
		{"en", "As of 20 June 2026, 14:10 CEST. This page reloads every minute."},
	}
	for _, tt := range tests {
		t.Run(tt.lang, func(t *testing.T) {
			t.Parallel()
			p := testPage(tt.lang, "Europe/Berlin")
			p.UpdatedAt = localeTestNow
			out, _, err := renderHTML(p)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(out), tt.want) {
				t.Errorf("footer lacks %q", tt.want)
			}
		})
	}
}

// mustZone loads a zone of the tzdata embedded in the binary.
func mustZone(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

// TestHTMLRecentAndOlderIncidents: a resolved incident up to recentDays old is
// listed unfolded, an older one only in the folded “older” section.
func TestHTMLRecentAndOlderIncidents(t *testing.T) {
	t.Parallel()
	p := testPage("en", "Europe/Berlin")
	now := p.UpdatedAt
	incident := func(name string, resolved time.Time) gen.PublicStatusIncident {
		return gen.PublicStatusIncident{Name: name, StartedAt: resolved.Add(-30 * time.Minute), ResolvedAt: &resolved}
	}
	p.Incidents = []gen.PublicStatusIncident{
		incident("Fresh outage", now.AddDate(0, 0, -2)),
		incident("Thirteen days outage", now.AddDate(0, 0, -(recentDays-1))),
		incident("Twenty days outage", now.AddDate(0, 0, -20)),
		incident("Fifteen days outage", now.AddDate(0, 0, -(recentDays+1))),
	}
	out, _, err := renderHTML(p)
	if err != nil {
		t.Fatal(err)
	}
	recent, older, folded := strings.Cut(string(out), `<details class="older">`)
	if !folded {
		t.Fatal("no folded section for older incidents")
	}
	older, _, _ = strings.Cut(older, "</details>")

	for _, name := range []string{"Fresh outage", "Thirteen days outage"} {
		if !strings.Contains(recent, "<b>"+name+"</b>") {
			t.Errorf("%q is not in the recent section", name)
		}
		if strings.Contains(older, name) {
			t.Errorf("%q is in the folded section", name)
		}
	}
	for _, name := range []string{"Twenty days outage", "Fifteen days outage"} {
		if !strings.Contains(older, "<b>"+name+"</b>") {
			t.Errorf("%q is not in the folded section", name)
		}
		if strings.Contains(recent, name) {
			t.Errorf("%q is in the recent section", name)
		}
	}
}

// TestHTMLDayBarTexts: every day bar carries its date and its value in the
// tooltip, and a day without data says so.
func TestHTMLDayBarTexts(t *testing.T) {
	t.Parallel()
	f := func(v float64) *float64 { return &v }
	day := func(d int, s gen.PublicStatus, uptime *float64) gen.PublicStatusDay {
		return gen.PublicStatusDay{Date: openapi_types.Date{Time: time.Date(2026, time.June, d, 0, 0, 0, 0, time.UTC)}, Status: s, Uptime: uptime}
	}
	days := []gen.PublicStatusDay{
		day(18, gen.PublicDown, f(97.5)),
		day(19, gen.PublicDegraded, f(99.9)),
		day(20, gen.PublicMaintenance, nil),
		day(21, gen.PublicUnknown, nil),
		day(22, gen.PublicOperational, f(100)),
	}
	tests := []struct {
		lang string
		// bars are the complete <i> elements of the days, in order.
		bars []string
	}{
		{"en", []string{
			`<i class="down" data-t="18 June: 97.50%"></i>`,
			`<i class="degraded" data-t="19 June: 99.90%"></i>`,
			`<i class="maintenance" data-t="20 June: Maintenance"></i>`,
			`<i class="unknown" data-t="21 June: No data"></i>`,
			`<i data-t="22 June: 100%"></i>`,
		}},
		{"de", []string{
			"<i class=\"down\" data-t=\"18. Juni: 97,50\u00a0%\"></i>",
			"<i class=\"degraded\" data-t=\"19. Juni: 99,90\u00a0%\"></i>",
			`<i class="maintenance" data-t="20. Juni: Wartung"></i>`,
			`<i class="unknown" data-t="21. Juni: Keine Daten"></i>`,
			"<i data-t=\"22. Juni: 100\u00a0%\"></i>",
		}},
	}
	for _, tt := range tests {
		t.Run(tt.lang, func(t *testing.T) {
			t.Parallel()
			p := testPage(tt.lang, "Europe/Berlin")
			p.Status = gen.PublicDown
			p.Groups = []gen.PublicStatusGroup{{Name: "G", Status: gen.PublicDown, Entries: []gen.PublicStatusEntry{
				{Name: "Website", Status: gen.PublicDown, Days: days},
			}}}
			out, _, err := renderHTML(p)
			if err != nil {
				t.Fatal(err)
			}
			html := string(out)
			for _, bar := range tt.bars {
				if !strings.Contains(html, bar) {
					t.Errorf("page lacks day bar %s", bar)
				}
			}
			if n := strings.Count(html, `<div class="strip"`); n != 1 {
				t.Fatalf("%d strips, want 1", n)
			}
			if n := strings.Count(html, `data-t="`); n != len(days) {
				t.Errorf("%d bars with a tooltip, want %d", n, len(days))
			}
		})
	}
}
