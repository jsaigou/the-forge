// SPDX-License-Identifier: Apache-2.0

package launchers

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

// Since ADR-0026 step (e) each embedded start-aN.sh is the generic shim, byte-identical to what is installed on ForgeHost. This is the text, with the
// slot name as the only variable. Smith restores a missing launcher from these bytes, so they must stay exactly what the unit can run.
func wantShim(slot string) string {
	return "#!/bin/bash\n" +
		"# Generic slot launcher (ADR-0026): all engine knowledge lives in the database row; this only hands over to forge.\n" +
		"exec /opt/forge/forge slot-exec " + slot + "\n"
}

func TestEmbeddedSlotLaunchersAreTheShimForTheirOwnSlot(t *testing.T) {
	for _, slot := range []string{"a1", "a2", "a3", "a4"} {
		b, ok := Content("start-" + slot + ".sh")
		if !ok {
			t.Fatalf("start-%s.sh is not embedded", slot)
		}
		if string(b) != wantShim(slot) {
			t.Errorf("start-%s.sh = %q, want the shim %q", slot, b, wantShim(slot))
		}
		// Names its own slot and no other slot (a copy-paste error would start the wrong engine).
		for _, other := range []string{"a1", "a2", "a3", "a4"} {
			if other != slot && strings.Contains(string(b), other) {
				t.Errorf("start-%s.sh mentions %s", slot, other)
			}
		}
	}
}

// The legacy launchers' llama-server fallbacks, argument parsing and port numbers are gone from the embedded copies for good; a regression to the
// old script would bring back a second source of truth for the command line.
func TestEmbeddedSlotLaunchersCarryNoEngineKnowledge(t *testing.T) {
	for _, slot := range []string{"a1", "a2", "a3", "a4"} {
		b, _ := Content("start-" + slot + ".sh")
		for _, banned := range []string{"llama-server", "LLAMA_BIN", "ARGS_FILE", "mapfile", "--port"} {
			if strings.Contains(string(b), banned) {
				t.Errorf("start-%s.sh contains %q: engine knowledge belongs in the database row, not the launcher", slot, banned)
			}
		}
	}
}

// start-comfyui.sh is not a slot launcher and is untouched by the shim change.
func TestComfyuiLauncherStillEmbedded(t *testing.T) {
	b, ok := Content("start-comfyui.sh")
	if !ok || len(b) == 0 || strings.Contains(string(b), "slot-exec") {
		t.Errorf("start-comfyui.sh: ok=%v len=%d", ok, len(b))
	}
}

func TestUnknownLauncherHasNoCanonicalCopy(t *testing.T) {
	if _, ok := Content("start-a9.sh"); ok {
		t.Error("start-a9.sh unexpectedly embedded")
	}
}

// The embedded pool launcher is a reference for drift detection and must equal its source. If this fails, systemd/start-pool.sh was edited without the copy:
//
//	cp systemd/start-pool.sh go/internal/smith/launchers/start-pool.sh.reference
func TestPoolReferenceEqualsItsSource(t *testing.T) {
	src, err := os.ReadFile("../../../../systemd/start-pool.sh")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(PoolReference(), src) {
		t.Fatal("start-pool.sh.reference differs from systemd/start-pool.sh; run: cp systemd/start-pool.sh go/internal/smith/launchers/start-pool.sh.reference")
	}
}

// Embedding the pool launcher for comparison must NOT make it restorable: Content feeds launcherInstallAllowed and the restore proposer, so a name that
// reached it would widen what install_unit_launcher may write (the operator keeps Radiance and pool findings report-only).
func TestPoolLauncherIsNotReachableThroughContent(t *testing.T) {
	for _, name := range []string{"start-pool.sh", "start-pool.sh.reference", "pool", "start-pool"} {
		if _, ok := Content(name); ok {
			t.Errorf("Content(%q) returned the pool launcher: it would become restorable", name)
		}
	}
}

func TestPoolReferenceIsACopy(t *testing.T) {
	a := PoolReference()
	a[0] = '!'
	if PoolReference()[0] == '!' {
		t.Fatal("PoolReference hands out the embedded bytes themselves")
	}
}

// The installer's own rendering (installer/host.sh render_pool_launcher) must normalise back to the reference, byte for byte.
func TestNormalizePoolInstalledUndoesTheInstallersRendering(t *testing.T) {
	ref := PoolReference()
	if n, f := NormalizePoolInstalled(ref); !bytes.Equal(n, ref) || f != "" {
		t.Fatalf("the reference itself must be unchanged: folder=%q", f)
	}
	rendered := bytes.Replace(ref, []byte("\nEXTRA_MODEL_ROOT=\"\"\n"), []byte("\nEXTRA_MODEL_ROOT='/var/lib/forge/models'\n"), 1)
	if bytes.Equal(rendered, ref) {
		t.Fatal("the reference has no EXTRA_MODEL_ROOT line to render: the installer and this check would disagree")
	}
	n, f := NormalizePoolInstalled(rendered)
	if !bytes.Equal(n, ref) || f != "/var/lib/forge/models" {
		t.Fatalf("a rendered launcher must normalise to the reference and report its folder: folder=%q equal=%v", f, bytes.Equal(n, ref))
	}
}

func TestNormalizePoolInstalledHidesNothingElse(t *testing.T) {
	ref := PoolReference()
	edited := append(append([]byte{}, ref...), []byte("# edited\n")...)
	if n, _ := NormalizePoolInstalled(edited); bytes.Equal(n, ref) {
		t.Fatal("an edited launcher normalised to the reference")
	}
	// A second assignment later in the file would override the first: it is not normalised, so it reads as drift.
	rendered := bytes.Replace(ref, []byte("\nEXTRA_MODEL_ROOT=\"\"\n"), []byte("\nEXTRA_MODEL_ROOT='/var/lib/forge/models'\n"), 1)
	twice := append(append([]byte{}, rendered...), []byte("EXTRA_MODEL_ROOT='/'\n")...)
	if n, f := NormalizePoolInstalled(twice); bytes.Equal(n, ref) || f != "" {
		t.Fatalf("two EXTRA_MODEL_ROOT assignments must not be hidden: folder=%q", f)
	}
	// A folder that would break the quoting is left alone.
	odd := bytes.Replace(ref, []byte("\nEXTRA_MODEL_ROOT=\"\"\n"), []byte("\nEXTRA_MODEL_ROOT='/a'b'\n"), 1)
	if n, _ := NormalizePoolInstalled(odd); bytes.Equal(n, ref) {
		t.Fatal("a folder containing a quote was normalised")
	}
}
