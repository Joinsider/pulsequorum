// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

// Package aggregator derives the consensus status of the monitors from the
// heartbeats of all responsible nodes and records status changes and incidents
// via Raft (FA-CON-01/02/03/05/06, FA-INC-01, ADR 0021).
//
// Every voter runs an Aggregator, but only the leader evaluates: it evaluates
// each check round (slot) of a monitor exactly once, when all responsible nodes
// reported or at the deadline. A new leader waits for a grace period, then
// rebuilds the streaks from the stored heartbeats.
package aggregator

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/joinsider/pulsequorum/internal/checker"
	"github.com/joinsider/pulsequorum/internal/cluster"
	pb "github.com/joinsider/pulsequorum/internal/pb/pulsequorum/v1"
	"github.com/joinsider/pulsequorum/internal/scheduler"
	"github.com/joinsider/pulsequorum/internal/store"
)

const (
	observeQueueSize             = 1024
	observeDrainMax              = 64
	maxDroppedMonitors           = 10_000
	maxProposalsPerTenantPerStep = 20
	maxProposalsPerStep          = 200
	applyTimeout                 = 5 * time.Second
	tickInterval                 = time.Second
	registryTTL                  = time.Second
	defaultLeaderGrace           = 10 * time.Second // as the health grace (ADR 0017)
	defaultReportDelay           = 5 * time.Second  // FA-CON-05 deadline
)

// Applier proposes Raft commands.
type Applier interface {
	Apply(ctx context.Context, cmd *pb.Command) (cluster.ApplyResult, error)
}

// Options configure an Aggregator.
type Options struct {
	State   store.State
	Metrics store.Metrics
	Cluster Applier
	// NodeID is this node. It is the only responsible node while the registry
	// is empty (single voter before registration).
	NodeID string
	// IsLeader reports whether this node leads. Only the leader proposes
	// status changes. Nil means never.
	IsLeader func() bool
	// Registry returns the node registry (ADR 0017). Nil means empty.
	Registry func(ctx context.Context) ([]store.Node, error)
	// Assigner decides the responsible nodes of a monitor (ADR 0017).
	Assigner scheduler.Assigner
	// Exclude removes a node from the responsible nodes, e.g. a node that
	// reports itself unhealthy (FA-CON-04, AP-3.2). Nil means none.
	Exclude func(nodeID string) bool
	// Maintenance reports whether m is in a maintenance window at the start of
	// a round. Such rounds are not evaluated (FA-MNT-02). Nil means none.
	Maintenance func(m store.Monitor, at time.Time) bool
	// Now is the clock for all decisions (ADR 0020). Nil means time.Now.
	Now func() time.Time
	// LeaderGrace is how long a new leader waits before it evaluates, so that
	// anti-entropy can deliver the heartbeats of the previous leader.
	// Zero means 10 s.
	LeaderGrace time.Duration
	// ReportDelay is added to the timeout for the deadline of a round. Zero
	// means 5 s (FA-CON-05).
	ReportDelay time.Duration
	// Unit is the length of one interval second; tests shrink it. Zero means
	// one second, the same as the scheduler.
	Unit   time.Duration
	Logger *slog.Logger
}

// monitorKey identifies a monitor. Monitor IDs are only unique per tenant.
type monitorKey struct {
	tenantID, monitorID string
}

type pendingProposal struct {
	key  monitorKey
	rev  uint64
	k    int64
	from store.MonitorStatus
	to   store.MonitorStatus
	cmd  *pb.Command
	reps int
}

// Aggregator evaluates the rounds of all monitors while it is the leader.
type Aggregator struct {
	opts     Options
	observed chan []store.Heartbeat

	dropMu          sync.Mutex
	droppedMonitors map[monitorKey]bool
	dropAllFlag     bool

	mu          sync.Mutex
	watches     map[monitorKey]*watch
	leaderSince time.Time // zero while not leader
	registry    []store.Node
	registryAt  time.Time
	// deviations, deviationSeen, and deviationTenantCounts hold the slots counted for Deviation (ADR 0022).
	deviations            []deviationEvent
	deviationSeen         map[deviationKey]int64
	deviationTenantCounts map[string]int
	lastDeviationPruneMs  int64
	// handover holds, per monitor, the end of the window the gap job
	// re-evaluated (ADR 0033). The next rebuild of that monitor replays from
	// there. The gap job clears them when its leadership starts.
	handover map[monitorKey]int64
}

