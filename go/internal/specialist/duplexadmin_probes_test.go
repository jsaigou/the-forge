// SPDX-License-Identifier: Apache-2.0

package specialist

import (
	"context"
	"sync/atomic"
	"testing"
)

// The duplex engines status read is polled by every open talk-studio page (every 10 s, every 1.5 s while an engine loads). It must not take the pool
// lock for slow catalog reads, and it must not run the live free-memory probe when no engine is being judged for placement.
// (open-code-review findings #8, #9 and #32 of 2026-12-03.)

// lockCheckCatalog counts estimate calls and records any made while m.mu is held (TryLock fails only when it is).
type lockCheckCatalog struct {
	*fakeCatalog
	m     *Manager
	calls atomic.Int32
	held  atomic.Int32
}

func (c *lockCheckCatalog) EstimateBytes(ctx context.Context, name string) int64 {
	c.calls.Add(1)
	if c.m.mu.TryLock() {
		c.m.mu.Unlock()
	} else {
		c.held.Add(1)
	}
	return c.fakeCatalog.EstimateBytes(ctx, name)
}

// countFree wraps the manager's free-memory probe and counts its calls.
func (e *env) countFree() *atomic.Int32 {
	var n atomic.Int32
	orig := e.m.d.FreeBytes
	e.m.d.FreeBytes = func() int64 { n.Add(1); return orig() }
	return &n
}

