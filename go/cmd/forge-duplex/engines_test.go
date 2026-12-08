package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jsaigou/the-forge/internal/duplexremote"
)

// fakeAdmin is the daemon seen through duplexremote.EngineAdmin.
type fakeAdmin struct {
	states  []duplexremote.EngineState
	statErr error
	load    duplexremote.EngineState
	loadErr error
	loaded  []string
}

func (f *fakeAdmin) Status(context.Context) ([]duplexremote.EngineState, error) {
	return f.states, f.statErr
}
func (f *fakeAdmin) Load(_ context.Context, engine string) (duplexremote.EngineState, error) {
	f.loaded = append(f.loaded, engine)
	return f.load, f.loadErr
}

func engineEnv(t *testing.T, admin duplexremote.EngineAdmin, tokens ...string) *testEnv {
	t.Helper()
	opts := Options{Tokens: tokens}
	if admin != nil {
		opts.Engines = &poolEngines{admin: admin, tenants: map[string]string{"haru": "haru-4b", "ghost": "not-there"}}
	}
	return newTestEnv(t, opts)
}

func doEngines(t *testing.T, e *testEnv, method, path, body, token string) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(method, e.ts.URL+path, bytes.NewBufferString(body))
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

func TestEngines_ReportsTheEngineBehindEachTenant(t *testing.T) {
	admin := &fakeAdmin{states: []duplexremote.EngineState{{Name: "haru-4b", State: "off", MemoryBytes: 13 << 30, CanLoad: true}}}
	code, out := doEngines(t, engineEnv(t, admin), "GET", "/v1/audio/duplex/engines", "", "")
	if code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	list := out["engines"].([]any)
	if len(list) != 2 {
		t.Fatalf("one entry per tenant: %v", list)
	}
	byTenant := map[string]map[string]any{}
	for _, v := range list {
		m := v.(map[string]any)
		byTenant[m["tenant"].(string)] = m
	}
	h := byTenant["haru"]
	if h["name"] != "haru-4b" || h["state"] != "off" || h["can_load"] != true || h["memory_bytes"].(float64) != float64(13<<30) {
		t.Errorf("haru: %v", h)
	}
	if b, ok := h["blockers"].([]any); !ok || len(b) != 0 {
		t.Errorf("blockers must be an empty list: %v", h["blockers"])
	}
	g := byTenant["ghost"]
	if g["state"] != "unavailable" || g["can_load"] != false || g["reason_code"] != "not_registered" {
		t.Errorf("a tenant whose engine the daemon does not list must say so rather than look loadable: %v", g)
	}
}

func TestEngines_NeedTheSameTokenAsTheTicket(t *testing.T) {
	e := engineEnv(t, &fakeAdmin{}, "s3cret")
	if code, _ := doEngines(t, e, "GET", "/v1/audio/duplex/engines", "", ""); code != 403 {
		t.Errorf("no token: %d, want 403", code)
	}
	if code, _ := doEngines(t, e, "GET", "/v1/audio/duplex/engines", "", "wrong"); code != 403 {
		t.Errorf("wrong token: %d, want 403", code)
	}
	if code, _ := doEngines(t, e, "POST", "/v1/audio/duplex/engines/load", `{"tenant":"haru"}`, ""); code != 403 {
		t.Errorf("load without a token: %d, want 403", code)
	}
	if code, _ := doEngines(t, e, "GET", "/v1/audio/duplex/engines", "", "s3cret"); code != 200 {
		t.Errorf("right token: %d, want 200", code)
	}
}

func TestEngines_AModeWithoutAPoolAnswers501(t *testing.T) {
	e := engineEnv(t, nil)
	if code, out := doEngines(t, e, "GET", "/v1/audio/duplex/engines", "", ""); code != 501 || out["code"] != "no_engine_control" {
		t.Errorf("%d %v, want 501 no_engine_control", code, out)
	}
	if code, out := doEngines(t, e, "POST", "/v1/audio/duplex/engines/load", `{"tenant":"x"}`, ""); code != 501 || out["code"] != "no_engine_control" {
		t.Errorf("%d %v", code, out)
	}
}