// New creates an Aggregator; call Run to start it.
func New(opts Options) *Aggregator {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.LeaderGrace <= 0 {
		opts.LeaderGrace = defaultLeaderGrace
	}
	if opts.ReportDelay <= 0 {
		opts.ReportDelay = defaultReportDelay
	}
	if opts.Unit <= 0 {
		opts.Unit = time.Second
	}
	return &Aggregator{opts: opts, observed: make(chan []store.Heartbeat, observeQueueSize),
		droppedMonitors: map[monitorKey]bool{},
		watches:         map[monitorKey]*watch{}, deviationSeen: map[deviationKey]int64{},
		deviationTenantCounts: map[string]int{},
		handover:              map[monitorKey]int64{}}
}

// HandOver records toMs as the end of the window the gap job re-evaluated
// for a monitor (ADR 0033). The next rebuild of that monitor replays the
// slots from toMs on, even if they lie before the usual lookback, so that no
// slot between the gap job and the live evaluation stays unevaluated. It is
// used once. A loss of leadership keeps it, because the gap job of the next
// leadership may record it before this aggregator noticed the loss; the gap
// job drops stale points with ClearHandOvers when its leadership starts.
func (a *Aggregator) HandOver(tenantID, monitorID string, toMs int64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.handover[monitorKey{tenantID, monitorID}] = toMs
}

// ClearHandOvers drops all recorded handover points (a new gap job run starts).
func (a *Aggregator) ClearHandOvers() {
	a.mu.Lock()
	defer a.mu.Unlock()
	clear(a.handover)
}

// Observe passes heartbeats that were stored (local, replicated or by
// anti-entropy). It never blocks: a batch that does not fit into the queue is
// dropped, and the round deadline covers it.
func (a *Aggregator) Observe(hbs []store.Heartbeat) {
	if len(hbs) == 0 {
		return
	}
	batch := slices.Clone(hbs)
	select {
	case a.observed <- batch:
	default:
		a.dropMu.Lock()
		if !a.dropAllFlag {
			for _, hb := range batch {
				if len(a.droppedMonitors) >= maxDroppedMonitors {
					a.dropAllFlag = true
					clear(a.droppedMonitors)
					break
				}
				a.droppedMonitors[monitorKey{hb.TenantID, hb.MonitorID}] = true
			}
		}
		a.dropMu.Unlock()
		a.opts.Logger.Debug("heartbeats not queued for evaluation, marking monitors for rebuild", "count", len(batch))
	}
}

// Sync sets the monitors of all tenants. Monitors that no longer exist are
// forgotten; a changed revision or interval restarts the evaluation of the
// monitor from its stored state. The reconciler calls it.
func (a *Aggregator) Sync(monitors []store.Monitor) {
	a.mu.Lock()
	defer a.mu.Unlock()
	keep := make(map[monitorKey]bool, len(monitors))
	for _, m := range monitors {
		key := monitorKey{m.TenantID, m.ID}
		keep[key] = true
		w := a.watches[key]
		if w == nil {
			w = &watch{}
			a.watches[key] = w
		}
		w.configure(m, a.opts.Unit, a.opts.ReportDelay)
	}
	for key := range a.watches {
		if !keep[key] {
			delete(a.watches, key)
		}
	}
}

// Run evaluates until ctx ends. It handles observed heartbeats as they come,
// and checks the deadlines every tick.
func (a *Aggregator) Run(ctx context.Context) {
	ticker := time.NewTicker(tickInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case batch := <-a.observed:
			a.absorb(batch)
		drain:
			for range observeDrainMax {
				select {
				case next := <-a.observed:
					a.absorb(next)
				default:
					break drain
				}
			}
			a.step(ctx)
		case <-ticker.C:
			a.step(ctx)
		}
	}
}

