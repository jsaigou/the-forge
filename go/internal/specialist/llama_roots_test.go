// SPDX-License-Identifier: Apache-2.0

package specialist

import (
	"context"
	"strings"
	"testing"

	"github.com/jsaigou/the-forge/internal/store"
)

// A public install builds llama.cpp into <engine root>/llama.cpp/build-vulkan, not into the reference host's tree. The pool accepts a
// llama-server anywhere under the engine root that the build guard allows, and nothing outside it.
const installedLlama = EngineRoot + "/llama.cpp/build-vulkan/bin/llama-server"

func embedder(params map[string]string) store.Occupant {
	p := map[string]string{"model": "/opt/forge/models/e.gguf", "embedding": "true"}
	for k, v := range params {
		p[k] = v
	}
	return store.Occupant{Name: "embed", Kind: "llama-server", Params: p}
}

func TestLlamaServerEngineNamesABuildOrAProgram(t *testing.T) {
	roots := []string{"/opt/forge/models"}
	for name, params := range map[string]map[string]string{
		"a build of the reference tree": {"build": "build-vulkan-plain"},
		"the installer's program":       {"bin": installedLlama},
	} {
		if err := Validate(embedder(params), roots); err != nil {
			t.Errorf("%s refused: %v", name, err)
		}
	}
	for name, params := range map[string]map[string]string{
		"neither":                  {},
		"both":                     {"build": "build-vulkan-plain", "bin": installedLlama},
		"outside the engine root":  {"bin": "/usr/bin/llama-server"},
		"a sibling of the root":    {"bin": EngineRoot + "-other/llama-server"},
		"another program":          {"bin": EngineRoot + "/llama.cpp/build-vulkan/bin/bash"},
		"climbing out of the root": {"bin": EngineRoot + "/../usr/bin/llama-server"},
		"relative":                 {"bin": "llama.cpp/llama-server"},
		"a quote in the path":      {"bin": EngineRoot + "/a\"b/llama-server"},
	} {
		if err := Validate(embedder(params), roots); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestPooledCatalogConfigMayRunAnyBuildUnderTheEngineRoot(t *testing.T) {
	roots := []string{"/opt/forge/models"}
	spec := LaunchSpec{Bin: installedLlama, Model: "/opt/forge/models/m.gguf", Alias: "m", Backend: "vulkan", Ctx: 4096}
	if err := ValidateLaunchSpec(spec, roots); err != nil {
		t.Errorf("the installer's build refused: %v", err)
	}
	spec.Bin = "/usr/local/bin/llama-server"
	if err := ValidateLaunchSpec(spec, roots); err == nil {
		t.Error("a program outside the engine root was accepted")
	}
}

// The catalog's build guard (catalog.build_roots) is asked about every program the pool is told to run by path.
func TestTheBuildGuardCanVetoAPoolProgram(t *testing.T) {
	var asked []string
	veto := func(_ context.Context, path string) string {
		asked = append(asked, path)
		return "must be under an allowed root"
	}
	if got := vetProgram(context.Background(), veto, embedder(map[string]string{"bin": installedLlama})); got == nil || !strings.Contains(got.Error(), "allowed root") {
		t.Errorf("veto ignored: %v", got)
	}
	if err := vetProgram(context.Background(), veto, embedder(map[string]string{"build": "build-vulkan-plain"})); err != nil {
		t.Errorf("an engine that names a build directory is not a program path: %v", err)
	}
	if len(asked) != 1 || asked[0] != installedLlama {
		t.Errorf("asked about %v, want only %s", asked, installedLlama)
	}
}
