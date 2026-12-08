// SPDX-License-Identifier: Apache-2.0

package smith

import (
	"strings"
	"testing"

	"github.com/jsaigou/the-forge/internal/config"
)

// The prompt compressor is out of the request path. Smith does not check its proxies, propose a restart or a budget change for them,
// restart one on request or from an old approval, or offer a chat action for it.
func TestSmithLeavesTheRetiredCompressorAlone(t *testing.T) {
	for _, c := range registry {
		if strings.HasPrefix(c.ID, "compressor") {
			t.Errorf("check %s is still registered", c.ID)
		}
	}
	for id := range proposers {
		if strings.HasPrefix(id, "compressor") {
			t.Errorf("proposer %s is still registered", id)
		}
	}
	cfg := &config.Config{}
	for _, unit := range []string{"forge-compress@local", "forge-compress@deepseek", "headroom@local", "headroom-local"} {
		if ok, _ := restartAllowed(cfg, unit); ok {
			t.Errorf("%s may still be restarted", unit)
		}
	}
	if allowedSmithSettingsKeys["smith.failopen_budget_ms"] {
		t.Error("the compressor's fail-open budget may still be changed")
	}
	if _, ok := restartUnitEntities["restart_compressor"]; ok {
		t.Error("restart_compressor still restarts a unit")
	}
	for _, e := range defaultActionEntities() {
		if e.entity == "restart_compressor" {
			t.Error("restart_compressor is still an action entity")
		}
	}
	for _, e := range defaultHealthEntities() {
		if e.entity == "compressor" {
			t.Error("compressor is still a health entity")
		}
	}
}
