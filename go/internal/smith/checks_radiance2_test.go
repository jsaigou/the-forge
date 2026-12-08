// SPDX-License-Identifier: Apache-2.0

package smith

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jsaigou/the-forge/internal/radianceyaml"
	"github.com/jsaigou/the-forge/internal/store"
)

var rad2Argv = []string{"--model", "/models/q.rad", "--served-model-name", "qwen", "--host", "127.0.0.1", "--port", "8080", "--max-model-len", "4096", "--tp", "1"}

// rad2Setup returns an env with one armed radiance2 row on an active slot a1, a real executable and the generated file already in place.
func rad2Setup(t *testing.T) (*CheckEnv, string, string) {
	t.Helper()
	dir := t.TempDir()
	exe := filepath.Join(dir, "radiance")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfgDir := filepath.Join(dir, "slot-config")
	if err := os.Mkdir(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	yml, err := radianceyaml.FromArgv(rad2Argv)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(cfgDir, "a1.yaml")
	if err := os.WriteFile(file, []byte(yml), 0o600); err != nil {
		t.Fatal(err)
	}
	row := store.SlotLaunch{Slot: "a1", Armed: true, ConfigName: "qwen", EngineKind: "radiance2", Exe: exe, Argv: rad2Argv}
	return &CheckEnv{Snap: launchSnap("qwen", 10), SlotLaunches: rowsOf(row), SlotConfigDir: cfgDir}, file, exe
}

func TestRadiance2Launch_Sound(t *testing.T) {
	env, _, _ := rad2Setup(t)
	f := runRadiance2Launch(context.Background(), env)
	if f.Severity != SeverityOK || f.SummaryKey != "checks.radiance2_launch.ok" {
		t.Fatalf("a matching file must pass: %s %q", f.Severity, f.Summary)
	}
}

func TestRadiance2Launch_FileProblems(t *testing.T) {
	ctx := context.Background()
	t.Run("hand-edited", func(t *testing.T) {
		env, file, _ := rad2Setup(t)
		if err := os.WriteFile(file, []byte("server:\n  port: 1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if f := runRadiance2Launch(ctx, env); f.Severity != SeverityWarn || !strings.Contains(f.Summary, "differs from what its launch row produces") {
			t.Fatalf("got %s %q", f.Severity, f.Summary)
		}
	})
	t.Run("missing while running", func(t *testing.T) {
		env, file, _ := rad2Setup(t)
		if err := os.Remove(file); err != nil {
			t.Fatal(err)
		}
		if f := runRadiance2Launch(ctx, env); f.Severity != SeverityWarn || !strings.Contains(f.Summary, "does not exist") {
			t.Fatalf("got %s %q", f.Severity, f.Summary)
		}
	})
	t.Run("missing while idle is fine", func(t *testing.T) {
		env, file, _ := rad2Setup(t)
		if err := os.Remove(file); err != nil {
			t.Fatal(err)
		}
		env.Snap = launchSnap("", 0) // empty slot
		if f := runRadiance2Launch(ctx, env); f.Severity != SeverityOK {
			t.Fatalf("an idle slot's file is rewritten at launch: %s %q", f.Severity, f.Summary)
		}
	})
	t.Run("world-writable file and directory", func(t *testing.T) {
		env, file, _ := rad2Setup(t)
		if err := os.Chmod(file, 0o666); err != nil {
			t.Fatal(err)
		}
		f := runRadiance2Launch(ctx, env)
		if f.Severity != SeverityWarn || !strings.Contains(f.Summary, "writable") {
			t.Fatalf("writable file: %s %q", f.Severity, f.Summary)
		}
		if err := os.Chmod(file, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(env.SlotConfigDir, 0o777); err != nil {
			t.Fatal(err)
		}
		if f := runRadiance2Launch(ctx, env); f.Severity != SeverityWarn || !strings.Contains(f.Summary, "settings directory") {
			t.Fatalf("writable directory: %s %q", f.Severity, f.Summary)
		}
	})
}

func TestRadiance2Launch_RowAndExecutableProblems(t *testing.T) {
	ctx := context.Background()
	t.Run("row that cannot be converted", func(t *testing.T) {
		env, _, exe := rad2Setup(t)
		bad := store.SlotLaunch{Slot: "a1", Armed: true, ConfigName: "qwen", EngineKind: "radiance2", Exe: exe, Argv: []string{"--port", "8080", "--port", "8081"}}
		env.SlotLaunches = rowsOf(bad)
		if f := runRadiance2Launch(ctx, env); f.Severity != SeverityWarn || !strings.Contains(f.Summary, "cannot be written as a 2.x settings file") {
			t.Fatalf("got %s %q", f.Severity, f.Summary)
		}
	})
	t.Run("missing and writable executable", func(t *testing.T) {
		env, _, exe := rad2Setup(t)
		if err := os.Chmod(exe, 0o775); err != nil {
			t.Fatal(err)
		}
		if f := runRadiance2Launch(ctx, env); f.Severity != SeverityWarn || !strings.Contains(f.Summary, "executable") || !strings.Contains(f.Summary, "writable") {
			t.Fatalf("writable exe: %s %q", f.Severity, f.Summary)
		}
		if err := os.Remove(exe); err != nil {
			t.Fatal(err)
		}
		if f := runRadiance2Launch(ctx, env); f.Severity != SeverityWarn || !strings.Contains(f.Summary, "does not exist") {
			t.Fatalf("missing exe: %s %q", f.Severity, f.Summary)
		}
	})
}

func TestRadiance2Launch_SkipsWithoutRadiance2Rows(t *testing.T) {
	env := &CheckEnv{Snap: launchSnap("m", 10), SlotLaunches: rowsOf(armedRow("radiance", "--port", "8080"), armedRow("llamacpp"))}
	if f := runRadiance2Launch(context.Background(), env); !strings.HasPrefix(f.Summary, "skipped:") {
		t.Fatalf("only radiance2 rows are examined: %s %q", f.Severity, f.Summary)
	}
}

// slot_launch_matches_process used to compare a 2.x process's `radiance --config FILE` with the stored flag list and report a false mismatch.
func TestSlotLaunchMatchesProcess_Radiance2ComparesTheConfigForm(t *testing.T) {
	env, _, exe := rad2Setup(t)
	env.Proc = fakeProcInspector{cmd: map[uint32][]string{10: {exe, "--config", filepath.Join(env.SlotConfigDir, "a1.yaml")}}}
	if f := runSlotLaunchMatchesProcess(context.Background(), env); f.Severity != SeverityOK {
		t.Fatalf("a correctly launched 2.x engine must match its row: %s %q", f.Severity, f.Summary)
	}
	env.Proc = fakeProcInspector{cmd: map[uint32][]string{10: {exe, "--config", "/tmp/other.yaml"}}}
	if f := runSlotLaunchMatchesProcess(context.Background(), env); f.Severity != SeverityWarn {
		t.Fatalf("a 2.x engine started with another file must still be caught: %s %q", f.Severity, f.Summary)
	}
}

func TestRadiance2Launch_Registered(t *testing.T) {
	for _, c := range registry {
		if c.ID == "radiance2_launch" {
			return
		}
	}
	t.Fatal("radiance2_launch is not registered")
}
