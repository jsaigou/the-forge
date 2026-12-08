// SPDX-License-Identifier: Apache-2.0

package httpapi

import (
	"bytes"
	"encoding/json"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/jsaigou/the-forge/internal/collector"
	"github.com/jsaigou/the-forge/internal/specialist"
)

type fixedSource struct{ snap *collector.Snapshot }

func (f fixedSource) Current() *collector.Snapshot { return f.snap }

var gpuNow = time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

func pct(v float64) *float64 { return &v }

// snapOf builds a snapshot with the given slots; mode "" is an empty slot.
func snapOf(slots map[string]collector.SlotState, inf map[string]collector.SlotInference) *collector.Snapshot {
	return &collector.Snapshot{Slots: slots, Inference: inf, Units: map[string]collector.UnitState{}}
}

func TestBuildDuplexGPU(t *testing.T) {
	old := gpuNow.Add(-time.Minute)
	cases := []struct {
		name      string
		snap      *collector.Snapshot
		exclude   map[string]bool
		comfy     string
		wantLevel string
		wantBusy  bool
		wantNames []string // "kind:name:generating"
	}{
		{"llama.cpp generating",
			snapOf(map[string]collector.SlotState{"a1": {Mode: "qwen36-35b-a3b", LastActivity: old}},
				map[string]collector.SlotInference{"a1": {RequestsProcessing: 1, ModelAlias: "qwen36-35b-a3b"}}),
			nil, "", GPULevelGenerating, true, []string{"llm:qwen36-35b-a3b:true"}},
		{"radiance generating, name from the engine's own alias",
			snapOf(map[string]collector.SlotState{"a2": {Mode: "qwen38-flash-next", LastActivity: old}},
				map[string]collector.SlotInference{"a2": {RequestsProcessing: 2, ModelAlias: "flash-next-alias"}}),
			nil, "", GPULevelGenerating, true, []string{"llm:flash-next-alias:true"}},
		{"one generating, one only loaded",
			snapOf(map[string]collector.SlotState{"a1": {Mode: "gemma", LastActivity: old}, "a3": {Mode: "swallow", LastActivity: old}},
				map[string]collector.SlotInference{"a1": {}, "a3": {RequestsProcessing: 1}}),
			nil, "", GPULevelGenerating, true, []string{"llm:gemma:false", "llm:swallow:true"}},
		{"idle: nothing loaded",
			snapOf(map[string]collector.SlotState{"a1": {}, "a2": {}}, nil),
			nil, "", GPULevelIdle, false, nil},
		{"loaded only: a model is there but quiet",
			snapOf(map[string]collector.SlotState{"a1": {Mode: "gemma", LastActivity: old}},
				map[string]collector.SlotInference{"a1": {}}),
			nil, "", GPULevelLoaded, false, []string{"llm:gemma:false"}},
		{"just served tokens: still generating inside the grace",
			snapOf(map[string]collector.SlotState{"a1": {Mode: "gemma", LastActivity: gpuNow.Add(-3 * time.Second)}},
				map[string]collector.SlotInference{"a1": {}}),
			nil, "", GPULevelGenerating, true, []string{"llm:gemma:true"}},
		{"served tokens a while ago: only loaded",
			snapOf(map[string]collector.SlotState{"a1": {Mode: "gemma", LastActivity: gpuNow.Add(-10 * time.Second)}},
				map[string]collector.SlotInference{"a1": {}}),
			nil, "", GPULevelLoaded, false, []string{"llm:gemma:false"}},
		{"not scraped yet: never claimed to be generating",
			snapOf(map[string]collector.SlotState{"a1": {Mode: "gemma", LastActivity: gpuNow}}, nil),
			nil, "", GPULevelLoaded, false, []string{"llm:gemma:false"}},
		{"the duplex engine's own slot is excluded",
			snapOf(map[string]collector.SlotState{"a1": {Mode: "haru-4b", LastActivity: gpuNow}},
				map[string]collector.SlotInference{"a1": {RequestsProcessing: 1}}),
			map[string]bool{"a1": true}, "", GPULevelIdle, false, nil},
		{"comfyui active and the GPU busy with nothing else to explain it",
			func() *collector.Snapshot {
				s := snapOf(map[string]collector.SlotState{"a1": {}}, nil)
				s.Units["forge-comfyui"] = collector.UnitState{ActiveState: "active"}
				s.Metrics.GPUUsePct = pct(97)
				return s
			}(), nil, "forge-comfyui", GPULevelGenerating, true, []string{"comfyui:ComfyUI:true"}},
		{"comfyui active but the GPU only as busy as a duplex engine alone (about 54%)",
			func() *collector.Snapshot {
				s := snapOf(map[string]collector.SlotState{"a1": {}}, nil)
				s.Units["forge-comfyui"] = collector.UnitState{ActiveState: "active"}
				s.Metrics.GPUUsePct = pct(54)
				return s
			}(), nil, "forge-comfyui", GPULevelLoaded, false, []string{"comfyui:ComfyUI:false"}},
		{"comfyui unit stopped: not a source at all",
			func() *collector.Snapshot {
				s := snapOf(map[string]collector.SlotState{"a1": {}}, nil)
				s.Units["forge-comfyui"] = collector.UnitState{ActiveState: "inactive", SubState: "dead", LoadState: "loaded"}
				s.Metrics.GPUUsePct = pct(99)
				return s
			}(), nil, "forge-comfyui", GPULevelIdle, false, nil},
		{"a generating model explains a busy GPU: comfyui is not blamed for it",
			func() *collector.Snapshot {
				s := snapOf(map[string]collector.SlotState{"a1": {Mode: "gemma", LastActivity: gpuNow.Add(-time.Minute)}},
					map[string]collector.SlotInference{"a1": {RequestsProcessing: 1}})
				s.Units["forge-comfyui"] = collector.UnitState{ActiveState: "active"}
				s.Metrics.GPUUsePct = pct(99)
				return s
			}(), nil, "forge-comfyui", GPULevelGenerating, true, []string{"llm:gemma:true", "comfyui:ComfyUI:false"}},
		{"no ComfyUI configured: a busy GPU alone says nothing",
			func() *collector.Snapshot {
				s := snapOf(map[string]collector.SlotState{"a1": {}}, nil)
				s.Metrics.GPUUsePct = pct(99)
				return s
			}(), nil, "", GPULevelIdle, false, nil},
	}
	for _, c := range cases {
		got := buildDuplexGPU(duplexGPUInput{Snap: c.snap, Now: gpuNow, Exclude: c.exclude, ComfyUnit: c.comfy})
		if got == nil {
			t.Errorf("%s: nil", c.name)
			continue
		}
		var names []string
		for _, s := range got.Sources {
			g := "false"
			if s.Generating {
				g = "true"
			}
			names = append(names, s.Kind+":"+s.Name+":"+g)
		}
		if got.Level != c.wantLevel || got.Busy != c.wantBusy || len(names) != len(c.wantNames) {
			t.Errorf("%s: level=%s busy=%v sources=%v, want level=%s busy=%v sources=%v", c.name, got.Level, got.Busy, names, c.wantLevel, c.wantBusy, c.wantNames)
			continue
		}
		for i := range names {
			if names[i] != c.wantNames[i] {
				t.Errorf("%s: sources=%v, want %v", c.name, names, c.wantNames)
			}
		}
		if got.Sources == nil {
			t.Errorf("%s: sources must be an empty list, not null, so a client can iterate it", c.name)
		}
	}
	if buildDuplexGPU(duplexGPUInput{Snap: nil, Now: gpuNow}) != nil {
		t.Error("no collector snapshot must give no block (unknown), not a made-up idle")
	}
}

