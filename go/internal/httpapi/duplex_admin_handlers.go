// SPDX-License-Identifier: Apache-2.0

package httpapi

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/jsaigou/the-forge/internal/specialist"
)

// Duplex engine state and a lease-free load (docs/smith-radiance-coverage-plan.md part B). talk-studio asks the user before it loads a speech-to-speech
// engine: it reads the state here, and starts the load here, instead of loading as a side effect of starting a session. Both calls are reachable with a
// duplex-scoped key. The pool's rules are unchanged: a load goes through the same placement, eviction and memory rules a resolve does.

type duplexBlockerJSON struct {
	Slot     string `json:"slot"`
	Occupant string `json:"occupant"`
	Why      string `json:"why"` // always_on | leased | busy | recently_used | starting
}

type duplexEngineJSON struct {
	Name        string              `json:"name"`
	Slot        string              `json:"slot,omitempty"`
	State       string              `json:"state"` // off | loading | ready | failed
	MemoryBytes int64               `json:"memory_bytes"`
	CanLoad     bool                `json:"can_load"`
	ReasonCode  string              `json:"reason_code,omitempty"` // disabled | stopped | unloading | no_room | not_enough_memory | unavailable
	Reason      string              `json:"reason,omitempty"`
	Blockers    []duplexBlockerJSON `json:"blockers"`
	RetryAfterS int                 `json:"retry_after_s,omitempty"`
	Leases      int                 `json:"leases"`
	Error       string              `json:"error,omitempty"` // the last start failure
}

func duplexEngineView(e specialist.EngineStatus) duplexEngineJSON {
	out := duplexEngineJSON{Name: e.Name, Slot: e.Slot, State: e.State, MemoryBytes: e.MemoryBytes, CanLoad: e.CanLoad, ReasonCode: e.ReasonCode, Reason: e.Reason,
		Blockers: []duplexBlockerJSON{}, RetryAfterS: int(e.RetryAfter / time.Second), Leases: e.Leases, Error: e.Err}
	for _, b := range e.Blockers {
		out.Blockers = append(out.Blockers, duplexBlockerJSON{Slot: b.Slot, Occupant: b.Occupant, Why: b.Why})
	}
	return out
}

// handleDuplexEngines reports every duplex engine's state and whether it could load now. Read-only: it never loads anything.
func (s *Server) handleDuplexEngines(w http.ResponseWriter, r *http.Request) {
	da, ok := s.duplexAdmin(w)
	if !ok {
		return
	}
	list, err := da.DuplexEngines(r.Context())
	if err != nil {
		s.writeSpecialistError(w, err)
		return
	}
	out := make([]duplexEngineJSON, 0, len(list))
	own := map[string]bool{}
	for _, e := range list {
		out = append(out, duplexEngineView(e))
		if e.Slot != "" {
			own[e.Slot] = true
		}
	}
	resp := map[string]any{"engines": out}
	// What else is using the GPU, so a consumer can warn that a duplex engine may stutter. Additive: a client that does not know "gpu" ignores it, and it is
	// left out (not an error) when the collector has no snapshot yet.
	if s.deps.Snapshots != nil {
		if gpu := buildDuplexGPU(duplexGPUInput{Snap: s.deps.Snapshots.Current(), Now: time.Now(), Exclude: own, ComfyUnit: s.comfyUnitName(r.Context())}); gpu != nil {
			resp["gpu"] = gpu
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, resp)
}

// handleDuplexLoad starts loading a duplex engine WITHOUT a lease and returns at once: 202 with state loading, or 200 when it is already running.
// Progress is read from handleDuplexEngines. When the pool's rules leave no way to make room, nothing is started: it answers 409 duplex_load_blocked with
// who blocks and why, and raises a notification so the operator hears that a load was refused.
func (s *Server) handleDuplexLoad(w http.ResponseWriter, r *http.Request) {
	da, ok := s.duplexAdmin(w)
	if !ok {
		return
	}
	var b duplexResolveBody
	if fields := decodeJSONBody(r, &b); fields != nil {
		writeValidationError(w, fields)
		return
	}
	if len(b.Engine) > 128 {
		writeValidationErrorCodes(w, map[string]string{"engine": "too long (at most 128 characters)"}, map[string]string{"engine": "too_large"})
		return
	}
	st, err := da.LoadDuplex(r.Context(), b.Engine)
	var blocked *specialist.LoadBlockedError
	if errors.As(err, &blocked) {
		v := duplexEngineView(blocked.Status)
		s.audit(r, identity(r).Name, "duplex_load_blocked", blocked.Status.Name, blocked.Status.ReasonCode)
		s.notifyDuplexLoadBlocked(r.Context(), blocked.Status)
		if blocked.Status.RetryAfter > 0 {
			w.Header().Set("Retry-After", fmt.Sprintf("%d", int(blocked.Status.RetryAfter/time.Second)+1))
		}
		transient := blocked.Status.ReasonCode == specialist.ReasonCodeNoRoom || blocked.Status.ReasonCode == specialist.ReasonCodeUnloading
		writeErrorCode(w, http.StatusConflict, "duplex_load_blocked", map[string]any{
			"engine": blocked.Status.Name, "reason": blocked.Status.Reason, "reason_code": blocked.Status.ReasonCode, "blockers": v.Blockers,
			"retry_after_s": v.RetryAfterS, "transient": transient,
		}, blocked.Error())
		return
	}
	if err != nil {
		s.writeDuplexError(w, err)
		return
	}
	status := http.StatusAccepted
	if st.State == specialist.EngineReady {
		status = http.StatusOK
	}
	// Audit what happened: a load that this call began. A repeated click while the engine is already loading starts nothing and a ready engine needs
	// nothing, so neither leaves a phantom "duplex_load" in the trail.
	if st.Started {
		s.audit(r, identity(r).Name, "duplex_load", st.Name, st.State)
	}
	writeJSON(w, status, duplexEngineView(st))
}

// DuplexLoadBlockedCode is the code of the notification raised when a duplex load is refused because nothing can be unloaded to make room.
const DuplexLoadBlockedCode = "DUPLEX_LOAD_BLOCKED"

// notifyDuplexLoadBlocked raises the operator notification for a refused load through the same store and event the alert sync uses. Its severity is warn:
// Smith opens investigations only for crit-class codes, and a refused load is the pool working as designed, which the operator should still hear about.
func (s *Server) notifyDuplexLoadBlocked(ctx context.Context, e specialist.EngineStatus) {
	if s.deps.Notifications == nil {
		return
	}
	var parts []string
	for _, b := range e.Blockers {
		parts = append(parts, fmt.Sprintf("%s %s: %s", b.Slot, b.Occupant, strings.ReplaceAll(b.Why, "_", " ")))
	}
	msg := fmt.Sprintf("Duplex engine %s was asked to load and could not: %s", e.Name, e.Reason)
	if len(parts) > 0 {
		msg += " (" + strings.Join(parts, "; ") + ")"
	}
	id, err := s.deps.Notifications.Upsert(ctx, DuplexLoadBlockedCode, "warn", e.Name, msg, DuplexLoadBlockedCode+":"+e.Name, time.Now())
	if err != nil {
		log.Printf("httpapi: duplex load of %s was refused and the notification could not be recorded: %v", e.Name, err)
		return
	}
	if s.deps.Publish != nil {
		s.deps.Publish.Publish(EventNotificationNew, map[string]any{"id": id, "code": DuplexLoadBlockedCode, "subject": e.Name, "message": msg})
	}
}
