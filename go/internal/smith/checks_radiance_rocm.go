// SPDX-License-Identifier: Apache-2.0

package smith

// checks_radiance_rocm.go — radiance_rocm (docs/smith-radiance-coverage-plan.md, A4).
//
// Radiance is built and validated against one ROCm tree (today a TheRock family build under /opt/forge). It does not compile against the system ROCm
// RPMs, and a second ROCm tree on PATH or in the dynamic linker's search path shadows the right one (this happened: 7.1, nightly and 7.15 trees sat
// ahead of 10.1 until removed, docs/radiance-evaluation-2026-11-10.md). The check therefore asks two things, both from the host as it is:
//
//   - the ROCm root a Radiance build names in its launch_env (ROCM_PATH, HIP_PATH, else the parent of a ROCm "lib" entry in LD_LIBRARY_PATH) exists;
//   - no OTHER ROCm tree is on the daemon's PATH or in the ld.so configuration (/etc/ld.so.conf and what it includes).
//
// The expected root always comes from the build record; nothing here names a version or a directory. It is the root the build's launch_env names or,
// when launch_env names none (the normal case), the one in the RUNPATH of the build's binary (checks_radiance_elf.go). A build whose binary cannot be
// read, or has no ROCm RUNPATH, is "cannot verify", never a pass or a failure; with no expectation at all the check says so and stops, rather than guess.
// Not read: the binary ld.so.cache (it needs ldconfig -p; the conf files it is built from are what an operator edits) and per-unit Environment= lines.

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// defaultLdConf is where the dynamic linker's search-path configuration starts.
const defaultLdConf = "/etc/ld.so.conf"

// ldConfDepth bounds include recursion (a loop in the configuration must not hang a sweep).
const ldConfDepth = 4

// rocmRootsOf returns the ROCm roots one launch environment names, in a stable order.
func rocmRootsOf(lenv map[string]string) []string {
	var roots []string
	add := func(p string) {
		p = filepath.Clean(strings.TrimSpace(p))
		if filepath.IsAbs(p) && !containsString(roots, p) {
			roots = append(roots, p)
		}
	}
	for _, k := range []string{"ROCM_PATH", "HIP_PATH"} {
		if v := lenv[k]; v != "" {
			add(v)
		}
	}
	if len(roots) == 0 {
		for _, seg := range strings.Split(lenv["LD_LIBRARY_PATH"], ":") {
			seg = filepath.Clean(strings.TrimSpace(seg))
			if b := filepath.Base(seg); (b == "lib" || b == "lib64") && looksLikeRocm(seg) {
				add(filepath.Dir(seg))
			}
		}
	}
	return roots
}

// looksLikeRocm reports whether a directory path is inside something called a ROCm tree: a path component that is exactly "rocm" or starts with
// "rocm-" (rocm, rocm-7.1, rocm-therock-10.1), or is named "hip". A bare prefix match would also take /srv/rocmuser or /opt/rocminfo for a ROCm
// tree and warn on a correctly configured host (review finding 7).
func looksLikeRocm(p string) bool {
	for _, c := range strings.Split(filepath.ToSlash(p), "/") {
		lc := strings.ToLower(c)
		if lc == "rocm" || strings.HasPrefix(lc, "rocm-") || lc == "hip" {
			return true
		}
	}
	return false
}

func under(p, root string) bool {
	p, root = filepath.Clean(p), filepath.Clean(root)
	return p == root || strings.HasPrefix(p, root+string(filepath.Separator))
}

// ldConfDirs lists the directories named by an ld.so configuration file and everything it includes. A file that does not exist is skipped silently
// (a host without the file has no such configuration); any other read failure is returned in unreadable, never dropped.
func ldConfDirs(read func(string) ([]byte, error), path string, depth int, seen map[string]bool) (dirs []string, unreadable []string) {
	if depth > ldConfDepth || seen[path] {
		return nil, nil
	}
	seen[path] = true
	raw, err := read(path)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			unreadable = append(unreadable, fmt.Sprintf("%s (%v)", path, err))
		}
		return nil, unreadable
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if i := strings.IndexByte(line, '#'); i >= 0 {
			line = line[:i]
		}
		line = strings.TrimSpace(line)
		switch {
		case line == "":
		case strings.HasPrefix(line, "include ") || strings.HasPrefix(line, "include\t"):
			pat := strings.TrimSpace(line[len("include"):])
			if !filepath.IsAbs(pat) {
				pat = filepath.Join(filepath.Dir(path), pat)
			}
			matches, gerr := filepath.Glob(pat)
			if gerr != nil {
				unreadable = append(unreadable, fmt.Sprintf("%s (include %q: %v)", path, pat, gerr))
				continue
			}
			sort.Strings(matches)
			for _, m := range matches {
				d, u := ldConfDirs(read, m, depth+1, seen)
				dirs, unreadable = append(dirs, d...), append(unreadable, u...)
			}
		case strings.HasPrefix(line, "hwcap"):
		default:
			// "dir" or "dir=soname-flag": the directory is the part before '='.
			if i := strings.IndexByte(line, '='); i >= 0 {
				line = strings.TrimSpace(line[:i])
			}
			dirs = append(dirs, filepath.Clean(line))
		}
	}
	return dirs, unreadable
}

