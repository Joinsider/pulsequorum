// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package alert

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/joinsider/pulsequorum/internal/cluster"
	"github.com/joinsider/pulsequorum/internal/store"
)

// Outcomes reported to LocalDelivery.Done (ADR 0024, section 3). Suppressed
// alerts never reach the dispatcher.
const (
	LocalOutcomeSent   = "sent"
	LocalOutcomeFailed = "failed"
)

// OutcomeThrottled is the outcome of an attempt that the receiver answered with
// a wait (HTTP 429, Retry-After). It is reported to OnOutcome only.
const OutcomeThrottled = "throttled"

// OutcomeFailed and OutcomeSent name the outcome of one delivery attempt for
// OnOutcome (ADR 0025, section 7).
const (
	OutcomeSent   = LocalOutcomeSent
	OutcomeFailed = LocalOutcomeFailed
)

// outcomeOf labels the result of one attempt for OnOutcome.
func outcomeOf(res result) string {
	switch {
	case res.delivered:
		return OutcomeSent
	case res.retryAfter > 0:
		return OutcomeThrottled
	default:
		return OutcomeFailed
	}
}

// localMaxAttempts is the default number of attempts of a local delivery.
const localMaxAttempts = 5

// errLocalStopped is reported for deliveries that arrive after Run has ended.
var errLocalStopped = errors.New("local dispatcher stopped")

// LocalDelivery is one alert of the degraded mode. It lives in memory only;
// the caller records the outcome in its own log.
type LocalDelivery struct {
	// TenantID and ChannelID identify the channel for rate limit and bundling.
	TenantID  string
	ChannelID string
	Target    Target
	Payload   cluster.AlertPayload
	// Done is called exactly once with LocalOutcomeSent or LocalOutcomeFailed.
	// It may be nil.
	Done func(outcome string, err error)
}

// LocalDispatcherOptions configures a LocalDispatcher. Zero values select the
// defaults, except for Sender, which is required.
type LocalDispatcherOptions struct {
	// Sender delivers the alerts. If it also implements BundleDeliverer,
	// Shoutrrr alerts can be bundled.
	Sender Deliverer
	// BundleWindow bundles the Shoutrrr alerts of one channel as in the
	// Dispatcher (ADR 0023). A DOWN alert due in the window flushes the due
	// alerts at once without moving the window end (ADR 0026). Zero disables
	// bundling.
	BundleWindow time.Duration
	// MaxAttempts is the number of attempts before a delivery fails (default 5).
	MaxAttempts int
	// Now is the clock (default time.Now).
	Now func() time.Time
	// Jitter returns a value in [0,1) that spreads retries (default math/rand/v2).
	Jitter func() float64
	// Interval is the period in which due deliveries are checked (default 500 ms).
	Interval time.Duration
	// OnOutcome is called once per delivery attempt with the kind of the
	// channel and the outcome (see DispatcherOptions.OnOutcome). Nil means none.
	OnOutcome func(kind, outcome string)
	// Suspended reports whether a tenant is suspended (ADR 0029). Pending
	// deliveries of suspended tenants are dropped without a send. Nil means none.
	Suspended func(tenantID string) bool
	Logger    *slog.Logger
}

// LocalDispatcher delivers the alerts of the degraded mode (ADR 0024). It keeps
// everything in memory and shares the rate limit, Retry-After block, bundling
// and backoff of the Dispatcher (ADR 0014, 0023, 0026). Deliveries are not
// at-least-once: a delivery pending at shutdown fails.
type LocalDispatcher struct {
	opts    LocalDispatcherOptions
	bundler BundleDeliverer // nil if the sender cannot bundle
	wake    chan struct{}

	// dispatchMu serializes dispatchDue snapshot-to-start so a concurrent call
	// cannot dispatch entries for a channel that was already busy when pending
	// was snapshotted.
	dispatchMu sync.Mutex

	// mu guards pending and stopped.
	mu      sync.Mutex
	pending []*localEntry
	stopped bool

	// chMu guards channels, busy, and tenantActive.
	chMu         sync.Mutex
	channels     map[channelKey]*channelState
	busy         map[channelKey]bool
	tenantActive map[string]int
	sem          chan struct{}
	workersWg    sync.WaitGroup
}

