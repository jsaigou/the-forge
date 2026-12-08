// SPDX-License-Identifier: Apache-2.0

package specialist

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jsaigou/the-forge/internal/store"
)

// Duplex engine administration (ADR-0029 follow-up, docs/smith-radiance-coverage-plan.md part B). A speech-to-speech session used to load its engine
// silently as a side effect of resolving it. A consumer that wants to ask the user first needs two things the lease API does not give: to read what state
// each duplex engine is in and whether it could load right now, and to start a load that takes no lease (nobody is talking yet, so nothing should be
// pinned). Neither changes the pool's rules: a load placed here goes through the same Ensure, the same eviction rules and the same memory gate, and an
// engine loaded this way is idle until a session leases it, so the idle-unload rule applies to it as it does to any on-demand member.

// Engine states reported by DuplexEngines.
const (
	EngineOff     = "off"     // not running; may or may not be loadable (see CanLoad)
	EngineLoading = "loading" // a start is in flight
	EngineReady   = "ready"   // running and healthy
	EngineFailed  = "failed"  // its last start failed (Err says why); a new attempt is allowed
)

// Reason codes of an engine that cannot load right now. They are stable: consumers map them to their own wording.
const (
	ReasonCodeDisabled         = "disabled"          // switched off in the pool
	ReasonCodeStopped          = "stopped"           // stopped by the operator; only an explicit load in the Forge clears it
	ReasonCodeUnloading        = "unloading"         // it is being stopped; try again in a moment
	ReasonCodeNoRoom           = "no_room"           // no free slot and nothing may be evicted (see Blockers)
	ReasonCodeNotEnoughMemory  = "not_enough_memory" // a slot exists but the engine would not fit in the free GPU memory
	ReasonCodeUnavailableOther = "unavailable"       // anything else the placement refused
)

// Why a slot's occupant cannot be evicted to make room.
const (
	BlockAlwaysOn     = "always_on"     // an always-on member (or one reserving the slot)
	BlockLeased       = "leased"        // a request holds a lease on it
	BlockBusy         = "busy"          // a request is in flight on it
	BlockRecentlyUsed = "recently_used" // not idle long enough yet; it becomes evictable after the idle-unload time
	BlockStarting     = "starting"      // a start or stop is in flight on the slot
)

// EngineBlocker is one occupant that stands in the way of a load.
type EngineBlocker struct {
	Slot     string
	Occupant string
	Why      string
}

// EngineStatus is one duplex engine as a consumer needs to see it.
type EngineStatus struct {
	Name  string
	Slot  string // where it runs now ("" when off)
	State string // EngineOff | EngineLoading | EngineReady | EngineFailed
	// MemoryBytes is what the engine uses (running) or is expected to need (not running); 0 when unknown.
	MemoryBytes int64
	CanLoad     bool
	// ReasonCode and Reason are set when CanLoad is false for an engine that is not running.
	ReasonCode string
	Reason     string
	Blockers   []EngineBlocker
	// RetryAfter is when the blockers are expected to have cleared, when that can be said (no_room).
	RetryAfter time.Duration
	// Leases is how many sessions hold the engine now.
	Leases int
	// Err is the last start failure (state failed, or off after a load that could not be placed).
	Err string
	// Started is set only on the answer of a LoadDuplex call that itself began a start. It is false for an engine that was already loading or running,
	// so a caller can tell "I started it" from "it was already underway" (for example to audit only real starts). Status reads never set it.
	Started bool
}

// LoadBlockedError is returned by LoadDuplex when the engine cannot be placed right now. Status carries the reason and the blockers.
type LoadBlockedError struct{ Status EngineStatus }

func (e *LoadBlockedError) Error() string {
	return fmt.Sprintf("duplex engine %s cannot load now: %s", e.Status.Name, e.Status.Reason)
}

// duplexLoadBudget bounds a background load, an engine start included (the longest launch health timeout is 120 s).
const duplexLoadBudget = 3 * time.Minute

