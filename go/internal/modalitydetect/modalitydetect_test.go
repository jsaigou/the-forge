// SPDX-License-Identifier: Apache-2.0

package modalitydetect

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/jsaigou/the-forge/internal/store"
)

type fakeCatalog struct {
	configs   []store.Config
	engines   []store.Engine
	builds    []store.Build
	artifacts []store.Artifact
	variants  []store.Variant
	models    []store.Model

	modelUpdates  map[int64][]string
	modelCalls    int
	outputUpdates map[int64][]string
}

func (f *fakeCatalog) ListConfigs(context.Context) ([]store.Config, error) { return f.configs, nil }
func (f *fakeCatalog) ListEngines(context.Context) ([]store.Engine, error) { return f.engines, nil }
func (f *fakeCatalog) ListBuilds(context.Context) ([]store.Build, error)   { return f.builds, nil }
func (f *fakeCatalog) ListArtifacts(context.Context) ([]store.Artifact, error) {
	return f.artifacts, nil
}
func (f *fakeCatalog) ListVariants(context.Context) ([]store.Variant, error) { return f.variants, nil }
func (f *fakeCatalog) ListModels(context.Context) ([]store.Model, error)     { return f.models, nil }

func (f *fakeCatalog) MergeModelModalities(_ context.Context, id int64, modalities []string) (bool, error) {
	if f.modelUpdates == nil {
		f.modelUpdates = map[int64][]string{}
	}
	f.modelCalls++
	f.modelUpdates[id] = append([]string(nil), modalities...)
	return true, nil
}

func (f *fakeCatalog) SetModelModalities(_ context.Context, id int64, modalities []string) (bool, error) {
	return f.MergeModelModalities(context.Background(), id, modalities)
}

func (f *fakeCatalog) MergeModelOutputModalities(_ context.Context, id int64, modalities []string) (bool, error) {
	if f.outputUpdates == nil {
		f.outputUpdates = map[int64][]string{}
	}
	f.outputUpdates[id] = append([]string(nil), modalities...)
	return true, nil
}

