package main

import (
	"os/exec"
	"testing"
)

// The wording of the GPU advisory lives in web/gpu-note.js, a plain ES module the page imports. Its tests are Node's own (gpu_note_test.mjs); this runs
// them with the rest of the package and skips when Node is not installed (the page itself needs no build step).
func TestGPUNoticeModule(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed; web/gpu-note.js is tested by gpu_note_test.mjs")
	}
	out, err := exec.Command(node, "--test", "gpu_note_test.mjs").CombinedOutput()
	if err != nil {
		t.Fatalf("node --test gpu_note_test.mjs failed: %v\n%s", err, out)
	}
}
