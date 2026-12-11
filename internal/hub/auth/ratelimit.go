package auth

import (
	"sync"
	"time"
)

const defaultMaxRateLimitEntries = 4096

type RateLimiter struct {
	mu            sync.Mutex
	maxAttempts   int
	window        time.Duration
	lockout       time.Duration
	maxEntries    int
	pruneInterval time.Duration
	lastPrune     time.Time
	entries       map[string]*limitEntry
}

type limitEntry struct {
	failures    []time.Time
	lockedUntil time.Time
	lastSeen    time.Time
}

func NewRateLimiter(maxAttempts int, window, lockout time.Duration) *RateLimiter {
	if maxAttempts <= 0 {
		maxAttempts = 1
	}
	pruneInterval := window
	if pruneInterval <= 0 || (lockout > 0 && lockout < pruneInterval) {
		pruneInterval = lockout
	}
	if pruneInterval <= 0 {
		pruneInterval = time.Minute
	}
	return &RateLimiter{
		maxAttempts:   maxAttempts,
		window:        window,
		lockout:       lockout,
		maxEntries:    defaultMaxRateLimitEntries,
		pruneInterval: pruneInterval,
		entries:       make(map[string]*limitEntry),
	}
}

func (rl *RateLimiter) Allow(key string, now time.Time) bool {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	e, ok := rl.entries[key]
	if !ok {
		return true
	}
	if !e.lockedUntil.IsZero() {
		if !now.After(e.lockedUntil) {
			return false
		}
		e.lockedUntil = time.Time{}
	}
	rl.trimFailuresLocked(e, now)
	if len(e.failures) == 0 {
		delete(rl.entries, key)
	}
	return true
}

// RecordFailure records a failed attempt and returns true if this failure triggered a new lockout.
func (rl *RateLimiter) RecordFailure(key string, now time.Time) bool {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	if rl.shouldPruneLocked(now) {
		rl.pruneLocked(now)
	}

	e, ok := rl.entries[key]
	if !ok {
		if len(rl.entries) >= rl.maxEntries {
			rl.pruneLocked(now)
			if len(rl.entries) >= rl.maxEntries {
				rl.evictOneLocked()
			}
		}
		e = &limitEntry{}
		rl.entries[key] = e
	}

	if !e.lockedUntil.IsZero() {
		if !now.After(e.lockedUntil) {
			e.lastSeen = now
			return false
		}
		e.lockedUntil = time.Time{}
	}

	rl.trimFailuresLocked(e, now)
	e.failures = append(e.failures, now)
	e.lastSeen = now

	if len(e.failures) >= rl.maxAttempts {
		e.lockedUntil = now.Add(rl.lockout)
		e.failures = nil
		return true
	}
	return false
}

func (rl *RateLimiter) Reset(key string) {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	delete(rl.entries, key)
}

func (rl *RateLimiter) shouldPruneLocked(now time.Time) bool {
	if len(rl.entries) == 0 {
		return false
	}
	if len(rl.entries) >= rl.maxEntries {
		return true
	}
	if rl.lastPrune.IsZero() {
		rl.lastPrune = now
		return false
	}
	return now.Sub(rl.lastPrune) >= rl.pruneInterval
}

func (rl *RateLimiter) pruneLocked(now time.Time) {
	for k, e := range rl.entries {
		if !e.lockedUntil.IsZero() {
			if !now.After(e.lockedUntil) {
				continue
			}
			e.lockedUntil = time.Time{}
		}
		rl.trimFailuresLocked(e, now)
		if len(e.failures) == 0 {
			delete(rl.entries, k)
		}
	}
	rl.lastPrune = now
}

func (rl *RateLimiter) trimFailuresLocked(e *limitEntry, now time.Time) {
	if len(e.failures) == 0 {
		return
	}
	cutoff := now.Add(-rl.window)
	kept := e.failures[:0]
	for _, ts := range e.failures {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	if len(kept) == 0 {
		e.failures = nil
		return
	}
	e.failures = kept
}

func (rl *RateLimiter) evictOneLocked() {
	var (
		victimKey   string
		victimLock  bool
		victimTime  time.Time
		foundVictim bool
	)
	for k, e := range rl.entries {
		if k == globalRateLimitKey {
			continue
		}
		isLocked := !e.lockedUntil.IsZero()
		ts := e.lastSeen
		if isLocked {
			ts = e.lockedUntil
		}
		if !foundVictim {
			victimKey = k
			victimLock = isLocked
			victimTime = ts
			foundVictim = true
			continue
		}
		if victimLock && !isLocked {
			victimKey = k
			victimLock = false
			victimTime = ts
			continue
		}
		if victimLock == isLocked && ts.Before(victimTime) {
			victimKey = k
			victimTime = ts
		}
	}
	if foundVictim {
		delete(rl.entries, victimKey)
	}
}

func (rl *RateLimiter) entryCount() int {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	return len(rl.entries)
}