func TestEnginesLoad_StartsTheEngineBehindTheTenantWithoutALease(t *testing.T) {
	admin := &fakeAdmin{load: duplexremote.EngineState{Name: "haru-4b", State: "loading", CanLoad: true}}
	e := engineEnv(t, admin)
	code, out := doEngines(t, e, "POST", "/v1/audio/duplex/engines/load", `{"tenant":"haru"}`, "")
	eng, _ := out["engine"].(map[string]any)
	if code != 202 || eng["state"] != "loading" || eng["tenant"] != "haru" || len(admin.loaded) != 1 || admin.loaded[0] != "haru-4b" {
		t.Fatalf("%d %v (loaded %v)", code, out, admin.loaded)
	}
	admin.load.State = "ready"
	if code, out := doEngines(t, e, "POST", "/v1/audio/duplex/engines/load", `{"tenant":"haru"}`, ""); code != 200 || out["engine"].(map[string]any)["state"] != "ready" {
		t.Fatalf("already up: %d %v", code, out)
	}
}

func TestEnginesLoad_ARefusalIs409WithTheBlockers(t *testing.T) {
	admin := &fakeAdmin{loadErr: &duplexremote.LoadRefused{State: duplexremote.EngineState{Name: "haru-4b", State: "off", ReasonCode: "no_room", Reason: "no room",
		Blockers: []duplexremote.EngineBlocker{{Slot: "s1", Occupant: "kokoro", Why: "always_on"}}}}}
	code, out := doEngines(t, engineEnv(t, admin), "POST", "/v1/audio/duplex/engines/load", `{"tenant":"haru"}`, "")
	eng, _ := out["engine"].(map[string]any)
	if code != 409 || out["code"] != "duplex_load_blocked" || eng["reason_code"] != "no_room" || len(eng["blockers"].([]any)) != 1 || eng["tenant"] != "haru" {
		t.Fatalf("%d %v", code, out)
	}
}

func TestEnginesLoad_BadRequests(t *testing.T) {
	e := engineEnv(t, &fakeAdmin{})
	for name, tc := range map[string]struct {
		body string
		want int
	}{"unknown tenant": {`{"tenant":"nope"}`, 404}, "no tenant": {`{}`, 400}, "not json": {`{`, 400}} {
		if code, _ := doEngines(t, e, "POST", "/v1/audio/duplex/engines/load", tc.body, ""); code != tc.want {
			t.Errorf("%s: %d, want %d", name, code, tc.want)
		}
	}
	if code, _ := doEngines(t, e, "GET", "/v1/audio/duplex/engines/load", "", ""); code != 405 {
		t.Errorf("GET on load: %d, want 405", code)
	}
	if code, _ := doEngines(t, e, "POST", "/v1/audio/duplex/engines", "", ""); code != 405 {
		t.Errorf("POST on engines: %d, want 405", code)
	}
}

func TestEngines_DaemonFailuresAre502AndKeepTheCode(t *testing.T) {
	e := engineEnv(t, &fakeAdmin{statErr: &duplexremote.AdminError{Status: 403, Code: "scope_denied"}})
	if code, out := doEngines(t, e, "GET", "/v1/audio/duplex/engines", "", ""); code != 502 || out["code"] != "scope_denied" {
		t.Errorf("%d %v", code, out)
	}
	e = engineEnv(t, &fakeAdmin{statErr: errors.New("the Forge daemon is unreachable")})
	if code, out := doEngines(t, e, "GET", "/v1/audio/duplex/engines", "", ""); code != 502 || out["code"] != "daemon_unreachable" {
		t.Errorf("%d %v", code, out)
	}
}

// The whole path: the service in front of a real DaemonLocator talking to a fake daemon, with the key checked at the daemon.
func TestEngines_WholePathThroughTheDaemonClient(t *testing.T) {
	const key = "fixture-duplex-key-bbbb2222"
	var seen []string
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/duplex/engines":
			_, _ = w.Write([]byte(`{"engines":[{"name":"haru-4b","state":"off","can_load":true,"blockers":[],"leases":0}]}`))
		case "/api/v1/duplex/load":
			w.WriteHeader(409)
			_, _ = w.Write([]byte(`{"error":"x","code":"duplex_load_blocked","params":{"engine":"haru-4b","reason_code":"no_room","reason":"no room","blockers":[{"slot":"s2","occupant":"worker","why":"leased"}]}}`))
		}
	}))
	defer daemon.Close()
	loc := &duplexremote.DaemonLocator{BaseURL: daemon.URL, Key: key}
	e := newTestEnv(t, Options{Engines: &poolEngines{admin: loc, tenants: map[string]string{"haru": "haru-4b"}}})
	if code, out := doEngines(t, e, "GET", "/v1/audio/duplex/engines", "", ""); code != 200 || len(out["engines"].([]any)) != 1 {
		t.Fatalf("%d %v", code, out)
	}
	code, out := doEngines(t, e, "POST", "/v1/audio/duplex/engines/load", `{"tenant":"haru"}`, "")
	eng, _ := out["engine"].(map[string]any)
	if code != 409 || eng["blockers"].([]any)[0].(map[string]any)["occupant"] != "worker" {
		t.Fatalf("%d %v", code, out)
	}
	for _, s := range seen {
		if !strings.HasSuffix(s, "Bearer "+key) {
			t.Errorf("the daemon must see the duplex key as a bearer header: %q", s)
		}
	}
}

