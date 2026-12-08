// SPDX-License-Identifier: Apache-2.0

// Package sched ports forge/scheduler.py + docs/scheduler.md: on-demand
// ensure_loaded, the priority queue with queue-jump, reservations (including
// ComfyUI as a reservable resource), and idle-/reservation-aware
// smallest-footprint-first eviction. Phase 5 implements it in-process behind
// one mutex, persisting to store for restart recovery. slots.json,
// queue.json, and all FileLock use are deleted by design.
//
// The Scheduler interface and types below are Contract 2 — frozen; additive
// changes go through the Phase 9 integration owner. JSON-facing shapes
// mirror Contract 1 (docs/v5-api-contract.md).
package sched

import (
	"context"
	"time"

	"github.com/jsaigou/the-forge/internal/memledger"
)

// Scheduler is consumed by httpapi (track C), the a0 router (track D). (An
// MCP server was a third consumer until it was removed on 2026-12-03.)
type Scheduler interface {
	// EnsureLoaded returns immediately if model is already loaded,
	// otherwise places/queues a load. requested_by identity drives
	// reservation ownership and priority.
	EnsureLoaded(ctx context.Context, req EnsureRequest) (Ticket, error)

	// Unload evicts one slot (or "all") through the scheduler so queue and
	// reservation state stay consistent.
	Unload(ctx context.Context, slot, requestedBy string) error

	// Status mirrors GET /api/v1/scheduler/status (Contract 1).
	Status() Status

	// Config / SetConfig mirror GET/PUT /api/v1/scheduler/config. Runtime
	// tunables persist to the store (settings table), not the config file.
	Config() Config
	SetConfig(Config) error

	// Reservation CRUD, mirroring /api/v1/reservations. Cancel/Update
	// enforce allow_agent_* flags against requestedBy identity kind.
	Reservations() []Reservation
	CreateReservation(ctx context.Context, r Reservation) error
	UpdateReservation(ctx context.Context, label string, r Reservation) error
	CancelReservation(ctx context.Context, label, requestedBy string) error

	// LoadStatus answers "what is model doing right now" without blocking
	// or mutating scheduler state (Sprint 1, a0 load visibility, 2026-08-27).
	// Distinct from EnsureLoaded: this never queues, never places, never
	// loads — a pure snapshot read a consumer can poll from a second
	// connection while its own chat request blocks inside EnsureLoaded.
	LoadStatus(model string) LoadState

	// CouldLoad answers "would EnsureLoaded(model) succeed right now, and
	// what would it have to evict?" without loading, unloading, or queuing
	// anything (performance-level routing, Sprint P2, 2026-09-13). See
	// Placement's and CouldLoad's own doc comments (place.go) for the
	// terminal-vs-retryable distinction and the one gap it can't see (the
	// engine's same-weights sibling guard, below place()).
	CouldLoad(ctx context.Context, model string, horizon time.Duration) (Placement, error)
}

// LoadState mirrors GET /v1/load-status?model=... on the a0 listener.
// Model-keyed rather than ticket-keyed: a consumer only ever knows the
// model name it asked for — ticket IDs are internal and don't survive
// EnsureLoaded's return (queue.go's dequeue deletes the row on every
// return path, success or failure). State resolution order: currently
// loaded > actively queued/loading > a short-lived memory of the last
// terminal outcome > "idle" (never requested, or too long ago to still be
// relevant).
type LoadState struct {
	Model         string        `json:"model"`
	State         string        `json:"state"` // "loaded"|"loading"|"queued"|"idle"|"failed"
	QueuePosition int           `json:"queue_position,omitempty"`
	Slot          string        `json:"slot,omitempty"`
	Reason        RefusalReason `json:"reason,omitempty"`
	Message       string        `json:"message,omitempty"`
	// Since is a pointer so an unknown/not-applicable time (the currently-
	// loaded case, which doesn't track when the load happened) omits
	// cleanly instead of marshaling as time.Time's zero value
	// ("0001-01-01T00:00:00Z") — a real, once-live wart in this API found
	// during Sprint 1's own verification pass, fixed before it had any
	// consumers.
	Since *time.Time `json:"since,omitempty"`
}

// EnsureRequest asks for a model to be available.
type EnsureRequest struct {
	Model       string
	RequestedBy string // key name / username / "a0"
	TargetSlot  string // "" = scheduler chooses
	SmallJob    bool   // eligible for priority queue-jump
	Priority    int
}

// Ticket mirrors the queue entries in scheduler status (Contract 1:
// QueueTicket).
type Ticket struct {
	TicketID    string
	Model       string
	RequestedBy string
	TargetSlot  string // "" = unassigned
	Status      string // "loaded" | "queued" | "loading" | "failed" | ...
	SmallJob    bool
	EnqueuedAt  time.Time

	// Reason/Message carry the most recent retryable blocker while queued
	// (Sprint 1, a0 load visibility) — set from place()'s RefusalReason
	// when a placement attempt can't proceed yet, so a live poll of the
	// queue sees WHY a ticket is stuck instead of just its bare status.
	// Both are "" when nothing has refused this ticket (e.g. still waiting
	// its turn) or on success.
	Reason  RefusalReason `json:"reason,omitempty"`
	Message string        `json:"message,omitempty"`
}

