// SPDX-License-Identifier: Apache-2.0

package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"sort"
	"sync"
	"time"

	"github.com/jsaigou/the-forge/internal/collector"
	"github.com/jsaigou/the-forge/internal/store"
)

// A speech-to-speech engine shares the GPU with everything else on the host, and it keeps real time only while nothing heavy runs beside it. Measured on
// ForgeHost (docs/duplex/haru-start-gap-investigation-2026-12-03.md, part 2): Haru alone had reply latency p50 77 ms, p95 90 ms, 0 of 450 frames over the 133 ms
// budget; beside a generating ROCm MoE model p50 97 ms with 1 frame late; beside a generating dense Vulkan 8B p50 145 ms, p95 228 ms and 89% of frames late,
// which sounds like stuttering and hesitation. talk-studio therefore shows an advisory when something else is generating. This file decides that from
// what the collector already knows; it adds no probe, endpoint, setting or schema. An idle loaded model was NOT measured, so it is reported as
// "loaded", never as "generating", and the page says nothing about it.

const (
	// GPULevelIdle: no inference slot holds a model and no other GPU job is seen.
	GPULevelIdle = "idle"
	// GPULevelLoaded: at least one model is loaded but none is generating (untested for its effect on a duplex engine).
	GPULevelLoaded = "loaded"
	// GPULevelGenerating: something other than the duplex engine is generating now.
	GPULevelGenerating = "generating"

	// duplexGPUGrace keeps a slot "generating" for a short while after its last sign of work. The collector scrapes about every 2 s and a gauge read can
	// miss a request that starts and ends between two scrapes (collector/run.go says so for the idle-eviction rule); three cycles avoid a flickering notice.
	duplexGPUGrace = 6 * time.Second

	// duplexGPUComfyBusyPct is the host GPU busy percentage at which an ACTIVE ComfyUI unit is taken to be generating. There is no per-process compute
	// signal, so this is an inference, and weaker than the slot rule: Haru alone measured about 54% busy, a generating model 99 to 100%.
	duplexGPUComfyBusyPct = 80.0
)

type duplexGPUSourceJSON struct {
	Kind       string `json:"kind"` // llm | comfyui
	Name       string `json:"name"`
	Slot       string `json:"slot,omitempty"`
	Generating bool   `json:"generating"`
}

type duplexGPUJSON struct {
	Busy    bool                  `json:"busy"`  // true exactly when level is "generating"
	Level   string                `json:"level"` // idle | loaded | generating
	Sources []duplexGPUSourceJSON `json:"sources"`
}

type duplexGPUInput struct {
	Snap *collector.Snapshot
	Now  time.Time
	// Exclude names slots that belong to the duplex engines themselves, so an engine never reports itself as the thing slowing it down. The pool slots are
	// not inference slots in the snapshot today; this is a guard that keeps the rule right if that ever changes.
	Exclude map[string]bool
	// ComfyUnit is the systemd unit of ComfyUI (smith.comfyui.unit), "" when none is configured.
	ComfyUnit string
}

