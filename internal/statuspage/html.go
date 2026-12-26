// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package statuspage

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"fmt"
	"html/template"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/joinsider/pulsequorum/internal/api/gen"
)

//go:embed page.html
var pageHTML string

//go:embed style.css
var styleCSS string

// CSP is the policy of the HTML page: no scripts at all, and only the one style
// sheet that is part of the page, allowed by its hash. Tenant texts are escaped
// by html/template; the policy is the second line of defence (ADR 0046).
var CSP = func() string {
	sum := sha256.Sum256([]byte(styleCSS))
	return "default-src 'none'; style-src 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) +
		"'; img-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"
}()

// NotFoundHTML answers every slug without a public page. It is the same for
// all reasons and therefore in both languages.
const NotFoundHTML = `<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Status page not found</title></head><body>
<h1>This status page does not exist.</h1>
<p lang="de">Diese Statusseite gibt es nicht.</p>
</body></html>
`

// recentDays is the age up to which resolved incidents are listed unfolded.
const recentDays = 14

var pageTemplate = template.Must(template.New("page").Funcs(template.FuncMap{
	"icon": func(s gen.PublicStatus) string { return icons[s] },
	// Replaced per language in renderHTML; Parse needs the name.
	"t": func(string) string { return "" },
}).Parse(pageHTML))

// icons are SVG paths in the 960 grid of the icons of the web interface.
var icons = map[gen.PublicStatus]string{
	gen.PublicOperational: "M480-80a400 400 0 1 1 0-800 400 400 0 0 1 0 800Zm-59-218 283-283-46-45-237 237-120-120-45 45 165 166Z",
	gen.PublicDown:        "M480-80a400 400 0 1 1 0-800 400 400 0 0 1 0 800ZM330-288l150-150 150 150 42-42-150-150 150-150-42-42-150 150-150-150-42 42 150 150-150 150 42 42Z",
	gen.PublicDegraded:    "m40-120 440-760 440 760H40Zm410-240h60v-220h-60v220Zm30 120a35 35 0 1 0 0-70 35 35 0 0 0 0 70Z",
	gen.PublicMaintenance: "M480-80a400 400 0 1 1 0-800 400 400 0 0 1 0 800Zm-130-230h80v-340h-80v340Zm180 0h80v-340h-80v340Z",
	gen.PublicUnknown:     "M480-80a400 400 0 1 1 0-800 400 400 0 0 1 0 800ZM280-450h400v-60H280v60Z",
}

type (
	pageView struct {
		Lang, Title, Description, Verdict, Note, AsOf string
		Band                                          gen.PublicStatus
		CSS                                           template.CSS
		Now                                           []nowView
		Groups                                        []groupView
		Recent, Older                                 []incidentView
	}
	nowView struct {
		Name, When string
		Status     gen.PublicStatus
	}
	groupView struct {
		Name    string
		Status  gen.PublicStatus
		Entries []entryView
	}
	entryView struct {
		Name, Label, H24, D7, D30 string
		Status                    gen.PublicStatus
		Days                      []dayView
	}
	dayView struct {
		Status gen.PublicStatus
		Tip    string
	}
	incidentView struct{ Name, When, Took string }
)

// renderHTML renders the page and compresses it once for all visitors.
func renderHTML(p gen.PublicStatusPage) (html, zipped []byte, err error) {
	loc, err := time.LoadLocation(p.Timezone)
	if err != nil {
		return nil, nil, fmt.Errorf("time zone: %w", err)
	}
	l := localeFor(p.Language, loc)
	tmpl, err := pageTemplate.Clone()
	if err != nil {
		return nil, nil, err
	}
	var buf bytes.Buffer
	if err := tmpl.Funcs(template.FuncMap{"t": l.text}).Execute(&buf, l.page(p)); err != nil {
		return nil, nil, err
	}
	var z bytes.Buffer
	w := gzip.NewWriter(&z)
	if _, err := w.Write(buf.Bytes()); err != nil {
		return nil, nil, err
	}
	if err := w.Close(); err != nil {
		return nil, nil, err
	}
	return buf.Bytes(), z.Bytes(), nil
}

func (l locale) page(p gen.PublicStatusPage) pageView {
	now := p.UpdatedAt
	v := pageView{
		Lang: string(p.Language), Title: p.Title, Band: p.Status,
		// The style sheet is a constant of this binary, never tenant input.
		CSS:  template.CSS(styleCSS), //nolint:gosec // see above
		AsOf: l.format("asof", l.dateYear(now), l.clock(now), l.zone(now)),
	}
	if p.Description != nil {
		v.Description = *p.Description
	}
	count := map[gen.PublicStatus]int{}
	for _, g := range p.Groups {
		gv := groupView{Name: g.Name, Status: g.Status}
		for _, e := range g.Entries {
			count[e.Status]++
			gv.Entries = append(gv.Entries, l.entry(e))
			if e.Since != nil && !p.Stale {
				v.Now = append(v.Now, nowView{Name: e.Name, Status: e.Status,
					When: l.format("now."+string(e.Status), l.moment(*e.Since, now), l.duration(now.Sub(*e.Since)))})
			}
		}
		v.Groups = append(v.Groups, gv)
	}
	v.Verdict = l.verdict(p.Status, count)
	if p.Stale {
		// The last known states may be outdated, so they are no verdict.
		v.Band, v.Verdict, v.Note = gen.PublicUnknown, l.text("verdict.unknown"), l.text("stale")
	}
	for _, in := range p.Incidents {
		if in.ResolvedAt == nil {
			continue // shown above as the current state
		}
		iv := incidentView{Name: in.Name, When: l.period(in.StartedAt, *in.ResolvedAt), Took: l.duration(in.ResolvedAt.Sub(in.StartedAt))}
		if in.ResolvedAt.After(now.AddDate(0, 0, -recentDays)) {
			v.Recent = append(v.Recent, iv)
		} else {
			v.Older = append(v.Older, iv)
		}
	}
	return v
}