// absorb buffers heartbeats of monitors known to this aggregator. A heartbeat
// of an unknown tenant and monitor pair is ignored (tenant boundary). On a
// node that is not evaluating, nothing is buffered: the rebuild reads the store.
func (a *Aggregator) absorb(hbs []store.Heartbeat) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, hb := range hbs {
		w := a.watches[monitorKey{hb.TenantID, hb.MonitorID}]
		if w == nil || !w.ready {
			continue
		}
		w.add(hb)
	}
}

type propOutcome struct {
	prop pendingProposal
	err  error
}

// step tracks leadership, evaluates watches fairly across tenants, and runs
// Raft proposals outside a.mu so slow consensus calls never block Observe/Sync.
func (a *Aggregator) step(ctx context.Context) {
	now := a.opts.Now()
	nowMs := now.UnixMilli()
	dropAll, dropped := a.takeDropped()

	a.mu.Lock()
	if !a.prepareLeaderLocked(now, dropAll, dropped) {
		a.mu.Unlock()
		return
	}
	registry, err := a.loadRegistry(ctx, now)
	if err != nil {
		a.mu.Unlock()
		a.opts.Logger.Error("reading the node registry failed, evaluation waits", "err", err)
		return
	}
	if nowMs-a.lastDeviationPruneMs >= time.Second.Milliseconds() {
		a.pruneDeviation(nowMs - deviationWindow.Milliseconds())
		a.lastDeviationPruneMs = nowMs
	}
	proposals := a.collectProposalsLocked(ctx, nowMs, registry)
	a.mu.Unlock()

	if len(proposals) == 0 {
		return
	}
	outcomes := a.applyProposals(ctx, proposals)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.applyOutcomesLocked(ctx, outcomes)
}

func (a *Aggregator) takeDropped() (bool, map[monitorKey]bool) {
	a.dropMu.Lock()
	defer a.dropMu.Unlock()
	dropAll := a.dropAllFlag
	dropped := a.droppedMonitors
	if dropAll || len(dropped) > 0 {
		a.dropAllFlag = false
		a.droppedMonitors = map[monitorKey]bool{}
	}
	return dropAll, dropped
}

func (a *Aggregator) prepareLeaderLocked(now time.Time, dropAll bool, dropped map[monitorKey]bool) bool {
	if a.opts.IsLeader == nil || !a.opts.IsLeader() {
		if !a.leaderSince.IsZero() {
			a.leaderSince = time.Time{}
			a.dropAll()
			a.opts.Logger.Info("no longer leader, monitor evaluation stopped")
		}
		return false
	}
	if a.leaderSince.IsZero() {
		a.leaderSince = now
		a.opts.Logger.Info("leader, monitor evaluation starts after the grace period", "grace", a.opts.LeaderGrace)
	}
	if now.Sub(a.leaderSince) < a.opts.LeaderGrace {
		return false
	}
	if dropAll {
		a.dropAll()
		return true
	}
	for key := range dropped {
		if w := a.watches[key]; w != nil {
			w.drop()
		}
	}
	return true
}

type proposalCollector struct {
	nowMs     int64
	registry  []store.Node
	byTenant  map[string][]monitorKey
	tenantIDs []string
	perTenant map[string]int
	proposals []pendingProposal
}

func (a *Aggregator) collectProposalsLocked(ctx context.Context, nowMs int64, registry []store.Node) []pendingProposal {
	byTenant, tenantIDs := a.watchesByTenantLocked()
	pc := &proposalCollector{
		nowMs:     nowMs,
		registry:  registry,
		byTenant:  byTenant,
		tenantIDs: tenantIDs,
		perTenant: make(map[string]int, len(tenantIDs)),
	}
	for idx := 0; ctx.Err() == nil; idx++ {
		if !a.collectRoundLocked(ctx, pc, idx) {
			break
		}
	}
	return pc.proposals
}

