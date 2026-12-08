// SPDX-License-Identifier: Apache-2.0

package smith

// The brain chain is a priority order: the first member that fits without
// evicting anything is the brain, and later members are the fallback for when
// memory is short (operator, 2026-12-08: qwen4 first, gemma4 when there is
// not enough free memory).

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/jsaigou/the-forge/internal/engine"
	"github.com/jsaigou/the-forge/internal/sched"
	"github.com/jsaigou/the-forge/internal/store"
)

// loadSched records EnsureLoaded calls; models in fail are refused.
type loadSched struct {
	chainSched
	fail  map[string]bool
	asked []string
}

func (l *loadSched) EnsureLoaded(_ context.Context, req sched.EnsureRequest) (sched.Ticket, error) {
	l.asked = append(l.asked, req.Model)
	if l.fail[req.Model] {
		return sched.Ticket{}, errors.New("wont_fit")
	}
	return sched.Ticket{Model: req.Model, TargetSlot: "a3", Status: "loaded"}, nil
}

type fitPlacer struct {
	Placer
	plans map[string]engine.Plan
}

func (f fitPlacer) FitPlan(mode string) (engine.Plan, error) { return f.plans[mode], nil }

func seedTwoBrains(t *testing.T, db *store.DB) {
	t.Helper()
	seedBrainCatalog(t, db)
	ctx := context.Background()
	base, err := db.Catalog().ConfigByName(ctx, "ornith-35b")
	if err != nil {
		t.Fatalf("ConfigByName: %v", err)
	}
	for _, name := range []string{"big-brain", "small-brain"} {
		if _, err := db.Catalog().CreateConfig(ctx, store.Config{
			Name: name, VariantID: base.VariantID, WeightArtifactID: base.WeightArtifactID, EngineID: base.EngineID,
			NCtx: 131072, Status: "unverified", Visibility: "visible",
		}); err != nil {
			t.Fatalf("CreateConfig %s: %v", name, err)
		}
	}
}

func TestBrainPriority(t *testing.T) {
	free := engine.Plan{Fits: true, Slot: "a3"}
	needsEviction := engine.Plan{Fits: true, Slot: "a1", Evict: []string{"a1"}}
	needsSpecialists := engine.Plan{Fits: true, Slot: "a3", EvictSpecialists: []string{"tts"}}
	smallResident := sched.Status{Slots: map[string]string{"a2": "small-brain"}, IdleSeconds: map[string]*float64{"a2": f64(600)}}
	bigResident := sched.Status{Slots: map[string]string{"a1": "big-brain"}, IdleSeconds: map[string]*float64{"a1": f64(600)}}

	cases := []struct {
		name      string
		status    sched.Status
		bigPlan   engine.Plan
		fail      map[string]bool
		wantAsked []string
		wantModel string
	}{
		{"nothing loaded, room for the first", sched.Status{}, free, nil, []string{"big-brain"}, "big-brain"},
		{"first would evict a model: use the backup", sched.Status{}, needsEviction, nil, []string{"small-brain"}, "small-brain"},
		{"first would evict specialists: use the backup", sched.Status{}, needsSpecialists, nil, []string{"small-brain"}, "small-brain"},
		{"first does not fit at all: use the backup", sched.Status{}, engine.Plan{}, nil, []string{"small-brain"}, "small-brain"},
		{"first fails to load: use the backup", sched.Status{}, free, map[string]bool{"big-brain": true}, []string{"big-brain", "small-brain"}, "small-brain"},
		{"backup resident, room for the first again", smallResident, free, nil, []string{"big-brain"}, "big-brain"},
		{"backup resident, still no room", smallResident, needsEviction, nil, nil, "small-brain"},
		{"backup resident, first fails to load", smallResident, free, map[string]bool{"big-brain": true}, []string{"big-brain"}, "small-brain"},
		{"backup resident and busy, still no room", sched.Status{Slots: smallResident.Slots, IdleSeconds: map[string]*float64{"a2": f64(1)}},
			needsEviction, nil, nil, "small-brain"},
		{"first resident: nothing to load", bigResident, needsEviction, nil, nil, "big-brain"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			db := openDB(t)
			seedTwoBrains(t, db)
			sch := &loadSched{chainSched: chainSched{st: c.status}, fail: c.fail}
			s := New(Deps{Store: db, Settings: db.Settings(), Catalog: db.Catalog(), Sched: sch, Logf: t.Logf,
				Placer: fitPlacer{plans: map[string]engine.Plan{"big-brain": c.bigPlan, "small-brain": free}}})
			setSetting(t, db, SettingModel, `"big-brain"`)
			setSetting(t, db, SettingBrainChain, `["big-brain","small-brain"]`)

			br := s.ensureBrainLoaded(context.Background())
			if br.Resolution != BrainLocalSlot || br.Model != c.wantModel {
				t.Errorf("brain = %+v, want %s on a slot", br, c.wantModel)
			}
			if !reflect.DeepEqual(sch.asked, c.wantAsked) {
				t.Errorf("load requests = %v, want %v", sch.asked, c.wantAsked)
			}
		})
	}
}

// The self-eviction handoff moves smith to a remote model by writing
// smith.model. A chain must not silently override that.
func TestBrainChain_RemoteSmithModelOverridesChain(t *testing.T) {
	db := openDB(t)
	seedTwoBrains(t, db)
	sch := &chainSched{st: sched.Status{Slots: map[string]string{"a1": "big-brain"}, IdleSeconds: map[string]*float64{"a1": f64(600)}}}
	s := New(Deps{Store: db, Settings: db.Settings(), Catalog: db.Catalog(), Sched: sch, Logf: t.Logf})
	setSetting(t, db, SettingBrainChain, `["big-brain","small-brain"]`)
	setSetting(t, db, SettingModel, `"deepseek-chat"`)

	br := s.Brain(context.Background())
	if br.Resolution != BrainRemote || br.Model != "deepseek-chat" {
		t.Fatalf("Brain = %+v, want the remote smith.model", br)
	}
}
