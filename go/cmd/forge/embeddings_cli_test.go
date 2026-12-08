// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakePool is the daemon's side of `forge embeddings register`: pool state in memory, writes recorded.
type fakePool struct {
	listing poolListing
	writes  []string
	bodies  []map[string]any
}

func (f *fakePool) GetJSON(_ string, v any) error { return fillJSON(v, f.listing) }

func (f *fakePool) PostJSON(path string, body, v any) error {
	f.writes = append(f.writes, "POST "+path)
	var b map[string]any
	if body != nil {
		if err := fillJSON(&b, body); err != nil {
			return err
		}
	}
	f.bodies = append(f.bodies, b)
	switch path {
	case "/api/v1/specialists/slots":
		name := "s" + string(rune('1'+len(f.listing.Slots)))
		f.listing.Slots = append(f.listing.Slots, poolSlot{Slot: name})
		return fillJSON(v, map[string]any{"slot": name})
	case "/api/v1/specialists/occupants":
		var o poolOccupant
		if err := fillJSON(&o, body); err != nil {
			return err
		}
		f.listing.Occupants = append(f.listing.Occupants, o)
	}
	return nil
}

func (f *fakePool) PutJSON(path string, body, _ any) error {
	f.writes = append(f.writes, "PUT "+path)
	var b struct{ Occupant string }
	if err := fillJSON(&b, body); err != nil {
		return err
	}
	if f.listing.Defaults == nil {
		f.listing.Defaults = map[string]string{}
	}
	f.listing.Defaults[path[strings.LastIndex(path, "/")+1:]] = b.Occupant
	return nil
}

func embedPlan() embeddingsPlan {
	return embeddingsPlan{Binary: "/opt/forge/llama.cpp/build-vulkan/bin/llama-server", Model: "/opt/forge/models/e/e.gguf",
		Name: embeddingsDefaultName, Ctx: 8192, Threads: 4, MemoryBytes: embeddingsDefaultMemory}
}

func TestEmbeddingsRegisterOnAFreshHostThenNothing(t *testing.T) {
	f := &fakePool{}
	var out bytes.Buffer
	if err := registerEmbeddings(f, embedPlan(), &out); err != nil {
		t.Fatal(err)
	}
	want := []string{"POST /api/v1/specialists/slots", "POST /api/v1/specialists/occupants", "PUT /api/v1/specialists/defaults/embeddings"}
	if strings.Join(f.writes, ";") != strings.Join(want, ";") {
		t.Fatalf("writes = %v, want %v", f.writes, want)
	}
	o := f.listing.Occupants[0]
	if o.Kind != "llama-server" || o.Policy != "always_on" || o.HomeSlot != "s1" || !o.Enabled || strings.Join(o.Functions, ",") != "embeddings" {
		t.Errorf("occupant = %+v", o)
	}
	for k, v := range map[string]string{"bin": "/opt/forge/llama.cpp/build-vulkan/bin/llama-server", "model": "/opt/forge/models/e/e.gguf",
		"embedding": "true", "ngl": "0", "ctx": "8192", "batch": "8192", "ubatch": "8192", "threads": "4"} {
		if o.Params[k] != v {
			t.Errorf("param %s = %q, want %q", k, o.Params[k], v)
		}
	}
	f.writes = nil
	if err := registerEmbeddings(f, embedPlan(), &out); err != nil || len(f.writes) != 0 {
		t.Errorf("a second run wrote %v (err %v)", f.writes, err)
	}
}

func TestEmbeddingsRegisterTakesAFreeSlot(t *testing.T) {
	f := &fakePool{listing: poolListing{
		Slots: []poolSlot{{Slot: "s1"}, {Slot: "s2", Occupant: "other"}, {Slot: "s3"}},
		Occupants: []poolOccupant{
			{Name: "kokoro", Functions: []string{"speech"}, Policy: "always_on", Enabled: true, HomeSlot: "s1"},
		},
	}}
	if err := registerEmbeddings(f, embedPlan(), &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if got := f.listing.Occupants[1].HomeSlot; got != "s3" {
		t.Errorf("home slot = %s, want s3 (s1 is reserved, s2 is occupied)", got)
	}
	if len(f.writes) != 2 {
		t.Errorf("writes = %v, want no new slot", f.writes)
	}
}

func TestEmbeddingsRegisterLeavesAnExistingEngineAlone(t *testing.T) {
	f := &fakePool{listing: poolListing{
		Occupants: []poolOccupant{{Name: "mine", Kind: "llama-server", Functions: []string{"embeddings"}, Policy: "on_demand", Enabled: true}},
	}}
	var out bytes.Buffer
	if err := registerEmbeddings(f, embedPlan(), &out); err != nil || len(f.writes) != 0 {
		t.Fatalf("wrote %v (err %v)", f.writes, err)
	}
	if !strings.Contains(out.String(), "mine") {
		t.Errorf("the existing engine is not named: %q", out.String())
	}
}

func TestEmbeddingsRegisterFinishesAHalfDoneRunAndRefusesAnotherEngineUnderItsName(t *testing.T) {
	ours := poolOccupant{Name: embeddingsDefaultName, Kind: "llama-server", Functions: []string{"embeddings"}, Policy: "always_on", Enabled: true, HomeSlot: "s1"}
	f := &fakePool{listing: poolListing{Slots: []poolSlot{{Slot: "s1"}}, Occupants: []poolOccupant{ours}}}
	if err := registerEmbeddings(f, embedPlan(), &bytes.Buffer{}); err != nil || strings.Join(f.writes, ";") != "PUT /api/v1/specialists/defaults/embeddings" {
		t.Errorf("half-done run: writes %v, err %v", f.writes, err)
	}
	ours.Functions = []string{"speech"}
	f = &fakePool{listing: poolListing{Occupants: []poolOccupant{ours}}}
	if err := registerEmbeddings(f, embedPlan(), &bytes.Buffer{}); err == nil || len(f.writes) != 0 {
		t.Errorf("another engine under the name: err %v, writes %v", err, f.writes)
	}
}

func TestEmbeddingsRegisterDryRunWritesNothing(t *testing.T) {
	f := &fakePool{}
	p := embedPlan()
	p.DryRun = true
	if err := registerEmbeddings(f, p, &bytes.Buffer{}); err != nil || len(f.writes) != 0 {
		t.Errorf("dry run wrote %v (err %v)", f.writes, err)
	}
}

func TestEmbeddingsRegisterNeedsReadableFiles(t *testing.T) {
	dir := t.TempDir()
	model := filepath.Join(dir, "e.gguf")
	if err := os.WriteFile(model, []byte("GGUF"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, args := range map[string][]string{
		"no arguments":       {"register"},
		"a missing program":  {"register", "-binary", filepath.Join(dir, "llama-server"), "-model", model, "-dry-run"},
		"a missing model":    {"register", "-binary", model, "-model", filepath.Join(dir, "nope.gguf"), "-dry-run"},
		"an unknown command": {"remove"},
	} {
		if err := runEmbeddingsCLI(args, &bytes.Buffer{}, &bytes.Buffer{}); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}
