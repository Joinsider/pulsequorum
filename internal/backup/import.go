// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package backup

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/joinsider/pulsequorum/internal/secrets"
	"github.com/joinsider/pulsequorum/internal/store"
)

// Target receives the state records of a backup during a restore (ADR 0038,
// "4. Restore"). It is not bound to SQLite: for PostgreSQL (AP-5.4) the same
// importer writes into one transaction. A Target must not make anything
// visible before the caller commits it: Import only knows that the file is
// complete after the trailer, so a failed Import leaves a target that the
// caller discards.
type Target interface {
	// PutSecretKeys stores the data keys, already wrapped with the KEK of the
	// restoring cluster under their original key IDs.
	PutSecretKeys(ctx context.Context, keys []store.SecretKey) error
	// Put stores one state record; rec is the value type of typ (see
	// records_state.go). Records arrive in TypeOrder.
	Put(ctx context.Context, typ string, rec any) error
	// Finish runs after the whole file was verified: it closes open incidents
	// at h.Scope.CutoffMs and sets the restore marker to h.BackupID.
	Finish(ctx context.Context, h Header) error
}

// MetricsTarget receives the metrics records of a backup on one voter (ADR
// 0038, point 5). Like Target, nothing may become visible before the caller
// commits it.
type MetricsTarget interface {
	// Put stores one metrics record; rec is a Series, UptimeRollup or
	// LatencyMinute value.
	Put(ctx context.Context, typ string, rec any) error
	// Finish runs after the whole file was verified and sets the import
	// marker to h.BackupID.
	Finish(ctx context.Context, h Header) error
}

// ErrNoMetrics reports a metrics import from a backup without metrics.
var ErrNoMetrics = errors.New("backup: the backup contains no metrics")

// ErrTooManySecretKeys reports a backup with more than maxBackupSecretKeys records.
var ErrTooManySecretKeys = errors.New("backup: too many secret_key records")

const maxBackupSecretKeys = 1000

// Summary is the verified content of a backup.
type Summary struct {
	Header               Header
	Counts               map[string]int64
	PublishedStatusPages int64
}

// Verify decrypts and reads the whole backup, decodes every record and checks
// the trailer, without touching any cluster (the dry run of ADR 0038, 4 step
// 1). Raw data keys are wiped as soon as they are checked.
func Verify(ctx context.Context, src io.Reader, o Opener) (Summary, error) {
	return read(ctx, src, o, nil, nil, nil)
}

// Import verifies the backup like Verify and feeds its state records into tgt.
// The data keys are wrapped with kek, the KEK of the restoring cluster; the
// old KEK is never needed (ADR 0038, 4C). Metrics records are verified but not
// imported here (they are local per voter, ADR 0038 point 5).
func Import(ctx context.Context, src io.Reader, o Opener, kek *secrets.KEK, tgt Target) (Summary, error) {
	if kek == nil || tgt == nil {
		return Summary{}, errors.New("backup: import needs a master key and a target")
	}
	return read(ctx, src, o, kek, tgt, nil)
}

// ImportMetrics verifies the backup like Verify and feeds only its metrics
// records into tgt. It needs no master key: data keys are checked and wiped,
// never stored. A backup without metrics fails with ErrNoMetrics.
func ImportMetrics(ctx context.Context, src io.Reader, o Opener, tgt MetricsTarget) (Summary, error) {
	if tgt == nil {
		return Summary{}, errors.New("backup: metrics import needs a target")
	}
	return read(ctx, src, o, nil, nil, tgt)
}

func read(ctx context.Context, src io.Reader, o Opener, kek *secrets.KEK, tgt Target, mtgt MetricsTarget) (Summary, error) {
	plain, err := o.Open(src)
	if err != nil {
		return Summary{}, err
	}
	rd, err := NewReader(plain)
	if err != nil {
		return Summary{}, err
	}
	h := rd.Header()
	if mtgt != nil && !h.Scope.Metrics {
		return Summary{}, ErrNoMetrics
	}

	im := &importer{kek: kek, state: tgt, metrics: mtgt}
	defer im.wipe()
	for {
		if err := ctx.Err(); err != nil {
			return Summary{}, err
		}
		rec, err := rd.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return Summary{}, err
		}
		if err := im.record(ctx, rec); err != nil {
			return Summary{}, err
		}
	}
	if err := im.finish(ctx, h); err != nil {
		return Summary{}, err
	}
	return Summary{Header: h, Counts: rd.Counts(), PublishedStatusPages: im.publishedStatusPages}, nil
}

