// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package cluster

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hashicorp/raft"
	"google.golang.org/protobuf/proto"

	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/secrets"
	"github.com/joinsider/pulsequorum/internal/store"
	"github.com/joinsider/pulsequorum/internal/tenant"
)

// statusHistoryRetention is how long consensus status changes are kept,
// measured in command time (requirements 7.3).
const statusHistoryRetention = 30 * 24 * time.Hour

// dedupRetention is how long applied request IDs are remembered, measured in
// command time (issued_at_ms), so pruning is deterministic (ADR 0005 point 3).
const dedupRetention = 24 * time.Hour

// ErrFSMHalted is returned for every command after the FSM stopped because of
// an infrastructure error (ADR 0012 A7, FA-CLU-13).
var ErrFSMHalted = errors.New("state machine halted")

// StateStore is the storage the FSM materializes into.
type StateStore interface {
	store.State
	WriteSnapshot(ctx context.Context, w io.Writer) error
	RestoreSnapshot(ctx context.Context, r io.Reader) error
}

// ApplyResult is what FSM.Apply returns for a log entry.
type ApplyResult struct {
	Index uint64
	// Result is the command-specific result as JSON (e.g. a PutResult).
	Result json.RawMessage
	// Duplicate is true if the request ID had been applied before; Result and
	// Err are then those of the first application.
	Duplicate bool
	// Err is a *CommandError for deterministic rejections, or ErrFSMHalted.
	Err error
}

// FSM applies Raft log entries to state.db. Apply is deterministic: it reads
// neither the clock nor a random source; time and IDs come with the command.
type FSM struct {
	state   StateStore
	log     *slog.Logger
	onFatal func(error)
	// maxVersion is the highest Command.version this FSM applies; it is
	// CommandVersion unless a test overrides it (ADR 0018).
	maxVersion uint32

	applied  atomic.Uint64
	haltErr  atomic.Pointer[error]
	haltOnce sync.Once
	// changes signals (coalesced) that state.db changed; it is a notification
	// outside the replicated state and does not affect determinism.
	changes chan struct{}
	subMu   sync.Mutex
	subNext uint64
	subs    map[uint64]chan struct{}
	// observer receives the StateEvents of committed transactions (see OnStateChange).
	observer atomic.Pointer[func(StateEvent)]
	// checkpoint is the last fingerprint this FSM computed; it is not replicated (ADR 0025).
	checkpointMu sync.Mutex
	checkpoint   checkpointRecord
}

// checkpointRecord is the fingerprint of the state at the log index of a checkpoint.
type checkpointRecord struct {
	index       uint64
	fingerprint string
}

// LastCheckpoint returns the log index and the fingerprint of the last
// checkpoint this FSM applied since it started, or 0 and "" if none (ADR 0025).
func (f *FSM) LastCheckpoint() (index uint64, fingerprint string) {
	f.checkpointMu.Lock()
	defer f.checkpointMu.Unlock()
	return f.checkpoint.index, f.checkpoint.fingerprint
}

var _ raft.FSM = (*FSM)(nil)

// NewFSM creates the FSM. onFatal is called once when the FSM halts; the
// caller is expected to stop the node (FA-CLU-13).
func NewFSM(ctx context.Context, state StateStore, log *slog.Logger, onFatal func(error)) (*FSM, error) {
	idx, err := state.AppliedIndex(ctx)
	if err != nil {
		return nil, err
	}
	f := &FSM{state: state, log: log, onFatal: onFatal, maxVersion: CommandVersion, changes: make(chan struct{}, 1)}
	f.applied.Store(idx)
	return f, nil
}

// Changes returns a channel that receives a value after state.db changed. Several
// changes may be coalesced into one signal.
func (f *FSM) Changes() <-chan struct{} { return f.changes }

// SubscribeChanges returns a dedicated coalesced change channel and an
// unsubscribe function, so multiple consumers (scheduler, probe gateway) do
// not steal signals from each other.
func (f *FSM) SubscribeChanges() (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	f.subMu.Lock()
	if f.subs == nil {
		f.subs = make(map[uint64]chan struct{})
	}
	id := f.subNext
	f.subNext++
	f.subs[id] = ch
	f.subMu.Unlock()
	return ch, func() {
		f.subMu.Lock()
		delete(f.subs, id)
		f.subMu.Unlock()
	}
}

func (f *FSM) notify() {
	select {
	case f.changes <- struct{}{}:
	default:
	}
	f.subMu.Lock()
	for _, ch := range f.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	f.subMu.Unlock()
}

// AppliedIndex returns the last log index reflected in state.db.
func (f *FSM) AppliedIndex() uint64 { return f.applied.Load() }

// Healthy returns the halt reason, or nil while the FSM works.
func (f *FSM) Healthy() error {
	if p := f.haltErr.Load(); p != nil {
		return *p
	}
	return nil
}