func TestParseRadInfoMeta(t *testing.T) {
	cases := []struct {
		name string
		meta string
		want []string
	}{
		{"vision", "metadata (2)\n  radiance.encoder  vision\n", []string{"vision"}},
		{"audio", "  radiance.encoder  audio", []string{"audio"}},
		{"both", "  radiance.encoder  vision,audio", []string{"vision", "audio"}},
		{"unknown values dropped", "  radiance.encoder  video\n", nil},
		{"no encoder line is text only", "  image_token_id  248056\n", nil},
		{"other keys are ignored", "  radiance.encoderless  vision\n", nil},
		{"codec decoder is audio output", "  codec.decoder_depths  8 3\n", nil},
		{"codec encoder is audio input", "  codec.encoder_depths  3 3\n", []string{"audio"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ParseRadInfoMeta(tc.meta); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("ParseRadInfoMeta = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestParseRadInfoDeclared(t *testing.T) {
	if info := ParseRadInfo("  radiance.encoder  vision\n"); !info.declared {
		t.Error("recognized encoder must be authoritative")
	}
	if info := ParseRadInfo("  radiance.encoder  video\n"); info.declared {
		t.Error("unrecognized encoder must not be authoritative")
	}
	if info := ParseRadInfo("  codec.decoder_depths  8 3\n"); info.declared || !reflect.DeepEqual(info.output, []string{"audio"}) {
		t.Errorf("codec decoder = %+v, want output [audio], not declared", info)
	}
}

func TestReconcileRadianceVision(t *testing.T) {
	dir := t.TempDir()
	binDir := filepath.Join(dir, "build", "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "rad-info"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	cat := &fakeCatalog{
		engines:   []store.Engine{{ID: 4, Kind: "radiance2"}},
		builds:    []store.Build{{ID: 29, EngineID: 4, BinaryPath: filepath.Join(binDir, "radiance")}},
		artifacts: []store.Artifact{{ID: 71, VariantID: 57, FilePath: "Qwen/flash.rad"}},
		variants:  []store.Variant{{ID: 57, ModelID: 37}},
		models:    []store.Model{{ID: 37, Name: "Flash", Modalities: []string{"text"}}},
		configs:   []store.Config{{ID: 81, Name: "flash", VariantID: 57, WeightArtifactID: 71, EngineID: 4, BuildID: 29}},
	}
	if err := os.MkdirAll(filepath.Join(dir, "Qwen"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Qwen", "flash.rad"), []byte("rad"), 0o644); err != nil {
		t.Fatal(err)
	}
	var ran []string
	d := New(cat, func() string { return dir }, nil)
	d.Run = func(_ context.Context, name string, args ...string) ([]byte, error) {
		ran = append(ran, name)
		ran = append(ran, args...)
		return []byte("metadata (2)\n  radiance.encoder  vision\n"), nil
	}

	n, err := d.Reconcile(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("Reconcile changed %d rows, want 1 (model only)", n)
	}
	wantPath := filepath.Join(dir, "Qwen/flash.rad")
	if len(ran) != 3 || ran[1] != "--meta" || ran[2] != wantPath {
		t.Errorf("rad-info invocation = %v, want --meta %s", ran, wantPath)
	}
	if got := cat.modelUpdates[37]; !reflect.DeepEqual(got, []string{"text", "vision"}) {
		t.Errorf("model update = %v, want [text vision]", got)
	}
}

// Two variants of one model report different encoders: one pass unions them into a single model write instead of
// letting the second config overwrite the first.
func TestReconcileUnionsVariantsWithOneModelWrite(t *testing.T) {
	dir := t.TempDir()
	binDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "rad-info"), nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "vision.rad"), []byte("v"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "audio.rad"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	cat := &fakeCatalog{
		engines: []store.Engine{{ID: 4, Kind: "radiance2"}},
		builds:  []store.Build{{ID: 29, EngineID: 4, BinaryPath: filepath.Join(binDir, "radiance")}},
		artifacts: []store.Artifact{
			{ID: 71, VariantID: 57, FilePath: "vision.rad"},
			{ID: 72, VariantID: 58, FilePath: "audio.rad"},
		},
		variants: []store.Variant{{ID: 57, ModelID: 37}, {ID: 58, ModelID: 37}},
		models:   []store.Model{{ID: 37, Name: "Omni", Modalities: []string{"text"}}},
		configs: []store.Config{
			{ID: 81, VariantID: 57, WeightArtifactID: 71, EngineID: 4, BuildID: 29},
			{ID: 82, VariantID: 58, WeightArtifactID: 72, EngineID: 4, BuildID: 29},
		},
	}
	d := New(cat, func() string { return dir }, nil)
	d.Run = func(_ context.Context, _ string, args ...string) ([]byte, error) {
		if strings.HasSuffix(args[len(args)-1], "vision.rad") {
			return []byte("  radiance.encoder  vision\n"), nil
		}
		return []byte("  radiance.encoder  audio\n"), nil
	}
	n, err := d.Reconcile(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("Reconcile changed %d rows, want 1 (one model row)", n)
	}
	if cat.modelCalls != 1 {
		t.Errorf("model writes = %d, want 1 (one union per model per pass)", cat.modelCalls)
	}
	if got := cat.modelUpdates[37]; !reflect.DeepEqual(got, []string{"text", "vision", "audio"}) {
		t.Errorf("model update = %v, want [text vision audio]", got)
	}
}

func TestReconcileDoesNotTouchExplicitOverride(t *testing.T) {
	dir := t.TempDir()
	binDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "rad-info"), nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "m.rad"), []byte("rad"), 0o644); err != nil {
		t.Fatal(err)
	}
	explicit := []string{"text"}
	cat := &fakeCatalog{
		engines:   []store.Engine{{ID: 4, Kind: "radiance2"}},
		builds:    []store.Build{{ID: 29, EngineID: 4, BinaryPath: filepath.Join(binDir, "radiance")}},
		artifacts: []store.Artifact{{ID: 71, VariantID: 57, FilePath: "m.rad"}},
		variants:  []store.Variant{{ID: 57, ModelID: 37}},
		models:    []store.Model{{ID: 37, Modalities: []string{"text"}}},
		configs:   []store.Config{{ID: 81, VariantID: 57, WeightArtifactID: 71, EngineID: 4, BuildID: 29, Modalities: &explicit}},
	}
	d := New(cat, func() string { return dir }, nil)
	d.Run = func(context.Context, string, ...string) ([]byte, error) {
		return []byte("  radiance.encoder  vision\n"), nil
	}
	if _, err := d.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := cat.modelUpdates[37]; !reflect.DeepEqual(got, []string{"text", "vision"}) {
		t.Errorf("model update = %v, want [text vision]", got)
	}
}

func TestReconcileRemovesStaleDeclaredEncoder(t *testing.T) {
	dir := t.TempDir()
	binDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "rad-info"), nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "m.rad"), []byte("replaced"), 0o644); err != nil {
		t.Fatal(err)
	}
	cat := &fakeCatalog{
		engines:   []store.Engine{{ID: 4, Kind: "radiance2"}},
		builds:    []store.Build{{ID: 29, EngineID: 4, BinaryPath: filepath.Join(binDir, "radiance")}},
		artifacts: []store.Artifact{{ID: 71, VariantID: 57, FilePath: "m.rad"}},
		variants:  []store.Variant{{ID: 57, ModelID: 37}},
		models:    []store.Model{{ID: 37, Modalities: []string{"text", "vision"}}},
		configs:   []store.Config{{ID: 81, VariantID: 57, WeightArtifactID: 71, EngineID: 4, BuildID: 29}},
	}
	d := New(cat, func() string { return dir }, nil)
	d.Run = func(context.Context, string, ...string) ([]byte, error) {
		return []byte("  radiance.encoder  audio\n"), nil
	}
	n, err := d.Reconcile(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("Reconcile changed %d rows, want 1 (model only)", n)
	}
	if got := cat.modelUpdates[37]; !reflect.DeepEqual(got, []string{"text", "audio"}) {
		t.Errorf("declared encoder set = %v, want [text audio] (vision removed)", got)
	}
}