// Status mirrors GET /api/v1/scheduler/status.
type Status struct {
	Slots       map[string]string // slot -> mode ("" = empty)
	SlotLabels  map[string]string
	IdleSeconds map[string]*float64 // nil = unknown/empty
	// SlotMemoryBytes is each occupied slot's real live GPU footprint
	// (collector.SlotState.MemoryBytes — VRAM+GTT via fdinfo, includes KV
	// cache), 0/absent for empty slots or when the probe couldn't read it.
	SlotMemoryBytes map[string]int64
	// UnitMemoryBytes is the NON-slot watched units' real GPU footprints by
	// unit name (S2 attribution: ComfyUI, always-on services, compressor
	// proxies — whoever holds GTT while no slot does). Units with 0 bytes or
	// unknown state are absent. Slot units never appear here — their figures
	// live in SlotMemoryBytes so consumers can sum both maps without
	// double-counting.
	UnitMemoryBytes map[string]int64
	MemoryBudget    Budget
	Queue           []Ticket
}

// Budget mirrors memory_budget in scheduler status. A1 bytes retrofit:
// fields are bytes (were MB). engine.Budget and this struct stay in lockstep.
type Budget struct {
	TotalBytes int64
	UsedBytes  int64
	// FreeBytes is what a new model load may still claim: the smallest bound of the host-memory ledger (Ledger.Free).
	FreeBytes int64
	// Ledger is the declared partition behind FreeBytes (internal/memledger); zero when the collector has not yet produced one.
	Ledger memledger.Ledger
}

// Config mirrors GET/PUT /api/v1/scheduler/config (Contract 1), defaults per
// validators.SchedulerConfigRequest.
type Config struct {
	IdleUnloadS            int `json:"idle_unload_s"`
	SmallJobTokenThreshold int `json:"small_job_token_threshold"`
	PriorityJumpCap        int `json:"priority_jump_cap"`
	ReservationSoonMin     int `json:"reservation_soon_min"`

	// ComfyUIEvictable is the operator opt-out for stopping the deployment's
	// ComfyUI service when a load needs its memory (S1, feedback F3). Nil
	// means "not set" → enabled: pre-S1 stored configs lack the field, and
	// an absent field must not silently flip the default off. Explicit
	// false is the opt-out.
	ComfyUIEvictable *bool `json:"comfyui_evictable,omitempty"`
}

// ComfyEvictable resolves the opt-out (default on).
func (c Config) ComfyEvictable() bool {
	return c.ComfyUIEvictable == nil || *c.ComfyUIEvictable
}

// DefaultConfig returns the documented defaults.
func DefaultConfig() Config {
	return Config{
		IdleUnloadS:            180,
		SmallJobTokenThreshold: 1500,
		PriorityJumpCap:        2,
		ReservationSoonMin:     10,
	}
}

// Reservation mirrors the /api/v1/reservations entries (Contract 1). Scope
// is "bay" | "whole_box" | "comfyui"; Bay is set iff scope == "bay".
type Reservation struct {
	Label                  string
	Model                  string
	Start                  time.Time
	End                    time.Time
	Scope                  string
	Bay                    string // "" unless Scope == "bay"
	CreatedBy              string
	AllowAgentReschedule   bool
	AllowAgentCancellation bool
}

// Stub is a compile-time placeholder Scheduler for tracks C/D and Phase 7.
type Stub struct {
	Cfg Config
}

var _ Scheduler = (*Stub)(nil)

func (s *Stub) EnsureLoaded(_ context.Context, req EnsureRequest) (Ticket, error) {
	return Ticket{
		TicketID:    "stub",
		Model:       req.Model,
		RequestedBy: req.RequestedBy,
		TargetSlot:  req.TargetSlot,
		Status:      "loaded",
		SmallJob:    req.SmallJob,
		EnqueuedAt:  time.Now(),
	}, nil
}

func (s *Stub) Unload(context.Context, string, string) error { return nil }

func (s *Stub) Status() Status {
	return Status{
		Slots:       map[string]string{},
		SlotLabels:  map[string]string{},
		IdleSeconds: map[string]*float64{},
	}
}

func (s *Stub) Config() Config {
	if s.Cfg == (Config{}) {
		return DefaultConfig()
	}
	return s.Cfg
}

func (s *Stub) SetConfig(c Config) error { s.Cfg = c; return nil }

func (s *Stub) Reservations() []Reservation { return nil }

func (s *Stub) CreateReservation(context.Context, Reservation) error { return nil }

func (s *Stub) UpdateReservation(context.Context, string, Reservation) error { return nil }

func (s *Stub) CancelReservation(context.Context, string, string) error { return nil }

func (s *Stub) LoadStatus(model string) LoadState { return LoadState{Model: model, State: "idle"} }

func (s *Stub) CouldLoad(context.Context, string, time.Duration) (Placement, error) {
	return Placement{Slot: "stub"}, nil
}