func (a *Aggregator) watchesByTenantLocked() (map[string][]monitorKey, []string) {
	byTenant := make(map[string][]monitorKey)
	for key := range a.watches {
		byTenant[key.tenantID] = append(byTenant[key.tenantID], key)
	}
	tenantIDs := make([]string, 0, len(byTenant))
	for tid, keys := range byTenant {
		tenantIDs = append(tenantIDs, tid)
		slices.SortFunc(keys, func(x, y monitorKey) int {
			if x.monitorID < y.monitorID {
				return -1
			}
			if x.monitorID > y.monitorID {
				return 1
			}
			return 0
		})
	}
	sort.Strings(tenantIDs)
	return byTenant, tenantIDs
}

func (a *Aggregator) collectRoundLocked(ctx context.Context, pc *proposalCollector, idx int) bool {
	progressed := false
	for _, tid := range pc.tenantIDs {
		if ctx.Err() != nil {
			break
		}
		keys := pc.byTenant[tid]
		if idx >= len(keys) {
			continue
		}
		progressed = true
		if len(pc.proposals) >= maxProposalsPerStep || pc.perTenant[tid] >= maxProposalsPerTenantPerStep {
			continue
		}
		w := a.watches[keys[idx]]
		if w == nil {
			continue
		}
		if prop := a.processLocked(ctx, keys[idx], w, pc.nowMs, pc.registry); prop != nil {
			pc.proposals = append(pc.proposals, *prop)
			pc.perTenant[tid]++
		}
	}
	return progressed
}

func (a *Aggregator) applyProposals(ctx context.Context, proposals []pendingProposal) []propOutcome {
	outcomes := make([]propOutcome, 0, len(proposals))
	for _, prop := range proposals {
		if ctx.Err() != nil {
			break
		}
		applyCtx, cancel := context.WithTimeout(ctx, applyTimeout)
		_, err := a.opts.Cluster.Apply(applyCtx, prop.cmd)
		cancel()
		outcomes = append(outcomes, propOutcome{prop: prop, err: err})
	}
	return outcomes
}

func (a *Aggregator) applyOutcomesLocked(ctx context.Context, outcomes []propOutcome) {
	for _, out := range outcomes {
		if !a.applyOneOutcomeLocked(ctx, out) {
			return
		}
	}
}

func (a *Aggregator) applyOneOutcomeLocked(ctx context.Context, out propOutcome) bool {
	prop := out.prop
	w := a.watches[prop.key]
	if w == nil || !w.ready || w.m.Revision != prop.rev || w.next != prop.k {
		return true
	}
	log := a.opts.Logger.With("tenant", prop.key.tenantID, "monitor", prop.key.monitorID, "from", prop.from, "to", prop.to, "round", prop.k)
	switch {
	case out.err == nil:
		w.t.status = prop.to
		w.next = prop.k + 1
		w.prune()
		log.Info("monitor status changed", "reports", prop.reps)
	case errors.Is(out.err, cluster.ErrEncodeCommand):
		log.Error("encoding status change failed; skipping round", "err", out.err)
		w.next = prop.k + 1
		w.prune()
	case errors.Is(out.err, store.ErrConflict), errors.Is(out.err, store.ErrNotFound), errors.Is(out.err, cluster.ErrNotApplied):
		log.Debug("status change superseded", "err", out.err)
		w.drop()
	case ctx.Err() != nil:
		return false
	default:
		log.Warn("recording status change failed; the next round retries", "err", out.err)
		w.next = prop.k + 1
		w.prune()
	}
	return true
}

// dropAll forgets the evaluation state of all monitors (leadership lost).
func (a *Aggregator) dropAll() {
	for _, w := range a.watches {
		w.drop()
	}
}

// loadRegistry returns the node registry, read at most once per registryTTL.
func (a *Aggregator) loadRegistry(ctx context.Context, now time.Time) ([]store.Node, error) {
	if a.opts.Registry == nil {
		return nil, nil
	}
	if !a.registryAt.IsZero() && !now.Before(a.registryAt) && now.Sub(a.registryAt) < registryTTL {
		return a.registry, nil
	}
	nodes, err := a.opts.Registry(ctx)
	if err != nil {
		return nil, err
	}
	a.registry, a.registryAt = nodes, now
	return nodes, nil
}