func (f *FSM) halt(err error) {
	f.haltOnce.Do(func() {
		wrapped := fmt.Errorf("%w: %w", ErrFSMHalted, err)
		f.haltErr.Store(&wrapped)
		f.log.Error("state machine halted; this node must be stopped and investigated", "err", err)
		if f.onFatal != nil {
			f.onFatal(wrapped)
		}
	})
}

// Apply implements raft.FSM.
func (f *FSM) Apply(l *raft.Log) any {
	if err := f.Healthy(); err != nil {
		return ApplyResult{Index: l.Index, Err: err}
	}
	// Entries up to the stored applied index are already in state.db; Raft
	// replays them after a restart (ADR 0012 A2).
	if l.Index <= f.applied.Load() {
		return ApplyResult{Index: l.Index}
	}

	ctx := context.Background()
	var cmd pb.Command
	if err := proto.Unmarshal(l.Data, &cmd); err != nil {
		return f.reject(ctx, l.Index, nil, invalid("decode command: %v", err))
	}
	if cmd.GetVersion() > f.maxVersion {
		// Feature gates must prevent this; applying partially would diverge.
		f.halt(fmt.Errorf("command version %d at index %d is newer than supported version %d", cmd.GetVersion(), l.Index, f.maxVersion))
		return ApplyResult{Index: l.Index, Err: f.Healthy()}
	}

	var outcome CommandOutcome
	var checkpoint *checkpointRecord
	err := f.state.Update(ctx, func(tx store.StateTx) error {
		outcome = CommandOutcome{}
		checkpoint = nil
		out, err := ApplyCommand(ctx, tx, l.Index, &cmd)
		if err != nil {
			return err
		}
		outcome = out
		// A checkpoint takes the fingerprint after the last write of the command
		// (ADR 0025); it is kept only once the transaction has committed. The
		// fingerprint is Raft-only; the PostgreSQL coordinator does not use it.
		if !out.Result.Duplicate && cmd.GetCheckpoint() != nil {
			fp, err := tx.Fingerprint(ctx)
			if err != nil {
				return fmt.Errorf("fingerprint at index %d: %w", l.Index, err)
			}
			checkpoint = &checkpointRecord{index: l.Index, fingerprint: fp}
		}
		return nil
	})

	var cmdErr *CommandError
	switch {
	case err == nil:
	case errors.As(err, &cmdErr):
		// The payload transaction was rolled back; record the rejection.
		return f.reject(ctx, l.Index, &cmd, cmdErr)
	default:
		f.halt(fmt.Errorf("apply index %d: %w", l.Index, err))
		return ApplyResult{Index: l.Index, Err: f.Healthy()}
	}
	f.applied.Store(l.Index)
	if checkpoint != nil {
		f.checkpointMu.Lock()
		f.checkpoint = *checkpoint
		f.checkpointMu.Unlock()
	}
	if !outcome.Result.Duplicate {
		f.notify()
		f.emit(outcome.Events)
	}
	return outcome.Result
}

// reject stores a deterministic command error and advances the applied index.
func (f *FSM) reject(ctx context.Context, index uint64, cmd *pb.Command, cmdErr *CommandError) ApplyResult {
	err := f.state.Update(ctx, func(tx store.StateTx) error {
		return RecordRejection(ctx, tx, index, cmd, cmdErr)
	})
	if err != nil {
		f.halt(fmt.Errorf("record rejection at index %d: %w", index, err))
		return ApplyResult{Index: index, Err: f.Healthy()}
	}
	f.applied.Store(index)
	return ApplyResult{Index: index, Err: cmdErr}
}

// applyPayload executes one command. Deterministic rejections are returned as
// *CommandError; any other error is an infrastructure failure.
func applyPayload(ctx context.Context, tx store.StateTx, cmd *pb.Command) (json.RawMessage, error) {
	if err := checkAuditHints(ctx, tx, cmd); err != nil {
		return nil, err
	}
	// Each group handles its own command types and reports whether it did.
	// The groups are disjoint, so the order between them does not matter.
	if res, handled, err := applyTenantAndAuthPayload(ctx, tx, cmd); handled {
		return res, err
	}
	if res, handled, err := applyClusterPayload(ctx, tx, cmd); handled {
		return res, err
	}
	if res, handled, err := applyMonitoringPayload(ctx, tx, cmd); handled {
		return res, err
	}
	return nil, unhandledPayload(cmd)
}

// unhandledPayload is the answer for a command whose payload no dispatch group
// handles: a missing payload is invalid, any other payload is unsupported.
func unhandledPayload(cmd *pb.Command) error {
	if cmd.GetPayload() == nil {
		return invalid("command without payload")
	}
	return &CommandError{Code: CodeUnsupported, Message: fmt.Sprintf("payload %T is not supported yet", cmd.GetPayload())}
}

