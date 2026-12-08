// SPDX-License-Identifier: Apache-2.0

package smith

import (
	"encoding/json"
	"testing"
)

// restartOnDownPort makes a down always-on port propose a restart of forge-comfyui for one test. No check proposes a unit restart for
// a service port itself (the services that had such units run in the specialist pool), so the tests of the sweep's own machinery —
// dedupe, proposal stamping, standing autonomy — register this one.
func restartOnDownPort(t *testing.T) {
	t.Helper()
	previous, had := proposers["always_on_ports"]
	proposers["always_on_ports"] = func(_ *CheckEnv, f Finding, _ BrainResolution) []ActionDraft {
		if f.Severity != SeverityWarn {
			return nil
		}
		detail, err := json.Marshal(restartUnitDetail{Unit: "forge-comfyui"})
		if err != nil {
			t.Errorf("marshal restart detail: %v", err)
			return nil
		}
		return []ActionDraft{{Kind: KindRestartForgeUnit, Title: "Restart forge-comfyui", Risk: RiskLow, Detail: detail,
			DedupeKey: KindRestartForgeUnit + ":forge-comfyui"}}
	}
	t.Cleanup(func() {
		if had {
			proposers["always_on_ports"] = previous
		} else {
			delete(proposers, "always_on_ports")
		}
	})
}
