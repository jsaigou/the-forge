// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeDuplexCatalog is the daemon's side of `forge duplex register`: state in memory, POSTs recorded.
type fakeDuplexCatalog struct {
	engines   []catalogEngine
	builds    []catalogBuild
	models    []catalogModel
	variants  []catalogVariant
	artifacts []catalogArtifact
	configs   []catalogConfig
	occupants []specialistOccupant
	nextID    int64
	posts     []struct {
		Path string
		Body map[string]any
	}
}

func fillJSON(dst, src any) error {
	b, err := json.Marshal(src)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, dst)
}

func (f *fakeDuplexCatalog) GetJSON(path string, v any) error {
	switch path {
	case "/api/v1/catalog/engines":
		return fillJSON(v, f.engines)
	case "/api/v1/catalog/builds":
		return fillJSON(v, f.builds)
	case "/api/v1/catalog/quantizations":
		return fillJSON(v, []nameID{{ID: 16, Name: "BF16"}, {ID: 2, Name: "Q4_K_M"}})
	case "/api/v1/catalog/formats":
		return fillJSON(v, []nameID{{ID: 3, Name: "rad"}, {ID: 1, Name: "GGUF"}})
	case "/api/v1/catalog/models":
		return fillJSON(v, f.models)
	case "/api/v1/catalog/variants":
		return fillJSON(v, f.variants)
	case "/api/v1/catalog/artifacts":
		return fillJSON(v, f.artifacts)
	case "/api/v1/catalog/configs":
		return fillJSON(v, f.configs)
	case "/api/v1/specialists":
		return fillJSON(v, specialistListing{Occupants: f.occupants})
	}
	return fmt.Errorf("unexpected GET %s", path)
}