func runRadianceRocm(ctx context.Context, env *CheckEnv) Finding {
	const id = "radiance_rocm"
	if env.Catalog == nil {
		return skipFinding(id, "no catalog source")
	}
	builds, hasConfig, err := radianceCatalog(ctx, env.Catalog)
	if err != nil {
		return Finding{CheckID: id, Severity: SeverityWarn, Summary: fmt.Sprintf("could not read the catalog to find Radiance builds: %v", err),
			SummaryKey: "checks.radiance_rocm.catalog_error", Params: map[string]any{"error": err.Error()}}
	}
	if len(builds) == 0 && !hasConfig {
		return skipFinding(id, "no non-retired Radiance build or config in the catalog")
	}
	reader := env.RadianceBuildEnv
	if reader == nil {
		reader = launchEnvOf(builds)
	}
	host := env.hostFS()

	var problems, unverified, roots []string
	// The dynamic linker's directories are read at most once, the first time something needs them (a needed library not found through the RUNPATH,
	// or the shadowing scan below).
	read := env.ReadFile
	if read == nil {
		read = os.ReadFile
	}
	conf := env.LdConfPath
	if conf == "" {
		conf = defaultLdConf
	}
	var ldDirs []string
	ldRead := false
	linkerDirs := func() []string {
		if !ldRead {
			ldRead = true
			dirs, unreadable := ldConfDirs(read, conf, 0, map[string]bool{})
			ldDirs = dirs
			unverified = append(unverified, unreadable...)
		}
		return ldDirs
	}
	type missingLib struct {
		build, lib string
		runPaths   []string
		roots      []string
	}
	var lateMissing []missingLib
	rootOf := map[string]string{}   // root → the first build naming it
	sourceOf := map[string]string{} // root → "launch_env" or "binary RUNPATH"
	name := func(root, build, source string) {
		if _, ok := rootOf[root]; !ok {
			rootOf[root], sourceOf[root] = build, source
			roots = append(roots, root)
		}
	}
	for _, b := range builds {
		lenv, err := reader.BuildLaunchEnv(b.ID)
		if err != nil {
			unverified = append(unverified, fmt.Sprintf("launch_env of build %q (%v)", b.Name, err))
			continue
		}
		if named := rocmRootsOf(lenv); len(named) > 0 {
			for _, r := range named {
				name(r, b.Name, "launch_env")
			}
			continue
		}
		// launch_env names no ROCm root (the normal case: it carries RADIANCE_HOME and RADIANCE_KERNELS). The binary records the tree it was linked
		// against in its RUNPATH.
		if b.BinaryPath == "" {
			continue // nothing to read; a build with no binary and no named root contributes no expectation
		}
		deps, err := env.readBinaryDeps(b.BinaryPath)
		if err != nil {
			unverified = append(unverified, fmt.Sprintf("binary of build %q (%v)", b.Name, err))
			continue
		}
		bRoots, missing, unv, ok := rocmFromBinary(host, deps)
		unverified = append(unverified, unv...)
		if !ok {
			unverified = append(unverified, fmt.Sprintf("binary of build %q (needs no ROCm library or has no ROCm RUNPATH)", b.Name))
			continue
		}
		for _, r := range bRoots {
			name(r, b.Name, "binary RUNPATH")
		}
		for _, m := range missing {
			lateMissing = append(lateMissing, missingLib{build: b.Name, lib: m, runPaths: deps.RunPaths, roots: bRoots})
		}
	}
	// A path is "the expected tree" when it lies under a root either as written or once symlinks are resolved: a binary whose RUNPATH names the
	// real versioned tree (/opt/rocm-6.0) and a PATH or ld.so.conf that names the usual alias (/opt/rocm -> /opt/rocm-6.0) are the same tree, not
	// drift. When a path cannot be resolved (it does not exist, no permission) the cleaned path is compared as it is. Both the library search below
	// and the shadowing scan further down use it (second review, finding 2: the search used to compare the names as written).
	eval := env.EvalSymlinks
	if eval == nil {
		eval = filepath.EvalSymlinks
	}
	resolve := func(p string) string {
		if r, err := eval(p); err == nil {
			return filepath.Clean(r)
		}
		return filepath.Clean(p)
	}
	underRootAs := func(p, root string) bool { return under(p, root) || under(resolve(p), resolve(root)) }

	// A library not found through the RUNPATH or the root's lib and lib64 may still be reached from a linker-configured directory under the expected
	// root; only one found nowhere is a real problem (review finding 2). A directory that cannot be read is "cannot verify", not a verdict.
	for _, m := range lateMissing {
		found, unreadable := false, false
		for _, d := range linkerDirs() {
			underRoot := false
			for _, r := range m.roots {
				if underRootAs(d, r) {
					underRoot = true
				}
			}
			if !underRoot {
				continue
			}
			if _, err := host.Stat(filepath.Join(d, m.lib)); err == nil {
				found = true
				break
			} else if !errors.Is(err, fs.ErrNotExist) {
				unreadable = true
				unverified = append(unverified, fmt.Sprintf("%s in %s (%v)", m.lib, d, err))
			}
		}
		if !found && !unreadable {
			problems = append(problems, fmt.Sprintf("the binary of build %q needs %s, which is in none of its RUNPATH directories (%s), the root's lib or lib64, or a linker directory under the root", m.build, m.lib, strings.Join(m.runPaths, ", ")))
		}
	}
	for _, r := range roots {
		fi, err := host.Stat(r)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			problems = append(problems, fmt.Sprintf("the ROCm root %s named by build %q does not exist", r, rootOf[r]))
		case err != nil:
			unverified = append(unverified, fmt.Sprintf("ROCm root %s (%v)", r, err))
		case !fi.IsDir():
			problems = append(problems, fmt.Sprintf("the ROCm root %s named by build %q is not a directory", r, rootOf[r]))
		}
	}
	ev := map[string]any{"radiance_builds": len(builds), "rocm_roots": roots, "root_sources": sourceOf}
	if len(roots) == 0 {
		if len(unverified) > 0 {
			sort.Strings(unverified)
			return Finding{CheckID: id, Severity: SeverityOK, Summary: "ROCm roots could not be read: " + strings.Join(unverified, "; "),
				SummaryKey: "checks.radiance_rocm.unverified", Params: map[string]any{"count": len(unverified), "items": strings.Join(unverified, "; ")}, Evidence: ev}
		}
		return Finding{CheckID: id, Severity: SeverityInfo,
			Summary:    "no Radiance build names a ROCm root, in its launch_env (ROCM_PATH, HIP_PATH or a ROCm lib entry in LD_LIBRARY_PATH) or in its binary's RUNPATH, so there is nothing to compare the host against",
			SummaryKey: "checks.radiance_rocm.no_root", Evidence: ev}
	}

	// Other ROCm trees the host would find first or alongside: the daemon's PATH, then the dynamic linker's configuration.
	resolvedRoots := make([]string, len(roots))
	for i, r := range roots {
		resolvedRoots[i] = resolve(r)
	}
	expected := func(p string) bool {
		rp := resolve(p)
		for i, r := range roots {
			if under(p, r) || under(rp, resolvedRoots[i]) {
				return true
			}
		}
		return false
	}
	seen := map[string]bool{}
	consider := func(where, dir string) {
		dir = filepath.Clean(dir)
		if dir == "" || !filepath.IsAbs(dir) || expected(dir) || !looksLikeRocm(dir) || seen[where+dir] {
			return
		}
		seen[where+dir] = true
		if _, err := host.Stat(dir); err != nil {
			if !errors.Is(err, fs.ErrNotExist) { // a ROCm directory that is not there shadows nothing
				unverified = append(unverified, fmt.Sprintf("%s entry %s (%v)", where, dir, err))
			}
			return
		}
		problems = append(problems, fmt.Sprintf("%s names %s, a ROCm tree other than %s", where, dir, strings.Join(roots, ", ")))
	}
	for _, seg := range strings.Split(host.Getenv("PATH"), ":") {
		consider("PATH", seg)
	}
	for _, d := range linkerDirs() {
		consider("ld.so.conf", d)
	}

	sort.Strings(problems)
	sort.Strings(unverified)
	ev["problems"], ev["cannot_verify"] = problems, unverified
	if len(problems) > 0 {
		summary := "ROCm toolchain drift: " + problems[0]
		if len(problems) > 1 {
			summary += fmt.Sprintf(" (+%d more)", len(problems)-1)
		}
		return Finding{CheckID: id, Severity: SeverityWarn, Summary: summary, SummaryKey: "checks.radiance_rocm.problem",
			Params: map[string]any{"first": problems[0], "more_count": len(problems) - 1}, Evidence: ev}
	}
	if len(unverified) > 0 {
		return Finding{CheckID: id, Severity: SeverityOK,
			Summary:    fmt.Sprintf("no ROCm drift found; %d item(s) could not be verified: %s", len(unverified), strings.Join(unverified, "; ")),
			SummaryKey: "checks.radiance_rocm.unverified", Params: map[string]any{"count": len(unverified), "items": strings.Join(unverified, "; ")}, Evidence: ev}
	}
	return Finding{CheckID: id, Severity: SeverityOK,
		Summary:    fmt.Sprintf("the ROCm root %s exists and no other ROCm tree is on PATH or in the linker configuration", strings.Join(roots, ", ")),
		SummaryKey: "checks.radiance_rocm.ok", Params: map[string]any{"roots": strings.Join(roots, ", ")}, Evidence: ev}
}
