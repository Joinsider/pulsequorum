// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package backup

// Metrics records (ADR 0038, 3B). They mirror the columns of metrics.db
// (ADR 0016, migrations 00003 and later) one to one: the JSON tag is the
// column name. The series ID is local to the source file. Rollups and minutes
// reference it through SeriesID, and the restore remaps it (ADR 0038).

// Series is one (tenant, monitor, node) of this node's metrics.db.
type Series struct {
	ID        int64  `json:"id"`
	TenantID  string `json:"tenant_id"`
	MonitorID string `json:"monitor_id"`
	NodeID    string `json:"node_id"`
}

// UptimeRollup is one uptime bucket of a series. Durations are in
// milliseconds, the start is a Unix time in milliseconds.
type UptimeRollup struct {
	SeriesID     int64 `json:"series_id"`
	BucketMs     int64 `json:"bucket_ms"`
	StartMs      int64 `json:"start_ms"`
	UpMs         int64 `json:"up_ms"`
	DownMs       int64 `json:"down_ms"`
	MaintMs      int64 `json:"maint_ms"`
	UnknownMs    int64 `json:"unknown_ms"`
	LatencyCount int64 `json:"latency_count"`
	LatencyAvgUs int64 `json:"latency_avg_us"`
	LatencyP95Us int64 `json:"latency_p95_us"`
}

// LatencyMinute is the latency summary of one minute of a series. Minimum and
// maximum are in milliseconds, average and p95 in microseconds.
type LatencyMinute struct {
	SeriesID int64 `json:"series_id"`
	MinuteMs int64 `json:"minute_ms"`
	MinMs    int64 `json:"min_ms"`
	MaxMs    int64 `json:"max_ms"`
	AvgUs    int64 `json:"avg_us"`
	P95Us    int64 `json:"p95_us"`
	OkCount  int64 `json:"ok_count"`
	ErrCount int64 `json:"err_count"`
}
