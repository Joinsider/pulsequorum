// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package backup

// The state records of a backup (ADR 0038, point 1). They are the stable
// representation of the exported tables of state.db. They mirror all columns
// of the schema after the last migration, but they are not the SQLite rows:
// the restore side must keep working when the schema changes, so only the
// version of the record type (TypeVersions) and this file change, not the
// database layout.
//
// Conventions:
//   - JSON tags are the column names of the table.
//   - Columns with INTEGER 0/1 values that are booleans are bool.
//   - Nullable columns are pointers; all other columns are plain values.
//   - Encrypted columns (url_enc, secrets_json, the header values in
//     webhook_headers_json, ...) hold the stored ciphertext. They are copied
//     verbatim and never decrypted here (ADR 0038, 4C).
//   - Records of tables with a composite key keep all key columns.
//
// The guard test in sqlitesource_test.go fails when a column of an exported
// table is missing here.

// Plan is one record of the plans table.
type Plan struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	LimitsJSON string `json:"limits_json"`
	CreatedMs  int64  `json:"created_ms"`
	UpdatedMs  int64  `json:"updated_ms"`
}

// Tenant is one record of the tenants table.
type Tenant struct {
	ID           string  `json:"id"`
	Name         string  `json:"name"`
	ZitadelOrgID *string `json:"zitadel_org_id"`
	Plan         string  `json:"plan"`
	LimitsJSON   string  `json:"limits_json"`
	Suspended    bool    `json:"suspended"`
	CreatedMs    int64   `json:"created_ms"`
	UpdatedMs    int64   `json:"updated_ms"`
	Source       string  `json:"source"`
}

// DeletedTenant is one tombstone of the deleted_tenants table.
type DeletedTenant struct {
	ID        string `json:"id"`
	DeletedMs int64  `json:"deleted_ms"`
}

// User is one record of the users table.
type User struct {
	TenantID     string `json:"tenant_id"`
	ID           string `json:"id"`
	Username     string `json:"username"`
	DisplayName  string `json:"display_name"`
	PasswordHash string `json:"password_hash"`
	Role         string `json:"role"`
	Disabled     bool   `json:"disabled"`
	Revision     int64  `json:"revision"`
	CreatedMs    int64  `json:"created_ms"`
	UpdatedMs    int64  `json:"updated_ms"`
	LastLoginMs  int64  `json:"last_login_ms"`
}

// NotificationChannel is one record of the notification_channels table. The
// channel URL and the webhook header values are stored as ciphertext.
type NotificationChannel struct {
	TenantID           string `json:"tenant_id"`
	ID                 string `json:"id"`
	Name               string `json:"name"`
	Kind               string `json:"kind"`
	URLEnc             string `json:"url_enc"`
	WebhookMethod      string `json:"webhook_method"`
	WebhookHeadersJSON string `json:"webhook_headers_json"`
	WebhookTemplate    string `json:"webhook_template"`
	WebhookSecretsJSON string `json:"webhook_secrets_json,omitempty"`
	EventsJSON         string `json:"events_json"`
	IsDefault          bool   `json:"is_default"`
	State              string `json:"state"`
	LastError          string `json:"last_error"`
	Revision           int64  `json:"revision"`
	CreatedMs          int64  `json:"created_ms"`
	UpdatedMs          int64  `json:"updated_ms"`
}

// Monitor is one monitor with its tags. Tags are the values of monitor_tags
// for this monitor, sorted; the value column tag of monitor_tags is the
// element type of Tags, and its key columns tenant_id and monitor_id are the
// keys of Monitor. The guard test checks this mapping. SecretsJSON is
// ciphertext.
type Monitor struct {
	TenantID          string   `json:"tenant_id"`
	ID                string   `json:"id"`
	Name              string   `json:"name"`
	Description       string   `json:"description"`
	Type              string   `json:"type"`
	ConfigJSON        string   `json:"config_json"`
	IntervalS         int64    `json:"interval_s"`
	TimeoutS          int64    `json:"timeout_s"`
	Retries           int64    `json:"retries"`
	RecoveryThreshold int64    `json:"recovery_threshold"`
	ResendIntervalMin int64    `json:"resend_interval_min"`
	AssignmentJSON    string   `json:"assignment_json"`
	ConsensusPolicy   string   `json:"consensus_policy"`
	Paused            bool     `json:"paused"`
	Revision          int64    `json:"revision"`
	CreatedMs         int64    `json:"created_ms"`
	UpdatedMs         int64    `json:"updated_ms"`
	SecretsJSON       string   `json:"secrets_json"`
	Tags              []string `json:"tags"`
}

