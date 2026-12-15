// SPDX-License-Identifier: Apache-2.0

package router

import (
	"sync"
	"time"
)

// passiveHealth tracks real request outcomes per upstream and marks an
// upstream degraded after consecutive failures. It is advisory: degraded
// backends are skipped only when another backend remains in the chain, so a
// single-backend route still attempts the request instead of failing closed
// on a stale signal. Keys are shared across aliases pointing at the same
// provider/base URL (not per wire-model name).
const (
	passiveHealthFailureThreshold = 3
	passiveHealthCooldown         = 30 * time.Second
)

type passiveHealthEntry struct {
	consecutiveFailures int
	degradedUntil       time.Time
}

type passiveHealth struct {
	mu      sync.Mutex
	entries map[string]*passiveHealthEntry
	now     func() time.Time
}

func newPassiveHealth() *passiveHealth {
	return &passiveHealth{entries: map[string]*passiveHealthEntry{}, now: time.Now}
}

func (h *passiveHealth) recordSuccess(key string) {
	if h == nil || key == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if e := h.entries[key]; e != nil {
		e.consecutiveFailures = 0
		e.degradedUntil = time.Time{}
	}
}

func (h *passiveHealth) recordFailure(key string) {
	if h == nil || key == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	e := h.entries[key]
	if e == nil {
		e = &passiveHealthEntry{}
		h.entries[key] = e
	}
	e.consecutiveFailures++
	if e.consecutiveFailures >= passiveHealthFailureThreshold {
		e.degradedUntil = h.now().Add(passiveHealthCooldown)
	}
}

func (h *passiveHealth) degraded(key string) bool {
	if h == nil || key == "" {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	e := h.entries[key]
	if e == nil {
		return false
	}
	if e.consecutiveFailures < passiveHealthFailureThreshold {
		return false
	}
	if !e.degradedUntil.IsZero() && h.now().After(e.degradedUntil) {
		// Cooldown elapsed: allow a half-open probe request. Reset failures so
		// the next failure does not immediately re-open a full cooldown.
		e.consecutiveFailures = passiveHealthFailureThreshold - 1
		e.degradedUntil = time.Time{}
		return false
	}
	return true
}

func (h *passiveHealth) state(key string) (failures int, degraded bool) {
	if h == nil || key == "" {
		return 0, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	e := h.entries[key]
	if e == nil {
		return 0, false
	}
	return e.consecutiveFailures, e.consecutiveFailures >= passiveHealthFailureThreshold
}
