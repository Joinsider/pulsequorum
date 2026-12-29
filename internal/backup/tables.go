// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package backup

// Handling says what a backup does with a table (ADR 0038, point 2).
type Handling int

const (
	// Exported tables are always part of the backup. IDs and revisions are kept.
	Exported Handling = iota + 1
	// KeysReencrypted is secret_keys: the raw DEKs go into the age envelope and
	// are wrapped with the KEK of the restoring cluster.
	KeysReencrypted
	// Regenerated tables are not exported and rebuilt after the restore
	// (monitor_states: monitors start in pending).
	Regenerated
	// NewIdentity tables are never exported: they belong to the identity of the
	// restoring cluster.
	NewIdentity
	// NewLogin tables are never exported: users sign in again.
	NewLogin
	// Volatile tables are never exported: volatile or cluster-bound.
	Volatile
	// OptionalMetrics tables of metrics.db are exported only with --metrics.
	OptionalMetrics
	// NeverMetrics tables of metrics.db are never exported.
	NeverMetrics
)

// StateTables maps every table of state.db to its handling. The guard test
// fails for any table that is missing here.
var StateTables = map[string]Handling{
	"tenants":                     Exported,
	"plans":                       Exported,
	"deleted_tenants":             Exported,
	"users":                       Exported,
	"monitors":                    Exported,
	"monitor_tags":                Exported,
	"notification_channels":       Exported, // includes system channels
	"push_monitors":               Exported,
	"monitor_channels":            Exported,
	"maintenance_windows":         Exported,
	"status_pages":                Exported,
	"status_page_slug_tombstones": Exported,
	"api_tokens":                  Exported,
	"incidents":                   Exported,
	"monitor_status_history":      Exported,
	"audit_log":                   Exported,

	"secret_keys": KeysReencrypted,

	"monitor_states": Regenerated,

	"cluster_ca":        NewIdentity,
	"issued_certs":      NewIdentity,
	"nodes":             NewIdentity,
	"node_incarnations": NewIdentity,
	"revoked_nodes":     NewIdentity,
	"revoked_certs":     NewIdentity,
	"join_tokens":       NewIdentity,

	"signing_keys":     NewLogin,
	"refresh_sessions": NewLogin,

	"request_dedup":      Volatile,
	"alert_outbox":       Volatile,
	"unconfirmed_alerts": Volatile,
	"system_alerts":      Volatile,
	"fsm_meta":           Volatile,
	// Not in the ADR table. Migration 00020 (ADR 0035): offline alert state of
	// private probes, written by the FSM and cleared with the probe or tenant.
	// Like unconfirmed_alerts it is alert state, not configuration: volatile.
	"probe_alerts": Volatile,
}

// MetricsTables maps every table of metrics.db to its handling.
var MetricsTables = map[string]Handling{
	// The ADR names uptime_rollups and latency_minutes: migration 00003
	// (ADR 0016) replaced them with the compact rollups and minutes. Those are
	// the condensed metrics of option 2B, so they are optional; the ADR's
	// "never" entries for rollups/minutes meant the pre-0016 tables.
	"series": OptionalMetrics,

	"heartbeats":       NeverMetrics,
	"minutes":          OptionalMetrics,
	"rollups":          OptionalMetrics,
	"stream_positions": NeverMetrics,
	"degraded_alerts":  NeverMetrics,
	"purged_tenants":   NeverMetrics,
	"meta":             NeverMetrics,
}
