// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func sttPlan() sttSetup {
	return sttSetup{Binary: "/opt/forge/llama.cpp/build-vulkan/bin/llama-server", Model: "/opt/forge/models/Qwen3-ASR-0.6B/Qwen3-ASR-0.6B-Q8_0.gguf",
		MMProj: "/opt/forge/models/Qwen3-ASR-0.6B/mmproj-Qwen3-ASR-0.6B-Q8_0.gguf", Name: sttDefaultName, Ctx: 16384, Threads: 4, MemoryBytes: sttDefaultMemory}
}

func TestSTTRegisterOnAFreshHostThenNothing(t *testing.T) {
	f := &fakePool{}
	var out bytes.Buffer
	if err := registerSTT(f, sttPlan(), &out); err != nil {
		t.Fatal(err)
	}
	want := []string{"POST /api/v1/specialists/slots", "POST /api/v1/specialists/occupants", "PUT /api/v1/specialists/defaults/transcription"}
	if strings.Join(f.writes, ";") != strings.Join(want, ";") {
		t.Fatalf("writes = %v, want %v", f.writes, want)
	}
	o := f.listing.Occupants[0]
	if o.Kind != "llama-server" || o.Policy != "always_on" || o.HomeSlot != "s1" || !o.Enabled || strings.Join(o.Functions, ",") != "transcription" {
		t.Errorf("occupant = %+v", o)
	}
	// The setup measured on ForgeHost: processor only, 16k context, one request at a time, no prompt cache.
	for k, v := range map[string]string{"bin": "/opt/forge/llama.cpp/build-vulkan/bin/llama-server", "model": "/opt/forge/models/Qwen3-ASR-0.6B/Qwen3-ASR-0.6B-Q8_0.gguf",
		"mmproj": "/opt/forge/models/Qwen3-ASR-0.6B/mmproj-Qwen3-ASR-0.6B-Q8_0.gguf", "alias": "qwen3-asr-0.6b", "ctx": "16384", "parallel": "1", "threads": "4",
		"ngl": "99", "cache_ram": "0", "cpu_only": "true"} {
		if o.Params[k] != v {
			t.Errorf("param %s = %q, want %q", k, o.Params[k], v)
		}
	}
	f.writes = nil
	if err := registerSTT(f, sttPlan(), &out); err != nil || len(f.writes) != 0 {
		t.Errorf("a second run wrote %v (err %v)", f.writes, err)
	}
}

func TestSTTRegisterLeavesAnExistingEngineAloneAndSharesTheHostWithEmbeddings(t *testing.T) {
	f := &fakePool{listing: poolListing{Occupants: []poolOccupant{{Name: "whisper", Kind: "llama-server", Functions: []string{"transcription"}, Policy: "on_demand", Enabled: true}}}}
	var out bytes.Buffer
	if err := registerSTT(f, sttPlan(), &out); err != nil || len(f.writes) != 0 || !strings.Contains(out.String(), "whisper") {
		t.Fatalf("wrote %v (err %v): %s", f.writes, err, out.String())
	}
	f = &fakePool{}
	if err := registerEmbeddings(f, embedPlan(), &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if err := registerSTT(f, sttPlan(), &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if len(f.listing.Occupants) != 2 || f.listing.Occupants[0].HomeSlot == f.listing.Occupants[1].HomeSlot || f.listing.Defaults["embeddings"] == "" || f.listing.Defaults["transcription"] == "" {
		t.Errorf("both engines should have their own slot and default: %+v %v", f.listing.Occupants, f.listing.Defaults)
	}
}

func TestSTTRegisterFinishesAHalfDoneRunAndRefusesAnotherEngineUnderItsName(t *testing.T) {
	ours := poolOccupant{Name: sttDefaultName, Kind: "llama-server", Functions: []string{"transcription"}, Policy: "always_on", Enabled: true, HomeSlot: "s1"}
	f := &fakePool{listing: poolListing{Slots: []poolSlot{{Slot: "s1"}}, Occupants: []poolOccupant{ours}}}
	if err := registerSTT(f, sttPlan(), &bytes.Buffer{}); err != nil || strings.Join(f.writes, ";") != "PUT /api/v1/specialists/defaults/transcription" {
		t.Errorf("half-done run: writes %v, err %v", f.writes, err)
	}
	ours.Kind = "qwen3-asr-server"
	f = &fakePool{listing: poolListing{Occupants: []poolOccupant{ours}}}
	if err := registerSTT(f, sttPlan(), &bytes.Buffer{}); err == nil || len(f.writes) != 0 {
		t.Errorf("another kind under the name: err %v, writes %v", err, f.writes)
	}
}

func TestSTTRegisterDryRunWritesNothing(t *testing.T) {
	f := &fakePool{}
	p := sttPlan()
	p.DryRun = true
	if err := registerSTT(f, p, &bytes.Buffer{}); err != nil || len(f.writes) != 0 {
		t.Errorf("dry run wrote %v (err %v)", f.writes, err)
	}
}

func TestSTTRegisterNeedsReadableFiles(t *testing.T) {
	dir := t.TempDir()
	model := filepath.Join(dir, "m.gguf")
	if err := os.WriteFile(model, []byte("GGUF"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, args := range map[string][]string{
		"no arguments":       {"register"},
		"no mmproj":          {"register", "-binary", model, "-model", model, "-dry-run"},
		"a missing mmproj":   {"register", "-binary", model, "-model", model, "-mmproj", filepath.Join(dir, "nope.gguf"), "-dry-run"},
		"a missing program":  {"register", "-binary", filepath.Join(dir, "llama-server"), "-model", model, "-mmproj", model, "-dry-run"},
		"an unknown command": {"remove"},
	} {
		if err := runSTTCLI(args, &bytes.Buffer{}, &bytes.Buffer{}); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}