func gpuOf(t *testing.T, out map[string]any) map[string]any {
	t.Helper()
	g, ok := out["gpu"].(map[string]any)
	if !ok {
		t.Fatalf("no gpu block in %v", out)
	}
	return g
}

func TestDuplexEngines_GPUBlockIsAdditiveAndOptional(t *testing.T) {
	// No collector at all: the answer is exactly what it was, with no gpu block, and it is not an error.
	s, p, _, _ := newAdminServer(t)
	p.engines = []specialist.EngineStatus{{Name: "haru-4b", Slot: "s8", State: specialist.EngineReady, CanLoad: true}}
	s.deps.Snapshots = nil // the shared test server wires a default snapshot; this case is the daemon with none
	code, out, _ := spCall(t, s, "GET", "/api/v1/duplex/engines", "")
	if code != 200 || out["gpu"] != nil || len(out["engines"].([]any)) != 1 {
		t.Fatalf("without a collector: %d %v", code, out)
	}
	// A collector that has no snapshot yet: still no block, still 200.
	s.deps.Snapshots = fixedSource{nil}
	if code, out, _ = spCall(t, s, "GET", "/api/v1/duplex/engines", ""); code != 200 || out["gpu"] != nil {
		t.Fatalf("collector without a snapshot: %d %v", code, out)
	}
	// A generating model on a1: the block says so, by the model's own name, and the engine list is unchanged.
	s.deps.Snapshots = fixedSource{snapOf(
		map[string]collector.SlotState{"a1": {Mode: "qwen36-35b-a3b", LastActivity: time.Now().Add(-time.Hour)}},
		map[string]collector.SlotInference{"a1": {RequestsProcessing: 1, ModelAlias: "qwen36-35b-a3b"}})}
	code, out, _ = spCall(t, s, "GET", "/api/v1/duplex/engines", "")
	g := gpuOf(t, out)
	src := g["sources"].([]any)[0].(map[string]any)
	if code != 200 || g["level"] != "generating" || g["busy"] != true || src["kind"] != "llm" || src["name"] != "qwen36-35b-a3b" || src["slot"] != "a1" || src["generating"] != true {
		t.Fatalf("generating: %d %v", code, out)
	}
	if eng := out["engines"].([]any)[0].(map[string]any); eng["name"] != "haru-4b" || eng["state"] != "ready" {
		t.Fatalf("the engine list must be unchanged: %v", out["engines"])
	}
	// Loaded only, then idle.
	s.deps.Snapshots = fixedSource{snapOf(map[string]collector.SlotState{"a1": {Mode: "gemma", LastActivity: time.Now().Add(-time.Hour)}}, map[string]collector.SlotInference{"a1": {}})}
	if _, out, _ = spCall(t, s, "GET", "/api/v1/duplex/engines", ""); gpuOf(t, out)["level"] != "loaded" || gpuOf(t, out)["busy"] != false {
		t.Fatalf("loaded: %v", out)
	}
	s.deps.Snapshots = fixedSource{snapOf(map[string]collector.SlotState{"a1": {}}, nil)}
	if _, out, _ = spCall(t, s, "GET", "/api/v1/duplex/engines", ""); gpuOf(t, out)["level"] != "idle" {
		t.Fatalf("idle: %v", out)
	}
}