// PushMonitor is one record of the push_monitors table (ADR 0045). TokenHash
// is the SHA-256 of the push token, not the token itself. LastMs is nil until
// the first push.
type PushMonitor struct {
	TenantID    string `json:"tenant_id"`
	MonitorID   string `json:"monitor_id"`
	TokenHash   string `json:"token_hash"`
	TokenMs     int64  `json:"token_ms"`
	LastMs      *int64 `json:"last_ms"`
	LastDown    bool   `json:"last_down"`
	LastMessage string `json:"last_message"`
}

// MonitorChannel is one record of the monitor_channels table.
type MonitorChannel struct {
	TenantID  string `json:"tenant_id"`
	MonitorID string `json:"monitor_id"`
	ChannelID string `json:"channel_id"`
}

// StatusPage is one record of the status_pages table (ADR 0046). DocumentJSON
// is the stored document: title, description, language, timezone and groups.
type StatusPage struct {
	TenantID     string `json:"tenant_id"`
	ID           string `json:"id"`
	Slug         string `json:"slug"`
	Published    bool   `json:"published"`
	DocumentJSON string `json:"document_json"`
	Revision     int64  `json:"revision"`
	CreatedMs    int64  `json:"created_ms"`
	UpdatedMs    int64  `json:"updated_ms"`
}

// StatusPageSlugTombstone is one record of the status_page_slug_tombstones table (ADR 0049).
type StatusPageSlugTombstone struct {
	Slug          string `json:"slug"`
	OwnerTenantID string `json:"owner_tenant_id"`
	DeletedMs     int64  `json:"deleted_ms"`
	ExpiresMs     int64  `json:"expires_ms"`
}

// MaintenanceWindow is one record of the maintenance_windows table.
type MaintenanceWindow struct {
	TenantID       string `json:"tenant_id"`
	ID             string `json:"id"`
	Name           string `json:"name"`
	Description    string `json:"description"`
	MonitorIDsJSON string `json:"monitor_ids_json"`
	ScheduleJSON   string `json:"schedule_json"`
	Active         bool   `json:"active"`
	Revision       int64  `json:"revision"`
	CreatedMs      int64  `json:"created_ms"`
	UpdatedMs      int64  `json:"updated_ms"`
}

// APIToken is one record of the api_tokens table. SecretHash is the SHA-256
// of the secret, not the secret itself.
type APIToken struct {
	ID            string `json:"id"`
	TenantID      string `json:"tenant_id"`
	Scope         string `json:"scope"`
	Name          string `json:"name"`
	Role          string `json:"role"`
	SecretHash    string `json:"secret_hash"`
	CreatedMs     int64  `json:"created_ms"`
	ExpiresMs     int64  `json:"expires_ms"`
	CreatedByKind string `json:"created_by_kind"`
	CreatedByID   string `json:"created_by_id"`
	CreatedByName string `json:"created_by_name"`
}

// Incident is one record of the incidents table.
type Incident struct {
	TenantID          string `json:"tenant_id"`
	ID                string `json:"id"`
	MonitorID         string `json:"monitor_id"`
	StartedMs         int64  `json:"started_ms"`
	ResolvedMs        int64  `json:"resolved_ms"`
	Cause             string `json:"cause"`
	ErrorClass        string `json:"error_class"`
	AffectedNodesJSON string `json:"affected_nodes_json"`
	Confirmed         bool   `json:"confirmed"`
	Reevaluated       bool   `json:"reevaluated"`
	// Restored is true if the incident was open in the backup it was restored
	// from and was closed at the backup time (ADR 0038).
	Restored bool `json:"restored"`
}

// StatusHistory is one record of the monitor_status_history table.
type StatusHistory struct {
	TenantID  string `json:"tenant_id"`
	MonitorID string `json:"monitor_id"`
	SinceMs   int64  `json:"since_ms"`
	Status    string `json:"status"`
}

// Audit is one record of the audit_log table. RaftIndex and Sub are the
// primary key.
type Audit struct {
	RaftIndex  int64  `json:"raft_index"`
	Sub        int64  `json:"sub"`
	AtMs       int64  `json:"at_ms"`
	TenantID   string `json:"tenant_id"`
	ActorKind  string `json:"actor_kind"`
	ActorID    string `json:"actor_id"`
	ActorName  string `json:"actor_name"`
	Action     string `json:"action"`
	ObjectKind string `json:"object_kind"`
	ObjectID   string `json:"object_id"`
	RequestID  string `json:"request_id"`
}