func (l locale) entry(e gen.PublicStatusEntry) entryView {
	v := entryView{Name: e.Name, Status: e.Status, H24: l.percent(e.Uptime24h), D7: l.percent(e.Uptime7d), D30: l.percent(e.Uptime30d)}
	bad := 0
	for _, d := range e.Days {
		tip := l.text("nodata")
		switch d.Status {
		case gen.PublicUnknown:
		case gen.PublicMaintenance:
			tip = l.text(string(gen.PublicMaintenance))
		default:
			tip = l.percent(d.Uptime)
		}
		if d.Status == gen.PublicDown || d.Status == gen.PublicDegraded {
			bad++
		}
		v.Days = append(v.Days, dayView{Status: d.Status, Tip: l.date(d.Date.Time) + ": " + tip})
	}
	v.Label = l.format("bars", bad)
	return v
}

// verdict is the headline: how many entries are in the worst state.
func (l locale) verdict(s gen.PublicStatus, count map[gen.PublicStatus]int) string {
	n := count[s]
	switch s {
	case gen.PublicUnknown:
		return l.text("verdict.unknown")
	case gen.PublicOperational:
		if count[gen.PublicUnknown] > 0 {
			return l.text("verdict.operational.partly")
		}
		return l.text("verdict.operational")
	}
	if n == 1 {
		return l.text("verdict." + string(s) + ".one")
	}
	return l.format("verdict."+string(s)+".many", n)
}

// locale formats texts and times in the language and time zone of a page.
type locale struct {
	de    bool
	texts map[string]string
	loc   *time.Location
}

func localeFor(lang gen.PublicStatusPageLanguage, loc *time.Location) locale {
	if lang == "de" {
		return locale{de: true, texts: textsDE, loc: loc}
	}
	return locale{texts: textsEN, loc: loc}
}

func (l locale) text(key string) string { return l.texts[key] }

func (l locale) format(key string, args ...any) string { return fmt.Sprintf(l.texts[key], args...) }

var monthsDE = [...]string{"Januar", "Februar", "März", "April", "Mai", "Juni", "Juli", "August", "September", "Oktober", "November", "Dezember"}

// date formats the calendar date of t as it is, without changing the zone.
func (l locale) date(t time.Time) string {
	if l.de {
		return strconv.Itoa(t.Day()) + ". " + monthsDE[t.Month()-1]
	}
	return t.Format("2 January")
}

func (l locale) dateYear(t time.Time) string {
	t = t.In(l.loc)
	return l.date(t) + " " + strconv.Itoa(t.Year())
}

func (l locale) clock(t time.Time) string { return t.In(l.loc).Format("15:04") }

// zone is the short name of the time zone at t.
func (l locale) zone(t time.Time) string {
	z := t.In(l.loc).Format("MST")
	if l.de {
		switch z {
		case "CET":
			return "MEZ"
		case "CEST":
			return "MESZ"
		}
	}
	return z
}

func sameDay(a, b time.Time) bool {
	return a.Year() == b.Year() && a.YearDay() == b.YearDay()
}

// moment is the time of t, with the date unless it is the day of now.
func (l locale) moment(t, now time.Time) string {
	if sameDay(t.In(l.loc), now.In(l.loc)) {
		return l.format("clock", l.clock(t))
	}
	return l.format("moment", l.date(t.In(l.loc)), l.clock(t))
}

func (l locale) period(from, to time.Time) string {
	if sameDay(from.In(l.loc), to.In(l.loc)) {
		return l.format("period", l.date(from.In(l.loc)), l.clock(from), l.clock(to))
	}
	return l.format("period.days", l.date(from.In(l.loc)), l.clock(from), l.date(to.In(l.loc)), l.clock(to))
}

// duration names the two largest units, cut to whole minutes.
func (l locale) duration(d time.Duration) string {
	minutes := max(int(d/time.Minute), 0)
	unit := func(n int, key string) string {
		if n == 1 {
			return l.text(key + ".one")
		}
		return l.format(key+".many", n)
	}
	switch {
	case minutes < 1:
		return l.text("moments")
	case minutes < 60:
		return unit(minutes, "minute")
	case minutes < 24*60:
		return joinUnits(unit(minutes/60, "hour"), minutes%60, unit(minutes%60, "minute"))
	}
	hours := minutes / 60
	return joinUnits(unit(hours/24, "day"), hours%24, unit(hours%24, "hour"))
}

func joinUnits(major string, rest int, minor string) string {
	if rest == 0 {
		return major
	}
	return major + " " + minor
}

// percent cuts to two decimals instead of rounding, so that 100 % means no
// recorded failure.
func (l locale) percent(v *float64) string {
	if v == nil {
		return "–"
	}
	s := strconv.FormatFloat(math.Floor(*v*100+1e-6)/100, 'f', 2, 64)
	s = strings.TrimSuffix(s, ".00")
	if l.de {
		return strings.Replace(s, ".", ",", 1) + "\u00a0%"
	}
	return s + "%"
}
