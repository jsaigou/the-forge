// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/jsaigou/the-forge/internal/store"
)

func TestResolveModalities(t *testing.T) {
	visionModel := store.Model{Modalities: []string{"text", "vision"}}
	textOnlyModel := store.Model{Modalities: []string{"text"}}
	emptyModalitiesModel := store.Model{Modalities: nil}

	cases := []struct {
		name          string
		cfg           store.Config
		mdl           store.Model
		mmprojMissing bool
		wantEnabled   []string
		wantUnavail   []string
		wantReason    string
	}{
		{
			name:        "explicit override wins verbatim",
			cfg:         store.Config{MMProjArtifactID: 0, Modalities: ptr([]string{"text", "vision"})},
			mdl:         textOnlyModel, // override should win even though the model itself is text-only
			wantEnabled: []string{"text", "vision"},
		},
		{
			name:        "explicit EMPTY override forces text-only",
			cfg:         store.Config{MMProjArtifactID: 42, Modalities: ptr([]string{})},
			mdl:         visionModel, // override should win even though model+mmproj would otherwise allow vision
			wantEnabled: []string{"text"},
		},
		{
			name:        "no mmproj linked is text-only with a gap",
			cfg:         store.Config{MMProjArtifactID: 0, Modalities: nil},
			mdl:         visionModel,
			wantEnabled: []string{"text"},
			wantUnavail: []string{"vision"},
			wantReason:  store.ModalityReasonNoMMProj,
		},
		{
			name:        "no mmproj linked, text-only model has no gap to report",
			cfg:         store.Config{MMProjArtifactID: 0, Modalities: nil},
			mdl:         textOnlyModel,
			wantEnabled: []string{"text"},
		},
		{
			name:          "mmproj missing on disk is text-only with a gap",
			cfg:           store.Config{MMProjArtifactID: 7, Modalities: nil},
			mdl:           visionModel,
			mmprojMissing: true,
			wantEnabled:   []string{"text"},
			wantUnavail:   []string{"vision"},
			wantReason:    store.ModalityReasonMMProjMissing,
		},
		{
			name:        "mmproj linked and present inherits model modalities",
			cfg:         store.Config{MMProjArtifactID: 7, Modalities: nil},
			mdl:         visionModel,
			wantEnabled: []string{"text", "vision"},
		},
		{
			name:        "model with nil modalities resolves to text only",
			cfg:         store.Config{MMProjArtifactID: 7, Modalities: nil},
			mdl:         emptyModalitiesModel,
			wantEnabled: []string{"text"},
		},
		{
			name: "unknown/zero artifact id must be treated as not-missing",
			cfg:  store.Config{MMProjArtifactID: 0, Modalities: nil},
			mdl:  visionModel,
			// mmprojMissing=true here would be a caller bug (MMProjArtifactID
			// is 0, so there's no artifact to be missing) — confirms the
			// "no mmproj linked" branch is checked first regardless.
			mmprojMissing: true,
			wantEnabled:   []string{"text"},
			wantUnavail:   []string{"vision"},
			wantReason:    store.ModalityReasonNoMMProj,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := store.ResolveModalities(tc.cfg, tc.mdl, tc.mmprojMissing)
			if !reflect.DeepEqual(res.Enabled, tc.wantEnabled) {
				t.Errorf("Enabled = %v, want %v", res.Enabled, tc.wantEnabled)
			}
			if !reflect.DeepEqual(res.Unavailable, tc.wantUnavail) && !(len(res.Unavailable) == 0 && len(tc.wantUnavail) == 0) {
				t.Errorf("Unavailable = %v, want %v", res.Unavailable, tc.wantUnavail)
			}
			if res.Reason != tc.wantReason {
				t.Errorf("Reason = %q, want %q", res.Reason, tc.wantReason)
			}
		})
	}
}

