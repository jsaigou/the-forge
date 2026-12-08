// SPDX-License-Identifier: Apache-2.0

package store

// The catalog join from a Config to what it can do: Config -> Variant -> Model, plus the linked mmproj Artifact. Four callers used to walk it
// themselves (a0's request gates, a0's /v1/models, and the dashboard cards), each with its own idea of what a failed lookup means. They now share
// this one function, so a0 and the dashboard can never disagree about a Config, and there is one failure rule:
//
//   - a lookup that fails (the store errors, or the Variant or Model is not there) is an error: the answer is UNKNOWN. The caller decides what
//     unknown means for it (a0's gates fail open: an unresolvable catalog never blocks a request; /v1/models leaves `architecture` out);
//   - a linked mmproj Artifact that does not exist counts as missing, so the Config does not claim a capability whose file is gone. (With foreign
//     keys on the column is cleared when its Artifact is deleted, so this is a defensive rule, not a path real data takes.)
//
// The lookup is a seam with two adapters: CatalogLookup reads live, by id, for the per-request gates; SnapshotLookup answers from rows the caller
// already loaded, for listings and cards. This module caches nothing; each caller keeps its own freshness.

import (
	"context"
	"errors"
	"fmt"

	"github.com/jsaigou/the-forge/internal/enginekind"
)

// ConfigLookup is the rows the join needs, by id. A row that is not there is an error wrapping ErrNotFound.
type ConfigLookup interface {
	Variant(ctx context.Context, id int64) (Variant, error)
	Model(ctx context.Context, id int64) (Model, error)
	Artifact(ctx context.Context, id int64) (Artifact, error)
}

// EngineKindLookup is the optional ConfigLookup extension that answers whether a Config's engine takes a separate
// projector (enginekind.Spec.RequiresMMProj). A lookup that cannot answer keeps the llama.cpp rule (requires an
// mmproj), so an old adapter never suddenly advertises a modality the engine cannot deliver; production adapters
// implement it so Radiance configs inherit their model's modalities without one.
type EngineKindLookup interface {
	EngineKind(ctx context.Context, id int64) (string, error)
}

// configNeedsProjectorRule reports whether the engine kind can change this config's answer at all. A text-only model
// with text output resolves the same under either rule, so the hot path (every chat request runs a config resolution
// for the capability gates) never pays for the engine lookup. An explicit override on the side in question wins before
// the rule is consulted, so it does not need the kind either.
func configNeedsProjectorRule(c Config, mdl Model) bool {
	if c.Modalities == nil {
		for _, m := range mdl.Modalities {
			if m != "text" {
				return true
			}
		}
	}
	if c.OutputModalities == nil {
		for _, o := range mdl.OutputModalities {
			if o == OutputAudio {
				return true
			}
		}
	}
	return false
}

// engineRequiresMMProj resolves the engine's projector requirement. Anything that cannot be resolved (no adapter, an
// unknown engine id, a kind missing from the table) keeps the historical llama.cpp answer.
func engineRequiresMMProj(ctx context.Context, lk ConfigLookup, cfg Config) bool {
	el, ok := lk.(EngineKindLookup)
	if !ok {
		return true
	}
	kind, err := el.EngineKind(ctx, cfg.EngineID)
	if err != nil {
		return true
	}
	spec, err := enginekind.Lookup(kind)
	if err != nil {
		return true
	}
	return spec.RequiresMMProj
}

// EngineRequiresMMProj reports whether cfg's engine takes its encoders from a separate projector file.
func EngineRequiresMMProj(ctx context.Context, lk ConfigLookup, cfg Config) bool {
	return engineRequiresMMProj(ctx, lk, cfg)
}

// ResolvedConfig is what one Config can do, with the Model it resolves to.
type ResolvedConfig struct {
	Model  Model
	Input  ModalityResolution
	Output OutputModalityResolution
}

// ResolveConfig walks Config -> Variant -> Model (-> mmproj Artifact) and applies ResolveModalities and ResolveOutputModalities. The error means
// the answer is unknown; see the package comment above for what each caller does with that.
func ResolveConfig(ctx context.Context, lk ConfigLookup, c Config) (ResolvedConfig, error) {
	v, err := lk.Variant(ctx, c.VariantID)
	if err != nil {
		return ResolvedConfig{}, fmt.Errorf("resolve config %q: variant: %w", c.Name, err)
	}
	mdl, err := lk.Model(ctx, v.ModelID)
	if err != nil {
		return ResolvedConfig{}, fmt.Errorf("resolve config %q: model: %w", c.Name, err)
	}
	mmprojMissing := false
	if c.MMProjArtifactID != 0 {
		a, err := lk.Artifact(ctx, c.MMProjArtifactID)
		switch {
		case err == nil:
			mmprojMissing = a.Missing
		case errors.Is(err, ErrNotFound):
			mmprojMissing = true // the linked file's row is gone: do not claim what it would have enabled
		default:
			return ResolvedConfig{}, fmt.Errorf("resolve config %q: mmproj: %w", c.Name, err)
		}
	}
	needsMMProj := true
	if configNeedsProjectorRule(c, mdl) {
		needsMMProj = engineRequiresMMProj(ctx, lk, c)
	}
	return ResolvedConfig{
		Model:  mdl,
		Input:  ResolveModalitiesForEngine(c, mdl, mmprojMissing, needsMMProj),
		Output: ResolveOutputModalitiesForEngine(c, mdl, mmprojMissing, needsMMProj),
	}, nil
}

