// SPDX-License-Identifier: Apache-2.0

package specialist

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jsaigou/the-forge/internal/store"
)

// Part B of docs/smith-radiance-coverage-plan.md: a consumer reads a duplex engine's state and starts a load without a lease.

// waitEngine polls an engine's status until pred holds (a background load finishes on its own goroutine).
func (e *env) waitEngine(t *testing.T, name string, pred func(EngineStatus) bool) EngineStatus {
	t.Helper()
	var st EngineStatus
	for i := 0; i < 1000; i++ {
		var err error
		if st, err = e.m.DuplexEngine(context.Background(), name); err != nil {
			t.Fatal(err)
		}
		if pred(st) {
			return st
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("engine %s never reached the wanted state; last %+v", name, st)
	return st
}

func TestDuplexEngines_ListsOnlyDuplexMembersWithTheirState(t *testing.T) {
	e := newEnv(t)
	e.add(t, "asr", store.PolicyOnDemand, "", 1<<30) // transcription only: not listed
	e.duplexEngine(t, "haru")
	list, err := e.m.DuplexEngines(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Name != "haru" {
		t.Fatalf("want only the duplex engine, got %+v", list)
	}
	h := list[0]
	if h.State != EngineOff || !h.CanLoad || h.MemoryBytes != 1<<30 || h.Slot != "" || h.Leases != 0 || h.Reason != "" {
		t.Fatalf("an unloaded engine with room: %+v", h)
	}
}

func TestLoadDuplex_LoadsWithoutALeaseAndReportsProgress(t *testing.T) {
	e := newEnv(t)
	e.health(8100, true)
	e.duplexEngine(t, "haru")
	st, err := e.m.LoadDuplex(context.Background(), "haru")
	if err != nil {
		t.Fatal(err)
	}
	if st.State != EngineLoading {
		t.Fatalf("a load that was started reports loading, got %q", st.State)
	}
	ready := e.waitEngine(t, "haru", func(s EngineStatus) bool { return s.State == EngineReady })
	if ready.Leases != 0 {
		t.Fatalf("a bare load takes no lease (nobody is talking yet), got %d", ready.Leases)
	}
	if ready.Slot != "s1" {
		t.Fatalf("slot = %q, want s1", ready.Slot)
	}
	// Loading again is a report, not a second start.
	n := len(e.sys.starts)
	if st, err := e.m.LoadDuplex(context.Background(), "haru"); err != nil || st.State != EngineReady {
		t.Fatalf("load of a running engine: %+v, %v", st, err)
	}
	if len(e.sys.starts) != n {
		t.Fatalf("a running engine must not be started again: %v", e.sys.starts)
	}
}

func TestLoadDuplex_AnEngineLoadedThisWayFollowsTheIdleRule(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.health(8100, true)
	e.health(8101, true)
	e.health(8102, true)
	e.duplexEngine(t, "haru")
	if _, err := e.m.LoadDuplex(ctx, "haru"); err != nil {
		t.Fatal(err)
	}
	e.waitEngine(t, "haru", func(s EngineStatus) bool { return s.State == EngineReady })
	// Fill the other two slots and ask for a fourth: haru is unleased, so once it has been idle past the unload time it is the one that gives way.
	e.add(t, "x", store.PolicyOnDemand, "", 1<<30)
	e.add(t, "y", store.PolicyOnDemand, "", 1<<30)
	e.add(t, "z", store.PolicyOnDemand, "", 1<<30)
	for _, n := range []string{"x", "y"} {
		if _, err := e.m.Ensure(ctx, n); err != nil {
			t.Fatal(err)
		}
	}
	e.advance(10 * time.Minute)
	if _, err := e.m.Ensure(ctx, "z"); err != nil {
		t.Fatalf("an idle, unleased engine must be evictable: %v", err)
	}
}

// pool fills the three slots: two always-on members and one on-demand member that holds a lease. It returns the lease id.
func (e *env) fullPool(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	for _, p := range []int{8100, 8101, 8102} {
		e.health(p, true)
	}
	e.add(t, "a", store.PolicyAlwaysOn, "s1", 1<<30)
	e.add(t, "b", store.PolicyAlwaysOn, "s2", 1<<30)
	e.add(t, "worker", store.PolicyOnDemand, "", 1<<30)
	for _, n := range []string{"a", "b"} {
		if _, err := e.m.Ensure(ctx, n); err != nil {
			t.Fatal(err)
		}
	}
	tg, err := e.m.Resolve(ctx, store.FnTranscription, "worker")
	if err != nil {
		t.Fatal(err)
	}
	return tg.LeaseID
}

func TestLoadDuplex_RefusesWhenNothingCanBeEvictedAndNamesWhoBlocks(t *testing.T) {
	e := newEnv(t)
	e.fullPool(t)
	e.duplexEngine(t, "haru")
	before := len(e.sys.starts)
	st, err := e.m.LoadDuplex(context.Background(), "haru")
	var blocked *LoadBlockedError
	if !errors.As(err, &blocked) {
		t.Fatalf("want *LoadBlockedError, got %v", err)
	}
	if st.CanLoad || st.ReasonCode != ReasonCodeNoRoom || st.State != EngineOff {
		t.Fatalf("status %+v", st)
	}
	why := map[string]string{}
	for _, b := range st.Blockers {
		why[b.Occupant] = b.Why
	}
	if why["a"] != BlockAlwaysOn || why["b"] != BlockAlwaysOn || why["worker"] != BlockLeased || len(why) != 3 {
		t.Fatalf("blockers %+v, want a and b always-on and worker leased", st.Blockers)
	}
	if len(e.sys.starts) != before {
		t.Fatalf("a refused load must start nothing: %v", e.sys.starts[before:])
	}
	// The read side says the same without trying: this is what the page shows before the user presses anything.
	list, _ := e.m.DuplexEngines(context.Background())
	if len(list) != 1 || list[0].CanLoad || len(list[0].Blockers) != 3 {
		t.Fatalf("the list must carry the same blockers: %+v", list)
	}
}

func TestLoadDuplex_ABlockerThatClearsMakesTheEngineLoadable(t *testing.T) {
	e := newEnv(t)
	lease := e.fullPool(t)
	e.duplexEngine(t, "haru")
	e.health(8102, true)
	if _, err := e.m.LoadDuplex(context.Background(), "haru"); err == nil {
		t.Fatal("blocked while worker holds a lease")
	}
	e.m.ReleaseSpeech(lease)
	e.advance(10 * time.Minute) // past the idle-unload time
	st, err := e.m.LoadDuplex(context.Background(), "haru")
	if err != nil || st.State != EngineLoading {
		t.Fatalf("once the lease is gone and the worker idle, haru takes its slot: %+v, %v", st, err)
	}
	e.waitEngine(t, "haru", func(s EngineStatus) bool { return s.State == EngineReady })
}

func TestLoadDuplex_NotEnoughMemoryIsItsOwnReason(t *testing.T) {
	e := newEnv(t)
	e.duplexEngine(t, "haru")
	e.free = 100 << 20 // 100 MiB free, haru needs 1 GiB
	st, err := e.m.LoadDuplex(context.Background(), "haru")
	var blocked *LoadBlockedError
	if !errors.As(err, &blocked) || st.ReasonCode != ReasonCodeNotEnoughMemory {
		t.Fatalf("want a memory refusal, got %+v, %v", st, err)
	}
	if len(e.sys.starts) != 0 {
		t.Fatalf("nothing may start: %v", e.sys.starts)
	}
}

func TestLoadDuplex_DisabledAndStoppedAreHardRefusals(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.duplexEngine(t, "haru")
	if err := e.sp.SetStopped(ctx, "haru", true); err != nil {
		t.Fatal(err)
	}
	var ue *UnavailableError
	if _, err := e.m.LoadDuplex(ctx, "haru"); !errors.As(err, &ue) || ue.Reason != ReasonStopped {
		t.Fatalf("a stopped engine: %v, want UnavailableError %q", err, ReasonStopped)
	}
	st, _ := e.m.DuplexEngine(ctx, "haru")
	if st.CanLoad || st.ReasonCode != ReasonCodeStopped {
		t.Fatalf("read side must say stopped: %+v", st)
	}
	if _, err := e.sp.CreateOccupant(ctx, store.Occupant{Name: "off", Kind: "qwen3-asr-server", Policy: store.PolicyOnDemand, Enabled: false,
		Functions: []string{store.FnDuplex}, Params: map[string]string{"model": "/opt/forge/models/off.gguf"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.LoadDuplex(ctx, "off"); !errors.As(err, &ue) || ue.Reason != ReasonDisabled {
		t.Fatalf("a disabled engine: %v", err)
	}
}

func TestLoadDuplex_IsStrictAboutTheName(t *testing.T) {
	e := newEnv(t)
	e.duplexEngine(t, "haru")
	e.add(t, "asr", store.PolicyOnDemand, "", 0)
	if _, err := e.m.LoadDuplex(context.Background(), "hary"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a mistyped name: %v, want ErrNotFound", err)
	}
	var ue *UnavailableError
	if _, err := e.m.LoadDuplex(context.Background(), "asr"); !errors.As(err, &ue) {
		t.Fatalf("a member that is not duplex: %v", err)
	}
	if _, err := e.m.LoadDuplex(context.Background(), ""); !errors.Is(err, ErrNoMatch) {
		t.Fatalf("no name and no default: %v, want ErrNoMatch", err)
	}
}

func TestLoadDuplex_AStartThatFailsLeavesItsReason(t *testing.T) {
	e := newEnv(t)
	e.duplexEngine(t, "haru")
	e.health(8100, false) // the engine never becomes healthy
	e.sys.mu.Lock()
	e.sys.startErr["forge-pool@s1"] = errors.New("exec format error")
	e.sys.mu.Unlock()
	if _, err := e.m.LoadDuplex(context.Background(), "haru"); err != nil {
		t.Fatal(err)
	}
	st := e.waitEngine(t, "haru", func(s EngineStatus) bool { return s.State != EngineLoading && s.Err != "" })
	if st.Err == "" || st.State == EngineReady {
		t.Fatalf("a failed start must say why: %+v", st)
	}
}
