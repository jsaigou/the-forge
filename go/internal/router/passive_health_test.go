// SPDX-License-Identifier: Apache-2.0

package router

import (
	"testing"
	"time"
)

func TestPassiveHealthDegradesAfterConsecutiveFailuresAndRecovers(t *testing.T) {
	now := time.Unix(1000, 0)
	h := newPassiveHealth()
	h.now = func() time.Time { return now }
	key := "remote|provider|https://api.example/v1"

	h.recordFailure(key)
	h.recordFailure(key)
	if h.degraded(key) {
		t.Fatal("degraded after only 2 failures")
	}
	h.recordFailure(key)
	if !h.degraded(key) {
		t.Fatal("not degraded after threshold failures")
	}
	// Cooldown elapsed: half-open probe allowed.
	now = now.Add(passiveHealthCooldown + time.Second)
	if h.degraded(key) {
		t.Fatal("still degraded after cooldown; should allow probe")
	}
	// Probe failure re-opens cooldown immediately (threshold-1 was reset).
	h.recordFailure(key)
	if !h.degraded(key) {
		t.Fatal("failed probe did not re-open degraded state")
	}
	// Success clears degraded state.
	h.recordSuccess(key)
	if h.degraded(key) {
		t.Fatal("success did not clear degraded state")
	}
}

func TestPassiveHealthKeysSharedAcrossAliases(t *testing.T) {
	a := &Backend{Name: "alias-a", Kind: "remote", BaseURL: "https://api.example/v1", Credential: "prov", WireModel: "m1"}
	b := &Backend{Name: "alias-b", Kind: "remote", BaseURL: "https://api.example/v1", Credential: "prov", WireModel: "m2"}
	if backendHealthKey(a) != backendHealthKey(b) {
		t.Fatalf("aliases on same provider/base should share health key: %q vs %q", backendHealthKey(a), backendHealthKey(b))
	}
	local := &Backend{Name: "a1", Kind: "foundry_slot", Port: 8080}
	if got := backendHealthKey(local); got != "" {
		t.Errorf("local slot key = %q, want empty (local slots use active health)", got)
	}
}

func TestPassiveHealthNilSafe(t *testing.T) {
	var h *passiveHealth
	h.recordSuccess("x")
	h.recordFailure("x")
	if h.degraded("x") {
		t.Fatal("nil tracker degraded")
	}
}
