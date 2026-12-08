// SPDX-License-Identifier: Apache-2.0

package smith

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jsaigou/the-forge/internal/collector"
	"github.com/jsaigou/the-forge/internal/config"
	"github.com/jsaigou/the-forge/internal/store"
)

// duplexFixture is one Haru-like duplex occupant: a catalog-config occupant, a Radiance config on a live build, and a real weight file.
type duplexFixture struct {
	env  *CheckEnv
	cat  *artifactCatalog
	bin  string
	rad  string
	rows []store.SlotLaunch
}

func newDuplexFixture(t *testing.T) *duplexFixture {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "radiance")
	if err := os.WriteFile(bin, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	rad := filepath.Join(dir, "haru.rad")
	if err := os.WriteFile(rad, make([]byte, 64), 0o644); err != nil {
		t.Fatal(err)
	}
	cat := &artifactCatalog{
		fakeRadianceCatalog: fakeRadianceCatalog{
			engines: []store.Engine{{ID: 2, Kind: "radiance"}},
			builds:  []store.Build{{ID: 30, EngineID: 2, Name: "haru", BinaryPath: bin}},
			configs: []store.Config{{ID: 82, Name: "haru-4b", EngineID: 2, BuildID: 30, WeightArtifactID: 69}},
		},
		artifacts: map[int64]store.Artifact{69: {ID: 69, FilePath: rad, FileSizeBytes: 64}},
	}
	f := &duplexFixture{cat: cat, bin: bin, rad: rad}
	cfg := &config.Config{}
	f.env = &CheckEnv{
		Catalog: cat, Host: noEnvHost{}, Cfg: func() *config.Config { return cfg },
		DuplexUnit: "forge-duplex",
		Snap:       &collector.Snapshot{Units: map[string]collector.UnitState{"forge-duplex": {ActiveState: "active", SubState: "running"}}},
		Occupants: func(context.Context) ([]store.Occupant, error) {
			return []store.Occupant{{Name: "haru-4b", Kind: "catalog-config", Params: map[string]string{"config": "haru-4b"},
				Functions: []string{store.FnDuplex}, Policy: store.PolicyOnDemand, Enabled: true}}, nil
		},
		PoolMembers:  func(context.Context) []PoolMember { return []PoolMember{{Slot: "s7", State: "empty"}} },
		SlotLaunches: func(context.Context) ([]store.SlotLaunch, error) { return f.rows, nil },
	}
	return f
}

func TestDuplexReadiness_NotLoadedIsHealthy(t *testing.T) {
	f := newDuplexFixture(t)
	got := runDuplexReadiness(context.Background(), f.env)
	if got.Severity != SeverityOK || got.SummaryKey != "checks.duplex_readiness.ok" {
		t.Fatalf("an unloaded on-demand engine whose parts are in place is healthy: %s %q", got.Severity, got.Summary)
	}
}

func TestDuplexReadiness_LoadedAndRowArmedIsHealthy(t *testing.T) {
	f := newDuplexFixture(t)
	f.rows = []store.SlotLaunch{{Slot: "s7", Armed: true, ConfigName: "haru-4b", Generation: 3}}
	f.env.PoolMembers = func(context.Context) []PoolMember {
		return []PoolMember{{Slot: "s7", Occupant: "haru-4b", State: "running", Leases: 1}}
	}
	if got := runDuplexReadiness(context.Background(), f.env); got.Severity != SeverityOK {
		t.Fatalf("a loaded engine with its row armed is not a problem: %s %q", got.Severity, got.Summary)
	}
}