// reportingAdmin is a daemon that also reports what else is using the GPU.
type reportingAdmin struct {
	fakeAdmin
	gpu *duplexremote.GPUState
}

func (r *reportingAdmin) Report(context.Context) (duplexremote.EngineReport, error) {
	return duplexremote.EngineReport{Engines: r.states, GPU: r.gpu}, r.statErr
}

func TestEngines_PassTheGPUBlockThroughWhenTheDaemonSendsOne(t *testing.T) {
	admin := &reportingAdmin{fakeAdmin: fakeAdmin{states: []duplexremote.EngineState{{Name: "haru-4b", State: "ready", CanLoad: true}}},
		gpu: &duplexremote.GPUState{Busy: true, Level: "generating", Sources: []duplexremote.GPUSource{{Kind: "llm", Name: "qwen36-35b-a3b", Slot: "a1", Generating: true}}}}
	code, out := doEngines(t, engineEnv(t, admin), "GET", "/v1/audio/duplex/engines", "", "")
	g, _ := out["gpu"].(map[string]any)
	if code != 200 || g["level"] != "generating" || g["busy"] != true || g["sources"].([]any)[0].(map[string]any)["name"] != "qwen36-35b-a3b" {
		t.Fatalf("the gpu block must reach the client untouched: %d %v", code, out)
	}
	if len(out["engines"].([]any)) != 2 {
		t.Errorf("the engine list is unchanged: %v", out["engines"])
	}
	// A daemon with no block: the key is absent, not null and not an error.
	admin.gpu = nil
	if code, out = doEngines(t, engineEnv(t, admin), "GET", "/v1/audio/duplex/engines", "", ""); code != 200 {
		t.Fatalf("%d %v", code, out)
	} else if _, has := out["gpu"]; has {
		t.Errorf("no gpu block from the daemon must mean no gpu key: %v", out)
	}
	// An admin that cannot report at all (the older shape): same answer as before the feature.
	if code, out = doEngines(t, engineEnv(t, &fakeAdmin{states: admin.states}), "GET", "/v1/audio/duplex/engines", "", ""); code != 200 {
		t.Fatalf("%d %v", code, out)
	} else if _, has := out["gpu"]; has {
		t.Errorf("an admin without Report must not invent a block: %v", out)
	}
	// A daemon failure is still a 502 with its code when the report path is used.
	bad := &reportingAdmin{fakeAdmin: fakeAdmin{statErr: &duplexremote.AdminError{Status: 403, Code: "scope_denied"}}}
	if code, out = doEngines(t, engineEnv(t, bad), "GET", "/v1/audio/duplex/engines", "", ""); code != 502 || out["code"] != "scope_denied" {
		t.Errorf("%d %v", code, out)
	}
}

func TestEngines_GPUBlockThroughTheRealDaemonClient(t *testing.T) {
	body := `{"engines":[{"name":"haru-4b","state":"ready","can_load":true,"blockers":[],"leases":0}],"gpu":{"busy":true,"level":"generating","sources":[{"kind":"llm","name":"qwen3-swallow-8b","slot":"a3","generating":true}]}}`
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	defer daemon.Close()
	loc := &duplexremote.DaemonLocator{BaseURL: daemon.URL, Key: "fixture-duplex-key-cccc3333"}
	e := newTestEnv(t, Options{Engines: &poolEngines{admin: loc, tenants: map[string]string{"haru": "haru-4b"}}})
	code, out := doEngines(t, e, "GET", "/v1/audio/duplex/engines", "", "")
	g, _ := out["gpu"].(map[string]any)
	if code != 200 || g["level"] != "generating" || g["sources"].([]any)[0].(map[string]any)["slot"] != "a3" {
		t.Fatalf("%d %v", code, out)
	}
	// An older daemon: no block in its body, none in ours.
	body = `{"engines":[{"name":"haru-4b","state":"ready","can_load":true,"blockers":[],"leases":0}]}`
	if code, out = doEngines(t, e, "GET", "/v1/audio/duplex/engines", "", ""); code != 200 {
		t.Fatalf("%d %v", code, out)
	} else if _, has := out["gpu"]; has {
		t.Errorf("an older daemon sends no block, so none may appear: %v", out)
	}
}
