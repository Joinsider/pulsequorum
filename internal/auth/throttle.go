// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package auth

import (
	"sync"
	"time"
)

// Throttle slows down password guessing per account and per IP (FA-AUTH-04,
// PF-33). From the Free-th failure on, every failure imposes a wait that
// doubles from Base up to Max (ADR 0008: "5 failed attempts → progressive
// delay"). Failures are forgotten after Max without a new failure.
// State is per node; in a cluster an attacker gains at most a factor of the
// number of voters.
type Throttle struct {
	Free  int           // failures without delay
	Base  time.Duration // first delay
	Max   time.Duration // longest delay
	Limit int           // entries kept; oldest are dropped first

	mu        sync.Mutex
	entries   map[string]*throttleEntry
	lastPurge time.Time
}

type throttleEntry struct {
	failures int
	inFlight int
	until    time.Time // no attempt before this time
	last     time.Time
}

// NewThrottle returns a throttle with the given number of free failures.
func NewThrottle(free int) *Throttle {
	return &Throttle{Free: free, Base: time.Second, Max: 15 * time.Minute, Limit: 100_000}
}

// Wait returns how long key must wait before the next attempt (0 = allowed).
func (t *Throttle) Wait(key string, now time.Time) time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.maybePurge(now)
	e := t.entries[key]
	if e == nil || !now.Before(e.until) {
		return 0
	}
	return e.until.Sub(now)
}

// Reserve atomically checks whether key may start an attempt and counts it as
// in-flight so parallel guesses cannot bypass Free before failures settle.
// Callers must finish every zero-wait reservation with FailReserved,
// SucceedReserved, or CancelReserved.
func (t *Throttle) Reserve(key string, now time.Time) time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.maybePurge(now)
	if t.entries == nil {
		t.entries = map[string]*throttleEntry{}
	}
	e := t.entries[key]
	if e == nil {
		return t.reserveNewLocked(key, now)
	}
	if wait := t.checkExistingLocked(e, now); wait > 0 {
		return wait
	}
	e.inFlight++
	e.last = now
	return 0
}

func (t *Throttle) reserveNewLocked(key string, now time.Time) time.Duration {
	if t.Free <= 0 {
		return t.Base
	}
	if len(t.entries) >= t.Limit {
		t.evict(now)
	}
	t.entries[key] = &throttleEntry{inFlight: 1, last: now}
	return 0
}

func (t *Throttle) checkExistingLocked(e *throttleEntry, now time.Time) time.Duration {
	if now.Before(e.until) {
		return e.until.Sub(now)
	}
	if e.inFlight == 0 && !e.last.IsZero() && now.Sub(e.last) > t.Max {
		*e = throttleEntry{}
	}
	if e.failures >= t.Free {
		if e.inFlight > 0 {
			return t.Base
		}
		return 0
	}
	if e.failures+e.inFlight >= t.Free {
		return t.Base
	}
	return 0
}

// Fail records a failed attempt.
func (t *Throttle) Fail(key string, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.recordFailureLocked(key, now, false)
}

// FailReserved releases an in-flight reservation and records it as a failure.
func (t *Throttle) FailReserved(key string, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.recordFailureLocked(key, now, true)
}

func (t *Throttle) recordFailureLocked(key string, now time.Time, reserved bool) {
	t.maybePurge(now)
	if t.entries == nil {
		t.entries = map[string]*throttleEntry{}
	}
	e := t.entries[key]
	if e == nil {
		if len(t.entries) >= t.Limit {
			t.evict(now)
		}
		e = &throttleEntry{}
		t.entries[key] = e
	}
	if reserved && e.inFlight > 0 {
		e.inFlight--
	}
	if e.inFlight == 0 && !e.last.IsZero() && now.Sub(e.last) > t.Max && !now.Before(e.until) {
		*e = throttleEntry{}
	}
	e.failures++
	e.last = now
	if over := e.failures - t.Free + 1; over > 0 {
		d := t.Base
		for i := 1; i < over && d < t.Max; i++ {
			d *= 2
		}
		e.until = now.Add(min(d, t.Max))
	}
}

// CancelReserved releases an in-flight reservation without recording a failure.
func (t *Throttle) CancelReserved(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.entries[key]
	if e == nil {
		return
	}
	if e.inFlight > 0 {
		e.inFlight--
	}
	if e.failures == 0 && e.inFlight == 0 {
		delete(t.entries, key)
	}
}

// Succeed clears the failures of key.
func (t *Throttle) Succeed(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.entries, key)
}

// SucceedReserved clears the failures of key and releases an in-flight reservation.
func (t *Throttle) SucceedReserved(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.entries[key]
	if e == nil {
		return
	}
	e.failures = 0
	e.until = time.Time{}
	if e.inFlight > 0 {
		e.inFlight--
	}
	if e.inFlight == 0 {
		delete(t.entries, key)
	}
}

func (t *Throttle) maybePurge(now time.Time) {
	if len(t.entries) == 0 || t.Max <= 0 {
		return
	}
	if !t.lastPurge.IsZero() && now.Sub(t.lastPurge) < t.Max {
		return
	}
	t.lastPurge = now
	for k, e := range t.entries {
		if e.inFlight == 0 && now.Sub(e.last) > t.Max && !now.Before(e.until) {
			delete(t.entries, k)
		}
	}
}

// evict makes room for one new key. It first drops all expired entries, or the
// oldest idle entry if none expired.
func (t *Throttle) evict(now time.Time) {
	var oldest string
	var oldestAt time.Time
	for k, e := range t.entries {
		if e.inFlight == 0 && now.Sub(e.last) > t.Max && !now.Before(e.until) {
			delete(t.entries, k)
			continue
		}
		if e.inFlight == 0 && (oldest == "" || e.last.Before(oldestAt)) {
			oldest, oldestAt = k, e.last
		}
	}
	if len(t.entries) >= t.Limit && oldest != "" {
		delete(t.entries, oldest)
	}
}
