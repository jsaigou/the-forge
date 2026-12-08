// SPDX-License-Identifier: Apache-2.0

package engine

// FitPlan tests for idle on-demand specialist-pool members as eviction
// candidates. A leftover specialist (the 2026-12-04 qwen38-flash-next case:
// an idle Nemotron transcribe holding ~20 GiB in s4) used to make a large
// LLM load permanently impossible, and the refusal claimed no other GPU
// memory holder could be freed. The plan now offers the idle member, names
// it, and the scheduler executes the unload.

import (
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/jsaigou/the-forge/internal/config"
)

// specialistManager stages an idle on-demand specialist in s4 holding
// gpuGiB, on a host with availGiB available and GTT of gttGiB already used.
// The mode to place needs incidentNeedBytes (50 GiB).
func specialistManager(t *testing.T, gpuGiB, gttGiB, availGiB int64) *Manager {
	t.Helper()
	cfg := siblingConfig(t)
	cfg.SpecialistSlots = map[string]config.Slot{
		"s4": {Unit: "forge-pool@s4", Port: 8103, Label: "S4", Order: 4},
	}
	const kibPerGiB = 1024 * 1024
	meminfo := "MemTotal: " + strconv.FormatInt(128*kibPerGiB, 10) + " kB\nMemAvailable: " + strconv.FormatInt(availGiB*kibPerGiB, 10) + " kB\n"
	root := incidentProcRoot(t, -1, 0, meminfo)
	pid := filepath.Join(root, "600")
	put(t, filepath.Join(pid, "comm"), "llama-server\n")
	put(t, filepath.Join(pid, "status"), "VmRSS:\t0 kB\nRssAnon:\t0 kB\nRssFile:\t0 kB\nRssShmem:\t0 kB\n")
	put(t, filepath.Join(pid, "fdinfo", "3"), "drm-driver:\tamdgpu\ndrm-client-id:\t7\ndrm-memory-gtt:\t"+
		strconv.FormatInt(gpuGiB*kibPerGiB, 10)+" KiB\n")
	sys := newFakeSys()
	sys.mainPIDs["forge-pool@s4"] = 600
	m, _, _ := newIncidentManager(t, cfg, sys, incidentGPU(t, gttGiB*incidentGiB, 120*incidentGiB), root, nil)
	m.d.ReclaimableSpecialists = func() []string { return []string{"s4"} }
	return m
}

func TestFitPlanProposesIdleSpecialistUnload(t *testing.T) {
	// 0 GiB free for a 50 GiB model; unloading the idle 60 GiB specialist closes the gap.
	m := specialistManager(t, 60, 60, 6)

	plan, err := m.FitPlan("gemma")
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.EvictSpecialists) != 1 || plan.EvictSpecialists[0] != "s4" {
		t.Fatalf("plan = %+v, want s4 proposed for unload", plan)
	}
	if plan.SpecialistBytes != float64(60*incidentGiB) {
		t.Errorf("SpecialistBytes = %v, want %d", plan.SpecialistBytes, 60*incidentGiB)
	}
	if !plan.Fits || plan.Slot == "" {
		t.Errorf("plan = %+v, want Fits with a placement once s4 is unloaded", plan)
	}
	if !strings.Contains(plan.Message, "s4") {
		t.Errorf("message = %q, want it to name the specialist", plan.Message)
	}
}

func TestFitPlanLeavesSpecialistAloneWhenSlotsSuffice(t *testing.T) {
	// 52 GiB free for a 50 GiB need: fits without touching the specialist.
	m := specialistManager(t, 60, 60, 60)

	plan, err := m.FitPlan("gemma")
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.EvictSpecialists) != 0 || plan.SpecialistBytes != 0 {
		t.Fatalf("plan = %+v, want the specialist untouched", plan)
	}
	if !plan.Fits {
		t.Fatalf("plan = %+v, want Fits", plan)
	}
}

func TestFitPlanNamesSpecialistEvenWhenItIsNotEnough(t *testing.T) {
	// 5 GiB from the specialist is still far short of 50 GiB: the refusal must
	// name it instead of claiming nothing else can be freed.
	m := specialistManager(t, 5, 5, 6)

	plan, err := m.FitPlan("gemma")
	if err != nil {
		t.Fatal(err)
	}
	if plan.Fits || plan.Slot != "" {
		t.Fatalf("plan = %+v, want refusal", plan)
	}
	if len(plan.EvictSpecialists) != 0 {
		t.Errorf("plan = %+v, a refusal must not ask for an unload that would not make room", plan)
	}
	if !strings.Contains(plan.Message, "not enough VRAM") {
		t.Errorf("message = %q, want explicit not-enough-VRAM wording", plan.Message)
	}
	if !strings.Contains(plan.Message, "s4") || !strings.Contains(plan.Message, "specialist") {
		t.Errorf("message = %q, want it to name the idle specialist", plan.Message)
	}
	if strings.Contains(plan.Message, "no other GPU memory holder") {
		t.Errorf("message = %q, must not claim nothing else can be freed", plan.Message)
	}
}
