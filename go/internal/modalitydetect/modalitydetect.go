// SPDX-License-Identifier: Apache-2.0

// Package modalitydetect fills catalog modality facts for engines that carry
// their encoders inside the model container. Radiance's .rad stores a vision
// tower (and, for speech models, a codec) without a separate mmproj artifact,
// so the llama.cpp mmproj rule cannot describe it. The container's own
// metadata is authoritative: `rad-info --meta` prints it without touching the
// GPU, and `radiance.encoder` names the encoders it carries.
//
// Detection is additive and idempotent. Input modalities are authoritative
// when the container declares a recognized radiance.encoder and the model is
// not shared with a projector engine (so a replaced .rad can remove a stale
// encoder); otherwise they are unioned in. Output modalities are only ever
// added: a container has no "no decoder" declaration, so audio output is never
// removed automatically. Configs are not materialized; they keep deriving from
// the model through store.ResolveModalitiesForEngine.
package modalitydetect

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jsaigou/the-forge/internal/enginekind"
	"github.com/jsaigou/the-forge/internal/store"
)

// Catalog is the slice of the catalog this package reads and writes.
type Catalog interface {
	ListConfigs(ctx context.Context) ([]store.Config, error)
	ListEngines(ctx context.Context) ([]store.Engine, error)
	ListBuilds(ctx context.Context) ([]store.Build, error)
	ListArtifacts(ctx context.Context) ([]store.Artifact, error)
	ListVariants(ctx context.Context) ([]store.Variant, error)
	ListModels(ctx context.Context) ([]store.Model, error)
	MergeModelModalities(ctx context.Context, id int64, modalities []string) (bool, error)
	SetModelModalities(ctx context.Context, id int64, modalities []string) (bool, error)
	MergeModelOutputModalities(ctx context.Context, id int64, modalities []string) (bool, error)
}

// radInfo is what one .rad container reports: the input encoders in
// radiance.encoder (authoritative when that line is present), plus the audio
// codec's encoder/decoder depths. The codec keys are what a speech container
// exposes; there is no explicit output-modality declaration.
type radInfo struct {
	input    []string
	output   []string
	declared bool // radiance.encoder was present, so input is authoritative
}

// Detector reconciles container-reported modalities into the catalog.
type Detector struct {
	Cat Catalog
	// ModelsDir resolves a catalog artifact's relative file_path. Empty means
	// the path is used as-is (absolute paths still work).
	ModelsDir func() string
	// Run executes rad-info. Defaults to exec.CommandContext.Output; injected
	// in tests.
	Run func(ctx context.Context, name string, args ...string) ([]byte, error)
	// Timeout bounds one rad-info run. Zero means 5s.
	Timeout time.Duration
	Logf    func(format string, args ...any)

	// probes memoizes a container's rad-info result by path + mtime + size, so
	// a text-only container (or one already found) is not re-launched every
	// tick. A replaced file changes the key and is probed again.
	mu     sync.Mutex
	probes map[string]radInfo
}

// New builds a production Detector. logf nil means no logging.
func New(cat Catalog, modelsDir func() string, logf func(string, ...any)) *Detector {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return &Detector{
		Cat:       cat,
		ModelsDir: modelsDir,
		Timeout:   5 * time.Second,
		Logf:      logf,
		probes:    map[string]radInfo{},
		Run: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			return exec.CommandContext(ctx, name, args...).Output()
		},
	}
}

// modelPlan is one model row's detected encoders/decoder and the derive-mode
// configs that should inherit input modalities, accumulated across variants so
// one pass writes the union once instead of overwriting per config.
type modelPlan struct {
	model    store.Model
	input    []string
	output   []string
	declared bool // any variant's recognized radiance.encoder made input authoritative
}