// applyClusterPayload dispatches the commands about nodes, probes, certificates,
// cluster CAs, backups and the audit or checkpoint housekeeping.
func applyClusterPayload(ctx context.Context, tx store.StateTx, cmd *pb.Command) (json.RawMessage, bool, error) {
	switch p := cmd.GetPayload().(type) {
	case *pb.Command_Checkpoint:
		res, err := applyCheckpoint(ctx, tx)
		return res, true, err
	case *pb.Command_PruneAudit:
		res, err := applyPruneAudit(ctx, tx, cmd, p.PruneAudit)
		return res, true, err
	case *pb.Command_Batch:
		res, err := applyBatch(ctx, tx, cmd, p.Batch)
		return res, true, err
	case *pb.Command_RegisterNode:
		res, err := applyRegisterNode(ctx, tx, cmd, p.RegisterNode)
		return res, true, err
	case *pb.Command_RegisterProbe:
		res, err := applyRegisterProbe(ctx, tx, cmd, p.RegisterProbe)
		return res, true, err
	case *pb.Command_RedeemJoinToken:
		res, err := applyRedeemJoinToken(ctx, tx, cmd, p.RedeemJoinToken)
		return res, true, err
	case *pb.Command_RevokeCertificate:
		res, err := applyRevokeCertificate(ctx, tx, cmd, p.RevokeCertificate)
		return res, true, err
	case *pb.Command_RevokeNode:
		res, err := applyRevokeNode(ctx, tx, cmd, p.RevokeNode)
		return res, true, err
	case *pb.Command_SetFeatureLevel:
		res, err := applySetFeatureLevel(ctx, tx, cmd, p.SetFeatureLevel)
		return res, true, err
	case *pb.Command_RecordIncarnation:
		res, err := applyRecordIncarnation(ctx, tx, cmd, p.RecordIncarnation)
		return res, true, err
	case *pb.Command_SetNodeHealth:
		res, err := applySetNodeHealth(ctx, tx, cmd, p.SetNodeHealth)
		return res, true, err
	case *pb.Command_SetNodeConnectivity:
		res, err := applySetNodeConnectivity(ctx, tx, cmd, p.SetNodeConnectivity)
		return res, true, err
	case *pb.Command_RecordBackup:
		res, err := applyRecordBackup(ctx, tx, cmd, p.RecordBackup)
		return res, true, err
	case *pb.Command_AddClusterCa:
		res, err := applyAddClusterCA(ctx, tx, cmd, p.AddClusterCa)
		return res, true, err
	case *pb.Command_ActivateClusterCa:
		res, err := applyActivateClusterCA(ctx, tx, cmd, p.ActivateClusterCa)
		return res, true, err
	case *pb.Command_RemoveClusterCa:
		res, err := applyRemoveClusterCA(ctx, tx, cmd, p.RemoveClusterCa)
		return res, true, err
	case *pb.Command_RecordIssuedCertificate:
		res, err := applyRecordIssuedCertificate(ctx, tx, cmd, p.RecordIssuedCertificate)
		return res, true, err
	case *pb.Command_RotateSecretKeys:
		res, err := applyRotateSecretKeys(ctx, tx, cmd, p.RotateSecretKeys)
		return res, true, err
	case *pb.Command_ReencryptSecrets:
		res, err := applyReencryptSecrets(ctx, tx, cmd, p.ReencryptSecrets)
		return res, true, err
	default:
		return nil, false, nil
	}
}

// applyMonitoringPayload dispatches the commands about entities, monitor state,
// alerts, push notifications and public status pages.
func applyMonitoringPayload(ctx context.Context, tx store.StateTx, cmd *pb.Command) (json.RawMessage, bool, error) {
	switch p := cmd.GetPayload().(type) {
	case *pb.Command_PutEntity:
		res, err := applyPut(ctx, tx, cmd, p.PutEntity)
		return res, true, err
	case *pb.Command_DeleteEntity:
		res, err := applyDelete(ctx, tx, cmd, p.DeleteEntity)
		return res, true, err
	case *pb.Command_SetMonitorState:
		res, err := applySetMonitorState(ctx, tx, cmd, p.SetMonitorState)
		return res, true, err
	case *pb.Command_EnqueueAlert:
		res, err := applyEnqueueAlert(ctx, tx, cmd, p.EnqueueAlert)
		return res, true, err
	case *pb.Command_AckAlertDelivery:
		res, err := applyAckAlertDelivery(ctx, tx, cmd, p.AckAlertDelivery)
		return res, true, err
	case *pb.Command_SetProbeAlert:
		res, err := applySetProbeAlert(ctx, tx, cmd, p.SetProbeAlert)
		return res, true, err
	case *pb.Command_ClearMonitorFlapping:
		res, err := applyClearMonitorFlapping(ctx, tx, cmd, p.ClearMonitorFlapping)
		return res, true, err
	case *pb.Command_ReportDegradedAlerts:
		res, err := applyReportDegradedAlerts(ctx, tx, cmd, p.ReportDegradedAlerts)
		return res, true, err
	case *pb.Command_ResolveUnconfirmedAlerts:
		res, err := applyResolveUnconfirmedAlerts(ctx, tx, cmd, p.ResolveUnconfirmedAlerts)
		return res, true, err
	case *pb.Command_RecordMonitorHistory:
		res, err := applyRecordMonitorHistory(ctx, tx, cmd, p.RecordMonitorHistory)
		return res, true, err
	case *pb.Command_SetSystemAlert:
		res, err := applySetSystemAlert(ctx, tx, cmd, p.SetSystemAlert)
		return res, true, err
	case *pb.Command_SetPushToken:
		res, err := applySetPushToken(ctx, tx, cmd, p.SetPushToken)
		return res, true, err
	case *pb.Command_RecordPushes:
		res, err := applyRecordPushes(ctx, tx, cmd, p.RecordPushes)
		return res, true, err
	case *pb.Command_PutStatusPage:
		res, err := applyPutStatusPage(ctx, tx, cmd, p.PutStatusPage)
		return res, true, err
	case *pb.Command_SetStatusPagePublished:
		res, err := applySetStatusPagePublished(ctx, tx, cmd, p.SetStatusPagePublished)
		return res, true, err
	case *pb.Command_DeleteStatusPage:
		res, err := applyDeleteStatusPage(ctx, tx, cmd, p.DeleteStatusPage)
		return res, true, err
	default:
		return nil, false, nil
	}
}

