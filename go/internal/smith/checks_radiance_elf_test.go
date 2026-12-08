// SPDX-License-Identifier: Apache-2.0

package smith

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// binEnv is a Radiance catalog whose build names no ROCm root in launch_env (the real ForgeHost shape) and has a binary path, with the ELF reader faked.
func binEnv(t *testing.T, deps ELFDeps, readErr error, path string) *CheckEnv {
	t.Helper()
	cat := radianceCat(false)
	cat.builds[1].BinaryPath = "/opt/radiance/x/build/bin/radiance"
	cat.builds[1].LaunchEnv = map[string]string{"RADIANCE_HOME": "/nonexistent-home-for-test", "RADIANCE_KERNELS": "libhalo"}
	return &CheckEnv{Catalog: cat, Host: pathHost{path: path}, LdConfPath: filepath.Join(t.TempDir(), "none"),
		ReadELFDeps: func(p string) (ELFDeps, error) {
			if p != "/opt/radiance/x/build/bin/radiance" {
				t.Errorf("the reader must get the build's binary path, got %q", p)
			}
			return deps, readErr
		}}
}

func TestRocmFromBinary(t *testing.T) {
	base := t.TempDir()
	root := rocmTree(t, base, "rocm-therock-10.1")
	for _, lib := range []string{"libamdhip64.so.7", "libhsa-runtime64.so.1"} {
		if err := os.WriteFile(filepath.Join(root, "lib", lib), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	d := ELFDeps{RunPaths: []string{filepath.Join(root, "lib")}, Needed: []string{"libc.so.6", "libamdhip64.so.7", "libhsa-runtime64.so.1"}}
	roots, missing, unv, ok := rocmFromBinary(osHostFS{}, d)
	if !ok || !reflect.DeepEqual(roots, []string{root}) || len(missing) != 0 || len(unv) != 0 {
		t.Fatalf("a ROCm RUNPATH gives its root: roots=%v missing=%v unverified=%v ok=%v", roots, missing, unv, ok)
	}
	// A library path that does not look like ROCm still counts when it holds the library the binary needs.
	other := filepath.Join(base, "toolchain", "lib")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, "libamdhip64.so.7"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	roots, _, _, ok = rocmFromBinary(osHostFS{}, ELFDeps{RunPaths: []string{other}, Needed: []string{"libamdhip64.so.7"}})
	if !ok || !reflect.DeepEqual(roots, []string{filepath.Join(base, "toolchain")}) {
		t.Errorf("a lib directory holding the needed library is the root's lib: %v %v", roots, ok)
	}
	// Needs no ROCm library, or has no RUNPATH: not a ROCm binary as far as we can tell.
	if _, _, _, ok := rocmFromBinary(osHostFS{}, ELFDeps{RunPaths: []string{"/usr/lib"}, Needed: []string{"libc.so.6"}}); ok {
		t.Error("a binary that needs no ROCm library names no ROCm root")
	}
	if _, _, _, ok := rocmFromBinary(osHostFS{}, ELFDeps{Needed: []string{"libamdhip64.so.7"}}); ok {
		t.Error("a ROCm-needing binary with no RUNPATH names no root")
	}
	// A needed ROCm library that is in none of the RUNPATH directories is reported missing.
	_, missing, _, ok = rocmFromBinary(osHostFS{}, ELFDeps{RunPaths: []string{filepath.Join(root, "lib")}, Needed: []string{"libamdhip64.so.8"}})
	if !ok || !reflect.DeepEqual(missing, []string{"libamdhip64.so.8"}) {
		t.Errorf("a library the RUNPATH tree lacks is missing: %v %v", missing, ok)
	}
}

func TestRadianceRocm_RootFromBinaryRunpath(t *testing.T) {
	base := t.TempDir()
	root := rocmTree(t, base, "rocm-therock-10.1")
	for _, lib := range []string{"libamdhip64.so.7", "libhsa-runtime64.so.1"} {
		if err := os.WriteFile(filepath.Join(root, "lib", lib), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	deps := ELFDeps{RunPaths: []string{filepath.Join(root, "lib")}, Needed: []string{"libamdhip64.so.7", "libhsa-runtime64.so.1"}}
	f := runRadianceRocm(context.Background(), binEnv(t, deps, nil, filepath.Join(root, "bin")+":/usr/bin"))
	if f.Severity != SeverityOK || f.SummaryKey != "checks.radiance_rocm.ok" {
		t.Fatalf("a clean host with the root from the binary: %s %q", f.Severity, f.Summary)
	}
	ev := f.Evidence
	if !reflect.DeepEqual(ev["rocm_roots"], []string{root}) {
		t.Errorf("the root comes from the binary: %v", ev["rocm_roots"])
	}
	if src, _ := ev["root_sources"].(map[string]string); src[root] != "binary RUNPATH" {
		t.Errorf("evidence must say where the root came from: %v", ev["root_sources"])
	}
}

func TestRadianceRocm_BinaryRootIsStillCheckedForExistenceAndShadowing(t *testing.T) {
	base := t.TempDir()
	root := rocmTree(t, base, "rocm-therock-10.1")
	foreign := rocmTree(t, base, "rocm-7.1")
	deps := ELFDeps{RunPaths: []string{filepath.Join(root, "lib")}, Needed: []string{"libamdhip64.so.7"}}
	if err := os.WriteFile(filepath.Join(root, "lib", "libamdhip64.so.7"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	f := runRadianceRocm(context.Background(), binEnv(t, deps, nil, filepath.Join(foreign, "bin")+":"+filepath.Join(root, "bin")))
	if f.Severity != SeverityWarn || !strings.Contains(f.Summary, foreign) {
		t.Fatalf("another ROCm tree on PATH shadows the binary's tree: %s %q", f.Severity, f.Summary)
	}
	// The tree the binary was linked against is gone.
	removed := filepath.Join(base, "rocm-gone-10.1")
	f = runRadianceRocm(context.Background(), binEnv(t, ELFDeps{RunPaths: []string{filepath.Join(removed, "lib")}, Needed: []string{"libamdhip64.so.7"}}, nil, "/usr/bin"))
	if f.Severity != SeverityWarn || !strings.Contains(f.Summary, "does not exist") {
		t.Errorf("a binary linked against a ROCm tree that is gone must warn: %s %q", f.Severity, f.Summary)
	}
	if !strings.Contains(f.Summary, "needs libamdhip64.so.7") && !strings.Contains(strings.Join(asStrings(f.Evidence["problems"]), "|"), "needs libamdhip64.so.7") {
		t.Errorf("and say the library is missing: %v", f.Evidence["problems"])
	}
}

// The RUNPATH names lib while the tree keeps the needed library in lib64, or in a directory the linker configuration adds under the same root: the
// engine starts from the right tree, so the library is not missing and the check must not warn about drift (review finding 2). A library that is
// nowhere still warns.
func TestRadianceRocm_ALibraryInLib64OrALinkerDirUnderTheRootIsNotMissing(t *testing.T) {
	base := t.TempDir()
	root := rocmTree(t, base, "rocm-therock-10.1")
	lib64 := filepath.Join(root, "lib64")
	extra := filepath.Join(root, "lib", "rocm-extra")
	for _, d := range []string{lib64, extra} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	deps := ELFDeps{RunPaths: []string{filepath.Join(root, "lib")}, Needed: []string{"libamdhip64.so.7"}}
	path := filepath.Join(root, "bin")

	// 1. only in the root's lib64
	if err := os.WriteFile(filepath.Join(lib64, "libamdhip64.so.7"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, missing, _, ok := rocmFromBinary(osHostFS{}, deps); !ok || len(missing) != 0 {
		t.Fatalf("a library in the root's lib64 is not missing: %v %v", missing, ok)
	}
	if f := runRadianceRocm(context.Background(), binEnv(t, deps, nil, path)); f.Severity != SeverityOK {
		t.Fatalf("a library in lib64 must not warn: %s %q", f.Severity, f.Summary)
	}
	if err := os.Remove(filepath.Join(lib64, "libamdhip64.so.7")); err != nil {
		t.Fatal(err)
	}

	// 2. only in a directory the linker configuration names under the same root
	if err := os.WriteFile(filepath.Join(extra, "libamdhip64.so.7"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	conf := filepath.Join(base, "ld.so.conf")
	writeConf(t, conf, extra+"\n")
	env := binEnv(t, deps, nil, path)
	env.LdConfPath = conf
	if f := runRadianceRocm(context.Background(), env); f.Severity != SeverityOK {
		t.Fatalf("a library in a linker directory under the root must not warn: %s %q", f.Severity, f.Summary)
	}
	// A linker directory OUTSIDE the root does not count as the expected tree.
	elsewhere := filepath.Join(base, "somewhere", "lib")
	if err := os.MkdirAll(elsewhere, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(extra, "libamdhip64.so.7")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(elsewhere, "libamdhip64.so.7"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	writeConf(t, conf, elsewhere+"\n")
	env = binEnv(t, deps, nil, path)
	env.LdConfPath = conf
	f := runRadianceRocm(context.Background(), env)
	if f.Severity != SeverityWarn || !strings.Contains(strings.Join(asStrings(f.Evidence["problems"]), "|"), "needs libamdhip64.so.7") {
		t.Fatalf("a library only outside the expected root is still missing from it: %s %q", f.Severity, f.Summary)
	}

	// 3. nowhere at all
	if err := os.Remove(filepath.Join(elsewhere, "libamdhip64.so.7")); err != nil {
		t.Fatal(err)
	}
	f = runRadianceRocm(context.Background(), binEnv(t, deps, nil, path))
	if f.Severity != SeverityWarn || !strings.Contains(strings.Join(asStrings(f.Evidence["problems"]), "|"), "needs libamdhip64.so.7") {
		t.Fatalf("a library found nowhere must warn: %s %q", f.Severity, f.Summary)
	}
}

// The library search must treat the tree and its symlinked alias as one tree, the way the shadowing scan does (second review, finding 2): the RUNPATH
// names the real versioned directory while the linker configuration spells the same directory through the usual alias, or the other way round.
func TestRadianceRocm_ALibraryInALinkerDirSpelledThroughAnAliasIsNotMissing(t *testing.T) {
	base := t.TempDir()
	real := rocmTree(t, base, "rocm-6.0")
	alias := filepath.Join(base, "rocm")
	if err := os.Symlink(real, alias); err != nil {
		t.Skipf("cannot create a symlink here: %v", err)
	}
	extra := filepath.Join(real, "lib", "rocm-extra")
	if err := os.MkdirAll(extra, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extra, "libamdhip64.so.7"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	needed := []string{"libamdhip64.so.7"}
	conf := filepath.Join(base, "ld.so.conf")

	// RUNPATH names the real tree; the linker directory is spelled through the alias.
	writeConf(t, conf, filepath.Join(alias, "lib", "rocm-extra")+"\n")
	env := binEnv(t, ELFDeps{RunPaths: []string{filepath.Join(real, "lib")}, Needed: needed}, nil, filepath.Join(real, "bin"))
	env.LdConfPath = conf
	if f := runRadianceRocm(context.Background(), env); f.Severity != SeverityOK {
		t.Fatalf("a linker directory spelled through the alias is under the same tree: %s %q", f.Severity, f.Summary)
	}

	// The other way round: RUNPATH names the alias; the linker directory is spelled with the real name.
	writeConf(t, conf, extra+"\n")
	env = binEnv(t, ELFDeps{RunPaths: []string{filepath.Join(alias, "lib")}, Needed: needed}, nil, filepath.Join(alias, "bin"))
	env.LdConfPath = conf
	if f := runRadianceRocm(context.Background(), env); f.Severity != SeverityOK {
		t.Fatalf("the real spelling of a linker directory is under the alias-named tree: %s %q", f.Severity, f.Summary)
	}

	// With no symlink resolution the two spellings are different trees and the library is, by name, outside the expected one (the fallback).
	env = binEnv(t, ELFDeps{RunPaths: []string{filepath.Join(real, "lib")}, Needed: needed}, nil, filepath.Join(real, "bin"))
	writeConf(t, conf, filepath.Join(alias, "lib", "rocm-extra")+"\n")
	env.LdConfPath = conf
	env.EvalSymlinks = func(string) (string, error) { return "", os.ErrPermission }
	if f := runRadianceRocm(context.Background(), env); f.Severity != SeverityWarn {
		t.Fatalf("with no symlink resolution the alias spelling is judged by its name: %s %q", f.Severity, f.Summary)
	}
}

func asStrings(v any) []string {
	s, _ := v.([]string)
	return s
}

func TestRadianceRocm_UnreadableOrNonRocmBinaryIsCannotVerify(t *testing.T) {
	for name, tc := range map[string]struct {
		deps ELFDeps
		err  error
	}{
		"unreadable": {err: errors.New("no such file")},
		"no rocm":    {deps: ELFDeps{RunPaths: []string{"/usr/lib"}, Needed: []string{"libc.so.6"}}},
	} {
		f := runRadianceRocm(context.Background(), binEnv(t, tc.deps, tc.err, "/usr/bin"))
		if f.Severity != SeverityOK || f.SummaryKey != "checks.radiance_rocm.unverified" {
			t.Errorf("%s must be cannot-verify, not a pass or a failure: %s %q", name, f.Severity, f.Summary)
		}
	}
}

func TestRadianceRocm_LaunchEnvRootWinsOverBinary(t *testing.T) {
	base := t.TempDir()
	root := rocmTree(t, base, "rocm-from-env")
	env := binEnv(t, ELFDeps{RunPaths: []string{"/never/read/lib"}, Needed: []string{"libamdhip64.so.7"}}, errors.New("must not be read"), filepath.Join(root, "bin"))
	env.Catalog.(fakeRadianceCatalog).builds[1].LaunchEnv["ROCM_PATH"] = root
	f := runRadianceRocm(context.Background(), env)
	if f.Severity != SeverityOK || f.SummaryKey != "checks.radiance_rocm.ok" {
		t.Fatalf("a launch_env root is used and the binary is not read: %s %q", f.Severity, f.Summary)
	}
	if src, _ := f.Evidence["root_sources"].(map[string]string); src[root] != "launch_env" {
		t.Errorf("evidence says launch_env: %v", f.Evidence["root_sources"])
	}
}

// The parser against real ELF files: this test binary (not a ROCm program) must parse without error and name no ROCm library; and a binary linked
// with a RUNPATH and a needed library is read back as the linker wrote it.
func TestReadELFDeps_RealBinaries(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	d, err := readELFDeps(self)
	if err != nil {
		if _, serr := os.Stat("/lib64/ld-linux-x86-64.so.2"); serr != nil {
			t.Skipf("the test binary is not a dynamic ELF here (%v): %v", serr, err)
		}
		t.Fatalf("a non-ROCm ELF must parse: %v", err)
	}
	for _, n := range d.Needed {
		if rocmNeeded(n) {
			t.Errorf("the test binary does not need ROCm: %v", d.Needed)
		}
	}
	if _, _, _, ok := rocmFromBinary(osHostFS{}, d); ok {
		t.Error("a non-ROCm binary names no ROCm root")
	}
	if _, err := readELFDeps(filepath.Join(t.TempDir(), "absent")); err == nil {
		t.Error("a missing file is an error")
	}
	notELF := filepath.Join(t.TempDir(), "script")
	if err := os.WriteFile(notELF, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := readELFDeps(notELF); err == nil {
		t.Error("a script is not an ELF: error, not a guess")
	}

	cc, lerr := exec.LookPath("gcc")
	if lerr != nil {
		t.Skip("no C compiler to build a binary with a RUNPATH")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "m.c")
	if err := os.WriteFile(src, []byte("int main(void){return 0;}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "m")
	if b, err := exec.Command(cc, "-o", out, src, "-Wl,--enable-new-dtags", "-Wl,-rpath,/opt/x/rocm-test-1/lib:$ORIGIN/../lib").CombinedOutput(); err != nil {
		t.Skipf("cannot link a test binary here: %v: %s", err, b)
	}
	d, err = readELFDeps(out)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"/opt/x/rocm-test-1/lib", filepath.Join(filepath.Dir(dir+"/m"), "..", "lib")}
	want[1] = filepath.Clean(want[1])
	if !reflect.DeepEqual(d.RunPaths, want) {
		t.Errorf("RUNPATH read back with $ORIGIN expanded: got %v, want %v", d.RunPaths, want)
	}
}
