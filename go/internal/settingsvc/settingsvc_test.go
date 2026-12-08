// SPDX-License-Identifier: Apache-2.0

package settingsvc

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/jsaigou/the-forge/internal/store"
)

// A settings key used anywhere in the source must be registered here, or `forge config set` would refuse it.
func TestKnownKeysCoverSource(t *testing.T) {
	re := regexp.MustCompile(`^(auth|billing|catalog|compressor|dashboard|infra|metrics|router|scheduler|usage|wizard|smith)\.[a-z_][a-z_0-9.]*$`)
	root := filepath.Join("..", "..")
	fset := token.NewFileSet()
	var missing []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		if strings.Contains(path, "settingsvc") {
			return nil
		}
		f, perr := parser.ParseFile(fset, path, nil, 0)
		if perr != nil {
			return nil
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if bl, ok := n.(*ast.BasicLit); ok && bl.Kind == token.STRING {
				if s, uerr := strconv.Unquote(bl.Value); uerr == nil && re.MatchString(s) && !Known(s) {
					missing = append(missing, s+" ("+fset.Position(bl.Pos()).String()+")")
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range missing {
		t.Errorf("settings key not registered in settingsvc.knownKeys: %s", m)
	}
}

func TestCheck(t *testing.T) {
	cases := []struct {
		name  string
		key   string
		value string
		force bool
		ok    bool
	}{
		{"unknown key refused", "smith.binaries.trackd", `[]`, false, false},
		{"unknown key forced", "test.scratch", `"x"`, true, true},
		{"open family accepted", "ui.theme", `"dark"`, false, true},
		{"not json", "ui.theme", `dark`, false, false},
		{"not json even when forced", "test.scratch", `dark`, true, false},
		{"bool ok", "catalog.require_if_match", `true`, false, true},
		{"bool wrong type", "catalog.require_if_match", `"yes"`, false, false},
		{"wrong shape is refused even when forced", "catalog.require_if_match", `1`, true, false},
		{"tracked ok", "smith.binaries.tracked", `[{"name":"llama.cpp","kind":"llama_build","path":"/opt/x/bin/llama-server","source_kind":"git","source_ref":"/opt/x","upstream_ref":"origin/master"}]`, false, true},
		{"tracked empty ok", "smith.binaries.tracked", `[]`, false, true},
		{"tracked not an array", "smith.binaries.tracked", `{"name":"x"}`, false, false},
		{"tracked bad kind", "smith.binaries.tracked", `[{"name":"a","kind":"binary","path":"/x"}]`, false, false},
		{"tracked relative path", "smith.binaries.tracked", `[{"name":"a","kind":"runtime","path":"bin/x"}]`, false, false},
		{"tracked shell metachar", "smith.binaries.tracked", `[{"name":"a","kind":"runtime","path":"/x;rm -rf /"}]`, false, false},
		{"tracked git without tree", "smith.binaries.tracked", `[{"name":"a","kind":"runtime","path":"/x","source_kind":"git"}]`, false, false},
		{"tracked unknown field", "smith.binaries.tracked", `[{"name":"a","kind":"runtime","path":"/x","colour":"red"}]`, false, false},
		{"tracked duplicate", "smith.binaries.tracked", `[{"name":"a","kind":"runtime","path":"/x"},{"name":"a","kind":"runtime","path":"/y"}]`, false, false},
		{"forks ok", "smith.build_refresh.forks", `[{"source_ref":"/opt/x","remote":"origin","upstream_ref":"origin/master","backends":{}}]`, false, true},
		{"forks missing remote", "smith.build_refresh.forks", `[{"source_ref":"/opt/x","upstream_ref":"origin/master"}]`, false, false},
		{"build roots ok", "catalog.build_roots", `["/opt/forge","/opt/forge"]`, false, true},
		{"build roots empty", "catalog.build_roots", `[]`, false, false},
		{"build roots relative", "catalog.build_roots", `["opt/forgehost"]`, false, false},
		{"launch env roots ok", "catalog.launch_env_roots", `["/opt/forge/rocm-therock-10.1"]`, false, true},
		{"launch env roots relative", "catalog.launch_env_roots", `["opt/rocm"]`, false, false},
		{"build roots filesystem root", "catalog.build_roots", `["/"]`, false, false},
		{"watchlist ok", "smith.build_refresh.watchlist", `["gfx1151"]`, false, true},
		{"watchlist wrong", "smith.build_refresh.watchlist", `"gfx1151"`, false, false},
		{"duplex unit ok", "smith.duplex.unit", `"forge-duplex"`, false, true},
		{"duplex unit cleared", "smith.duplex.unit", `""`, false, true},
		{"duplex unit template instance", "smith.duplex.unit", `"forge-pool@s8"`, false, true},
		{"duplex unit a number", "smith.duplex.unit", `42`, false, false},
		{"duplex unit a list", "smith.duplex.unit", `["forge-duplex"]`, false, false},
		{"duplex unit with .service", "smith.duplex.unit", `"forge-duplex.service"`, false, false},
		{"duplex unit with a space", "smith.duplex.unit", `"forge duplex"`, false, false},
		{"duplex unit with shell characters", "smith.duplex.unit", `"forge-duplex;reboot"`, false, false},
		{"duplex unit a path", "smith.duplex.unit", `"/etc/systemd/system/forge-duplex"`, false, false},
		{"comfyui unit ok", "smith.comfyui.unit", `"forge-comfyui"`, false, true},
		{"comfyui unit with .service", "smith.comfyui.unit", `"forge-comfyui.service"`, false, false},
		{"comfyui url ok (the value on ForgeHost)", "smith.comfyui.url", `"http://127.0.0.1:3001"`, false, true},
		{"comfyui url https with a host name", "smith.comfyui.url", `"https://comfyui.example.ts.net"`, false, true},
		{"comfyui url ipv6 with a port", "smith.comfyui.url", `"http://[::1]:3001"`, false, true},
		{"comfyui url cleared", "smith.comfyui.url", `""`, false, true},
		{"comfyui url a number", "smith.comfyui.url", `3001`, false, false},
		{"comfyui url a list", "smith.comfyui.url", `["http://127.0.0.1:3001"]`, false, false},
		{"comfyui url without a scheme", "smith.comfyui.url", `"127.0.0.1:3001"`, false, false},
		{"comfyui url with another scheme", "smith.comfyui.url", `"ftp://127.0.0.1:3001"`, false, false},
		{"comfyui url with no host", "smith.comfyui.url", `"http://:3001"`, false, false},
		{"comfyui url with userinfo", "smith.comfyui.url", `"http://operator@127.0.0.1:3001"`, false, false},
		{"comfyui url with a query", "smith.comfyui.url", `"http://127.0.0.1:3001/?token=x"`, false, false},
		{"comfyui url with a bare question mark", "smith.comfyui.url", `"http://127.0.0.1:3001?"`, false, false},
		{"comfyui url with a fragment", "smith.comfyui.url", `"http://127.0.0.1:3001/#a"`, false, false},
		{"comfyui url with a space", "smith.comfyui.url", `"http://127.0.0.1:3001 /x"`, false, false},
		{"comfyui url with a port out of range", "smith.comfyui.url", `"http://127.0.0.1:70000"`, false, false},
		{"comfyui url with port zero", "smith.comfyui.url", `"http://127.0.0.1:0"`, false, false},
		{"comfyui url with a huge port", "smith.comfyui.url", `"http://127.0.0.1:99999999999999999999"`, false, false},
		{"comfyui url with a non-numeric port", "smith.comfyui.url", `"http://127.0.0.1:abc"`, false, false},
		{"comfyui url refused even when forced", "smith.comfyui.url", `"not a url"`, true, false},
		{"wrong shape is refused even when forced for a unit", "smith.duplex.unit", `7`, true, false},
		// Review findings 24 and 25: names systemd itself refuses, typed names of other unit kinds, and JSON null (which unmarshals into a string
		// without error and would be stored as "null", read back as "not set").
		{"duplex unit null", "smith.duplex.unit", `null`, false, false},
		{"duplex unit null even when forced", "smith.duplex.unit", `null`, true, false},
		{"comfyui unit null", "smith.comfyui.unit", `null`, false, false},
		{"unit leading dot", "smith.duplex.unit", `".hidden"`, false, false},
		{"unit double dot", "smith.duplex.unit", `"a..b"`, false, false},
		{"unit trailing dot", "smith.duplex.unit", `"forge-duplex."`, false, false},
		{"comfyui unit trailing dot", "smith.comfyui.unit", `"forge-comfyui."`, false, false},
		{"unit with a single dot inside is fine", "smith.duplex.unit", `"forge.duplex"`, false, true},
		{"unit typed as a socket", "smith.comfyui.unit", `"forge-comfyui.socket"`, false, false},
		{"unit typed as a timer", "smith.duplex.unit", `"forge-duplex.timer"`, false, false},
		{"unit typed as a mount", "smith.duplex.unit", `"data.mount"`, false, false},
		{"comfyui url null", "smith.comfyui.url", `null`, false, false},
		{"comfyui url null even when forced", "smith.comfyui.url", `null`, true, false},
		{"comfyui url current value", "smith.comfyui.url", `"http://127.0.0.1:3001"`, false, true},
		{"comfyui url cleared", "smith.comfyui.url", `""`, false, true},
	}
	for _, c := range cases {
		err := Check(c.key, []byte(c.value), c.force)
		if (err == nil) != c.ok {
			t.Errorf("%s: err=%v, want ok=%v", c.name, err, c.ok)
		}
	}
}

type memSettings map[string][]byte

func (m memSettings) Get(_ context.Context, k string) ([]byte, error) {
	if v, ok := m[k]; ok {
		return v, nil
	}
	return nil, store.ErrNotFound
}
func (m memSettings) Set(_ context.Context, k string, v []byte) error { m[k] = v; return nil }

// Every writer behind the wrapper gets the shape checks; an unknown key is still allowed (only the CLI refuses it).
func TestValidatingStoreChecksShapeOnEveryWrite(t *testing.T) {
	inner := memSettings{}
	s := Validating(inner)
	ctx := context.Background()
	if err := s.Set(ctx, "smith.binaries.tracked", []byte(`[{"name":"x","kind":"binary","path":"/x"}]`)); err == nil {
		t.Error("a mis-shaped smith.binaries.tracked was written through the wrapper")
	}
	if _, ok := inner["smith.binaries.tracked"]; ok {
		t.Error("a refused write reached the store")
	}
	if err := s.Set(ctx, "smith.build_refresh.watchlist", []byte(`["a"]`)); err != nil {
		t.Errorf("valid write refused: %v", err)
	}
	if err := s.Set(ctx, "some.runtime.key", []byte(`1`)); err != nil {
		t.Errorf("an unknown key was refused behind the wrapper: %v", err)
	}
	if got, err := s.Get(ctx, "smith.build_refresh.watchlist"); err != nil || string(got) != `["a"]` {
		t.Errorf("Get = %q, %v", got, err)
	}
}