func applyTenantAndAuthPayload(ctx context.Context, tx store.StateTx, cmd *pb.Command) (json.RawMessage, bool, error) {
	switch p := cmd.GetPayload().(type) {
	case *pb.Command_CreateSession:
		res, err := applyCreateSession(ctx, tx, cmd, p.CreateSession)
		return res, true, err
	case *pb.Command_RotateSession:
		res, err := applyRotateSession(ctx, tx, cmd, p.RotateSession)
		return res, true, err
	case *pb.Command_RevokeSessions:
		res, err := applyRevokeSessions(ctx, tx, cmd, p.RevokeSessions)
		return res, true, err
	case *pb.Command_BindTenantOrg:
		res, err := applyBindTenantOrg(ctx, tx, cmd, p.BindTenantOrg)
		return res, true, err
	case *pb.Command_CreateTenant:
		res, err := applyCreateTenant(ctx, tx, cmd, p.CreateTenant)
		return res, true, err
	case *pb.Command_UpdateTenant:
		res, err := applyUpdateTenant(ctx, tx, cmd, p.UpdateTenant)
		return res, true, err
	case *pb.Command_SetTenantSuspended:
		res, err := applySetTenantSuspended(ctx, tx, cmd, p.SetTenantSuspended)
		return res, true, err
	case *pb.Command_DeleteTenant:
		res, err := applyDeleteTenant(ctx, tx, cmd, p.DeleteTenant)
		return res, true, err
	case *pb.Command_PutPlan:
		res, err := applyPutPlan(ctx, tx, cmd, p.PutPlan)
		return res, true, err
	case *pb.Command_DeletePlan:
		res, err := applyDeletePlan(ctx, tx, cmd, p.DeletePlan)
		return res, true, err
	case *pb.Command_CreateApiToken:
		res, err := applyCreateAPIToken(ctx, tx, cmd, p.CreateApiToken)
		return res, true, err
	case *pb.Command_RevokeApiToken:
		res, err := applyRevokeAPIToken(ctx, tx, cmd, p.RevokeApiToken)
		return res, true, err
	default:
		return nil, false, nil
	}
}

func applyPut(ctx context.Context, tx store.StateTx, cmd *pb.Command, put *pb.PutEntity) (json.RawMessage, error) {
	if put.GetId() == "" {
		return nil, invalid("put %s without ID", put.GetKind())
	}
	if err := checkEntityActor(ctx, tx, cmd, put.GetKind()); err != nil {
		return nil, err
	}
	issuedAt := cmd.GetIssuedAtMs()

	switch put.GetKind() {
	case pb.EntityKind_ENTITY_KIND_TENANT:
		return applyPutTenantEntity(ctx, tx, cmd, put, issuedAt)
	case pb.EntityKind_ENTITY_KIND_MONITOR:
		return applyPutMonitorEntity(ctx, tx, cmd, put, issuedAt)
	case pb.EntityKind_ENTITY_KIND_NOTIFICATION_CHANNEL:
		return applyPutChannelEntity(ctx, tx, cmd, put, issuedAt)
	case pb.EntityKind_ENTITY_KIND_MAINTENANCE_WINDOW:
		return applyPutMaintenanceEntity(ctx, tx, cmd, put, issuedAt)
	case pb.EntityKind_ENTITY_KIND_USER:
		return applyPutUser(ctx, tx, cmd, put)
	case pb.EntityKind_ENTITY_KIND_SIGNING_KEY:
		return applyPutSigningKey(ctx, tx, cmd, put)
	case pb.EntityKind_ENTITY_KIND_CLUSTER_CA:
		return applyPutClusterCA(ctx, tx, cmd, put)
	case pb.EntityKind_ENTITY_KIND_JOIN_TOKEN:
		return applyPutJoinToken(ctx, tx, cmd, put)
	case pb.EntityKind_ENTITY_KIND_SECRET_KEY:
		return applyPutSecretKeyEntity(ctx, tx, put, issuedAt)
	default:
		return nil, &CommandError{Code: CodeUnsupported, Message: fmt.Sprintf("put of %s is not supported yet", put.GetKind())}
	}
}