// DuplexEngines lists every pool member that serves the duplex function, with its state and whether it could load now.
func (m *Manager) DuplexEngines(ctx context.Context) ([]EngineStatus, error) {
	list, err := m.d.Store.ListOccupants(ctx)
	if err != nil {
		return nil, err
	}
	occ := map[string]store.Occupant{}
	for _, o := range list {
		occ[o.Name] = o
	}
	busy := m.busyMembers(ctx, occ) // network probes: before the lock
	var duplex []store.Occupant
	for _, o := range list {
		if serves(o, store.FnDuplex) {
			duplex = append(duplex, o)
		}
	}
	free, est := m.duplexProbes(ctx, duplex)
	out := []EngineStatus{}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, o := range duplex {
		out = append(out, m.duplexStatusLocked(o, occ, busy, free, est))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// duplexProbes does, outside m.mu, the slow reads a status needs, and only the ones it needs. This read is polled by every open talk-studio page (every
// 10 s, every 1.5 s while an engine loads), so it must stay cheap:
//   - the free-memory probe (in the daemon a live D-Bus and DB read) is only used when an engine is judged for placement, i.e. when it is not already
//     running or loading, so it is skipped when no listed engine needs it, as Ensure skips it for a running member;
//   - the catalog's weight estimate (it can reload the catalog snapshot or stat model files) is only needed for an engine with no stored memory figure
//     whose status will not be overridden by what it uses while running.
//
// A short look at the pool decides what is needed. State can change before the judging pass takes the lock again; the worst case is a status that
// reports an unknown memory figure (0) or judges placement without a free-memory figure (no gate, as when there is no probe), for one poll.
func (m *Manager) duplexProbes(ctx context.Context, duplex []store.Occupant) (free int64, est map[string]int64) {
	needFree := false
	var needEst []store.Occupant
	m.mu.Lock()
	for _, o := range duplex {
		running := false
		if slot := m.slotOf(o.Name); slot != "" {
			r := m.slots[slot]
			running = r.state == StateRunning && r.memory > 0
		}
		if o.MemoryBytes == 0 && o.Kind == KindCatalogConfig && m.d.Catalog != nil && !running {
			needEst = append(needEst, o)
		}
		if m.reachesPlacementLocked(o) {
			needFree = true
		}
	}
	m.mu.Unlock()
	free = -1
	if needFree {
		free = m.freeBytesProbe()
	}
	est = map[string]int64{}
	for _, o := range needEst {
		est[o.Name] = m.d.Catalog.EstimateBytes(ctx, o.Params["config"])
	}
	return free, est
}

// reachesPlacementLocked reports whether duplexStatusLocked will judge o with a dry-run placement (caller holds m.mu): it is not running, loading or
// being unloaded, and it is enabled and not stopped by the operator.
func (m *Manager) reachesPlacementLocked(o store.Occupant) bool {
	if m.duplexStarting[o.Name] {
		return false // already claimed by a load in flight: reported as loading, never placed again
	}
	if slot := m.slotOf(o.Name); slot != "" {
		switch m.slots[slot].state {
		case StateRunning, StateStarting, StateStopping:
			return false
		}
	}
	return o.Enabled && !o.Stopped
}

// freeBytesProbe reads the free-memory probe, or -1 when there is none. It must not run under m.mu (in the daemon it asks this manager for ReservedBytes).
func (m *Manager) freeBytesProbe() int64 {
	if m.d.FreeBytes == nil {
		return -1
	}
	return m.d.FreeBytes()
}

// duplexStatusLocked judges one engine (caller holds m.mu; busy, free and the catalog estimates were read before the lock, see duplexProbes).
func (m *Manager) duplexStatusLocked(o store.Occupant, occ map[string]store.Occupant, busy map[string]bool, free int64, est map[string]int64) EngineStatus {
	st := EngineStatus{Name: o.Name, MemoryBytes: o.MemoryBytes, Err: m.duplexLoadErr[o.Name]}
	need := o.MemoryBytes
	if need == 0 {
		need = est[o.Name] // 0 when the catalog has no figure (or none was needed)
		st.MemoryBytes = need
	}
	if slot := m.slotOf(o.Name); slot != "" {
		r := m.slots[slot]
		switch r.state {
		case StateRunning:
			st.State, st.Slot, st.CanLoad, st.Err = EngineReady, slot, true, ""
			st.Leases = m.leaseCountLocked(slot)
			if r.memory > 0 {
				st.MemoryBytes = r.memory
			}
			return st
		case StateStarting:
			st.State, st.Slot, st.CanLoad, st.Err = EngineLoading, slot, true, ""
			return st
		case StateStopping:
			st.State = EngineOff
			st.ReasonCode, st.Reason = ReasonCodeUnloading, "it is being unloaded; try again in a moment"
			return st
		case StateFailed:
			st.State, st.Err = EngineFailed, r.err
		}
	}
	// A start LoadDuplex has claimed but Ensure has not yet recorded (it is still probing ports) is loading, whatever an earlier failed attempt left.
	if m.duplexStarting[o.Name] {
		st.State, st.CanLoad, st.Err = EngineLoading, true, ""
		return st
	}
	if st.State == "" {
		st.State = EngineOff
	}
	switch {
	case !o.Enabled:
		st.ReasonCode, st.Reason = ReasonCodeDisabled, "it is switched off in the Forge Engines tab"
		return st
	case o.Stopped:
		st.ReasonCode, st.Reason = ReasonCodeStopped, ReasonStopped
		return st
	}
	// A dry run of the placement a real load would make: the same place(), the same memory gate.
	slot, victim, perr := m.place(o, occ, busy)
	if perr == nil {
		perr = m.fitNeed(o, slot, victim, free, need)
	}
	var full *PoolFullError
	var unavail *UnavailableError
	switch {
	case perr == nil:
		st.CanLoad = true
	case errors.As(perr, &full):
		st.ReasonCode = ReasonCodeNoRoom
		st.Reason = "there is no free slot and nothing in the pool may be unloaded to make room"
		st.Blockers = m.blockersLocked(occ, busy, o.Name)
		st.RetryAfter = full.RetryAfter
	case errors.As(perr, &unavail):
		st.ReasonCode, st.Reason = ReasonCodeUnavailableOther, unavail.Reason
		if strings.HasPrefix(unavail.Reason, "not enough GPU memory") {
			st.ReasonCode = ReasonCodeNotEnoughMemory
		}
	default:
		st.ReasonCode, st.Reason = ReasonCodeUnavailableOther, perr.Error()
	}
	return st
}

// blockersLocked lists, slot by slot, who holds the pool and why it cannot be evicted for `except` (caller holds m.mu). It is the structured form of
// PoolFullError.Holders and applies the same rules place() applies.
func (m *Manager) blockersLocked(occ map[string]store.Occupant, busy map[string]bool, except string) []EngineBlocker {
	idle := m.d.IdleUnload()
	now := m.d.Now()
	out := []EngineBlocker{}
	for _, s := range m.slotNames() {
		r := m.rec(s)
		switch r.state {
		case StateEmpty:
			// A free slot is only a blocker when it is reserved for an always-on member (place() skips it for everyone else).
			if reserved(occ, s, except) {
				name := ""
				for _, o := range occ {
					if o.Enabled && o.Policy == store.PolicyAlwaysOn && o.HomeSlot == s && o.Name != except {
						name = o.Name
						break
					}
				}
				out = append(out, EngineBlocker{Slot: s, Occupant: name, Why: BlockAlwaysOn})
			}
		case StateStarting, StateStopping:
			out = append(out, EngineBlocker{Slot: s, Occupant: r.occupant, Why: BlockStarting})
		case StateRunning:
			g, known := occ[r.occupant]
			switch {
			case !known || g.Policy != store.PolicyOnDemand:
				out = append(out, EngineBlocker{Slot: s, Occupant: r.occupant, Why: BlockAlwaysOn})
			case m.leaseCountLocked(s) > 0:
				out = append(out, EngineBlocker{Slot: s, Occupant: r.occupant, Why: BlockLeased})
			case busy[s]:
				out = append(out, EngineBlocker{Slot: s, Occupant: r.occupant, Why: BlockBusy})
			case now.Sub(r.lastUse) < idle:
				out = append(out, EngineBlocker{Slot: s, Occupant: r.occupant, Why: BlockRecentlyUsed})
			}
		}
	}
	return out
}

// duplexOccupant finds the named duplex engine (the function's default for an empty name). ErrNoMatch, ErrNotFound, or *UnavailableError for a member
// that does not serve duplex; never another member.
func (m *Manager) duplexOccupant(ctx context.Context, name string) (store.Occupant, error) {
	if name == "" {
		defaults, err := m.d.Store.Defaults(ctx)
		if err != nil {
			return store.Occupant{}, err
		}
		if name = defaults[store.FnDuplex]; name == "" {
			return store.Occupant{}, ErrNoMatch
		}
	}
	o, err := m.d.Store.OccupantByName(ctx, name)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return store.Occupant{}, ErrNotFound
	case err != nil:
		return store.Occupant{}, err
	case !serves(o, store.FnDuplex):
		return store.Occupant{}, &UnavailableError{Occupant: name, Reason: fmt.Sprintf("it serves %v, not %s", o.Functions, store.FnDuplex)}
	}
	return o, nil
}

// DuplexEngine returns one engine's status (see duplexOccupant for the errors).
func (m *Manager) DuplexEngine(ctx context.Context, name string) (EngineStatus, error) {
	o, err := m.duplexOccupant(ctx, name)
	if err != nil {
		return EngineStatus{}, err
	}
	occ := m.occupantsByName(ctx)
	busy := m.busyMembers(ctx, occ)
	free, est := m.duplexProbes(ctx, []store.Occupant{o})
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.duplexStatusLocked(o, occ, busy, free, est), nil
}

// claimDuplexStart marks name's background load as claimed, atomically under the pool lock, and reports whether the caller won the claim. A caller that
// loses must not start a load of its own and must not report one as started. Winning clears the engine's last recorded failure, as a new attempt does.
// The claim is released by the goroutine LoadDuplex starts, on every way out of it.
func (m *Manager) claimDuplexStart(name string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.duplexStarting == nil {
		m.duplexStarting = map[string]bool{}
	}
	if m.duplexStarting[name] {
		return false
	}
	m.duplexStarting[name] = true
	delete(m.duplexLoadErr, name)
	return true
}

// LoadDuplex starts loading the named duplex engine and returns at once; progress is read with DuplexEngine. It takes no lease: nobody is talking yet,
// so nothing is pinned, and the engine is evictable by the usual idle rule until a session leases it.
//
// The placement is judged first, with the same rules a real load applies. An engine that is already loading or running is reported as it is. One that
// cannot be placed right now returns *LoadBlockedError carrying the blockers (nothing is started). One that is disabled or stopped by the operator returns
// *UnavailableError, as a resolve does. A start that fails afterwards leaves its reason in the engine's status.
func (m *Manager) LoadDuplex(ctx context.Context, name string) (EngineStatus, error) {
	o, err := m.duplexOccupant(ctx, name)
	if err != nil {
		return EngineStatus{}, err
	}
	if !o.Enabled {
		return EngineStatus{}, &UnavailableError{Occupant: o.Name, Reason: ReasonDisabled}
	}
	if o.Stopped {
		return EngineStatus{}, &UnavailableError{Occupant: o.Name, Reason: ReasonStopped}
	}
	st, err := m.DuplexEngine(ctx, o.Name)
	if err != nil {
		return EngineStatus{}, err
	}
	switch {
	case st.State == EngineReady || st.State == EngineLoading:
		return st, nil
	case !st.CanLoad:
		return st, &LoadBlockedError{Status: st}
	}
	// Claim the start NOW, under the lock, before anything slow runs. The status read above was taken before any start was recorded, and Ensure only
	// records StateStarting after it has probed ports; two quick calls would both have seen "off, can load" and both answered Started. Only the call
	// that wins the claim starts the load and reports Started; the other reports the engine as loading (second review, finding 3).
	if !m.claimDuplexStart(o.Name) {
		st.State = EngineLoading
		return st, nil
	}
	go func() {
		var lerr error
		var panicked any
		// The claim is released on every way out, in the same critical section that records a failure, so a status read never sees the engine as
		// free while its failure is still unrecorded: normal return, an Ensure error, or a panic.
		defer func() {
			panicked = recover()
			switch {
			case panicked != nil:
				m.logf("duplex load of %s panicked: %v", o.Name, panicked)
			case lerr != nil:
				m.logf("duplex load of %s failed: %v", o.Name, lerr)
			}
			m.mu.Lock()
			switch {
			case panicked != nil:
				m.duplexLoadErr[o.Name] = fmt.Sprintf("the load stopped unexpectedly: %v", panicked)
			case lerr != nil:
				m.duplexLoadErr[o.Name] = lerr.Error()
			}
			delete(m.duplexStarting, o.Name)
			m.mu.Unlock()
		}()
		// Its own context: the caller returned long ago, and a load nobody waits for must still finish (or fail visibly).
		lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), duplexLoadBudget)
		defer cancel()
		_, lerr = m.Ensure(lctx, o.Name)
	}()
	st.State, st.Started = EngineLoading, true
	return st, nil
}
