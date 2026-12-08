// SPDX-License-Identifier: Apache-2.0

package specialist

// Reclaimable is the pool's answer to "which on-demand members may an LLM
// load unload?". It must mirror place()'s eviction rule: only on-demand,
// only after the idle threshold, never a member with a request in flight,
// and always-on members are never candidates.

import (
	"context"
	"testing"
	"time"

	"github.com/jsaigou/the-forge/internal/store"
)

func TestReclaimable_UsesTheRegularModelIdlePeriod(t *testing.T) {
	// Demand-driven eviction must use the same idle period as the LLM slots (scheduler.idle_unload_s), not the longer auto-unload window.
	e := newEnv(t)
	ctx := context.Background()
	e.health(8100, true)
	e.cat.specs["d1-2b"] = d1Spec()
	e.cat.est["d1-2b"] = 7 << 30
	e.addCatalog(t, "d1-2b", "d1-2b", store.PolicyOnDemand, "")
	e.m.d.IdleUnload = func() time.Duration { return 30 * time.Second }
	if s, err := e.m.Ensure(ctx, "d1-2b"); err != nil || s.Slot != "s1" {
		t.Fatalf("Ensure -> %+v, %v", s, err)
	}
	e.advance(40 * time.Second) // past the 30 s model idle period, well short of 5 min
	if got := e.m.Reclaimable(ctx); len(got) != 1 || got[0] != "s1" {
		t.Fatalf("Reclaimable at 40s with idle_unload_s=30: %v, want [s1]", got)
	}
}

func TestAutoUnloadIdle_UnloadsAfterFiveMinutes(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.health(8100, true)
	e.add(t, "asr", store.PolicyOnDemand, "", 1<<30)
	if s, err := e.m.Ensure(ctx, "asr"); err != nil || s.Slot != "s1" {
		t.Fatalf("Ensure -> %+v, %v", s, err)
	}

	e.advance(4 * time.Minute)
	e.m.Tick(ctx)
	if st := state(t, e, "s1"); st.State != StateRunning {
		t.Fatalf("at 4 min: %+v, want still resident", st)
	}

	e.advance(2 * time.Minute) // 6 min idle, past the 5 min auto-unload window
	e.m.Tick(ctx)
	if st := state(t, e, "s1"); st.State != StateEmpty || st.Occupant != "" {
		t.Fatalf("at 6 min: %+v, want the slot unloaded", st)
	}
	if e.sys.active["forge-pool@s1"] {
		t.Error("the unit was left running after the auto-unload")
	}
}

func TestAutoUnloadIdle_SparesBusyLeasedAndAlwaysOn(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	for _, p := range []int{8100, 8101} {
		e.health(p, true)
	}
	e.cat.specs["d1-2b"] = d1Spec()
	e.cat.est["d1-2b"] = 7 << 30
	e.addCatalog(t, "d1-2b", "d1-2b", store.PolicyOnDemand, "")
	e.add(t, "ao", store.PolicyAlwaysOn, "s2", 1<<30)
	if _, err := e.m.Ensure(ctx, "d1-2b"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.Ensure(ctx, "ao"); err != nil {
		t.Fatal(err)
	}
	e.advance(6 * time.Minute)

	// A request in flight keeps the on-demand member.
	e.busy[8100] = true
	e.m.Tick(ctx)
	if st := state(t, e, "s1"); st.State != StateRunning {
		t.Fatalf("busy member: %+v, want it kept", st)
	}
	e.busy[8100] = false

	// A lease keeps it too.
	if _, _, err := e.m.grantLease("d1-2b", "s1"); err != nil {
		t.Fatal(err)
	}
	e.m.Tick(ctx)
	if st := state(t, e, "s1"); st.State != StateRunning {
		t.Fatalf("leased member: %+v, want it kept", st)
	}
	// The always-on member is never an auto-unload candidate.
	if st := state(t, e, "s2"); st.State != StateRunning {
		t.Fatalf("always-on member: %+v, want it kept", st)
	}
}

func TestAutoUnloadIdle_ZeroDisablesTheSweep(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.health(8100, true)
	e.add(t, "asr", store.PolicyOnDemand, "", 1<<30)
	if _, err := e.m.Ensure(ctx, "asr"); err != nil {
		t.Fatal(err)
	}
	e.m.d.AutoUnloadIdle = func() time.Duration { return 0 }
	e.advance(30 * time.Minute)
	e.m.Tick(ctx)
	if st := state(t, e, "s1"); st.State != StateRunning {
		t.Fatalf("disabled sweep: %+v, want still resident", st)
	}
}

func TestReclaimable_MirrorsThePlacementEvictionRule(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.health(8100, true)
	e.health(8101, true)
	e.cat.specs["d1-2b"] = d1Spec()
	e.cat.est["d1-2b"] = 7 << 30
	e.addCatalog(t, "d1-2b", "d1-2b", store.PolicyOnDemand, "")

	if s, err := e.m.Ensure(ctx, "d1-2b"); err != nil || s.Slot != "s1" {
		t.Fatalf("Ensure -> %+v, %v", s, err)
	}
	if got := e.m.Reclaimable(ctx); len(got) != 0 {
		t.Fatalf("just used: %v, want nothing reclaimable", got)
	}

	e.advance(200 * time.Second)
	if got := e.m.Reclaimable(ctx); len(got) != 1 || got[0] != "s1" {
		t.Fatalf("idle past the threshold: %v, want [s1]", got)
	}

	e.busy[8100] = true
	if got := e.m.Reclaimable(ctx); len(got) != 0 {
		t.Fatalf("request in flight: %v, want nothing reclaimable", got)
	}
	e.busy[8100] = false

	// An always-on member that is equally idle is never a candidate.
	e.add(t, "ao", store.PolicyAlwaysOn, "s2", 1<<30)
	if s, err := e.m.Ensure(ctx, "ao"); err != nil || s.Slot != "s2" {
		t.Fatalf("always-on -> %+v, %v", s, err)
	}
	e.advance(200 * time.Second)
	if got := e.m.Reclaimable(ctx); len(got) != 1 || got[0] != "s1" {
		t.Fatalf("with an idle always-on member: %v, want only [s1]", got)
	}
}