// importer checks the records of one backup and feeds them to its targets;
// both targets are optional.
type importer struct {
	kek     *secrets.KEK
	state   Target
	metrics MetricsTarget
	// keys are the plaintext data keys; they come before all other records.
	keys                 []SecretKey
	seenKeyIDs           map[string]struct{}
	keysDone             bool
	publishedStatusPages int64
}

func (im *importer) wipe() { Wipe(im.keys) }

func (im *importer) record(ctx context.Context, rec Record) error {
	if rec.Type == TypeSecretKey {
		return im.addKey(rec)
	}
	if err := im.flushKeys(ctx); err != nil {
		return err
	}
	v, err := decodeRecord(rec)
	if err != nil {
		return fmt.Errorf("backup: %s: %w", rec.Type, err)
	}
	if rec.Type == TypeStatusPage {
		if sp, ok := v.(StatusPage); ok && sp.Published {
			im.publishedStatusPages++
		}
	}
	switch {
	case IsMetricsType(rec.Type):
		if im.metrics != nil {
			err = im.metrics.Put(ctx, rec.Type, v)
		}
	case im.state != nil:
		err = im.state.Put(ctx, rec.Type, v)
	}
	if err != nil {
		return fmt.Errorf("backup: import %s: %w", rec.Type, err)
	}
	return nil
}

// addKey keeps the key before it is validated, so that wipe also clears an
// invalid one.
func (im *importer) addKey(rec Record) error {
	if len(im.keys) >= maxBackupSecretKeys {
		return ErrTooManySecretKeys
	}
	k, err := Decode[SecretKey](rec)
	if err != nil {
		return fmt.Errorf("backup: %s: %w", rec.Type, err)
	}
	im.keys = append(im.keys, k)
	if err := k.Validate(); err != nil {
		return err
	}
	if im.seenKeyIDs == nil {
		im.seenKeyIDs = make(map[string]struct{})
	}
	if _, dup := im.seenKeyIDs[k.KeyID]; dup {
		return fmt.Errorf("backup: duplicate secret_key %q", k.KeyID)
	}
	im.seenKeyIDs[k.KeyID] = struct{}{}
	return nil
}

// flushKeys stores the data keys once, wrapped with the master key.
func (im *importer) flushKeys(ctx context.Context) error {
	if im.keysDone {
		return nil
	}
	im.keysDone = true
	if im.state == nil {
		return nil
	}
	wrapped, err := WrapKeys(im.kek, im.keys)
	if err != nil {
		return err
	}
	return im.state.PutSecretKeys(ctx, wrapped)
}

func (im *importer) finish(ctx context.Context, h Header) error {
	// A backup without state records still carries its keys.
	if err := im.flushKeys(ctx); err != nil {
		return err
	}
	if im.state != nil {
		if err := im.state.Finish(ctx, h); err != nil {
			return fmt.Errorf("backup: finish import: %w", err)
		}
	}
	if im.metrics != nil {
		if err := im.metrics.Finish(ctx, h); err != nil {
			return fmt.Errorf("backup: finish metrics import: %w", err)
		}
	}
	return nil
}

// decodeRecord decodes rec into the value type of its record type.
func decodeRecord(rec Record) (any, error) {
	switch rec.Type {
	case TypePlan:
		return Decode[Plan](rec)
	case TypeTenant:
		return Decode[Tenant](rec)
	case TypeDeletedTenant:
		return Decode[DeletedTenant](rec)
	case TypeUser:
		return Decode[User](rec)
	case TypeNotificationChannel:
		return Decode[NotificationChannel](rec)
	case TypeMonitor:
		return Decode[Monitor](rec)
	case TypePushMonitor:
		return Decode[PushMonitor](rec)
	case TypeMonitorChannel:
		return Decode[MonitorChannel](rec)
	case TypeMaintenanceWindow:
		return Decode[MaintenanceWindow](rec)
	case TypeStatusPage:
		return Decode[StatusPage](rec)
	case TypeStatusPageSlugTombstone:
		return Decode[StatusPageSlugTombstone](rec)
	case TypeAPIToken:
		return Decode[APIToken](rec)
	case TypeIncident:
		return Decode[Incident](rec)
	case TypeStatusHistory:
		return Decode[StatusHistory](rec)
	case TypeAudit:
		return Decode[Audit](rec)
	case TypeSeries:
		return Decode[Series](rec)
	case TypeUptimeRollup:
		return Decode[UptimeRollup](rec)
	case TypeLatencyMinute:
		return Decode[LatencyMinute](rec)
	}
	return nil, fmt.Errorf("%w: %q", ErrUnknownType, rec.Type)
}