func applyPutTenantEntity(ctx context.Context, tx store.StateTx, cmd *pb.Command, put *pb.PutEntity, issuedAt int64) (json.RawMessage, error) {
	if put.GetId() == store.SystemTenantID && cmd.GetActor().GetKind() != pb.Actor_KIND_SYSTEM {
		return nil, invalid("the system tenant is reserved")
	}
	var doc TenantDocument
	if err := json.Unmarshal(put.GetDocumentJson(), &doc); err != nil {
		return nil, invalid("tenant document: %v", err)
	}
	if put.GetId() == store.SystemTenantID && doc.ZitadelOrgID != "" {
		return nil, invalid("the system tenant cannot be bound to an organization")
	}
	if err := checkPutTenant(ctx, tx, cmd, put.GetId(), doc); err != nil {
		return nil, err
	}
	err := tx.PutTenant(ctx, store.Tenant{
		ID: put.GetId(), Name: doc.Name, Plan: doc.Plan, ZitadelOrgID: doc.ZitadelOrgID,
		Limits: doc.Limits, Suspended: doc.Suspended, Source: tenant.SourceBootstrap,
		CreatedMs: issuedAt, UpdatedMs: issuedAt,
	})
	if err != nil {
		return nil, storeError(err)
	}
	return json.Marshal(PutResult{ID: put.GetId()})
}

func applyPutMonitorEntity(ctx context.Context, tx store.StateTx, cmd *pb.Command, put *pb.PutEntity, issuedAt int64) (json.RawMessage, error) {
	if cmd.GetTenantId() == store.SystemTenantID {
		return nil, invalid("the system tenant has no monitors")
	}
	if cmd.GetTenantId() == "" {
		return nil, invalid("monitor command without tenant")
	}
	var doc MonitorDocument
	if err := json.Unmarshal(put.GetDocumentJson(), &doc); err != nil {
		return nil, invalid("monitor document: %v", err)
	}
	if err := checkMonitorSecrets(doc.Secrets); err != nil {
		return nil, err
	}
	create := put.GetExpectedRevision() == 0
	target := limitTarget{kind: pb.EntityKind_ENTITY_KIND_MONITOR, create: create, interval: doc.IntervalSeconds}
	if !create {
		if old, err := tx.GetMonitor(ctx, cmd.GetTenantId(), put.GetId()); err == nil {
			target.oldInterval = old.IntervalSeconds
		} else if !errors.Is(err, store.ErrNotFound) {
			return nil, storeError(err)
		}
	}
	if err := checkTenantLimits(ctx, tx, cmd.GetTenantId(), target); err != nil {
		return nil, err
	}
	err := tx.PutMonitor(ctx, store.Monitor{
		TenantID:              cmd.GetTenantId(),
		ID:                    put.GetId(),
		Name:                  doc.Name,
		Description:           doc.Description,
		Type:                  doc.Type,
		Config:                doc.Config,
		IntervalSeconds:       doc.IntervalSeconds,
		TimeoutSeconds:        doc.TimeoutSeconds,
		Retries:               doc.Retries,
		RecoveryThreshold:     doc.RecoveryThreshold,
		ResendIntervalMinutes: doc.ResendIntervalMinutes,
		Assignment:            doc.Assignment,
		ConsensusPolicy:       doc.ConsensusPolicy,
		Tags:                  doc.Tags,
		ChannelIDs:            doc.NotificationChannelIDs,
		Secrets:               doc.Secrets,
		Paused:                doc.Paused,
		CreatedMs:             issuedAt,
		UpdatedMs:             issuedAt,
	}, put.GetExpectedRevision())
	if err != nil {
		return nil, storeError(err)
	}
	if err := syncPausedState(ctx, tx, cmd.GetTenantId(), put.GetId(), doc.Paused, create, issuedAt); err != nil {
		return nil, err
	}
	return json.Marshal(PutResult{ID: put.GetId(), Revision: put.GetExpectedRevision() + 1})
}