// Reconcile scans the catalog once and returns how many rows (model and
// config) it updated. Listing failures are returned; a per-config rad-info
// failure is logged and skipped (one unreadable container must not stop the
// rest).
func (d *Detector) Reconcile(ctx context.Context) (int, error) {
	cfgs, err := d.Cat.ListConfigs(ctx)
	if err != nil {
		return 0, fmt.Errorf("modalitydetect: list configs: %w", err)
	}
	engines, err := d.Cat.ListEngines(ctx)
	if err != nil {
		return 0, fmt.Errorf("modalitydetect: list engines: %w", err)
	}
	builds, err := d.Cat.ListBuilds(ctx)
	if err != nil {
		return 0, fmt.Errorf("modalitydetect: list builds: %w", err)
	}
	artifacts, err := d.Cat.ListArtifacts(ctx)
	if err != nil {
		return 0, fmt.Errorf("modalitydetect: list artifacts: %w", err)
	}
	variants, err := d.Cat.ListVariants(ctx)
	if err != nil {
		return 0, fmt.Errorf("modalitydetect: list variants: %w", err)
	}
	models, err := d.Cat.ListModels(ctx)
	if err != nil {
		return 0, fmt.Errorf("modalitydetect: list models: %w", err)
	}

	kindByID := make(map[int64]string, len(engines))
	for _, e := range engines {
		kindByID[e.ID] = e.Kind
	}
	buildByID := make(map[int64]store.Build, len(builds))
	for _, b := range builds {
		buildByID[b.ID] = b
	}
	artifactByID := make(map[int64]store.Artifact, len(artifacts))
	for _, a := range artifacts {
		artifactByID[a.ID] = a
	}
	variantByID := make(map[int64]store.Variant, len(variants))
	for _, v := range variants {
		variantByID[v.ID] = v
	}
	modelByID := make(map[int64]store.Model, len(models))
	for _, m := range models {
		modelByID[m.ID] = m
	}

	// A model shared with a config on a projector engine (llama.cpp) can carry
	// modalities that only that variant's mmproj provides. The detector must
	// never remove those, so exact-set input replacement is limited to models
	// that are Radiance-only.
	sharedWithProjector := map[int64]bool{}
	for _, cfg := range cfgs {
		spec, err := enginekind.Lookup(kindByID[cfg.EngineID])
		if err != nil || !spec.RequiresMMProj {
			continue
		}
		if variant, ok := variantByID[cfg.VariantID]; ok {
			sharedWithProjector[variant.ModelID] = true
		}
	}

	plans := map[int64]*modelPlan{}
	for _, cfg := range cfgs {
		spec, err := enginekind.Lookup(kindByID[cfg.EngineID])
		if err != nil || spec.RequiresMMProj {
			continue
		}
		weight, ok := artifactByID[cfg.WeightArtifactID]
		if !ok || !strings.EqualFold(filepath.Ext(weight.FilePath), ".rad") {
			continue
		}
		variant, ok := variantByID[cfg.VariantID]
		if !ok {
			continue
		}
		model, ok := modelByID[variant.ModelID]
		if !ok {
			continue
		}
		build, ok := buildByID[cfg.BuildID]
		if !ok || build.Retired || build.BinaryPath == "" {
			continue
		}
		infoPath := filepath.Join(filepath.Dir(build.BinaryPath), "rad-info")
		if _, err := os.Stat(infoPath); err != nil {
			continue
		}
		modelPath := d.resolvePath(weight.FilePath)
		if _, err := os.Stat(modelPath); err != nil {
			continue
		}

		info, err := d.probe(ctx, infoPath, modelPath)
		if err != nil {
			d.Logf("modalitydetect: config %q: %v", cfg.Name, err)
			continue
		}
		if len(info.input) == 0 && len(info.output) == 0 && !info.declared {
			continue
		}
		plan := plans[model.ID]
		if plan == nil {
			plan = &modelPlan{model: model}
			plans[model.ID] = plan
		}
		plan.input = unionModalities(plan.input, info.input)
		plan.output = unionValues(plan.output, info.output)
		if !sharedWithProjector[model.ID] {
			plan.declared = plan.declared || info.declared
		}
	}

	changed := 0
	for _, plan := range plans {
		modelChanged := false
		var inputErr error
		if plan.declared {
			// The container explicitly declares its encoders and the model is
			// Radiance-only: the detected set is authoritative, so a replaced
			// .rad that dropped one removes it.
			inputChanged, err := d.Cat.SetModelModalities(ctx, plan.model.ID, store.MergeModalities(nil, plan.input))
			inputErr = err
			modelChanged = modelChanged || inputChanged
		} else if len(plan.input) > 0 {
			inputChanged, err := d.Cat.MergeModelModalities(ctx, plan.model.ID, store.MergeModalities(plan.model.Modalities, plan.input))
			inputErr = err
			modelChanged = modelChanged || inputChanged
		}
		if inputErr != nil {
			d.Logf("modalitydetect: model %q: %v", plan.model.Name, inputErr)
			continue
		}
		if len(plan.output) > 0 {
			outputChanged, err := d.Cat.MergeModelOutputModalities(ctx, plan.model.ID, plan.output)
			if err != nil {
				d.Logf("modalitydetect: model %q outputs: %v", plan.model.Name, err)
			} else {
				modelChanged = modelChanged || outputChanged
			}
		}
		if modelChanged {
			changed++
		}
	}

	return changed, nil
}

