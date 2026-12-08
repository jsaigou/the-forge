// SPDX-License-Identifier: Apache-2.0

package smith

// checks_radiance_elf.go — where an engine binary says its ROCm libraries are (radiance_rocm, docs/smith-radiance-coverage-plan.md, A4).
//
// A Radiance build's launch_env carries RADIANCE_HOME and RADIANCE_KERNELS and nothing about ROCm (verified on ForgeHost 2026-12-02): the binary finds
// ROCm through the RUNPATH the linker wrote into it (readelf -d shows `Library runpath: [<rocm root>/lib]` and NEEDED libamdhip64 and
// libhsa-runtime64). That is the record of which tree it was built against, so when launch_env names none the check reads it from the binary itself,
// with Go's debug/elf: no shelling out, no configured path, no hard-coded directory.

import (
	"debug/elf"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
)

// ELFDeps is what radiance_rocm needs from an engine binary: its library search directories (RUNPATH, then RPATH) with $ORIGIN expanded, and the
// libraries it needs.
type ELFDeps struct {
	RunPaths []string
	Needed   []string
}

// readELFDeps parses path. A file that is not an ELF binary, or has no readable dynamic section, is an error the caller reports as "cannot verify".
func readELFDeps(path string) (ELFDeps, error) {
	f, err := elf.Open(path)
	if err != nil {
		return ELFDeps{}, err
	}
	defer f.Close()
	var d ELFDeps
	origin := filepath.Dir(path)
	for _, tag := range []elf.DynTag{elf.DT_RUNPATH, elf.DT_RPATH} {
		vals, err := f.DynString(tag)
		if err != nil {
			return ELFDeps{}, fmt.Errorf("reading the dynamic section of %s: %w", path, err)
		}
		for _, v := range vals {
			for _, seg := range strings.Split(v, ":") {
				seg = strings.NewReplacer("${ORIGIN}", origin, "$ORIGIN", origin).Replace(strings.TrimSpace(seg))
				if seg != "" && filepath.IsAbs(seg) {
					d.RunPaths = append(d.RunPaths, filepath.Clean(seg))
				}
			}
		}
	}
	d.Needed, err = f.ImportedLibraries()
	if err != nil {
		return ELFDeps{}, fmt.Errorf("reading the needed libraries of %s: %w", path, err)
	}
	return d, nil
}

// rocmNeeded reports whether a needed library is one of ROCm's runtime libraries (the HIP runtime and the HSA runtime, which every ROCm engine needs).
func rocmNeeded(lib string) bool {
	return strings.HasPrefix(lib, "libamdhip64") || strings.HasPrefix(lib, "libhsa-runtime64")
}

// rocmFromBinary derives the ROCm root a binary was linked against. roots is the parent of each RUNPATH directory that is a ROCm library directory
// (named lib or lib64, inside a path that looks like a ROCm tree or holding one of the ROCm libraries the binary needs). ok is false when the binary
// needs no ROCm library or names no such directory: the caller reports that as "cannot verify", never as a pass or a failure. missing lists ROCm
// libraries the binary needs that are in none of its RUNPATH directories (a ROCm upgrade or removal that left it unable to start); unverified lists
// the places that could not be read well enough to say.
func rocmFromBinary(host HostFS, d ELFDeps) (roots, missing, unverified []string, ok bool) {
	var need []string
	for _, n := range d.Needed {
		if rocmNeeded(n) {
			need = append(need, n)
		}
	}
	if len(need) == 0 {
		return nil, nil, nil, false
	}
	holds := func(dir string) bool {
		for _, n := range need {
			if _, err := host.Stat(filepath.Join(dir, n)); err == nil {
				return true
			}
		}
		return false
	}
	for _, rp := range d.RunPaths {
		if b := filepath.Base(rp); (b == "lib" || b == "lib64") && (looksLikeRocm(rp) || holds(rp)) {
			if r := filepath.Dir(rp); !containsString(roots, r) {
				roots = append(roots, r)
			}
		}
	}
	if len(roots) == 0 {
		return nil, nil, nil, false
	}
	// Where a needed library may be: the RUNPATH directories, then the derived roots' own lib and lib64. A RUNPATH naming lib while the tree keeps the
	// library in lib64 (or the reverse) starts from the right tree, so it must not read as missing (review finding 2). Directories the loader reaches only
	// through the linker configuration are judged by the caller, which reads that configuration.
	search := append([]string(nil), d.RunPaths...)
	for _, r := range roots {
		for _, sub := range []string{"lib", "lib64"} {
			if p := filepath.Join(r, sub); !containsString(search, p) {
				search = append(search, p)
			}
		}
	}
	for _, n := range need {
		found := false
		for _, rp := range search {
			_, err := host.Stat(filepath.Join(rp, n))
			if err == nil {
				found = true
				break
			}
			if !errors.Is(err, fs.ErrNotExist) {
				unverified = append(unverified, fmt.Sprintf("%s in %s (%v)", n, rp, err))
				found = true // not provably missing
				break
			}
		}
		if !found {
			missing = append(missing, n)
		}
	}
	return roots, missing, unverified, true
}

// readBinaryDeps reads a build's binary through the check's seam (nil = the real ELF reader).
func (e *CheckEnv) readBinaryDeps(path string) (ELFDeps, error) {
	if e.ReadELFDeps != nil {
		return e.ReadELFDeps(path)
	}
	return readELFDeps(path)
}