func applyPutChannelEntity(ctx context.Context, tx store.StateTx, cmd *pb.Command, put *pb.PutEntity, issuedAt int64) (json.RawMessage, error) {
	var doc ChannelDocument
	if err := json.Unmarshal(put.GetDocumentJson(), &doc); err != nil {
		return nil, invalid("channel document: %v", err)
	}
	level, err := currentCommandLevel(ctx, tx)
	if err != nil {
		return nil, err
	}
	ch, err := channelFromDocument(cmd.GetTenantId(), put.GetId(), doc, issuedAt, level)
	if err != nil {
		return nil, err
	}
	target := limitTarget{kind: pb.EntityKind_ENTITY_KIND_NOTIFICATION_CHANNEL, create: put.GetExpectedRevision() == 0}
	if err := checkTenantLimits(ctx, tx, cmd.GetTenantId(), target); err != nil {
		return nil, err
	}
	if err := tx.PutChannel(ctx, ch, put.GetExpectedRevision()); err != nil {
		return nil, storeError(err)
	}
	return json.Marshal(PutResult{ID: put.GetId(), Revision: put.GetExpectedRevision() + 1})
}

func applyPutMaintenanceEntity(ctx context.Context, tx store.StateTx, cmd *pb.Command, put *pb.PutEntity, issuedAt int64) (json.RawMessage, error) {
	var doc MaintenanceDocument
	if err := json.Unmarshal(put.GetDocumentJson(), &doc); err != nil {
		return nil, invalid("maintenance document: %v", err)
	}
	w, err := maintenanceFromDocument(cmd.GetTenantId(), put.GetId(), doc, issuedAt)
	if err != nil {
		return nil, err
	}
	if put.GetExpectedRevision() == 0 {
		level, err := currentCommandLevel(ctx, tx)
		if err != nil {
			return nil, err
		}
		if level >= HardeningCommandLevel {
			n, err := tx.CountTenantMaintenanceWindows(ctx, cmd.GetTenantId())
			if err != nil {
				return nil, storeError(err)
			}
			if n >= MaxMaintenanceWindowsPerTenant {
				return nil, &CommandError{
					Code:    CodeLimitExceeded,
					Message: fmt.Sprintf("maintenance window limit reached: at most %d windows per tenant", MaxMaintenanceWindowsPerTenant),
				}
			}
		}
	}
	if err := tx.PutMaintenanceWindow(ctx, w, put.GetExpectedRevision()); err != nil {
		return nil, storeError(err)
	}
	return json.Marshal(PutResult{ID: put.GetId(), Revision: put.GetExpectedRevision() + 1})
}

func applyPutSecretKeyEntity(ctx context.Context, tx store.StateTx, put *pb.PutEntity, issuedAt int64) (json.RawMessage, error) {
	var doc SecretKeyDocument
	if err := json.Unmarshal(put.GetDocumentJson(), &doc); err != nil {
		return nil, invalid("secret key document: %v", err)
	}
	if len(doc.WrappedDEK) == 0 || doc.KEKFingerprint == "" {
		return nil, invalid("secret key without wrapped key or master key fingerprint")
	}
	if err := checkMasterKey(ctx, tx, doc.KEKFingerprint); err != nil {
		return nil, err
	}
	err := tx.PutSecretKey(ctx, store.SecretKey{
		KeyID: put.GetId(), WrappedDEK: doc.WrappedDEK, KEKFingerprint: doc.KEKFingerprint,
		CreatedMs: issuedAt, RetiredMs: doc.RetiredMs,
	})
	if err != nil {
		return nil, storeError(err)
	}
	return json.Marshal(PutResult{ID: put.GetId()})
}

func applyDelete(ctx context.Context, tx store.StateTx, cmd *pb.Command, del *pb.DeleteEntity) (json.RawMessage, error) {
	if err := checkEntityActor(ctx, tx, cmd, del.GetKind()); err != nil {
		return nil, err
	}
	switch del.GetKind() {
	case pb.EntityKind_ENTITY_KIND_MONITOR:
		if err := tx.DeleteMonitor(ctx, cmd.GetTenantId(), del.GetId()); err != nil {
			return nil, storeError(err)
		}
		return json.Marshal(PutResult{ID: del.GetId()})
	case pb.EntityKind_ENTITY_KIND_USER:
		return applyDeleteUser(ctx, tx, cmd, del.GetId(), del.GetExpectedRevision())
	case pb.EntityKind_ENTITY_KIND_JOIN_TOKEN:
		return applyDeleteJoinToken(ctx, tx, cmd.GetTenantId(), del.GetId())
	case pb.EntityKind_ENTITY_KIND_NOTIFICATION_CHANNEL:
		if err := tx.DeleteChannel(ctx, cmd.GetTenantId(), del.GetId()); err != nil {
			return nil, storeError(err)
		}
		return json.Marshal(PutResult{ID: del.GetId()})
	case pb.EntityKind_ENTITY_KIND_MAINTENANCE_WINDOW:
		if err := tx.DeleteMaintenanceWindow(ctx, cmd.GetTenantId(), del.GetId()); err != nil {
			return nil, storeError(err)
		}
		return json.Marshal(PutResult{ID: del.GetId()})
	default:
		return nil, &CommandError{Code: CodeUnsupported, Message: fmt.Sprintf("delete of %s is not supported yet", del.GetKind())}
	}
}

