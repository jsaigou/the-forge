// SPDX-License-Identifier: Apache-2.0

package smith

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

type pathHost struct {
	osHostFS
	path string
}

func (h pathHost) Getenv(k string) string {
	if k == "PATH" {
		return h.path
	}
	return ""
}

// rocmTree makes <tmp>/<name>/bin and <name>/lib and returns the root.
func rocmTree(t *testing.T, base, name string) string {
	t.Helper()
	root := filepath.Join(base, name)
	for _, d := range []string{"bin", "lib"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func writeConf(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestRocmRootsOf(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  map[string]string
		want []string
	}{
		{"ROCM_PATH", map[string]string{"ROCM_PATH": "/opt/x/rocm-therock-10.1"}, []string{"/opt/x/rocm-therock-10.1"}},
		{"both, deduplicated", map[string]string{"ROCM_PATH": "/opt/r", "HIP_PATH": "/opt/r/"}, []string{"/opt/r"}},
		{"from LD_LIBRARY_PATH", map[string]string{"LD_LIBRARY_PATH": "/opt/other/lib:/opt/rocm-x/lib:/usr/lib"}, []string{"/opt/rocm-x"}},
		{"lib that is not ROCm", map[string]string{"LD_LIBRARY_PATH": "/opt/other/lib"}, nil},
		{"relative path ignored", map[string]string{"ROCM_PATH": "rocm"}, nil},
		{"explicit root wins over library path", map[string]string{"ROCM_PATH": "/a/rocm", "LD_LIBRARY_PATH": "/b/rocm/lib"}, []string{"/a/rocm"}},
	} {
		if got := rocmRootsOf(tc.env); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func rocmEnv(t *testing.T, root, path, conf string) *CheckEnv {
	t.Helper()
	cat := radianceCat(false)
	cat.builds[1].LaunchEnv = map[string]string{"ROCM_PATH": root}
	return &CheckEnv{Catalog: cat, Host: pathHost{path: path}, LdConfPath: conf}
}

func TestRadianceRocm_CleanHost(t *testing.T) {
	base := t.TempDir()
	root := rocmTree(t, base, "rocm-therock-10.1")
	conf := filepath.Join(base, "ld.so.conf")
	writeConf(t, conf, "include "+filepath.Join(base, "ld.so.conf.d", "*.conf")+"\n")
	writeConf(t, filepath.Join(base, "ld.so.conf.d", "forge.conf"), "# the expected tree\n"+filepath.Join(root, "lib")+"\n/usr/lib64\n")
	f := runRadianceRocm(context.Background(), rocmEnv(t, root, filepath.Join(root, "bin")+":/usr/bin", conf))
	if f.Severity != SeverityOK || f.SummaryKey != "checks.radiance_rocm.ok" {
		t.Fatalf("expected tree only: %s %q", f.Severity, f.Summary)
	}
}

func TestRadianceRocm_MissingRoot(t *testing.T) {
	base := t.TempDir()
	f := runRadianceRocm(context.Background(), rocmEnv(t, filepath.Join(base, "rocm-gone"), "", filepath.Join(base, "none")))
	if f.Severity != SeverityWarn || !strings.Contains(f.Summary, "does not exist") {
		t.Fatalf("a missing root must warn: %s %q", f.Severity, f.Summary)
	}
}

func TestRadianceRocm_ForeignTreeOnPath(t *testing.T) {
	base := t.TempDir()
	root := rocmTree(t, base, "rocm-therock-10.1")
	other := rocmTree(t, base, "rocm-7.1")
	f := runRadianceRocm(context.Background(), rocmEnv(t, root, filepath.Join(other, "bin")+":"+filepath.Join(root, "bin"), filepath.Join(base, "none")))
	if f.Severity != SeverityWarn || !strings.Contains(f.Summary, "PATH names "+filepath.Join(other, "bin")) {
		t.Fatalf("a second ROCm tree on PATH must warn: %s %q", f.Severity, f.Summary)
	}
}

func TestRadianceRocm_ForeignTreeInLinkerConfig(t *testing.T) {
	base := t.TempDir()
	root := rocmTree(t, base, "rocm-therock-10.1")
	other := rocmTree(t, base, "rocm-nightly")
	conf := filepath.Join(base, "ld.so.conf")
	writeConf(t, conf, "include ld.so.conf.d/*.conf\n") // relative include, as /etc/ld.so.conf does
	writeConf(t, filepath.Join(base, "ld.so.conf.d", "rocm.conf"), filepath.Join(other, "lib")+"\n")
	f := runRadianceRocm(context.Background(), rocmEnv(t, root, "", conf))
	if f.Severity != SeverityWarn || !strings.Contains(f.Summary, "ld.so.conf names "+filepath.Join(other, "lib")) {
		t.Fatalf("a second ROCm tree in the linker configuration must warn: %s %q", f.Severity, f.Summary)
	}
}

func TestRadianceRocm_AbsentForeignDirectoryShadowsNothing(t *testing.T) {
	base := t.TempDir()
	root := rocmTree(t, base, "rocm-therock-10.1")
	conf := filepath.Join(base, "ld.so.conf")
	writeConf(t, conf, filepath.Join(base, "rocm-removed", "lib")+"\n")
	f := runRadianceRocm(context.Background(), rocmEnv(t, root, filepath.Join(base, "rocm-removed", "bin"), conf))
	if f.Severity != SeverityOK {
		t.Fatalf("a removed ROCm tree still named in configuration is not drift: %s %q", f.Severity, f.Summary)
	}
}

func TestRadianceRocm_IncludeLoopAndUnreadableConfigAreBounded(t *testing.T) {
	base := t.TempDir()
	root := rocmTree(t, base, "rocm-therock-10.1")
	conf := filepath.Join(base, "ld.so.conf")
	writeConf(t, conf, "include "+conf+"\n/usr/lib\n") // includes itself
	if f := runRadianceRocm(context.Background(), rocmEnv(t, root, "", conf)); f.Severity != SeverityOK {
		t.Fatalf("a self-including file must terminate cleanly: %s %q", f.Severity, f.Summary)
	}
	// A directory where a file is expected is a read error, reported as cannot-verify and not as drift or silence.
	f := runRadianceRocm(context.Background(), rocmEnv(t, root, "", base))
	if f.Severity != SeverityOK || f.SummaryKey != "checks.radiance_rocm.unverified" {
		t.Fatalf("an unreadable linker configuration must be said: %s %q", f.Severity, f.Summary)
	}
}

func TestRadianceRocm_NoExpectedRootAndSkips(t *testing.T) {
	ctx := context.Background()
	env := &CheckEnv{Catalog: radianceCat(false), Host: pathHost{}, LdConfPath: filepath.Join(t.TempDir(), "none")}
	if f := runRadianceRocm(ctx, env); f.Severity != SeverityInfo || f.SummaryKey != "checks.radiance_rocm.no_root" {
		t.Errorf("no build names a root: %s %q", f.Severity, f.Summary)
	}
	if f := runRadianceRocm(ctx, &CheckEnv{}); !strings.HasPrefix(f.Summary, "skipped:") {
		t.Errorf("no catalog: %q", f.Summary)
	}
	if f := runRadianceRocm(ctx, &CheckEnv{Catalog: radianceCat(true)}); !strings.HasPrefix(f.Summary, "skipped:") {
		t.Errorf("no active Radiance: %q", f.Summary)
	}
}

func TestRadianceRocm_RegisteredAndSkipped(t *testing.T) {
	for _, c := range registry {
		if c.ID == "radiance_rocm" {
			if c.Skip == nil || c.Fast {
				t.Fatalf("radiance_rocm must be a slow-sweep check skipped without Radiance: %+v", c)
			}
			return
		}
	}
	t.Fatal("radiance_rocm is not registered")
}

// A directory that merely STARTS with "rocm" is not a ROCm tree: /srv/rocmuser and /opt/rocminfo must not read as a second toolchain (review
// finding 7). The tree the host really uses stays unflagged.
func TestRadianceRocm_NamesThatOnlyStartWithRocmAreNotTrees(t *testing.T) {
	base := t.TempDir()
	root := rocmTree(t, base, "rocm-therock-10.1")
	user := filepath.Join(base, "home", "rocmuser", ".local", "bin")
	info := filepath.Join(base, "opt", "rocminfo", "bin")
	for _, d := range []string{user, info} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	f := runRadianceRocm(context.Background(), rocmEnv(t, root, user+":"+info+":"+filepath.Join(root, "bin"), filepath.Join(base, "none")))
	if f.Severity != SeverityOK || f.SummaryKey != "checks.radiance_rocm.ok" {
		t.Fatalf("rocmuser and rocminfo are not ROCm trees: %s %q", f.Severity, f.Summary)
	}
	for in, want := range map[string]bool{"/opt/rocm/lib": true, "/opt/rocm-7.1/lib": true, "/opt/x/hip/lib": true, "/srv/examples/rocmuser/bin": false, "/opt/rocminfo": false, "/opt/rocm10-hip-shim": false} {
		if got := looksLikeRocm(in); got != want {
			t.Errorf("looksLikeRocm(%q) = %v, want %v", in, got, want)
		}
	}
}

// The binary's RUNPATH names the real versioned tree while PATH uses the usual alias (alias -> real): the same tree, not drift (review finding 7).
func TestRadianceRocm_ASymlinkedAliasOfTheExpectedTreeIsNotDrift(t *testing.T) {
	base := t.TempDir()
	real := rocmTree(t, base, "rocm-6.0")
	alias := filepath.Join(base, "rocm")
	if err := os.Symlink(real, alias); err != nil {
		t.Skipf("cannot create a symlink here: %v", err)
	}
	conf := filepath.Join(base, "ld.so.conf")
	writeConf(t, conf, filepath.Join(alias, "lib")+"\n")
	f := runRadianceRocm(context.Background(), rocmEnv(t, real, filepath.Join(alias, "bin"), conf))
	if f.Severity != SeverityOK {
		t.Fatalf("an alias of the expected tree is the same tree: %s %q", f.Severity, f.Summary)
	}
	// When the path cannot be resolved the cleaned path is compared, so the alias is judged by its name and flagged (the old behaviour, as a fallback).
	env := rocmEnv(t, real, filepath.Join(alias, "bin"), conf)
	env.EvalSymlinks = func(string) (string, error) { return "", os.ErrPermission }
	if f := runRadianceRocm(context.Background(), env); f.Severity != SeverityWarn {
		t.Fatalf("with no symlink resolution the alias falls back to a name comparison: %s %q", f.Severity, f.Summary)
	}
}