// buildDuplexGPU decides what is using the GPU beside the duplex engines. It returns nil when there is no collector snapshot: the caller then leaves the
// block out of its answer, which a client reads as "not known", not as a failure.
//
// Which signal says "generating" (evidence in the collector):
//   - llama.cpp and Radiance inference slots: SlotInference.RequestsProcessing > 0. It is llamacpp:requests_processing for llama.cpp and
//     vllm:num_requests_running for Radiance (collector/llama.go, collector/radiance.go). The hang detector requires it as the proof of active work
//     (collector/hang.go), and it stays correct during one long request. The token gauges and totals do NOT (llama.cpp #26920 froze them during a long
//     generation), so they are not used on their own. A short request can be missed between two scrapes, so SlotState.LastActivity, which the collector
//     also advances when the token counters move, keeps the slot "generating" for duplexGPUGrace.
//   - A duplex engine's own sessions are not counted: its slot is excluded, and Radiance reports an open duplex session as not running anyway.
//   - ComfyUI: only an active unit, and only when the host GPU is busy beyond duplexGPUComfyBusyPct while no inference slot explains it.
func buildDuplexGPU(in duplexGPUInput) *duplexGPUJSON {
	snap := in.Snap
	if snap == nil {
		return nil
	}
	out := &duplexGPUJSON{Sources: []duplexGPUSourceJSON{}}
	slots := make([]string, 0, len(snap.Slots))
	for name := range snap.Slots {
		slots = append(slots, name)
	}
	sort.Strings(slots)
	anyGenerating := false
	for _, name := range slots {
		st := snap.Slots[name]
		if in.Exclude[name] || st.Mode == "" {
			continue
		}
		label := st.Mode
		inf, scraped := snap.Inference[name]
		if scraped && inf.ModelAlias != "" {
			label = inf.ModelAlias
		}
		gen := scraped && inf.RequestsProcessing > 0
		if !gen && scraped && !st.LastActivity.IsZero() && in.Now.Sub(st.LastActivity) <= duplexGPUGrace {
			gen = true
		}
		anyGenerating = anyGenerating || gen
		out.Sources = append(out.Sources, duplexGPUSourceJSON{Kind: "llm", Name: label, Slot: name, Generating: gen})
	}
	if in.ComfyUnit != "" && snap.Units[in.ComfyUnit].Active() {
		gen := !anyGenerating && snap.Metrics.GPUUsePct != nil && *snap.Metrics.GPUUsePct >= duplexGPUComfyBusyPct
		anyGenerating = anyGenerating || gen
		out.Sources = append(out.Sources, duplexGPUSourceJSON{Kind: "comfyui", Name: "ComfyUI", Generating: gen})
	}
	switch {
	case anyGenerating:
		out.Level = GPULevelGenerating
	case len(out.Sources) > 0:
		out.Level = GPULevelLoaded
	default:
		out.Level = GPULevelIdle
	}
	out.Busy = out.Level == GPULevelGenerating
	return out
}

var comfyUnitLog struct {
	sync.Mutex
	last time.Time
}

// warnComfyUnit logs a problem with smith.comfyui.unit, at most once a minute: the page polls, so a persistent problem would otherwise fill the log.
// The decision is made under the lock and the write happens after it is released, so a stalled log cannot hold up the next poll.
func warnComfyUnit(format string, args ...any) {
	comfyUnitLog.Lock()
	due := time.Since(comfyUnitLog.last) > time.Minute
	if due {
		comfyUnitLog.last = time.Now()
	}
	comfyUnitLog.Unlock()
	if due {
		log.Printf(format, args...)
	}
}

// comfyUnitName reads smith.comfyui.unit ("" when unset). A value that cannot be read, or is not a JSON string, also gives "" (the ComfyUI half of the
// GPU notice is then off) but is logged, throttled, never dropped silently: the value is operator data and can predate the write-time validator.
func (s *Server) comfyUnitName(ctx context.Context) string {
	if s.deps.Settings == nil {
		return ""
	}
	raw, err := s.deps.Settings.Get(ctx, "smith.comfyui.unit")
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			warnComfyUnit("httpapi: reading smith.comfyui.unit for the duplex GPU notice: %v", err)
		}
		return ""
	}
	// A *string: decoding JSON null into a plain string succeeds and leaves it empty, which would hide a stored null from the log.
	var unit *string
	if jerr := json.Unmarshal(raw, &unit); jerr != nil {
		warnComfyUnit("httpapi: smith.comfyui.unit is not a JSON string, so the ComfyUI part of the duplex GPU notice is off: %v", jerr)
		return ""
	}
	if unit == nil {
		warnComfyUnit("httpapi: smith.comfyui.unit is JSON null, not a string, so the ComfyUI part of the duplex GPU notice is off")
		return ""
	}
	return *unit
}