func TestDuplexStatus_DoesNotRunTheFreeMemoryProbeWhenNothingIsBeingPlaced(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	e.health(8100, true)
	e.duplexEngine(t, "haru")
	if _, err := e.m.LoadDuplex(ctx, "haru"); err != nil {
		t.Fatal(err)
	}
	e.waitEngine(t, "haru", func(s EngineStatus) bool { return s.State == EngineReady })
	probes := e.countFree()

	read := func() {
		t.Helper()
		if _, err := e.m.DuplexEngines(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := e.m.DuplexEngine(ctx, "haru"); err != nil {
			t.Fatal(err)
		}
	}
	read()
	if n := probes.Load(); n != 0 {
		t.Fatalf("a running engine is not judged for placement, yet the free-memory probe ran %d times", n)
	}

	// A loading engine is not judged either.
	e.m.mu.Lock()
	e.m.rec("s1").state = StateStarting
	e.m.mu.Unlock()
	read()
	if n := probes.Load(); n != 0 {
		t.Fatalf("a loading engine is not judged for placement, yet the probe ran %d times", n)
	}
	e.m.mu.Lock()
	e.m.rec("s1").state = StateRunning
	e.m.mu.Unlock()

	// Once it is off it IS judged, so the probe runs and the answer is unchanged.
	if err := e.m.Unload(ctx, "s1"); err != nil {
		t.Fatal(err)
	}
	st, err := e.m.DuplexEngine(ctx, "haru")
	if err != nil {
		t.Fatal(err)
	}
	if probes.Load() == 0 {
		t.Fatal("an engine that is off is judged for placement and needs the free-memory figure")
	}
	if st.State != EngineOff || !st.CanLoad {
		t.Fatalf("an unloaded engine with room: %+v", st)
	}
}

func TestDuplexStatus_ReadsTheCatalogEstimateOutsideThePoolLock(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	lc := &lockCheckCatalog{fakeCatalog: e.cat, m: e.m}
	e.m.d.Catalog = lc
	e.cat.est["haru-4b"] = 7 << 30
	e.addDuplex(t, "haru", "haru-4b")

	st, err := e.m.DuplexEngine(ctx, "haru")
	if err != nil {
		t.Fatal(err)
	}
	if st.MemoryBytes != 7<<30 || !st.CanLoad {
		t.Fatalf("an engine with no stored figure is described by the catalog's estimate: %+v", st)
	}
	list, err := e.m.DuplexEngines(ctx)
	if err != nil || len(list) != 1 || list[0].MemoryBytes != 7<<30 {
		t.Fatalf("the list says the same: %+v, %v", list, err)
	}
	if lc.calls.Load() == 0 {
		t.Fatal("the estimate was never asked for")
	}
	if n := lc.held.Load(); n != 0 {
		t.Fatalf("the catalog estimate (it can reload the snapshot) was read %d times while the pool lock was held", n)
	}

	// The memory gate uses the same estimate, still without the lock.
	e.free = 1 << 30
	st, err = e.m.DuplexEngine(ctx, "haru")
	if err != nil {
		t.Fatal(err)
	}
	if st.CanLoad || st.ReasonCode != ReasonCodeNotEnoughMemory {
		t.Fatalf("7 GiB does not fit in 1 GiB free: %+v", st)
	}
	if n := lc.held.Load(); n != 0 {
		t.Fatalf("the fit gate asked the catalog %d times under the lock", n)
	}
}

func TestDuplexStatus_DoesNotAskTheCatalogForARunningEngineWhoseMemoryIsKnown(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	lc := &lockCheckCatalog{fakeCatalog: e.cat, m: e.m}
	e.m.d.Catalog = lc
	e.cat.est["haru-4b"] = 7 << 30
	e.addDuplex(t, "haru", "haru-4b")
	e.m.mu.Lock()
	r := e.m.rec("s1")
	r.state, r.occupant, r.memory = StateRunning, "haru", 2<<30
	e.m.mu.Unlock()

	st, err := e.m.DuplexEngine(ctx, "haru")
	if err != nil {
		t.Fatal(err)
	}
	if st.State != EngineReady || st.MemoryBytes != 2<<30 {
		t.Fatalf("a running engine reports what it uses: %+v", st)
	}
	if n := lc.calls.Load(); n != 0 {
		t.Fatalf("the estimate is thrown away for a running engine, yet the catalog was asked %d times", n)
	}
}

func TestDuplexStatus_AFailedLoadIsForgottenOnceTheEngineLoadsAndStopsAgain(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	e.health(8100, true)
	e.duplexEngine(t, "haru")
	e.m.mu.Lock()
	e.m.duplexLoadErr["haru"] = "exec format error" // an earlier background load failed
	e.m.mu.Unlock()
	if st, err := e.m.DuplexEngine(ctx, "haru"); err != nil || st.Err != "exec format error" {
		t.Fatalf("while it is off the failure is shown: %+v, %v", st, err)
	}

	// The engine is later loaded by another route (a session resolve, the supervisor), not by LoadDuplex.
	if _, err := e.m.Ensure(ctx, "haru"); err != nil {
		t.Fatal(err)
	}
	if err := e.m.Unload(ctx, "s1"); err != nil {
		t.Fatal(err)
	}
	st, err := e.m.DuplexEngine(ctx, "haru")
	if err != nil {
		t.Fatal(err)
	}
	if st.State != EngineOff || st.Err != "" {
		t.Fatalf("a failure that a later load has outlived must not reappear after a stop: %+v", st)
	}
}

// Started tells a caller whether its LoadDuplex call began a start (finding #22): true for the call that starts it, false for one that finds it already
// loading, and never set by a status read.
func TestLoadDuplex_StartedIsTrueOnlyForTheCallThatBeganTheStart(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	e.health(8100, false) // it never becomes healthy while we look
	e.duplexEngine(t, "haru")

	first, err := e.m.LoadDuplex(ctx, "haru")
	if err != nil {
		t.Fatal(err)
	}
	if first.State != EngineLoading || !first.Started {
		t.Fatalf("the call that starts a load says so: %+v", first)
	}
	// Hold the engine in the loading state, as it is while the first call's start is in flight.
	e.m.mu.Lock()
	r := e.m.rec("s1")
	r.state, r.occupant = StateStarting, "haru"
	e.m.mu.Unlock()
	again, err := e.m.LoadDuplex(ctx, "haru")
	if err != nil {
		t.Fatal(err)
	}
	if again.State != EngineLoading || again.Started {
		t.Fatalf("a call that finds the engine already loading started nothing: %+v", again)
	}
	if st, err := e.m.DuplexEngine(ctx, "haru"); err != nil || st.Started {
		t.Fatalf("a status read never claims to have started anything: %+v, %v", st, err)
	}
}