// localEntry is one pending delivery and its attempts.
type localEntry struct {
	del      LocalDelivery
	attempts int
	// nextAttempt is the earliest time of the next attempt (zero: now).
	nextAttempt time.Time
}

// NewLocalDispatcher creates a dispatcher with defaults applied to opts.
func NewLocalDispatcher(opts LocalDispatcherOptions) *LocalDispatcher {
	if opts.MaxAttempts <= 0 {
		opts.MaxAttempts = localMaxAttempts
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Jitter == nil {
		// Jitter only spreads retries; it is not security-relevant.
		opts.Jitter = rand.Float64
	}
	if opts.Interval <= 0 {
		opts.Interval = 500 * time.Millisecond
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	bundler, _ := opts.Sender.(BundleDeliverer)
	return &LocalDispatcher{
		opts:         opts,
		bundler:      bundler,
		wake:         make(chan struct{}, 1),
		channels:     make(map[channelKey]*channelState),
		busy:         make(map[channelKey]bool),
		tenantActive: make(map[string]int),
		sem:          make(chan struct{}, defaultConcurrency),
	}
}

// Enqueue adds a delivery. It returns at once; the outcome arrives through
// Done. A delivery enqueued after Run has ended fails at once.
func (d *LocalDispatcher) Enqueue(del LocalDelivery) {
	d.mu.Lock()
	if d.stopped {
		d.mu.Unlock()
		finishLocal(del, LocalOutcomeFailed, errLocalStopped)
		return
	}
	d.pending = append(d.pending, &localEntry{del: del})
	d.mu.Unlock()
	select {
	case d.wake <- struct{}{}:
	default:
	}
}

// Run delivers the pending alerts until ctx ends. On the end, every pending
// delivery fails with ctx.Err(). Run is meant to be called once.
func (d *LocalDispatcher) Run(ctx context.Context) {
	ticker := time.NewTicker(d.opts.Interval)
	defer ticker.Stop()
	for {
		d.dispatchDue(ctx, d.opts.Now())
		select {
		case <-ctx.Done():
			d.stop(ctx.Err())
			return
		case <-ticker.C:
		case <-d.wake:
		}
	}
}

// stop ends the dispatcher, waits for running sends, and fails every pending
// delivery with err.
func (d *LocalDispatcher) stop(err error) {
	d.mu.Lock()
	d.stopped = true
	d.mu.Unlock()
	d.workersWg.Wait()
	d.mu.Lock()
	dropped := d.pending
	d.pending = nil
	d.mu.Unlock()
	for _, e := range dropped {
		finishLocal(e.del, LocalOutcomeFailed, err)
	}
}

// errTenantSuspended is the error of a delivery dropped for a suspended tenant.
var errTenantSuspended = errors.New("tenant is suspended")

// dropSuspended removes the pending deliveries of suspended tenants: the
// degraded mode keeps nothing for later (ADR 0029). The verdict is taken once
// per tenant. It returns the dropped entries, whose Done the caller must call
// after releasing mu. It must be called with mu held.
func (d *LocalDispatcher) dropSuspended(busyAtStart map[channelKey]bool) []*localEntry {
	if d.opts.Suspended == nil {
		return nil
	}
	verdict := make(map[string]bool)
	var dropped []*localEntry
	kept := d.pending[:0]
	for _, e := range d.pending {
		if busyAtStart[channelKey{tenant: e.del.TenantID, channel: e.del.ChannelID}] {
			kept = append(kept, e)
			continue
		}
		s, ok := verdict[e.del.TenantID]
		if !ok {
			s = d.opts.Suspended(e.del.TenantID)
			verdict[e.del.TenantID] = s
		}
		if s {
			dropped = append(dropped, e)
		} else {
			kept = append(kept, e)
		}
	}
	clear(d.pending[len(kept):])
	d.pending = kept
	return dropped
}

// deliverDue sends the due deliveries and waits for the workers started in
// this round to finish.
func (d *LocalDispatcher) deliverDue(ctx context.Context, now time.Time) {
	d.dispatchDue(ctx, now).Wait()
}

// dispatchDue starts one worker per idle channel with due entries without
// waiting for slow channels, so one tenant's slow receiver cannot delay other
// tenants during a quorum loss.
func (d *LocalDispatcher) dispatchDue(ctx context.Context, now time.Time) *sync.WaitGroup {
	d.dispatchMu.Lock()
	defer d.dispatchMu.Unlock()

	keys, due, tenants, dropped := d.snapshotDue(now)
	for _, e := range dropped {
		finishLocal(e.del, LocalOutcomeFailed, errTenantSuspended)
	}
	tenantCap := localTenantCap(len(tenants))
	var roundWg sync.WaitGroup
	for _, k := range keys {
		if ctx.Err() != nil {
			break
		}
		st, ok := d.claimLocalChannel(k, now, tenantCap)
		if !ok {
			continue
		}
		d.spawnLocalChannel(ctx, now, &roundWg, k, st, due[k])
	}
	return &roundWg
}

func (d *LocalDispatcher) snapshotDue(now time.Time) ([]channelKey, map[channelKey][]*localEntry, map[string]bool, []*localEntry) {
	d.chMu.Lock()
	busyAtStart := maps.Clone(d.busy)
	d.chMu.Unlock()

	d.mu.Lock()
	defer d.mu.Unlock()
	var keys []channelKey
	due := make(map[channelKey][]*localEntry)
	tenants := make(map[string]bool)
	dropped := d.dropSuspended(busyAtStart)
	for _, e := range d.pending {
		k := channelKey{tenant: e.del.TenantID, channel: e.del.ChannelID}
		if busyAtStart[k] || e.nextAttempt.After(now) {
			continue
		}
		if _, ok := due[k]; !ok {
			keys = append(keys, k)
		}
		due[k] = append(due[k], e)
		tenants[k.tenant] = true
	}
	return keys, due, tenants, dropped
}

func localTenantCap(tenantCount int) int {
	if defaultConcurrency <= 1 {
		return defaultConcurrency
	}
	if tenantCount > 1 {
		return max(1, defaultConcurrency/2)
	}
	return max(1, defaultConcurrency-1)
}

func (d *LocalDispatcher) claimLocalChannel(k channelKey, now time.Time, tenantCap int) (*channelState, bool) {
	capForTenant := tenantCap
	if k.tenant == store.SystemTenantID {
		capForTenant = defaultConcurrency
	}
	select {
	case d.sem <- struct{}{}:
	default:
		return nil, false
	}
	d.chMu.Lock()
	if d.busy[k] || d.tenantActive[k.tenant] >= capForTenant {
		d.chMu.Unlock()
		<-d.sem
		return nil, false
	}
	st := d.channels[k]
	if st == nil {
		st = &channelState{tokens: rateBurst, last: now}
		d.channels[k] = st
	}
	d.busy[k] = true
	d.tenantActive[k.tenant]++
	d.chMu.Unlock()
	return st, true
}

func (d *LocalDispatcher) spawnLocalChannel(ctx context.Context, now time.Time, roundWg *sync.WaitGroup, k channelKey, st *channelState, entries []*localEntry) {
	roundWg.Add(1)
	d.workersWg.Add(1)
	go func() {
		defer func() {
			d.releaseLocalChannel(k)
			roundWg.Done()
			d.workersWg.Done()
		}()
		d.runChannel(ctx, now, st, entries)
	}()
}

func (d *LocalDispatcher) releaseLocalChannel(k channelKey) {
	d.chMu.Lock()
	delete(d.busy, k)
	d.tenantActive[k.tenant]--
	if d.tenantActive[k.tenant] <= 0 {
		delete(d.tenantActive, k.tenant)
	}
	d.chMu.Unlock()
	<-d.sem
}

// runChannel plans and sends the due entries of one channel at now.
func (d *LocalDispatcher) runChannel(ctx context.Context, now time.Time, st *channelState, entries []*localEntry) {
	if now.Before(st.blockedUntil) || ctx.Err() != nil {
		return
	}
	if d.shouldBundleLocal(entries) {
		d.runBundledChannel(ctx, now, st, entries)
		return
	}
	for _, e := range entries {
		if !st.take(now) || now.Before(st.blockedUntil) {
			return // the rest waits for a later round
		}
		d.send(ctx, st, []*localEntry{e})
	}
}

func (d *LocalDispatcher) shouldBundleLocal(entries []*localEntry) bool {
	return d.opts.BundleWindow > 0 && d.bundler != nil && entries[0].del.Target.Kind == store.ChannelShoutrrr
}

func (d *LocalDispatcher) runBundledChannel(ctx context.Context, now time.Time, st *channelState, entries []*localEntry) {
	// As in the Dispatcher: the first alert goes out at once, alerts due
	// inside the window wait, and at its end all due alerts go out as one
	// (ADR 0023). A DOWN alert does not wait: it sends the due alerts now
	// and keeps the window end (ADR 0026).
	if now.Before(st.windowEnd) {
		if anyLocalDown(entries) && st.take(now) {
			d.send(ctx, st, entries)
		}
		return
	}
	if !st.take(now) {
		return
	}
	st.windowEnd = now.Add(d.opts.BundleWindow)
	d.send(ctx, st, entries)
}

// anyLocalDown reports whether one of the deliveries is a DOWN alert (ADR 0026).
func anyLocalDown(entries []*localEntry) bool {
	for _, e := range entries {
		if e.del.Payload.Event == store.EventDown {
			return true
		}
	}
	return false
}

// send makes one message of entries and records the outcome of each entry: a
// delivered or finally failed entry leaves the pending list, a retried one
// stays with its next attempt.
func (d *LocalDispatcher) send(ctx context.Context, st *channelState, entries []*localEntry) {
	var err error
	if len(entries) == 1 {
		err = sendWithRecover(d.opts.Logger, func() error { return d.opts.Sender.Send(ctx, entries[0].del.Target, entries[0].del.Payload) })
	} else {
		ps := make([]cluster.AlertPayload, len(entries))
		for i, e := range entries {
			ps[i] = e.del.Payload
		}
		err = sendWithRecover(d.opts.Logger, func() error { return d.bundler.SendBundle(ctx, entries[0].del.Target, ps) })
	}
	if err != nil && ctx.Err() != nil {
		// Cut short by shutdown: Run fails the entries that are still pending.
		for _, e := range entries {
			d.finish(e, LocalOutcomeFailed, ctx.Err())
		}
		return
	}

	res := classify(err)
	if res.retryAfter > 0 {
		if until := d.opts.Now().Add(res.retryAfter); until.After(st.blockedUntil) {
			st.blockedUntil = until
		}
	}
	for _, e := range entries {
		e.attempts++
		d.observe(e.del.Target.Kind, outcomeOf(res))
		switch {
		case res.delivered:
			d.finish(e, LocalOutcomeSent, nil)
		case res.permanent || e.attempts >= d.opts.MaxAttempts:
			d.logFailure(e, res, false)
			d.finish(e, LocalOutcomeFailed, errors.New(res.msg))
		default:
			wait := max(backoffDelay(e.attempts, d.opts.Jitter()), res.retryAfter)
			d.mu.Lock()
			e.nextAttempt = d.opts.Now().Add(wait)
			d.mu.Unlock()
			d.logFailure(e, res, true)
		}
	}
}

// observe reports one delivery attempt to OnOutcome, if set.
func (d *LocalDispatcher) observe(kind, outcome string) {
	if d.opts.OnOutcome != nil {
		d.opts.OnOutcome(kind, outcome)
	}
}

// finish removes a delivery from the pending list and reports its final
// outcome. Retries never come here: they keep the entry pending.
func (d *LocalDispatcher) finish(e *localEntry, outcome string, err error) {
	d.remove(e)
	finishLocal(e.del, outcome, err)
}

func (d *LocalDispatcher) remove(e *localEntry) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for i, p := range d.pending {
		if p == e {
			d.pending = append(d.pending[:i], d.pending[i+1:]...)
			return
		}
	}
}

func (d *LocalDispatcher) logFailure(e *localEntry, res result, retry bool) {
	d.opts.Logger.Warn("degraded alert delivery failed",
		"tenant", e.del.TenantID, "channel", e.del.ChannelID, "monitor", e.del.Payload.MonitorID,
		"attempt", e.attempts, "error", res.msg, "permanent", res.permanent, "retry", retry)
}

// finishLocal calls Done once, if set.
func finishLocal(del LocalDelivery, outcome string, err error) {
	if del.Done != nil {
		del.Done(outcome, err)
	}
}
