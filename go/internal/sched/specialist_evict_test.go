// SPDX-License-Identifier: Apache-2.0

package sched

// Idle on-demand specialist eviction: FitPlan proposes the pool member
// (Plan.EvictSpecialists), the scheduler executes the unload through the
// Specialist seam, re-probes the fit, then loads. This is the fix for the
// 2026-12-04 qwen38-flash-next deadlock: an idle Nemotron transcribe held
// ~20 GiB in s4 and the gate called the load impossible.

import (
	"context"
	"testing"
	"time"

	"github.com/jsaigou/the-forge/internal/engine"
)

func specialistPlan() engine.Plan {
	return engine.Plan{
		NeedBytes:        96 << 30,
		FreeBytes:        81 << 30,
		EvictSpecialists: []string{"s4"},
		SpecialistBytes:  20 << 30,
		Message:          "Needs unload idle specialist(s) [s4] to fit",
	}
}

func specialistCore(t *testing.T) (*Core, *fakeEngine, *[]string) {
	t.Helper()
	eng := newFakeEngine()
	unloaded := []string{}
	eng.planFn = func(string) (engine.Plan, error) {
		if len(unloaded) > 0 {
			return engine.Plan{Fits: true, Message: "Fits now"}, nil
		}
		return specialistPlan(), nil
	}
	c := newTestCore(t, eng, staticSource(testNow, eng.Slots(), nil), func(d *Deps) {
		d.Now = func() time.Time { return testNow }
		d.Specialist = &SpecialistSeam{Unload: func(_ context.Context, slot string) error {
			unloaded = append(unloaded, slot)
			return nil
		}}
	})
	return c, eng, &unloaded
}

func TestPlaceProposesIdleSpecialistUnload(t *testing.T) {
	c, _, _ := specialistCore(t)

	pl := c.place(context.Background(), "qwen38-flash-next", "", DefaultConfig(), nil, 30*time.Second)
	if pl.slot == "" {
		t.Fatalf("place = %+v, want an actionable placement", pl)
	}
	if pl.terminal {
		t.Fatalf("place = %+v, want it actionable, not terminal", pl)
	}
	if len(pl.evictSpecialists) != 1 || pl.evictSpecialists[0] != "s4" {
		t.Fatalf("place = %+v, want s4 named for unload", pl)
	}
}

func TestAttemptLoadUnloadsSpecialistThenLoads(t *testing.T) {
	c, eng, unloaded := specialistCore(t)

	out := c.attemptLoad(context.Background(), EnsureRequest{Model: "qwen38-flash-next"}, DefaultConfig(), nil, 30*time.Second)
	if !out.success || out.slot == "" {
		t.Fatalf("attemptLoad = %+v, want success", out)
	}
	if len(*unloaded) != 1 || (*unloaded)[0] != "s4" {
		t.Fatalf("unloaded = %v, want exactly s4", *unloaded)
	}
	if len(eng.loadCalls) != 1 {
		t.Fatalf("load calls = %v, want exactly one load after the unload", eng.loadCalls)
	}
}

func TestAttemptLoadWithoutSpecialistSeamRefuses(t *testing.T) {
	eng := newFakeEngine()
	eng.planFn = func(string) (engine.Plan, error) { return specialistPlan(), nil }
	c := newTestCore(t, eng, staticSource(testNow, eng.Slots(), nil), func(d *Deps) {
		d.Now = func() time.Time { return testNow }
		d.Specialist = nil
	})

	pl := c.place(context.Background(), "qwen38-flash-next", "", DefaultConfig(), nil, 30*time.Second)
	if !pl.terminal || pl.reason != ReasonSpecialistNotConfigured {
		t.Fatalf("place = %+v, want a terminal not-configured refusal", pl)
	}
	out := c.attemptLoad(context.Background(), EnsureRequest{Model: "qwen38-flash-next"}, DefaultConfig(), nil, 30*time.Second)
	if out.success {
		t.Fatal("attemptLoad succeeded without a specialist seam")
	}
	if len(eng.loadCalls) != 0 {
		t.Fatalf("load calls = %v, want none", eng.loadCalls)
	}
}
