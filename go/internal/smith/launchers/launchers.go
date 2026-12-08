// SPDX-License-Identifier: Apache-2.0

// Package launchers embeds the canonical content of every static
// /usr/local/lib/forge/*.sh launcher script — the single source of truth
// scripts/migrate-foundry-to-forge.sh installs from, and now also what
// smith's restore_unit_launcher procedure (procedures/restore_unit_launcher.go)
// restores a MISSING launcher from.
//
// These files live inside the go module tree (not their historical home,
// scripts/) specifically so go:embed can reach them — go:embed patterns may
// not contain ".." and cannot cross a module boundary, and scripts/ is a
// sibling of go/, not a descendant. This is also what makes them
// self-healing on a host with no repo checkout at all: the deployed forge
// binary carries its own launcher content, so a restore needs nothing but
// the binary already running.
//
// start-a1..a4.sh are the generic slot shim (ADR-0026 step e): three lines that exec `/opt/forge/forge slot-exec <slot>`, byte-identical to what is
// installed on ForgeHost. The launch itself comes from the slot_launches database row, so a restored shim is correct only while the installed forge binary
// has slot-exec. The legacy full scripts live on only as frozen test oracles in internal/launch/testdata/legacy.
//
// The pool launcher is the one exception to "only copy": its source stays at systemd/start-pool.sh (the installer renders it, the unit's comment and the
// specialist tests read it there), and start-pool.sh.reference is a byte-identical copy kept ONLY so Smith can tell when the installed
// /usr/local/lib/forge/start-pool.sh has drifted (launcher_matches_embedded). It is deliberately not reachable through Content: Content feeds
// restore_unit_launcher, and embedding the pool launcher for comparison must not widen what install_unit_launcher may write. A test keeps the copy
// identical to the source and another keeps it out of Content.
//
// Keep this the ONLY copy of every other launcher — the exact bug this
// package exists to prevent (forge-comfyui crash-looped a week undetected,
// 2026-09-01) was a launcher script with no tracked source anywhere.
package launchers

import (
	"bytes"
	"embed"
	"strings"
)

//go:embed start-a1.sh start-a2.sh start-a3.sh start-a4.sh start-comfyui.sh
var files embed.FS

// poolReference is the pool launcher as tracked in systemd/start-pool.sh, for drift comparison only (see the package comment).
//
//go:embed start-pool.sh.reference
var poolReference []byte

// PoolReference returns a copy of the reference pool launcher text.
func PoolReference() []byte { return append([]byte(nil), poolReference...) }

const (
	poolFolderUnset  = `EXTRA_MODEL_ROOT=""`
	poolFolderPrefix = "EXTRA_MODEL_ROOT='"
)

// NormalizePoolInstalled undoes the one change the installer makes to the pool launcher (installer/host.sh render_pool_launcher): on a host whose
// models live outside the engine root it replaces the line EXTRA_MODEL_ROOT="" with EXTRA_MODEL_ROOT='<models folder>'. It returns the text with that
// line put back to the reference form, and the folder that was written ("" when the line was not rendered). Only a launcher with exactly ONE such
// assignment is normalised: a second assignment later in the file would override the first, so a file with two is returned unchanged and reads as
// drift.
func NormalizePoolInstalled(installed []byte) (normalized []byte, folder string) {
	lines := bytes.Split(installed, []byte("\n"))
	idx := -1
	for i, l := range lines {
		s := string(l)
		if strings.HasPrefix(s, poolFolderPrefix) && strings.HasSuffix(s, "'") && len(s) > len(poolFolderPrefix) {
			if idx >= 0 {
				return installed, "" // two assignments: do not hide either
			}
			idx = i
		}
	}
	if idx < 0 {
		return installed, ""
	}
	s := string(lines[idx])
	folder = s[len(poolFolderPrefix) : len(s)-1]
	if strings.ContainsAny(folder, "'\r") {
		return installed, ""
	}
	out := make([][]byte, len(lines))
	copy(out, lines)
	out[idx] = []byte(poolFolderUnset)
	return bytes.Join(out, []byte("\n")), folder
}

// Content returns the embedded content for a launcher's basename (e.g.
// "start-comfyui.sh"), and whether one exists. Never errors — an unknown
// name simply has no canonical copy to restore from.
func Content(basename string) ([]byte, bool) {
	b, err := files.ReadFile(basename)
	if err != nil {
		return nil, false
	}
	return b, true
}