// An engine that carries its encoders inside the model container (Radiance) does not take an mmproj, so the model's
// own modalities are the truth; the projector-gap reasons belong only to llama.cpp.
func TestResolveModalitiesForEngine(t *testing.T) {
	visionModel := store.Model{Modalities: []string{"text", "vision"}}
	cases := []struct {
		name            string
		cfg             store.Config
		mdl             store.Model
		mmprojMissing   bool
		requiresMMProj  bool
		wantEnabled     []string
		wantUnavailable []string
		wantReason      string
	}{
		{
			name:           "radiance inherits model vision without an mmproj",
			cfg:            store.Config{},
			mdl:            visionModel,
			requiresMMProj: false,
			wantEnabled:    []string{"text", "vision"},
		},
		{
			name:           "radiance ignores a missing mmproj",
			cfg:            store.Config{MMProjArtifactID: 7},
			mdl:            visionModel,
			mmprojMissing:  true,
			requiresMMProj: false,
			wantEnabled:    []string{"text", "vision"},
		},
		{
			name:           "explicit override still wins for radiance",
			cfg:            store.Config{Modalities: ptr([]string{"text"})},
			mdl:            visionModel,
			requiresMMProj: false,
			wantEnabled:    []string{"text"},
		},
		{
			name:            "llama.cpp still needs the mmproj",
			cfg:             store.Config{},
			mdl:             visionModel,
			requiresMMProj:  true,
			wantEnabled:     []string{"text"},
			wantUnavailable: []string{"vision"},
			wantReason:      store.ModalityReasonNoMMProj,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := store.ResolveModalitiesForEngine(tc.cfg, tc.mdl, tc.mmprojMissing, tc.requiresMMProj)
			if !reflect.DeepEqual(res.Enabled, tc.wantEnabled) {
				t.Errorf("Enabled = %v, want %v", res.Enabled, tc.wantEnabled)
			}
			if !reflect.DeepEqual(res.Unavailable, tc.wantUnavailable) && !(len(res.Unavailable) == 0 && len(tc.wantUnavailable) == 0) {
				t.Errorf("Unavailable = %v, want %v", res.Unavailable, tc.wantUnavailable)
			}
			if res.Reason != tc.wantReason {
				t.Errorf("Reason = %q, want %q", res.Reason, tc.wantReason)
			}
		})
	}
}

func ptr[T any](v T) *T { return &v }

// TestModalityDetectorWrites covers the narrow model-row writes internal/modalitydetect uses.
func TestModalityDetectorWrites(t *testing.T) {
	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	cat := db.Catalog()

	mdlID, err := cat.CreateModel(ctx, store.Model{Name: "Probe"})
	if err != nil {
		t.Fatal(err)
	}
	if changed, err := cat.MergeModelModalities(ctx, mdlID, []string{"text", "vision"}); err != nil || !changed {
		t.Fatalf("model update = %v, %v; want true, nil", changed, err)
	}
	mdl, _ := cat.GetModel(ctx, mdlID)
	if !reflect.DeepEqual(mdl.Modalities, []string{"text", "vision"}) {
		t.Errorf("model modalities = %v, want [text vision]", mdl.Modalities)
	}
	if changed, err := cat.MergeModelModalities(ctx, mdlID, []string{"text", "audio"}); err != nil || !changed {
		t.Errorf("second model update = %v, %v; want true, nil", changed, err)
	}
	mdl, _ = cat.GetModel(ctx, mdlID)
	if !reflect.DeepEqual(mdl.Modalities, []string{"text", "vision", "audio"}) {
		t.Errorf("merged modalities = %v, want [text vision audio]", mdl.Modalities)
	}
	if changed, err := cat.MergeModelModalities(ctx, mdlID, []string{"text", "vision"}); err != nil || changed {
		t.Errorf("no-op merge = %v, %v; want false, nil", changed, err)
	}
	if changed, err := cat.SetModelModalities(ctx, mdlID, []string{"text", "vision"}); err != nil || !changed {
		t.Errorf("declared set = %v, %v; want true, nil", changed, err)
	}
	mdl, _ = cat.GetModel(ctx, mdlID)
	if !reflect.DeepEqual(mdl.Modalities, []string{"text", "vision"}) {
		t.Errorf("declared set = %v, want [text vision] (audio removed)", mdl.Modalities)
	}
	if changed, err := cat.MergeModelOutputModalities(ctx, mdlID, []string{"audio"}); err != nil || !changed {
		t.Errorf("output merge = %v, %v; want true, nil", changed, err)
	}
	mdl, _ = cat.GetModel(ctx, mdlID)
	if !reflect.DeepEqual(mdl.OutputModalities, []string{"text", "audio"}) {
		t.Errorf("output modalities = %v, want [text audio]", mdl.OutputModalities)
	}
	if changed, err := cat.MergeModelOutputModalities(ctx, mdlID, []string{"audio"}); err != nil || changed {
		t.Errorf("no-op output merge = %v, %v; want false, nil", changed, err)
	}
	if _, err := cat.MergeModelModalities(ctx, mdlID, []string{"smell"}); err == nil {
		t.Error("invalid modality accepted")
	}
	if _, err := cat.MergeModelModalities(ctx, mdlID, nil); err == nil {
		t.Error("empty modality list accepted")
	}
	if _, err := cat.MergeModelModalities(ctx, 99999, []string{"text"}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("missing model update = %v, want ErrNotFound", err)
	}

}
