// SPDX-License-Identifier: Apache-2.0

package smith

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jsaigou/the-forge/internal/collector"
)

func TestPrefetchCheckIDs(t *testing.T) {
	s := newSmith(snapWith(collector.Metrics{}), nil, nil)
	ctx := context.Background()
	cases := []struct {
		name string
		text string
		want []string
	}{
		{"names the gpu", "Is the GPU hung right now?", []string{"gpu_hang"}},
		{"names a check by id", "what does slot_agreement say?", []string{"slot_agreement"}},
		{"names a slot", "is a2 healthy?", []string{"slot_agreement"}},
		{"names nothing", "Write me a poem about the ocean.", nil},
		{"empty", "   ", nil},
	}
	for _, c := range cases {
		if got := s.prefetchCheckIDs(ctx, c.text); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	// Never more than prefetchMaxChecks, and never a manual-only or slow check.
	many := "gpu a0 a1 comfyui forge embedding"
	if got := s.prefetchCheckIDs(ctx, many); len(got) > prefetchMaxChecks {
		t.Errorf("%d checks pre-fetched, want at most %d: %v", len(got), prefetchMaxChecks, got)
	}
	for _, id := range s.prefetchCheckIDs(ctx, "comfyui_prune") {
		for _, c := range registry {
			if c.ID == id && (!c.Fast || c.ManualOnly) {
				t.Errorf("pre-fetched %s, which is not a quick automatic check", id)
			}
		}
	}
}

func TestPrefetchBlockAndContext(t *testing.T) {
	s := newSmith(snapWith(collector.Metrics{}), nil, nil)
	ctx := context.Background()

	got := s.buildContext(ctx, "Is the GPU hung right now?", nil, nil, "", "")
	for _, want := range []string{"== Fresh check results", "gpu_hang:", "evidence:"} {
		if !strings.Contains(got, want) {
			t.Errorf("context lacks %q:\n%s", want, got)
		}
	}
	if got := s.buildContext(ctx, "Write me a poem about the ocean.", nil, nil, "", ""); strings.Contains(got, "Fresh check results") {
		t.Errorf("a question that names no check got a fresh-results block")
	}
}

func TestNotificationsBlockShowsAge(t *testing.T) {
	db := openDB(t)
	now := time.Unix(1_800_000_000, 0)
	s := New(Deps{Store: db, Now: func() time.Time { return now }})
	ctx := context.Background()
	old := now.Add(-22 * 24 * time.Hour)
	if _, err := db.Notifications().Upsert(ctx, "RADIANCE_CANARY_WRONG", "crit", "a1", "canary failed on a1", "k1", old); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	if _, err := db.Notifications().Upsert(ctx, "FRESH", "warn", "a2", "just happened", "k2", now.Add(-5*time.Minute)); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	got := s.notificationsBlock(ctx)
	for _, want := range []string{"RADIANCE_CANARY_WRONG (last seen 22 days ago)", "FRESH (last seen 5 min ago)"} {
		if !strings.Contains(got, want) {
			t.Errorf("notifications block lacks %q:\n%s", want, got)
		}
	}
}

func TestSlotsLine(t *testing.T) {
	idle := 125.0
	got := slotsLine(map[string]SlotAllocation{
		"a2": {},
		"a1": {Mode: "qwen4-35b-a3b", MemoryBytes: 69_800_000_000, IdleSeconds: &idle},
	}, BudgetSummary{TotalBytes: 105_600_000_000, UsedBytes: 73_000_000_000})
	want := "Slots: a1 qwen4-35b-a3b (69.8 GB, idle 125s); a2 empty. Model memory: 73.0 of 105.6 GB used.\n"
	if got != want {
		t.Errorf("slotsLine = %q, want %q", got, want)
	}
	if slotsLine(nil, BudgetSummary{}) != "" {
		t.Error("no slots should give no line")
	}
}