// responsible returns the nodes whose heartbeats count for m, sorted by ID
// (FA-CON-05, ADR 0021). Without a registry it is this node alone.
func (a *Aggregator) responsible(m store.Monitor, registry []store.Node) []string {
	ids := []string{a.opts.NodeID}
	if len(registry) > 0 {
		ids = a.opts.Assigner.Nodes(m, registry)
	}
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if a.opts.Exclude != nil && a.opts.Exclude(id) {
			continue
		}
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// processLocked evaluates due slots of w until it stops or produces a status
// change proposal to apply outside a.mu.
func (a *Aggregator) processLocked(ctx context.Context, key monitorKey, w *watch, nowMs int64, registry []store.Node) *pendingProposal {
	if !w.enabled() {
		return nil
	}
	responsible := a.responsible(w.m, registry)
	rebuilt := false
	for ctx.Err() == nil {
		prop, done, didRebuild := a.stepWatchLocked(ctx, key, w, nowMs, responsible, rebuilt)
		if didRebuild {
			rebuilt = true
		}
		if done {
			return prop
		}
	}
	return nil
}

func (a *Aggregator) stepWatchLocked(ctx context.Context, key monitorKey, w *watch, nowMs int64, responsible []string, rebuilt bool) (prop *pendingProposal, done, didRebuild bool) {
	skipStalledRounds(w, nowMs, rebuilt)
	k := w.next
	if !w.due(k, nowMs, responsible) {
		return nil, true, false
	}
	if a.skipMaintenanceSlot(w, k, rebuilt) {
		return nil, false, false
	}
	if !w.ready {
		if !a.tryRebuild(ctx, w, nowMs) {
			return nil, true, false
		}
		return nil, false, true
	}
	if w.t.status == store.StatusMaintenance || w.t.status == store.StatusPaused {
		w.drop()
		return nil, true, false
	}
	if prop := a.prepareProposal(key, w, k, responsible); prop != nil {
		return prop, true, false
	}
	w.next = k + 1
	w.prune()
	return nil, false, false
}

// skipStalledRounds moves the next round of a ready watch up to the lookback
// after a long stall, instead of walking through every missed round: the rounds
// before the lookback are no reports or are covered by the rebuild. A rebuild in
// this call sets w.next itself, possibly before the floor after a handover
// (ADR 0033), so the clamp skips it then.
func skipStalledRounds(w *watch, nowMs int64, rebuilt bool) {
	floor := w.slotOf(nowMs) - w.lookback()
	if !rebuilt && w.next < floor {
		w.next = floor
	}
}

func (a *Aggregator) skipMaintenanceSlot(w *watch, k int64, rebuilt bool) bool {
	if a.opts.Maintenance == nil || !a.opts.Maintenance(w.m, time.UnixMilli(w.start(k))) {
		return false
	}
	if w.ready {
		w.t.resetStreaks()
		// The controller sets MAINTENANCE meanwhile; marking it here makes
		// the first round after the window drop the watch, so the rebuild
		// reloads the replicated status (PENDING once the controller has
		// left maintenance). A rebuild in this call replays old windows
		// instead: it keeps the replicated status, or the watch would be
		// dropped again and the replay would loop.
		if !rebuilt {
			w.t.status = store.StatusMaintenance
		}
	}
	w.next = k + 1
	return true
}

func (a *Aggregator) tryRebuild(ctx context.Context, w *watch, nowMs int64) bool {
	if err := a.rebuild(ctx, w, nowMs); err != nil {
		if ctx.Err() == nil {
			a.opts.Logger.Warn("rebuilding the monitor state failed, retrying", "tenant", w.m.TenantID, "monitor", w.m.ID, "err", err)
		}
		return false
	}
	return true
}

func (a *Aggregator) rebuild(ctx context.Context, w *watch, nowMs int64) error {
	m := w.m
	cur, err := a.opts.State.GetMonitor(ctx, m.TenantID, m.ID)
	if err != nil {
		return fmt.Errorf("load monitor state: %w", err)
	}
	from := max(cur.State.SinceMs, w.start(w.slotOf(nowMs)-w.lookback()))
	// A handover from the gap job reaches back to its window end (ADR 0033).
	// It is used once; rebuild runs under a.mu, which step holds.
	key := monitorKey{m.TenantID, m.ID}
	if h, ok := a.handover[key]; ok {
		from = max(cur.State.SinceMs, min(from, h))
		delete(a.handover, key)
	}
	first := w.slotOf(from)
	if w.start(first) < from {
		first++
	}
	w.hbs = make(map[slotKey]store.Heartbeat)
	w.next = first
	w.ready = false
	if err := a.streamHeartbeats(ctx, m.TenantID, m.ID, w.start(first)-2*w.intervalMs+1, 0, func(hb store.Heartbeat) {
		w.add(hb)
	}); err != nil {
		w.hbs = nil
		return fmt.Errorf("load heartbeats: %w", err)
	}
	w.t = &tracker{status: cur.State.Status}
	w.ready = true
	return nil
}

func (a *Aggregator) streamHeartbeats(ctx context.Context, tenantID, monitorID string, fromMs, toMs int64, fn func(store.Heartbeat)) error {
	q := store.HeartbeatQuery{MonitorID: monitorID, FromMs: fromMs, ToMs: toMs}
	for {
		page, err := a.opts.Metrics.ListHeartbeats(ctx, tenantID, q)
		if err != nil {
			return err
		}
		for _, hb := range page.Items {
			fn(hb)
		}
		if page.Next == nil {
			return nil
		}
		q.After = page.Next
	}
}

// loadHeartbeats reads the heartbeats of all nodes of a monitor from fromMs on,
// up to toMs if it is not zero (the store reads without bound for zero), with
// Details stripped so callers never hold full check detail payloads in memory.
func (a *Aggregator) loadHeartbeats(ctx context.Context, tenantID, monitorID string, fromMs, toMs int64) ([]store.Heartbeat, error) {
	var out []store.Heartbeat
	if err := a.streamHeartbeats(ctx, tenantID, monitorID, fromMs, toMs, func(hb store.Heartbeat) {
		hb.Details = nil
		out = append(out, hb)
	}); err != nil {
		return nil, err
	}
	return out, nil
}

func (a *Aggregator) prepareProposal(key monitorKey, w *watch, k int64, responsible []string) *pendingProposal {
	reports := w.reporters(k, responsible)
	startMs := w.start(k)
	a.recordDeviation(w, k, w.allReporters(k), startMs)
	to, since, change := decide(w.t, w.m, startMs, reports)
	if !change {
		return nil
	}
	m := w.m
	c := cluster.StateChange{TenantID: m.TenantID, MonitorID: m.ID, From: w.t.status, To: to, SinceMs: since,
		Reporters: nodeIDs(reports), SenderNodeID: a.opts.NodeID}
	if to == store.StatusDown {
		c.Incident = incidentOf(uuid.NewString(), reports)
	}
	return &pendingProposal{
		key:  key,
		rev:  m.Revision,
		k:    k,
		from: c.From,
		to:   to,
		cmd:  cluster.NewSetMonitorState(c),
		reps: len(reports),
	}
}

// incidentOf opens the incident with the given ID for a change to DOWN
// (FA-INC-01). The affected nodes are those that reported DOWN in the
// triggering round; cause and error class come from the first of them by node ID.
func incidentOf(id string, reports []store.Heartbeat) *store.Incident {
	inc := &store.Incident{ID: id}
	for _, r := range reports {
		if r.Status != store.CheckDown {
			continue
		}
		if len(inc.AffectedNodes) == 0 {
			inc.Cause = checker.SanitizeMessage(r.Message)
			inc.ErrorClass = r.ErrorClass
		}
		inc.AffectedNodes = append(inc.AffectedNodes, r.NodeID)
	}
	return inc
}