func TestReconcileAddsCodecAudioOutput(t *testing.T) {
	dir := t.TempDir()
	binDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "rad-info"), nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "speech.rad"), []byte("speech"), 0o644); err != nil {
		t.Fatal(err)
	}
	cat := &fakeCatalog{
		engines:   []store.Engine{{ID: 4, Kind: "radiance2"}},
		builds:    []store.Build{{ID: 29, EngineID: 4, BinaryPath: filepath.Join(binDir, "radiance")}},
		artifacts: []store.Artifact{{ID: 71, VariantID: 57, FilePath: "speech.rad"}},
		variants:  []store.Variant{{ID: 57, ModelID: 37}},
		models:    []store.Model{{ID: 37, Modalities: []string{"text"}}},
		configs:   []store.Config{{ID: 81, VariantID: 57, WeightArtifactID: 71, EngineID: 4, BuildID: 29}},
	}
	d := New(cat, func() string { return dir }, nil)
	d.Run = func(context.Context, string, ...string) ([]byte, error) {
		return []byte("  codec.encoder_depths  3 3 3\n  codec.decoder_depths  8 3 3\n"), nil
	}
	n, err := d.Reconcile(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("Reconcile changed %d rows, want 1 (one model row)", n)
	}
	if got := cat.modelUpdates[37]; !reflect.DeepEqual(got, []string{"text", "audio"}) {
		t.Errorf("input update = %v, want [text audio]", got)
	}
	if got := cat.outputUpdates[37]; !reflect.DeepEqual(got, []string{"audio"}) {
		t.Errorf("output update = %v, want [audio]", got)
	}
}

// A model shared with a llama.cpp config can carry modalities that variant's
// mmproj provides; the Radiance container must not remove them.
func TestReconcileSharedModelOnlyMerges(t *testing.T) {
	dir := t.TempDir()
	binDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "rad-info"), nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "m.rad"), []byte("rad"), 0o644); err != nil {
		t.Fatal(err)
	}
	cat := &fakeCatalog{
		engines:   []store.Engine{{ID: 1, Kind: "llamacpp"}, {ID: 4, Kind: "radiance2"}},
		builds:    []store.Build{{ID: 29, EngineID: 4, BinaryPath: filepath.Join(binDir, "radiance")}},
		artifacts: []store.Artifact{{ID: 71, VariantID: 57, FilePath: "m.rad"}, {ID: 72, VariantID: 57, FilePath: "m.gguf"}},
		variants:  []store.Variant{{ID: 57, ModelID: 37}},
		models:    []store.Model{{ID: 37, Modalities: []string{"text", "vision"}}},
		configs: []store.Config{
			{ID: 81, VariantID: 57, WeightArtifactID: 71, EngineID: 4, BuildID: 29},
			{ID: 82, VariantID: 57, WeightArtifactID: 72, EngineID: 1, BuildID: 29},
		},
	}
	d := New(cat, func() string { return dir }, nil)
	d.Run = func(context.Context, string, ...string) ([]byte, error) {
		return []byte("  radiance.encoder  audio\n"), nil
	}
	n, err := d.Reconcile(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("Reconcile changed %d rows, want 1", n)
	}
	if got := cat.modelUpdates[37]; !reflect.DeepEqual(got, []string{"text", "vision", "audio"}) {
		t.Errorf("shared model update = %v, want vision preserved + audio", got)
	}
}

