// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package statuspage

// Texts of the page. Both languages have the same keys (tested).
var textsDE = map[string]string{
	"operational": "Betriebsbereit", "degraded": "Eingeschränkt", "down": "Ausgefallen",
	"maintenance": "Wartung", "unknown": "Unbekannt",

	"verdict.operational":        "Alle Dienste sind betriebsbereit",
	"verdict.operational.partly": "Keine Störung bekannt",
	"verdict.unknown":            "Der aktuelle Zustand ist unbekannt",
	"verdict.down.one":           "Ein Dienst ist ausgefallen",
	"verdict.down.many":          "%d Dienste sind ausgefallen",
	"verdict.degraded.one":       "Ein Dienst ist eingeschränkt",
	"verdict.degraded.many":      "%d Dienste sind eingeschränkt",
	"verdict.maintenance.one":    "Ein Dienst wird gewartet",
	"verdict.maintenance.many":   "%d Dienste werden gewartet",

	"now.down":        "ausgefallen seit %s (%s)",
	"now.degraded":    "eingeschränkt seit %s (%s)",
	"now.maintenance": "in Wartung seit %s (%s)",
	"stale":           "Zurzeit kommen keine neuen Messwerte an. Die Angaben unten können veraltet sein.",

	"h24": "24 Std.", "d7": "7 Tage", "d30": "30 Tage",
	"days90": "Letzte 90 Tage", "ago90": "Vor 90 Tagen", "ago45": "Vor 45 Tagen", "today": "Heute",
	"bars":   "Letzte 90 Tage, Tage mit Störung: %d",
	"nodata": "Keine Daten",

	"legend": "Bedeutung der Balken", "legend.operational": "Keine Störung",
	"legend.degraded": "Kurze Störung", "legend.down": "Längerer Ausfall",

	"past":  "Behobene Störungen",
	"none":  "In den letzten 14 Tagen gab es keine Störung.",
	"older": "Ältere Störungen anzeigen",

	"clock": "%s Uhr", "moment": "%s, %s Uhr",
	"period": "%s, %s bis %s Uhr", "period.days": "%s, %s Uhr bis %s, %s Uhr",
	"moments": "unter einer Minute", "minute.one": "1 Minute", "minute.many": "%d Minuten",
	"hour.one": "1 Stunde", "hour.many": "%d Stunden", "day.one": "1 Tag", "day.many": "%d Tage",

	"asof":    "Stand: %s, %s Uhr %s. Die Seite lädt sich jede Minute neu.",
	"powered": "Bereitgestellt mit Pulsequorum",
}

var textsEN = map[string]string{
	"operational": "Operational", "degraded": "Degraded", "down": "Down",
	"maintenance": "Maintenance", "unknown": "Unknown",

	"verdict.operational":        "All services are operational",
	"verdict.operational.partly": "No known disruption",
	"verdict.unknown":            "The current status is unknown",
	"verdict.down.one":           "One service is down",
	"verdict.down.many":          "%d services are down",
	"verdict.degraded.one":       "One service is degraded",
	"verdict.degraded.many":      "%d services are degraded",
	"verdict.maintenance.one":    "One service is under maintenance",
	"verdict.maintenance.many":   "%d services are under maintenance",

	"now.down":        "down since %s (%s)",
	"now.degraded":    "degraded since %s (%s)",
	"now.maintenance": "under maintenance since %s (%s)",
	"stale":           "No new measurements are arriving. The information below may be outdated.",

	"h24": "24 hrs", "d7": "7 days", "d30": "30 days",
	"days90": "Last 90 days", "ago90": "90 days ago", "ago45": "45 days ago", "today": "Today",
	"bars":   "Last 90 days, days with a disruption: %d",
	"nodata": "No data",

	"legend": "Meaning of the bars", "legend.operational": "No disruption",
	"legend.degraded": "Short disruption", "legend.down": "Longer outage",

	"past":  "Resolved incidents",
	"none":  "No incidents in the last 14 days.",
	"older": "Show older incidents",

	"clock": "%s", "moment": "%s, %s",
	"period": "%s, %s to %s", "period.days": "%s, %s to %s, %s",
	"moments": "less than a minute", "minute.one": "1 minute", "minute.many": "%d minutes",
	"hour.one": "1 hour", "hour.many": "%d hours", "day.one": "1 day", "day.many": "%d days",

	"asof":    "As of %s, %s %s. This page reloads every minute.",
	"powered": "Powered by Pulsequorum",
}