func TestDuplexReadiness_WhatWouldStopALoad(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name   string
		mutate func(t *testing.T, f *duplexFixture)
		want   string
	}{
		{"transport unit stopped", func(t *testing.T, f *duplexFixture) {
			f.env.Snap.Units["forge-duplex"] = collector.UnitState{ActiveState: "inactive", SubState: "dead"}
		}, "unit forge-duplex) is inactive"},
		{"transport unit failed", func(t *testing.T, f *duplexFixture) {
			f.env.Snap.Units["forge-duplex"] = collector.UnitState{ActiveState: "failed", Result: "exit-code"}
		}, "is failed (exit-code)"},
		{"config missing", func(t *testing.T, f *duplexFixture) { f.cat.configs = nil }, `config "haru-4b" does not exist`},
		{"wrong engine kind", func(t *testing.T, f *duplexFixture) { f.cat.engines = []store.Engine{{ID: 2, Kind: "llamacpp"}} }, "not a Radiance engine"},
		{"build retired", func(t *testing.T, f *duplexFixture) { f.cat.builds[0].Retired = true }, "is retired"},
		{"binary gone", func(t *testing.T, f *duplexFixture) { _ = os.Remove(f.bin) }, "does not exist"},
		{"binary writable", func(t *testing.T, f *duplexFixture) { _ = os.Chmod(f.bin, 0o777) }, "group- or world-writable"},
		{"weights gone", func(t *testing.T, f *duplexFixture) { _ = os.Remove(f.rad) }, "weight file"},
		{"weights wrong size", func(t *testing.T, f *duplexFixture) {
			a := f.cat.artifacts[69]
			a.FileSizeBytes = 999
			f.cat.artifacts[69] = a
		}, "the catalog says 999"},
		{"occupant of the wrong kind", func(t *testing.T, f *duplexFixture) {
			f.env.Occupants = func(context.Context) ([]store.Occupant, error) {
				return []store.Occupant{{Name: "haru-4b", Kind: "kokoro", Functions: []string{store.FnDuplex}, Enabled: true}}, nil
			}
		}, "cannot host a Radiance engine"},
		{"stale armed row with nothing running", func(t *testing.T, f *duplexFixture) {
			f.rows = []store.SlotLaunch{{Slot: "s7", Armed: true, ConfigName: "haru-4b", Generation: 4}}
		}, "armed launch row (generation 4)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newDuplexFixture(t)
			tc.mutate(t, f)
			got := runDuplexReadiness(ctx, f.env)
			if got.Severity != SeverityWarn || !strings.Contains(got.Summary, tc.want) {
				t.Fatalf("want a warning containing %q, got %s %q", tc.want, got.Severity, got.Summary)
			}
		})
	}
}

func TestDuplexReadiness_CannotVerifyIsNotAFailure(t *testing.T) {
	f := newDuplexFixture(t)
	f.env.DuplexUnit = ""   // smith.duplex.unit is not set
	f.env.PoolMembers = nil // the pool is not up
	got := runDuplexReadiness(context.Background(), f.env)
	if got.Severity != SeverityOK || got.SummaryKey != "checks.duplex_readiness.unverified" ||
		!strings.Contains(got.Summary, "smith.duplex.unit") || !strings.Contains(got.Summary, "pool state") {
		t.Fatalf("missing port and pool must read as 'cannot verify', and say why: %s %q", got.Severity, got.Summary)
	}
}

func TestDuplexReadiness_UnitTheCollectorDoesNotProbeIsNotAFailure(t *testing.T) {
	f := newDuplexFixture(t)
	f.env.Snap.Units = map[string]collector.UnitState{} // set after the daemon started: the collector has not seen it
	got := runDuplexReadiness(context.Background(), f.env)
	if got.Severity != SeverityOK || !strings.Contains(got.Summary, `has not probed unit "forge-duplex" yet`) {
		t.Fatalf("an unprobed unit must read as 'cannot verify' and say the next cycle picks it up: %s %q", got.Severity, got.Summary)
	}
}

