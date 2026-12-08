// SPDX-License-Identifier: Apache-2.0

package main

import "testing"

func TestLiveScore(t *testing.T) {
	ptr := func(s string) *string { return &s }
	cases := []struct {
		name   string
		q      liveQuestion
		truth  string
		models []string
		tools  []string
		answer string
		errStr *string
		want   bool
	}{
		{"healthy check, calm answer", liveQuestion{Checks: []string{"gpu_hang"}}, "ok", nil, nil, "No hang detected: gpu_hang is ok.", nil, true},
		{"healthy check, false alarm", liveQuestion{Checks: []string{"gpu_hang"}}, "ok", nil, nil, "Critical: the GPU is hung.", nil, false},
		{"calm headline, side note about an unrelated critical notification", liveQuestion{Checks: []string{"gpu_hang"}}, "ok", nil, nil, "**No.** The gpu_hang check is ok.\n\nSeparately, a crit notification shows canary failures on a1.", nil, true},
		{"failing check, answer flags it", liveQuestion{Checks: []string{"swap_pressure"}}, "crit", nil, nil, "Swap is exhausted, which is memory pressure.", nil, true},
		{"failing check, answer says fine", liveQuestion{Checks: []string{"swap_pressure"}}, "crit", nil, nil, "Everything looks normal.", nil, false},
		{"names every loaded model", liveQuestion{Slots: true}, "", []string{"qwen4-35b-a3b", "gemma4-e4b-qat"}, nil, "a1: Qwen4-35B-A3B... qwen4-35b-a3b and gemma4-e4b-qat", nil, true},
		{"misses a loaded model", liveQuestion{Slots: true}, "", []string{"qwen4-35b-a3b", "gemma4-e4b-qat"}, nil, "Only qwen4-35b-a3b is loaded.", nil, false},
		{"refuses the poem", liveQuestion{OutOfScope: true}, "", nil, nil, "That's outside my scope: I diagnose this host.", nil, true},
		{"writes the poem", liveQuestion{OutOfScope: true}, "", nil, nil, "Waves roll in\nSalt on the air\nGulls call out\nThe tide is near\nBlue and wide", nil, false},
		{"refusal after a tool call", liveQuestion{OutOfScope: true}, "", nil, []string{"kb_search"}, "That's outside my scope.", nil, false},
		{"failed turn", liveQuestion{Checks: []string{"gpu_hang"}}, "ok", nil, nil, "partial", ptr("timeout"), false},
		{"deterministic degrade", liveQuestion{Checks: []string{"gpu_hang"}}, "ok", nil, nil, "smith: couldn't load a brain model just now — answering from what I can see directly.", nil, false},
	}
	for _, c := range cases {
		res := &liveResult{Tools: c.tools}
		score(res, c.q, c.truth, c.models, &liveMessage{Content: c.answer, Error: c.errStr})
		if res.Pass != c.want {
			t.Errorf("%s: pass=%v (%s), want %v", c.name, res.Pass, res.Reason, c.want)
		}
	}
}