func TestReconcileSkipsNonRadianceContainers(t *testing.T) {
	dir := t.TempDir()
	binDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "rad-info"), nil, 0o755); err != nil {
		t.Fatal(err)
	}
	cat := &fakeCatalog{
		engines:   []store.Engine{{ID: 1, Kind: "llamacpp"}, {ID: 4, Kind: "radiance2"}},
		builds:    []store.Build{{ID: 29, EngineID: 4, BinaryPath: filepath.Join(binDir, "radiance")}},
		artifacts: []store.Artifact{{ID: 71, VariantID: 57, FilePath: "m.rad"}, {ID: 72, VariantID: 58, FilePath: "m.gguf"}},
		variants:  []store.Variant{{ID: 57, ModelID: 37}, {ID: 58, ModelID: 38}},
		models:    []store.Model{{ID: 37, Modalities: []string{"text"}}, {ID: 38, Modalities: []string{"text"}}},
		configs: []store.Config{
			{ID: 82, VariantID: 58, WeightArtifactID: 72, EngineID: 4, BuildID: 29}, // not .rad
			{ID: 83, VariantID: 58, WeightArtifactID: 72, EngineID: 1, BuildID: 29}, // llama.cpp
		},
	}
	d := New(cat, func() string { return dir }, nil)
	d.Run = func(context.Context, string, ...string) ([]byte, error) {
		t.Fatal("rad-info must not run for skipped configs")
		return nil, nil
	}
	n, err := d.Reconcile(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("Reconcile changed %d, want 0", n)
	}
}

// A .rad that is replaced with one carrying an additional encoder is re-probed for a model that already has a
// non-text modality; the model row gains the new modality, and derive-mode configs are left alone so they keep
// inheriting whatever the model resolves to.
func TestReconcileRedetectsExistingModel(t *testing.T) {
	dir := t.TempDir()
	binDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "rad-info"), nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "m.rad"), []byte("replaced"), 0o644); err != nil {
		t.Fatal(err)
	}
	cat := &fakeCatalog{
		engines:   []store.Engine{{ID: 4, Kind: "radiance2"}},
		builds:    []store.Build{{ID: 29, EngineID: 4, BinaryPath: filepath.Join(binDir, "radiance")}},
		artifacts: []store.Artifact{{ID: 71, VariantID: 57, FilePath: "m.rad"}},
		variants:  []store.Variant{{ID: 57, ModelID: 37}},
		models:    []store.Model{{ID: 37, Modalities: []string{"text", "vision"}}},
		configs:   []store.Config{{ID: 81, VariantID: 57, WeightArtifactID: 71, EngineID: 4, BuildID: 29}},
	}
	d := New(cat, func() string { return dir }, nil)
	d.Run = func(context.Context, string, ...string) ([]byte, error) {
		return []byte("  radiance.encoder  vision,audio\n"), nil
	}
	n, err := d.Reconcile(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("Reconcile changed %d rows, want 1 (model only)", n)
	}
	if got := cat.modelUpdates[37]; !reflect.DeepEqual(got, []string{"text", "vision", "audio"}) {
		t.Errorf("model update = %v, want [text vision audio]", got)
	}
}

func TestParseRadInfoVideo(t *testing.T) {
	const video = "  video_preprocessor.patch_size  16\n"
	if got := ParseRadInfoMeta("  radiance.encoder  vision\n" + video); !reflect.DeepEqual(got, []string{"vision", "video"}) {
		t.Errorf("vision tower with video settings = %v, want vision, video", got)
	}
	if got := ParseRadInfoMeta("  radiance.encoder  vision\n"); !reflect.DeepEqual(got, []string{"vision"}) {
		t.Errorf("vision tower alone = %v, want vision", got)
	}
	// Without a vision tower the settings alone mean nothing.
	if got := ParseRadInfoMeta(video); len(got) != 0 {
		t.Errorf("video settings without a tower = %v, want none", got)
	}
}