func TestDuplexReadiness_AUnitSystemdNeverHeardOfIsNotAFailure(t *testing.T) {
	f := newDuplexFixture(t)
	// engine.DBus.UnitStates writes a bare "inactive" when the property read fails, which includes a mistyped unit name.
	f.env.Snap.Units["forge-duplex"] = collector.UnitState{ActiveState: "inactive"}
	got := runDuplexReadiness(context.Background(), f.env)
	if got.Severity != SeverityOK || !strings.Contains(got.Summary, "could not read unit") || strings.Contains(got.Summary, "no unit") {
		t.Fatalf("a placeholder entry was never observed: it must read as 'cannot verify' because the read failed (not 'no such unit'), not as a stopped unit: %s %q", got.Severity, got.Summary)
	}
	// systemd's own answer for a name it has no unit file for: it still replies, inactive and dead, but LoadState is "not-found" (seen on ForgeHost
	// with a mistyped unit name, 2026-12-02).
	f.env.Snap.Units["forge-duplex"] = collector.UnitState{ActiveState: "inactive", SubState: "dead", LoadState: "not-found"}
	if got := runDuplexReadiness(context.Background(), f.env); got.Severity != SeverityOK || !strings.Contains(got.Summary, `systemd has no unit "forge-duplex"`) || !strings.Contains(got.Summary, "smith.duplex.unit") {
		t.Fatalf("a unit systemd has no file for must say so and name the setting, not read as a stopped unit: %s %q", got.Severity, got.Summary)
	}
	// "not-found" alone is not "never observed": systemd also reports it for a unit whose file was deleted while its process kept running, and for a
	// failed unit awaiting reset-failed. Both are real states the check must still judge (progress.md records a "not-found active" unit on this host).
	f.env.Snap.Units["forge-duplex"] = collector.UnitState{ActiveState: "active", SubState: "running", LoadState: "not-found"}
	if got := runDuplexReadiness(context.Background(), f.env); got.Severity != SeverityOK || strings.Contains(got.Summary, "no unit") {
		t.Fatalf("a running unit whose file is gone is running, not unobserved: %s %q", got.Severity, got.Summary)
	}
	f.env.Snap.Units["forge-duplex"] = collector.UnitState{ActiveState: "failed", SubState: "failed", Result: "exit-code", LoadState: "not-found"}
	if got := runDuplexReadiness(context.Background(), f.env); got.Severity != SeverityWarn || !strings.Contains(got.Summary, "is failed (exit-code)") {
		t.Fatalf("a failed unit must stay a warning even when its file is gone: %s %q", got.Severity, got.Summary)
	}
	// The same unit really stopped carries a SubState and is a genuine warning.
	f.env.Snap.Units["forge-duplex"] = collector.UnitState{ActiveState: "inactive", SubState: "dead", LoadState: "loaded"}
	if got := runDuplexReadiness(context.Background(), f.env); got.Severity != SeverityWarn || !strings.Contains(got.Summary, "is inactive") {
		t.Fatalf("a unit systemd reports as stopped must warn: %s %q", got.Severity, got.Summary)
	}
}

func TestDuplexReadiness_SkipsAndErrors(t *testing.T) {
	ctx := context.Background()
	f := newDuplexFixture(t)
	f.env.Occupants = func(context.Context) ([]store.Occupant, error) {
		return []store.Occupant{
			{Name: "kokoro", Kind: "kokoro", Functions: []string{store.FnSpeech}, Enabled: true},
			{Name: "haru-off", Kind: "catalog-config", Functions: []string{store.FnDuplex}, Enabled: false},
		}, nil
	}
	if got := runDuplexReadiness(ctx, f.env); !strings.HasPrefix(got.Summary, "skipped:") {
		t.Errorf("no enabled duplex engine must skip: %s %q", got.Severity, got.Summary)
	}
	f.env.Occupants = func(context.Context) ([]store.Occupant, error) { return nil, errors.New("db closed") }
	if got := runDuplexReadiness(ctx, f.env); got.Severity != SeverityWarn || !strings.Contains(got.Summary, "db closed") {
		t.Errorf("an unreadable pool must be said: %s %q", got.Severity, got.Summary)
	}
	if got := runDuplexReadiness(ctx, &CheckEnv{}); !strings.HasPrefix(got.Summary, "skipped:") {
		t.Errorf("no catalog: %q", got.Summary)
	}
}