func (d *Detector) resolvePath(path string) string {
	if path == "" || filepath.IsAbs(path) || d.ModelsDir == nil {
		return path
	}
	dir := d.ModelsDir()
	if dir == "" {
		return path
	}
	return filepath.Join(dir, path)
}

func (d *Detector) probe(ctx context.Context, infoPath, modelPath string) (radInfo, error) {
	key, ok := probeKey(infoPath, modelPath)
	if ok {
		d.mu.Lock()
		info, hit := d.probes[key]
		d.mu.Unlock()
		if hit {
			return info, nil
		}
	}
	info, err := d.detect(ctx, infoPath, modelPath)
	if err != nil {
		return radInfo{}, err
	}
	if ok {
		d.mu.Lock()
		if d.probes == nil {
			d.probes = map[string]radInfo{}
		}
		d.probes[key] = info
		d.mu.Unlock()
	}
	return info, nil
}

func probeKey(infoPath, modelPath string) (string, bool) {
	st, err := os.Stat(modelPath)
	if err != nil {
		return "", false
	}
	return fmt.Sprintf("%s|%s|%d|%d", infoPath, modelPath, st.ModTime().UnixNano(), st.Size()), true
}

func (d *Detector) detect(ctx context.Context, infoPath, modelPath string) (radInfo, error) {
	timeout := d.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	out, err := d.Run(cctx, infoPath, "--meta", modelPath)
	if err != nil {
		return radInfo{}, fmt.Errorf("rad-info --meta: %w", err)
	}
	return ParseRadInfo(string(out)), nil
}

// ParseRadInfo extracts what a Radiance container reports. A recognized
// `radiance.encoder` value (vision and/or audio) makes the input set
// authoritative; an unrecognized value is ignored and does not. `codec.encoder_depths` and
// `codec.decoder_depths` describe a speech codec: the former adds audio input,
// the latter audio output. A vision encoder with `video_preprocessor.*` keys adds
// video input. Anything unrecognized is ignored.
func ParseRadInfo(meta string) radInfo {
	var info radInfo
	var input, output []string
	videoPreprocessor := false
	for _, line := range strings.Split(meta, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if strings.HasPrefix(fields[0], "video_preprocessor.") {
			videoPreprocessor = true
		}
		switch fields[0] {
		case "radiance.encoder":
			recognized := false
			for _, value := range fields[1:] {
				for _, part := range strings.FieldsFunc(value, func(r rune) bool {
					return r == ',' || r == '+' || r == '/' || r == '|'
				}) {
					switch strings.ToLower(part) {
					case "vision", "image":
						input = appendUnique(input, "vision")
						recognized = true
					case "audio", "speech":
						input = appendUnique(input, "audio")
						recognized = true
					}
				}
			}
			// An unrecognized value (a future encoder name) is not an
			// authoritative empty set: it must not remove real modalities.
			info.declared = info.declared || recognized
		case "codec.encoder_depths":
			input = appendUnique(input, "audio")
		case "codec.decoder_depths":
			output = appendUnique(output, "audio")
		}
	}
	// Video runs through the vision tower, so it needs both: the encoder and the settings that say how frames are cut.
	if videoPreprocessor && slices.Contains(input, "vision") {
		input = append(input, "video")
	}
	info.input = input
	info.output = output
	return info
}

// ParseRadInfoMeta is the input-only view of ParseRadInfo, kept for callers
// that only care which input modalities the container reports.
func ParseRadInfoMeta(meta string) []string {
	return ParseRadInfo(meta).input
}

func appendUnique(xs []string, v string) []string {
	for _, x := range xs {
		if x == v {
			return xs
		}
	}
	return append(xs, v)
}

func unionValues(a, b []string) []string {
	out := append([]string(nil), a...)
	for _, v := range b {
		out = appendUnique(out, v)
	}
	return out
}

func unionModalities(a, b []string) []string {
	seen := make(map[string]bool, len(a)+len(b))
	out := make([]string, 0, len(a)+len(b))
	for _, group := range [][]string{a, b} {
		for _, m := range group {
			if m != "text" && !seen[m] {
				seen[m] = true
				out = append(out, m)
			}
		}
	}
	return out
}

func hasNonText(mods []string) bool {
	for _, m := range mods {
		if m != "text" {
			return true
		}
	}
	return false
}