func TestDuplexEngines_GPUBlockExcludesTheEnginesOwnSlot(t *testing.T) {
	s, p, _, _ := newAdminServer(t)
	p.engines = []specialist.EngineStatus{{Name: "haru-4b", Slot: "a1", State: specialist.EngineReady, CanLoad: true}}
	s.deps.Snapshots = fixedSource{snapOf(
		map[string]collector.SlotState{"a1": {Mode: "haru-4b", LastActivity: time.Now()}},
		map[string]collector.SlotInference{"a1": {RequestsProcessing: 1}})}
	_, out, _ := spCall(t, s, "GET", "/api/v1/duplex/engines", "")
	if g := gpuOf(t, out); g["level"] != "idle" || len(g["sources"].([]any)) != 0 {
		t.Fatalf("an engine must never warn about itself: %v", out)
	}
}

func TestDuplexEngines_GPUBlockReadsTheComfyUnitFromSettings(t *testing.T) {
	s, p, db, _ := newAdminServer(t)
	p.engines = []specialist.EngineStatus{{Name: "haru-4b", Slot: "s8", State: specialist.EngineReady, CanLoad: true}}
	snap := snapOf(map[string]collector.SlotState{"a1": {}}, nil)
	snap.Units["forge-comfyui"] = collector.UnitState{ActiveState: "active"}
	snap.Metrics.GPUUsePct = pct(98)
	s.deps.Snapshots, s.deps.Settings = fixedSource{snap}, db.Settings()
	// Unit not configured: a busy GPU alone is not blamed on anything.
	if _, out, _ := spCall(t, s, "GET", "/api/v1/duplex/engines", ""); gpuOf(t, out)["level"] != "idle" {
		t.Fatalf("no comfyui unit set: %v", out)
	}
	raw, _ := json.Marshal("forge-comfyui")
	if err := db.Settings().Set(t.Context(), "smith.comfyui.unit", raw); err != nil {
		t.Fatal(err)
	}
	_, out, _ := spCall(t, s, "GET", "/api/v1/duplex/engines", "")
	src := gpuOf(t, out)["sources"].([]any)[0].(map[string]any)
	if gpuOf(t, out)["level"] != "generating" || src["kind"] != "comfyui" {
		t.Fatalf("comfyui configured, active and the GPU busy: %v", out)
	}
}