// syncPausedState keeps the monitor state in line with the paused flag: a new
// monitor starts PENDING (or PAUSED), pausing ends an open incident, and
// resuming starts a new PENDING phase.
func syncPausedState(ctx context.Context, tx store.StateTx, tenantID, monitorID string, paused, create bool, nowMs int64) error {
	next := store.MonitorState{Status: store.StatusPending, Confirmed: true, SinceMs: nowMs}
	if paused {
		next.Status = store.StatusPaused
	}
	resolved := false
	if !create {
		cur, err := tx.GetMonitorState(ctx, tenantID, monitorID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if err == nil && paused == (cur.Status == store.StatusPaused) {
			return nil
		}
		if err == nil && cur.Status == store.StatusDown {
			if err := tx.ResolveIncident(ctx, tenantID, monitorID, nowMs); err != nil {
				return err
			}
			resolved = true
		}
	}
	if err := tx.PutMonitorState(ctx, tenantID, monitorID, next); err != nil {
		return err
	}
	recordStateEvent(ctx, StateEvent{TenantID: tenantID, MonitorID: monitorID, Status: next.Status,
		Confirmed: next.Confirmed, SinceMs: next.SinceMs, IncidentResolved: resolved})
	return tx.PruneStatusHistory(ctx, tenantID, monitorID, nowMs-statusHistoryRetention.Milliseconds())
}

// applySetMonitorState records a status change decided by the leader and
// opens or resolves the incident with it (FA-CON-06, FA-INC-01).
func applySetMonitorState(ctx context.Context, tx store.StateTx, cmd *pb.Command, set *pb.SetMonitorState) (json.RawMessage, error) {
	tenantID, monitorID := cmd.GetTenantId(), set.GetMonitorId()
	to := store.MonitorStatus(set.GetStatus())
	if err := validateMonitorStateChange(tenantID, monitorID, to, set); err != nil {
		return nil, err
	}

	cur, err := tx.GetMonitorState(ctx, tenantID, monitorID)
	if err != nil {
		return nil, storeError(err)
	}
	if err := checkMonitorStateTransition(cur, to, set, monitorID); err != nil {
		return nil, err
	}
	// The history must stay ordered; a change never predates the current state.
	since := max(set.GetSinceMs(), cur.SinceMs)

	if cur.Status == store.StatusDown {
		if err := tx.ResolveIncident(ctx, tenantID, monitorID, since); err != nil {
			return nil, storeError(err)
		}
		level, err := currentCommandLevel(ctx, tx)
		if err != nil {
			return nil, err
		}
		if level >= HardeningCommandLevel {
			if err := tx.TrimMonitorIncidents(ctx, tenantID, monitorID, MaxResolvedIncidentsPerMonitor); err != nil {
				return nil, storeError(err)
			}
		}
	}
	if to == store.StatusDown {
		if err := openMonitorIncident(ctx, tx, tenantID, monitorID, set, since); err != nil {
			return nil, storeError(err)
		}
	}
	if err := tx.PutMonitorState(ctx, tenantID, monitorID, store.MonitorState{Status: to, Confirmed: set.GetConfirmed(), SinceMs: since}); err != nil {
		return nil, storeError(err)
	}
	if err := finishMonitorStateChange(ctx, tx, cmd, set, cur, to, since); err != nil {
		return nil, err
	}
	return json.Marshal(StateResult{Status: to})
}

// validateMonitorStateChange rejects a change that is malformed on its own,
// before the monitor state is read.
func validateMonitorStateChange(tenantID, monitorID string, to store.MonitorStatus, set *pb.SetMonitorState) error {
	switch {
	case tenantID == "" || monitorID == "":
		return invalid("monitor state without tenant or monitor")
	case !to.Valid() || to == store.StatusPaused:
		return invalid("monitor state %q cannot be set", to)
	case to == store.StatusDown && set.GetIncident().GetIncidentId() == "":
		return invalid("change to DOWN without incident")
	}
	return nil
}

// checkMonitorStateTransition rejects a change against the current state of the
// monitor: a paused monitor, a stale expectation or a change to the same state.
func checkMonitorStateTransition(cur store.MonitorState, to store.MonitorStatus, set *pb.SetMonitorState, monitorID string) error {
	if cur.Status == store.StatusPaused {
		return &CommandError{Code: CodeConflict, Message: fmt.Sprintf("monitor %s is paused", monitorID)}
	}
	if cur.Status != store.MonitorStatus(set.GetExpectedStatus()) {
		return &CommandError{Code: CodeConflict, Message: fmt.Sprintf("monitor %s is %s, not %s", monitorID, cur.Status, set.GetExpectedStatus())}
	}
	if cur.Status == to {
		return invalid("monitor %s is already %s", monitorID, to)
	}
	return nil
}

// openMonitorIncident opens the incident that a change to DOWN starts.
func openMonitorIncident(ctx context.Context, tx store.StateTx, tenantID, monitorID string, set *pb.SetMonitorState, since int64) error {
	inc := set.GetIncident()
	return tx.OpenIncident(ctx, store.Incident{
		TenantID:      tenantID,
		ID:            inc.GetIncidentId(),
		MonitorID:     monitorID,
		StartedMs:     since,
		Cause:         inc.GetCause(),
		ErrorClass:    ErrorClassFromProto(inc.GetErrorClass()),
		AffectedNodes: inc.GetAffectedNodeIds(),
		Confirmed:     set.GetConfirmed(),
	})
}

// finishMonitorStateChange records the state event, prunes the status history,
// and notifies the subscribers unless flapping suppresses the change. The
// returned errors are already converted to command errors where they are
// deterministic.
func finishMonitorStateChange(ctx context.Context, tx store.StateTx, cmd *pb.Command, set *pb.SetMonitorState, cur store.MonitorState, to store.MonitorStatus, since int64) error {
	tenantID, monitorID := cmd.GetTenantId(), set.GetMonitorId()
	ev := StateEvent{TenantID: tenantID, MonitorID: monitorID, Status: to, Confirmed: set.GetConfirmed(),
		SinceMs: since, IncidentResolved: cur.Status == store.StatusDown}
	if to == store.StatusDown {
		ev.IncidentOpened = set.GetIncident().GetIncidentId()
	}
	recordStateEvent(ctx, ev)
	if err := tx.PruneStatusHistory(ctx, tenantID, monitorID, cmd.GetIssuedAtMs()-statusHistoryRetention.Milliseconds()); err != nil {
		return err
	}
	// Flapping decides whether the change notifies at all (ADR 0023, 4); the
	// status itself is written in any case.
	suppressed, err := handleFlapping(ctx, tx, cmd, set, cur, to, since)
	if err != nil {
		return storeError(err)
	}
	if suppressed {
		return nil
	}
	if err := notifyStateChange(ctx, tx, cmd, set, cur.Status, to, since); err != nil {
		return storeError(err)
	}
	return nil
}

// StateResult is the result of a SetMonitorState command.
type StateResult struct {
	Status store.MonitorStatus `json:"status"`
}

// storeError turns deterministic store errors into command errors and passes
// everything else through as an infrastructure failure.
func storeError(err error) error {
	switch {
	case errors.Is(err, store.ErrConflict):
		return &CommandError{Code: CodeConflict, Message: err.Error()}
	case errors.Is(err, store.ErrNotFound):
		return &CommandError{Code: CodeNotFound, Message: err.Error()}
	}
	return err
}

// Snapshot implements raft.FSM. The copy is taken in Persist, concurrently with
// further Apply calls; that "fuzzy" snapshot is safe because the applied index
// is part of the copy (ADR 0012 A1).
func (f *FSM) Snapshot() (raft.FSMSnapshot, error) {
	return &fsmSnapshot{state: f.state}, nil
}

// Restore implements raft.FSM: it replaces state.db with the snapshot.
func (f *FSM) Restore(rc io.ReadCloser) error {
	defer func() { _ = rc.Close() }()
	ctx := context.Background()
	if err := f.state.RestoreSnapshot(ctx, rc); err != nil {
		// An invalid snapshot leaves the old state untouched, but the node no
		// longer matches the cluster; stop instead of serving wrong data.
		f.halt(fmt.Errorf("restore snapshot: %w", err))
		return err
	}
	idx, err := f.state.AppliedIndex(ctx)
	if err != nil {
		f.halt(fmt.Errorf("read applied index after restore: %w", err))
		return err
	}
	f.applied.Store(idx)
	f.notify()
	f.log.Info("restored state from snapshot", "applied_index", idx)
	return nil
}

type fsmSnapshot struct {
	state StateStore
}

func (s *fsmSnapshot) Persist(sink raft.SnapshotSink) error {
	if err := s.state.WriteSnapshot(context.Background(), sink); err != nil {
		_ = sink.Cancel()
		return fmt.Errorf("persist snapshot: %w", err)
	}
	return sink.Close()
}

func (s *fsmSnapshot) Release() {
	// Nothing to release: Persist streams directly from SQLite and closes on return.
}

// checkMonitorSecrets rejects secrets whose pointer is not a JSON pointer into
// Config or whose value is not a ciphertext (ADR 0015). Keys are visited in
// sorted order so that the error is deterministic.
func checkMonitorSecrets(fields map[string]string) error {
	pointers := make([]string, 0, len(fields))
	for p := range fields {
		pointers = append(pointers, p)
	}
	sort.Strings(pointers)
	for _, p := range pointers {
		if !strings.HasPrefix(p, "/") {
			return invalid("monitor secret pointer %q is invalid", p)
		}
		if !secrets.IsEncrypted(fields[p]) {
			return invalid("monitor secret %s is not encrypted", p)
		}
	}
	return nil
}
