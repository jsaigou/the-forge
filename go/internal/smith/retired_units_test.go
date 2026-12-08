// SPDX-License-Identifier: Apache-2.0

package smith

import (
	"testing"

	"github.com/jsaigou/the-forge/internal/config"
)

// Speech-to-text, embedding and alignment run in the specialist pool. Their standalone units are retired: Smith may not restart one,
// offers no chat action for it, and turns a silent port into no restart proposal.
func TestSmithNeverRestartsTheRetiredPoolUnits(t *testing.T) {
	cfg := &config.Config{Ports: map[string]int{"stt": 8101, "embedding": 8100, "aligner": 8102}}
	retired := []string{"forge-stt", "forge-embedding", "forge-aligner"}
	for _, unit := range retired {
		if ok, _ := restartAllowed(cfg, unit); ok {
			t.Errorf("%s may still be restarted", unit)
		}
		for entity, u := range restartUnitEntities {
			if u == unit {
				t.Errorf("%s still restarts %s", entity, u)
			}
		}
		for _, e := range defaultActionEntities() {
			if e.entity == "restart_"+unit {
				t.Errorf("%q is still an action entity", e.entity)
			}
		}
	}
	down := Finding{CheckID: "always_on_ports", Severity: SeverityWarn, Evidence: map[string]any{"down": []map[string]any{
		{"service": "stt", "port": 8101}, {"service": "embedding", "port": 8100}, {"service": "aligner", "port": 8102},
	}}}
	if propose, ok := proposers[down.CheckID]; ok {
		if drafts := propose(&CheckEnv{Cfg: func() *config.Config { return cfg }}, down, BrainResolution{}); len(drafts) != 0 {
			t.Errorf("a silent port still produces proposals: %+v", drafts)
		}
	}
}