// A smith.comfyui.unit that is not a JSON string (operator data that can predate the write-time validator) turns the ComfyUI half of the notice off; that
// must be said in the log, once a minute at most, not dropped silently (open-code-review finding #23 of 2026-12-03).
func TestComfyUnitName_AMalformedValueIsLoggedOnceAMinute(t *testing.T) {
	s, _, db, _ := newAdminServer(t)
	s.deps.Settings = db.Settings()
	var buf bytes.Buffer
	orig := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(orig) })
	comfyUnitLog.Lock()
	comfyUnitLog.last = time.Time{}
	comfyUnitLog.Unlock()

	if err := db.Settings().Set(t.Context(), "smith.comfyui.unit", []byte("42")); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		if got := s.comfyUnitName(t.Context()); got != "" {
			t.Fatalf("a malformed value reads as no unit, got %q", got)
		}
	}
	out := buf.String()
	if n := strings.Count(out, "smith.comfyui.unit is not a JSON string"); n != 1 {
		t.Fatalf("five polls of a malformed value must log once, logged %d times:\n%s", n, out)
	}

	// JSON null is also not a string: it must be logged too, not read as "unset".
	buf.Reset()
	comfyUnitLog.Lock()
	comfyUnitLog.last = time.Time{}
	comfyUnitLog.Unlock()
	if err := db.Settings().Set(t.Context(), "smith.comfyui.unit", []byte("null")); err != nil {
		t.Fatal(err)
	}
	if got := s.comfyUnitName(t.Context()); got != "" {
		t.Fatalf("null reads as no unit, got %q", got)
	}
	if n := strings.Count(buf.String(), "smith.comfyui.unit is JSON null"); n != 1 {
		t.Fatalf("a stored null must be logged once, logged %d times:\n%s", n, buf.String())
	}

	// A good value is read and says nothing.
	buf.Reset()
	comfyUnitLog.Lock()
	comfyUnitLog.last = time.Time{}
	comfyUnitLog.Unlock()
	raw, _ := json.Marshal("forge-comfyui")
	if err := db.Settings().Set(t.Context(), "smith.comfyui.unit", raw); err != nil {
		t.Fatal(err)
	}
	if got := s.comfyUnitName(t.Context()); got != "forge-comfyui" || buf.Len() != 0 {
		t.Fatalf("a well-formed value: %q, log %q", got, buf.String())
	}
}