// CatalogLookup is the live adapter: one point query per row, for callers on the request path.
func CatalogLookup(cat Catalog) ConfigLookup { return catalogLookup{cat} }

type catalogLookup struct{ cat Catalog }

func (l catalogLookup) Variant(ctx context.Context, id int64) (Variant, error) {
	return l.cat.GetVariant(ctx, id)
}
func (l catalogLookup) Model(ctx context.Context, id int64) (Model, error) {
	return l.cat.GetModel(ctx, id)
}
func (l catalogLookup) Artifact(ctx context.Context, id int64) (Artifact, error) {
	return l.cat.GetArtifact(ctx, id)
}

// engineGetter is the optional by-id read catalogView implements. ConfigLookup runs on the request path (the
// modality/capability gates and capability substitution), so the live adapter uses a point read when it can and only
// falls back to a table scan for a Catalog implementation that does not expose one.
type engineGetter interface {
	GetEngine(ctx context.Context, id int64) (Engine, error)
}

// EngineKind answers the optional EngineKindLookup extension.
func (l catalogLookup) EngineKind(ctx context.Context, id int64) (string, error) {
	if g, ok := l.cat.(engineGetter); ok {
		e, err := g.GetEngine(ctx, id)
		if err != nil {
			return "", err
		}
		return e.Kind, nil
	}
	engines, err := l.cat.ListEngines(ctx)
	if err != nil {
		return "", err
	}
	for _, e := range engines {
		if e.ID == id {
			return e.Kind, nil
		}
	}
	return "", fmt.Errorf("%w: engine %d", ErrNotFound, id)
}

// SnapshotLookup is the in-memory adapter over rows the caller already holds, for listings and cards that resolve many
// Configs at once. It has no engines and therefore keeps the llama.cpp projector rule; callers that have the engine
// rows should use SnapshotLookupWithEngines.
func SnapshotLookup(variants []Variant, models []Model, artifacts []Artifact) ConfigLookup {
	return SnapshotLookupWithEngines(variants, models, artifacts, nil)
}

// SnapshotLookupWithEngines is SnapshotLookup plus the engine rows, so engine-aware modality resolution (Radiance's
// in-container encoders) works from an existing snapshot. engines nil keeps the llama.cpp rule for every config.
func SnapshotLookupWithEngines(variants []Variant, models []Model, artifacts []Artifact, engines []Engine) ConfigLookup {
	l := snapshotLookup{
		variants:       make(map[int64]Variant, len(variants)),
		models:         make(map[int64]Model, len(models)),
		artifacts:      make(map[int64]Artifact, len(artifacts)),
		engineKindByID: make(map[int64]string, len(engines)),
	}
	for _, v := range variants {
		l.variants[v.ID] = v
	}
	for _, m := range models {
		l.models[m.ID] = m
	}
	for _, a := range artifacts {
		l.artifacts[a.ID] = a
	}
	for _, e := range engines {
		l.engineKindByID[e.ID] = e.Kind
	}
	return l
}

type snapshotLookup struct {
	variants       map[int64]Variant
	models         map[int64]Model
	artifacts      map[int64]Artifact
	engineKindByID map[int64]string
}

func (l snapshotLookup) Variant(_ context.Context, id int64) (Variant, error) {
	if v, ok := l.variants[id]; ok {
		return v, nil
	}
	return Variant{}, fmt.Errorf("%w: variant %d", ErrNotFound, id)
}
func (l snapshotLookup) Model(_ context.Context, id int64) (Model, error) {
	if m, ok := l.models[id]; ok {
		return m, nil
	}
	return Model{}, fmt.Errorf("%w: model %d", ErrNotFound, id)
}
func (l snapshotLookup) Artifact(_ context.Context, id int64) (Artifact, error) {
	if a, ok := l.artifacts[id]; ok {
		return a, nil
	}
	return Artifact{}, fmt.Errorf("%w: artifact %d", ErrNotFound, id)
}

func (l snapshotLookup) EngineKind(_ context.Context, id int64) (string, error) {
	if kind, ok := l.engineKindByID[id]; ok {
		return kind, nil
	}
	return "", fmt.Errorf("%w: engine %d", ErrNotFound, id)
}