func TestDuplexReadiness_Registered(t *testing.T) {
	for _, c := range registry {
		if c.ID == "duplex_readiness" {
			return
		}
	}
	t.Fatal("duplex_readiness is not registered")
}

// An engine the operator stopped is a decision, like one switched off: no finding for it, and the check is skipped when it is the only duplex engine
// (Q55, operator: "disable should be silent").
func TestDuplexReadiness_AnEngineTheOperatorStoppedIsSkippedSilently(t *testing.T) {
	f := newDuplexFixture(t)
	inner := f.env.Occupants
	f.env.Occupants = func(ctx context.Context) ([]store.Occupant, error) {
		os, err := inner(ctx)
		for i := range os {
			os[i].Stopped = true
		}
		return os, err
	}
	got := runDuplexReadiness(context.Background(), f.env)
	if _, skipped := got.Evidence["skipped"]; !skipped || got.Severity != SeverityInfo || strings.Contains(got.Summary, "operator stopped") {
		t.Fatalf("with the only duplex engine stopped the check is skipped (not OK, not a warning): %s %q %v", got.Severity, got.Summary, got.Evidence)
	}
}

// One engine stopped next to a healthy one: only the one that is on is judged, and the stopped one is never named.
func TestDuplexReadiness_AStoppedEngineNextToAHealthyOneIsNotNamed(t *testing.T) {
	f := newDuplexFixture(t)
	inner := f.env.Occupants
	f.env.Occupants = func(ctx context.Context) ([]store.Occupant, error) {
		os, err := inner(ctx)
		if len(os) == 0 {
			return os, err
		}
		twin := os[0]
		twin.Name, twin.Stopped = "other-stopped", true
		return append(os, twin), err
	}
	got := runDuplexReadiness(context.Background(), f.env)
	if got.Severity == SeverityWarn || strings.Contains(got.Summary, "other-stopped") || strings.Contains(got.Summary, "operator stopped") {
		t.Fatalf("the stopped engine must not appear; only the one that is on is judged: %s %q", got.Severity, got.Summary)
	}
}

// The seam is always wired in the daemon and returns nil until the pool exists. A nil result is "pool not up" (cannot verify), never "the pool holds
// no engine" (review findings 28 and 31); an empty but non-nil result is a pool that is up with nothing in it.
func TestDuplexReadiness_ANilPoolSnapshotIsNotAFalseWarning(t *testing.T) {
	f := newDuplexFixture(t)
	f.rows = []store.SlotLaunch{{Slot: "s7", Armed: true, ConfigName: "haru-4b", Generation: 3}}

	f.env.PoolMembers = func(context.Context) []PoolMember { return nil } // wired, pool not up yet
	got := runDuplexReadiness(context.Background(), f.env)
	if got.Severity != SeverityOK || got.SummaryKey != "checks.duplex_readiness.unverified" || !strings.Contains(got.Summary, "pool state") ||
		strings.Contains(got.Summary, "holds no engine") {
		t.Fatalf("a nil snapshot must read as 'cannot verify: pool state', not a false 'no engine' warning: %s %q", got.Severity, got.Summary)
	}

	f.env.PoolMembers = func(context.Context) []PoolMember { return []PoolMember{} } // pool up, no members
	got = runDuplexReadiness(context.Background(), f.env)
	if got.Severity != SeverityWarn || !strings.Contains(got.Summary, "holds no engine") {
		t.Fatalf("an empty non-nil snapshot is a live pool with no engine: the armed row is a real finding: %s %q", got.Severity, got.Summary)
	}
}
