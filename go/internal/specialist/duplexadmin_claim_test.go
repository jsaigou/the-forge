// SPDX-License-Identifier: Apache-2.0

package specialist

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jsaigou/the-forge/internal/engine"
)

// Second review, finding 3: Started was derived from a status read taken before the start was recorded, and Ensure only records StateStarting after it
// has probed ports, so two quick LoadDuplex calls could both see "off, can load", both launch a load and both answer Started (and both be audited).
// The start is now claimed under the pool lock before the goroutine runs.

// startingMarkers reports how many engines still hold a claimed start.
func (e *env) startingMarkers() int {
	e.m.mu.Lock()
	defer e.m.mu.Unlock()
	return len(e.m.duplexStarting)
}

// waitNoMarker waits for the background goroutine of a claimed load to release its claim.
func (e *env) waitNoMarker(t *testing.T) {
	t.Helper()
	for i := 0; i < 1000; i++ {
		if e.startingMarkers() == 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("a claimed start was never released (%d markers left)", e.startingMarkers())
}

func TestLoadDuplex_OnlyOneOfManyConcurrentCallsStarts(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	e.health(8100, true)
	e.duplexEngine(t, "haru")
	// Widen the window the bug lived in: every caller's status read (which probes ports) takes a moment while the engine still reads "off", so all of
	// them reach the point where they decide to start. Without the claim every one of them started.
	inner := e.m.d.Busy
	e.m.d.Busy = func(c context.Context, port int) bool { time.Sleep(25 * time.Millisecond); return inner(c, port) }

	const callers = 10
	var wg sync.WaitGroup
	statuses := make([]EngineStatus, callers)
	errs := make([]error, callers)
	start := make(chan struct{})
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			statuses[i], errs[i] = e.m.LoadDuplex(ctx, "haru")
		}(i)
	}
	close(start)
	wg.Wait()

	started := 0
	for i := range statuses {
		if errs[i] != nil {
			t.Fatalf("caller %d: %v", i, errs[i])
		}
		if statuses[i].State != EngineLoading && statuses[i].State != EngineReady {
			t.Errorf("caller %d must see the engine loading (or already ready), got %+v", i, statuses[i])
		}
		if statuses[i].Started {
			started++
		}
	}
	if started != 1 {
		t.Fatalf("exactly one of %d concurrent calls may report Started, got %d", callers, started)
	}
	e.waitEngine(t, "haru", func(s EngineStatus) bool { return s.State == EngineReady })
	e.waitNoMarker(t)
}

// The claim itself is atomic: of any number of callers that all decided to start, exactly one wins, whatever the timing between their status reads and
// the claim (the gap the concurrent test above can only hit by luck).
func TestClaimDuplexStart_OnlyTheFirstCallerWins(t *testing.T) {
	e := newEnv(t)
	e.m.mu.Lock()
	e.m.duplexLoadErr["haru"] = "an old failure"
	e.m.mu.Unlock()
	if !e.m.claimDuplexStart("haru") {
		t.Fatal("the first caller wins the claim")
	}
	e.m.mu.Lock()
	_, stale := e.m.duplexLoadErr["haru"]
	e.m.mu.Unlock()
	if stale {
		t.Error("winning the claim starts a new attempt and clears the last failure")
	}
	for i := 0; i < 20; i++ {
		if e.m.claimDuplexStart("haru") {
			t.Fatalf("caller %d must lose: the claim is held", i)
		}
	}
	if !e.m.claimDuplexStart("other") {
		t.Error("a claim is per engine")
	}
	// Under real concurrency: one winner among many.
	var wg sync.WaitGroup
	var mu sync.Mutex
	wins := 0
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if e.m.claimDuplexStart("racing") {
				mu.Lock()
				wins++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if wins != 1 {
		t.Fatalf("exactly one of 50 concurrent claims may win, got %d", wins)
	}
}

// A claimed start that has not been recorded by Ensure yet is reported as loading by every status read.
func TestDuplexStatus_AClaimedStartReadsAsLoading(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	e.health(8100, false)
	e.duplexEngine(t, "haru")
	e.m.mu.Lock()
	e.m.duplexStarting = map[string]bool{"haru": true}
	e.m.duplexLoadErr["haru"] = "an old failure"
	e.m.mu.Unlock()
	st, err := e.m.DuplexEngine(ctx, "haru")
	if err != nil {
		t.Fatal(err)
	}
	if st.State != EngineLoading || !st.CanLoad || st.Err != "" || st.Started {
		t.Fatalf("a claimed start reads as loading, with no stale error and no Started: %+v", st)
	}
	// ...and a LoadDuplex that finds the claim starts nothing.
	again, err := e.m.LoadDuplex(ctx, "haru")
	if err != nil || again.State != EngineLoading || again.Started {
		t.Fatalf("a call that finds the claim started nothing: %+v %v", again, err)
	}
}

// The claim is released on every way out of the goroutine: a failed start records its reason and leaves the engine free to be loaded again.
func TestLoadDuplex_AFailedStartReleasesTheClaimAndKeepsItsReason(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	e.health(8100, false)
	e.duplexEngine(t, "haru")
	e.sys.mu.Lock()
	e.sys.startErr["forge-pool@s1"] = errors.New("boom: the unit would not start")
	e.sys.mu.Unlock()
	st, err := e.m.LoadDuplex(ctx, "haru")
	if err != nil || !st.Started {
		t.Fatalf("the first call starts the load: %+v %v", st, err)
	}
	e.waitNoMarker(t)
	got, err := e.m.DuplexEngine(ctx, "haru")
	if err != nil {
		t.Fatal(err)
	}
	if got.State == EngineLoading || got.Err == "" {
		t.Fatalf("after the failure the engine is not loading and carries the reason: %+v", got)
	}
}

// panicSys makes the unit start panic, to prove the claim is released even then.
type panicSys struct{ engine.Systemd }

func (panicSys) Start(context.Context, string) error { panic("kaboom") }

func TestLoadDuplex_APanicInTheLoadReleasesTheClaim(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	e.health(8100, false)
	e.duplexEngine(t, "haru")
	e.m.d.Sys = panicSys{e.sys}
	st, err := e.m.LoadDuplex(ctx, "haru")
	if err != nil || !st.Started {
		t.Fatalf("the first call starts the load: %+v %v", st, err)
	}
	e.waitNoMarker(t) // a leaked claim would leave a later LoadDuplex answering "already loading" for ever
	e.m.mu.Lock()
	reason := e.m.duplexLoadErr["haru"]
	e.m.mu.Unlock()
	if reason == "" {
		t.Fatalf("a panicked load must record why, so the operator is not left guessing")
	}
	// NOT asserted: the slot's own state. Ensure has already recorded StateStarting before it calls the unit start and does not reset it when the start
	// panics (existing behaviour, outside this finding), so the status keeps reading "loading" through the slot record, not through the claim.
}