func (f *fakeDuplexCatalog) PostJSON(path string, body, v any) error {
	var m map[string]any
	if err := fillJSON(&m, body); err != nil {
		return err
	}
	f.posts = append(f.posts, struct {
		Path string
		Body map[string]any
	}{path, m})
	f.nextID++
	id := f.nextID + 100
	switch path {
	case "/api/v1/catalog/models":
		f.models = append(f.models, catalogModel{ID: id, Name: str(m["name"])})
		return fillJSON(v, catalogModel{ID: id})
	case "/api/v1/catalog/variants":
		f.variants = append(f.variants, catalogVariant{ID: id, ModelID: int64(m["model_id"].(float64)), Name: str(m["name"])})
		return fillJSON(v, catalogVariant{ID: id})
	case "/api/v1/catalog/artifacts":
		f.artifacts = append(f.artifacts, catalogArtifact{ID: id, VariantID: int64(m["variant_id"].(float64)), FilePath: str(m["file_path"])})
		return fillJSON(v, catalogArtifact{ID: id})
	case "/api/v1/catalog/configs":
		f.configs = append(f.configs, catalogConfig{ID: id, Name: str(m["name"]),
			VariantID: int64(m["variant_id"].(float64)), WeightArtifactID: int64(m["weight_artifact_id"].(float64)),
			EngineID: int64(m["engine_id"].(float64)), BuildID: int64(m["build_id"].(float64)), NCtx: int(m["n_ctx"].(float64))})
		return fillJSON(v, catalogConfig{ID: id})
	case "/api/v1/specialists/occupants":
		occ := specialistOccupant{Name: str(m["name"]), Kind: str(m["kind"]), Policy: str(m["policy"]), Enabled: m["enabled"] == true,
			Params: map[string]string{}, Functions: []string{}}
		if p, ok := m["params"].(map[string]any); ok {
			for k, v := range p {
				occ.Params[k] = str(v)
			}
		}
		if fs, ok := m["functions"].([]any); ok {
			for _, fn := range fs {
				occ.Functions = append(occ.Functions, str(fn))
			}
		}
		f.occupants = append(f.occupants, occ)
		return fillJSON(v, occ)
	}
	return fmt.Errorf("unexpected POST %s", path)
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func newHaruCatalog(t *testing.T) *fakeDuplexCatalog {
	t.Helper()
	return &fakeDuplexCatalog{
		engines: []catalogEngine{{ID: 1, Kind: "radiance"}},
		builds: []catalogBuild{{ID: 27, EngineID: 1, Name: "radiance-unofficial/haru-hs1b-rocm-10.1",
			BinaryPath: "/opt/radiance/haru-hs1b/build/bin/radiance", Backend: "rocm"}},
	}
}

func haruPlan(t *testing.T) duplexPlan {
	t.Helper()
	dir := t.TempDir()
	model := filepath.Join(dir, "haru-bf16.rad")
	if err := os.WriteFile(model, []byte("RAD"), 0o644); err != nil {
		t.Fatal(err)
	}
	return duplexPlan{ModelPath: model, BuildName: "radiance-unofficial/haru-hs1b-rocm-10.1",
		Name: "haru-4b", ModelName: "Haru 4B", Ctx: 14500, MemoryBytes: duplexDefaultMemory}
}

func TestDuplexRegisterCreatesTheRowsOnce(t *testing.T) {
	f := newHaruCatalog(t)
	plan := haruPlan(t)
	var out strings.Builder
	if err := registerDuplex(f, plan, &out); err != nil {
		t.Fatalf("first run: %v", err)
	}
	if len(f.models) != 1 || len(f.variants) != 1 || len(f.artifacts) != 1 || len(f.configs) != 1 || len(f.occupants) != 1 {
		t.Fatalf("expected one model, variant, artifact, config and occupant; got %d/%d/%d/%d/%d",
			len(f.models), len(f.variants), len(f.artifacts), len(f.configs), len(f.occupants))
	}
	occ := f.occupants[0]
	if occ.Kind != "catalog-config" || occ.Params["config"] != "haru-4b" || occ.Policy != "on_demand" || !occ.Enabled ||
		len(occ.Functions) != 1 || occ.Functions[0] != "duplex" {
		t.Fatalf("occupant is not an on-demand duplex catalog-config: %+v", occ)
	}
	// The config must carry the duplex flags (no pool-owned flag among them) and the HS-1b memory.
	cfg := f.posts[len(f.posts)-2].Body
	if cfg["name"] != "haru-4b" || int(cfg["n_ctx"].(float64)) != 14500 || cfg["visibility"] != "hidden" {
		t.Fatalf("config body wrong: %v", cfg)
	}
	args, _ := cfg["extra_args"].([]any)
	if len(args) != len(duplexDefaultArgs) {
		t.Fatalf("config extra_args %v, want %v", args, duplexDefaultArgs)
	}
	for i := range args {
		if str(args[i]) != duplexDefaultArgs[i] {
			t.Fatalf("config extra_args %v, want %v", args, duplexDefaultArgs)
		}
	}
	if mem := int64(f.posts[len(f.posts)-1].Body["memory_bytes"].(float64)); mem != duplexDefaultMemory {
		t.Fatalf("occupant memory %d, want %d (12.75 GiB)", mem, duplexDefaultMemory)
	}

	posts := len(f.posts)
	out.Reset()
	if err := registerDuplex(f, plan, &out); err != nil {
		t.Fatalf("second run: %v", err)
	}
	if len(f.posts) != posts {
		t.Fatalf("a second run wrote %d more rows; it must be idempotent", len(f.posts)-posts)
	}
	if !strings.Contains(out.String(), "already") {
		t.Fatalf("a second run should say the rows already exist, got:\n%s", out.String())
	}
}

func TestDuplexArgsFollowContext(t *testing.T) {
	if got := duplexArgsFor(duplexDefaultCtx); len(got) != len(duplexDefaultArgs) {
		t.Fatalf("args length changed: %v", got)
	}
	args := duplexArgsFor(8192)
	if len(args) != len(duplexDefaultArgs) {
		t.Fatalf("args length changed: %v", args)
	}
	at := -1
	for i := range args {
		if args[i] == "--duplex-max-ctx" {
			at = i
		}
	}
	if at < 0 || args[at+1] != "8192" {
		t.Fatalf("--duplex-max-ctx did not follow -ctx: %v", args)
	}
	// Everything else must stay the production flag set.
	for i := range args {
		if i == at+1 {
			continue
		}
		if args[i] != duplexDefaultArgs[i] {
			t.Fatalf("arg %d changed: %v", i, args)
		}
	}
}

func TestDuplexRegisterRefusesToCreateAnotherModelsRow(t *testing.T) {
	f := newHaruCatalog(t)
	p := haruPlan(t)
	p.ModelName = "Some Other Model"
	err := registerDuplex(f, p, &strings.Builder{})
	if err == nil || !strings.Contains(err.Error(), "only creates the Haru 4B model") {
		t.Fatalf("a non-Haru model name must be refused before writing metadata, got %v", err)
	}
	if len(f.posts) != 0 {
		t.Fatalf("nothing may be written, got %d posts", len(f.posts))
	}
}

func TestDuplexRegisterNeedsTheBuild(t *testing.T) {
	f := newHaruCatalog(t)
	f.builds = nil
	err := registerDuplex(f, haruPlan(t), &strings.Builder{})
	if err == nil || !strings.Contains(err.Error(), "no catalog build named") || !strings.Contains(err.Error(), "register it first") {
		t.Fatalf("a missing build must fail with the command to run, got %v", err)
	}
	if len(f.posts) != 0 {
		t.Fatalf("nothing may be written without the build, got %d posts", len(f.posts))
	}
}

func TestDuplexRegisterRefusesAnExistingConfigThatDiffers(t *testing.T) {
	f := newHaruCatalog(t)
	f.configs = []catalogConfig{{ID: 82, Name: "haru-4b", VariantID: 1, WeightArtifactID: 1, EngineID: 1, BuildID: 26, NCtx: 14500}}
	err := registerDuplex(f, haruPlan(t), &strings.Builder{})
	if err == nil || !strings.Contains(err.Error(), "already exists on build") {
		t.Fatalf("an existing config on another build must be refused, got %v", err)
	}
	if len(f.posts) != 0 {
		t.Fatalf("nothing may be written when the existing config disagrees, got %d posts", len(f.posts))
	}
}

// The reference host's rows: model 53, variant "bf16 (Radiance .rad)", artifact 69 (relative path),
// config 82 on build 27. A re-run must adopt them and touch nothing in the catalog.
func TestDuplexRegisterAdoptsAnExistingDeployment(t *testing.T) {
	f := newHaruCatalog(t)
	f.configs = []catalogConfig{{ID: 82, Name: "haru-4b", VariantID: 58, WeightArtifactID: 69, EngineID: 1, BuildID: 27, NCtx: 14500}}
	p := haruPlan(t)
	p.ModelPath = "Haru-4B/haru-bf16.rad"
	var out strings.Builder
	if err := registerDuplex(f, p, &out); err != nil {
		t.Fatalf("adopting an existing deployment: %v", err)
	}
	catalogWrites := 0
	for _, post := range f.posts {
		if strings.HasPrefix(post.Path, "/api/v1/catalog/") {
			catalogWrites++
		}
	}
	if catalogWrites != 0 {
		t.Fatalf("an existing config on the right build must not write catalog rows, got %d", catalogWrites)
	}
	if len(f.occupants) != 1 {
		t.Fatalf("the pool occupant should be created once, got %d", len(f.occupants))
	}
	if !strings.Contains(out.String(), "already points at this build") {
		t.Fatalf("it should say the config already points at the build, got:\n%s", out.String())
	}
}

func TestDuplexRegisterRefusesAnOccupantThatIsNotThisEngine(t *testing.T) {
	f := newHaruCatalog(t)
	f.occupants = []specialistOccupant{{Name: "haru-4b", Kind: "catalog-config", Params: map[string]string{"config": "haru-4b"},
		Functions: []string{"speech"}, Policy: "on_demand", Enabled: true}}
	// The config rows are created before the occupant is checked; that is fine, the run still fails.
	err := registerDuplex(f, haruPlan(t), &strings.Builder{})
	if err == nil || !strings.Contains(err.Error(), "is not this engine") {
		t.Fatalf("an occupant on another function must be refused, got %v", err)
	}
}

func TestDuplexRegisterDryRunWritesNothing(t *testing.T) {
	f := newHaruCatalog(t)
	plan := haruPlan(t)
	plan.DryRun = true
	var out strings.Builder
	if err := registerDuplex(f, plan, &out); err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if len(f.posts) != 0 {
		t.Fatalf("dry run wrote %d rows", len(f.posts))
	}
	if !strings.Contains(out.String(), "would create model") {
		t.Fatalf("dry run should print the plan, got:\n%s", out.String())
	}
}
