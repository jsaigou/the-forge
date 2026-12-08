package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"
)

// fakeDuplex is forge-duplex's engine control: a scripted list and a scripted load answer, recording what it was asked and with which token.
type fakeDuplex struct {
	mu         sync.Mutex
	engines    string // body of GET /v1/audio/duplex/engines
	listCode   int
	loadCode   int
	loadBody   string
	seen       []string
	loadBodyIn string
}

func (f *fakeDuplex) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.seen = append(f.seen, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/audio/duplex/engines":
			w.WriteHeader(f.listCode)
			_, _ = w.Write([]byte(f.engines))
		case "/v1/audio/duplex/engines/load":
			b, _ := io.ReadAll(r.Body)
			f.loadBodyIn = string(b)
			w.WriteHeader(f.loadCode)
			_, _ = w.Write([]byte(f.loadBody))
		default:
			http.NotFound(w, r)
		}
	})
}

const haruOff = `{"tenant":"haru","name":"haru-4b","state":"off","memory_bytes":13958643712,"can_load":true,"blockers":[],"leases":0}`

func TestEngine_ReportsTheStateOfTheModelsEngine(t *testing.T) {
	f := &fakeDuplex{listCode: 200, engines: `{"engines":[{"tenant":"other","name":"x","state":"ready"},` + haruOff + `]}`}
	srv := httptest.NewServer(f.handler())
	defer srv.Close()
	_, ts := newTestServer(t, srv.URL, "tok-abc")
	code, out := jsonCall(t, ts, "GET", "/api/engine?model=haru", nil)
	eng, _ := out["engine"].(map[string]any)
	if code != 200 || out["known"] != true || eng["state"] != "off" || eng["can_load"] != true || eng["name"] != "haru-4b" || eng["memory_bytes"].(float64) != 13958643712 {
		t.Fatalf("%d %v", code, out)
	}
	if len(f.seen) != 1 || f.seen[0] != "GET /v1/audio/duplex/engines Bearer tok-abc" {
		t.Errorf("forge-duplex saw %v", f.seen)
	}
	raw, _ := json.Marshal(out)
	if strings.Contains(string(raw), "tok-abc") {
		t.Fatal("the long-lived token reached the browser")
	}
}

const haruReady = `{"tenant":"haru","name":"haru-4b","state":"ready","memory_bytes":13958643712,"can_load":true,"blockers":[],"leases":0}`

func engineWithGPU(t *testing.T, gpu string) (int, map[string]any) {
	t.Helper()
	body := `{"engines":[` + haruReady + `]`
	if gpu != "" {
		body += `,"gpu":` + gpu
	}
	f := &fakeDuplex{listCode: 200, engines: body + `}`}
	srv := httptest.NewServer(f.handler())
	t.Cleanup(srv.Close)
	_, ts := newTestServer(t, srv.URL, "tok-abc")
	return jsonCall(t, ts, "GET", "/api/engine?model=haru", nil)
}

func TestEngine_RelaysTheGPUBlockForThePage(t *testing.T) {
	code, out := engineWithGPU(t, `{"busy":true,"level":"generating","sources":[{"kind":"llm","name":"qwen3-swallow-8b","slot":"a3","generating":true},{"kind":"comfyui","name":"ComfyUI","generating":false}]}`)
	g, _ := out["gpu"].(map[string]any)
	if code != 200 || g["level"] != "generating" || g["busy"] != true || len(g["sources"].([]any)) != 2 ||
		g["sources"].([]any)[0].(map[string]any)["name"] != "qwen3-swallow-8b" || g["sources"].([]any)[0].(map[string]any)["slot"] != "a3" {
		t.Fatalf("%d %v", code, out)
	}
	if eng, _ := out["engine"].(map[string]any); eng["state"] != "ready" {
		t.Errorf("the engine part is unchanged: %v", out)
	}
	// loaded and idle are relayed too (the page decides to say nothing for them).
	if _, out = engineWithGPU(t, `{"busy":false,"level":"loaded","sources":[{"kind":"llm","name":"gemma","slot":"a1","generating":false}]}`); out["gpu"].(map[string]any)["level"] != "loaded" {
		t.Errorf("%v", out)
	}
	if _, out = engineWithGPU(t, `{"busy":false,"level":"idle","sources":[]}`); out["gpu"].(map[string]any)["level"] != "idle" {
		t.Errorf("%v", out)
	}
}

func TestEngine_NoGPUBlockMeansNoGPUKey(t *testing.T) {
	// An older daemon or forge-duplex sends none: the answer is exactly what it was.
	if code, out := engineWithGPU(t, ""); code != 200 {
		t.Fatalf("%d %v", code, out)
	} else if _, has := out["gpu"]; has {
		t.Errorf("no block in, none out: %v", out)
	}
}

func TestEngine_AGPUBlockItDoesNotUnderstandIsDroppedNotRelayed(t *testing.T) {
	// A future daemon's new word must never become a warning, and nothing the page does not need goes through.
	if _, out := engineWithGPU(t, `{"busy":true,"level":"melting","sources":[]}`); out["gpu"] != nil {
		t.Errorf("an unknown level must be dropped: %v", out)
	}
	var many []string
	for i := 0; i < 20; i++ {
		many = append(many, `{"kind":"llm","name":"`+strings.Repeat("n", 300)+`","slot":"a1","generating":true,"secret":"x"}`)
	}
	many = append(many, `{"kind":"weird","name":"nope","generating":true}`)
	_, out := engineWithGPU(t, `{"busy":true,"level":"generating","sources":[`+strings.Join(many, ",")+`]}`)
	srcs := out["gpu"].(map[string]any)["sources"].([]any)
	if len(srcs) != maxGPUSources {
		t.Fatalf("the source list is bounded to %d: %d", maxGPUSources, len(srcs))
	}
	first := srcs[0].(map[string]any)
	if len(first["name"].(string)) != 96 || first["secret"] != nil {
		t.Errorf("names are bounded and unknown fields do not pass: %v", first)
	}
	// busy follows the level, not what the sender claimed.
	if _, out = engineWithGPU(t, `{"busy":true,"level":"loaded","sources":[]}`); out["gpu"].(map[string]any)["busy"] != false {
		t.Errorf("busy must be derived from the level: %v", out)
	}
}

func TestEngine_ADevelopmentModeWithoutAPoolIsUnknownNotAnError(t *testing.T) {
	for _, code := range []int{501, 404} {
		f := &fakeDuplex{listCode: code, engines: `{"error":"no pool","code":"no_engine_control"}`}
		srv := httptest.NewServer(f.handler())
		_, ts := newTestServer(t, srv.URL, "")
		c, out := jsonCall(t, ts, "GET", "/api/engine?model=haru", nil)
		srv.Close()
		if c != 200 || out["known"] != false {
			t.Errorf("forge-duplex %d: %d %v, want known=false so the page starts as before", code, c, out)
		}
	}
}

func TestEngine_ATenantTheListLacksIsUnknown(t *testing.T) {
	f := &fakeDuplex{listCode: 200, engines: `{"engines":[{"tenant":"other","name":"x","state":"ready"}]}`}
	srv := httptest.NewServer(f.handler())
	defer srv.Close()
	_, ts := newTestServer(t, srv.URL, "")
	if c, out := jsonCall(t, ts, "GET", "/api/engine?model=haru", nil); c != 200 || out["known"] != false {
		t.Errorf("%d %v", c, out)
	}
}

func TestEngine_Failures(t *testing.T) {
	_, ts := newTestServer(t, "", "")
	if c, out := jsonCall(t, ts, "GET", "/api/engine?model=haru", nil); c != 503 || out["code"] != "duplex_not_configured" {
		t.Errorf("not configured: %d %v", c, out)
	}
	if c, _ := jsonCall(t, ts, "GET", "/api/engine?model=nope", nil); c != 404 {
		t.Errorf("unknown model: %d", c)
	}
	f := &fakeDuplex{listCode: 403, engines: `forbidden`}
	srv := httptest.NewServer(f.handler())
	_, ts2 := newTestServer(t, srv.URL, "bad")
	if c, out := jsonCall(t, ts2, "GET", "/api/engine?model=haru", nil); c != 502 || out["code"] != "duplex_refused" {
		t.Errorf("refused: %d %v", c, out)
	}
	srv.Close() // now unreachable
	if c, out := jsonCall(t, ts2, "GET", "/api/engine?model=haru", nil); c != 502 || out["code"] != "duplex_unreachable" {
		t.Errorf("unreachable: %d %v", c, out)
	}
}

func TestEngineLoad_StartsTheLoadForTheModelsTenant(t *testing.T) {
	f := &fakeDuplex{loadCode: 202, loadBody: `{"engine":{"tenant":"haru","name":"haru-4b","state":"loading","can_load":true,"blockers":[],"leases":0}}`}
	srv := httptest.NewServer(f.handler())
	defer srv.Close()
	_, ts := newTestServer(t, srv.URL, "tok-abc")
	code, out := jsonCall(t, ts, "POST", "/api/engine/load", map[string]any{"model": "haru"})
	eng, _ := out["engine"].(map[string]any)
	if code != 202 || eng["state"] != "loading" {
		t.Fatalf("%d %v", code, out)
	}
	if !strings.Contains(f.loadBodyIn, `"tenant":"haru"`) || f.seen[0] != "POST /v1/audio/duplex/engines/load Bearer tok-abc" {
		t.Errorf("forge-duplex was asked %q (%v): the load is by tenant", f.loadBodyIn, f.seen)
	}
	f.loadCode, f.loadBody = 200, `{"engine":{"tenant":"haru","name":"haru-4b","state":"ready","can_load":true,"blockers":[],"leases":0}}`
	if c, out := jsonCall(t, ts, "POST", "/api/engine/load", map[string]any{"model": "haru"}); c != 200 || out["engine"].(map[string]any)["state"] != "ready" {
		t.Errorf("already up: %d %v", c, out)
	}
}

func TestEngineLoad_ARefusalReachesThePageWithTheBlockers(t *testing.T) {
	f := &fakeDuplex{loadCode: 409, loadBody: `{"code":"duplex_load_blocked","error":"no room","engine":{"tenant":"haru","name":"haru-4b","state":"off","can_load":false,"reason_code":"no_room","reason":"nothing may be unloaded","blockers":[{"slot":"s1","occupant":"kokoro","why":"always_on"}]}}`}
	srv := httptest.NewServer(f.handler())
	defer srv.Close()
	_, ts := newTestServer(t, srv.URL, "")
	code, out := jsonCall(t, ts, "POST", "/api/engine/load", map[string]any{"model": "haru"})
	eng, _ := out["engine"].(map[string]any)
	if code != 409 || out["code"] != "duplex_load_blocked" || eng["reason_code"] != "no_room" || len(eng["blockers"].([]any)) != 1 {
		t.Fatalf("%d %v", code, out)
	}
}

func TestEngineLoad_Failures(t *testing.T) {
	_, ts := newTestServer(t, "", "")
	if c, out := jsonCall(t, ts, "POST", "/api/engine/load", map[string]any{"model": "haru"}); c != 503 || out["code"] != "duplex_not_configured" {
		t.Errorf("not configured: %d %v", c, out)
	}
	f := &fakeDuplex{loadCode: 501, loadBody: `{"error":"x","code":"no_engine_control"}`}
	srv := httptest.NewServer(f.handler())
	defer srv.Close()
	_, ts2 := newTestServer(t, srv.URL, "")
	if c, out := jsonCall(t, ts2, "POST", "/api/engine/load", map[string]any{"model": "haru"}); c != 501 || out["code"] != "no_engine_control" {
		t.Errorf("no pool: %d %v", c, out)
	}
	if c, _ := jsonCall(t, ts2, "POST", "/api/engine/load", map[string]any{"model": "nope"}); c != 404 {
		t.Errorf("unknown model: %d", c)
	}
	f.loadCode, f.loadBody = 502, `{"error":"the Forge daemon refused (scope_denied)","code":"scope_denied"}`
	if c, out := jsonCall(t, ts2, "POST", "/api/engine/load", map[string]any{"model": "haru"}); c != 502 || out["code"] != "scope_denied" {
		t.Errorf("daemon refusal passes its code: %d %v", c, out)
	}
	if c, _ := call(t, ts2, "POST", "/api/engine/load", strings.NewReader(`{"model":"haru","extra":1}`), map[string]string{"Content-Type": "application/json"}); c != 400 {
		t.Errorf("an unknown field: %d, want 400", c)
	}
}

func TestEngineLoad_AStateChangeFromAnotherOriginIsRefused(t *testing.T) {
	_, ts := newTestServer(t, "http://127.0.0.1:1", "")
	code, _ := call(t, ts, "POST", "/api/engine/load", strings.NewReader(`{"model":"haru"}`), map[string]string{"Content-Type": "application/json", "Origin": "https://evil.example"})
	if code != 403 {
		t.Errorf("a cross-origin load: %d, want 403", code)
	}
}

func TestSession_IsUnchangedByTheGate(t *testing.T) {
	// The silent-load path stays for a client that skips the gate: POST /api/session still only mints a ticket.
	f := &fakeDuplex{}
	var hit []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit = append(hit, r.URL.Path)
		_, _ = w.Write([]byte(`{"ticket":"t","expires_in":30}`))
	}))
	defer srv.Close()
	_ = f
	_, ts := newTestServer(t, srv.URL, "")
	if c, out := jsonCall(t, ts, "POST", "/api/session", map[string]any{"model": "haru"}); c != 200 || out["ticket"] != "t" {
		t.Fatalf("%d %v", c, out)
	}
	if len(hit) != 1 || hit[0] != "/v1/audio/duplex/ticket" {
		t.Errorf("a session start must not touch the engine endpoints: %v", hit)
	}
}

// #3: forge-duplex's own {error, code} envelope reaches the page on the GET path, so a daemon outage is not reported as a bare refusal.
func TestEngine_ADaemonOutageIsReportedWithItsCause(t *testing.T) {
	f := &fakeDuplex{listCode: 502, engines: `{"error":"the Forge daemon is unreachable","code":"daemon_unreachable"}`}
	srv := httptest.NewServer(f.handler())
	defer srv.Close()
	_, ts := newTestServer(t, srv.URL, "tok")
	c, out := jsonCall(t, ts, "GET", "/api/engine?model=haru", nil)
	if c != 502 || out["code"] != "daemon_unreachable" || out["error"] != "the Forge daemon is unreachable" {
		t.Fatalf("the cause must reach the page: %d %v", c, out)
	}
	f.engines = `<html>bad gateway</html>` // not an envelope: the generic refusal, as before
	c, out = jsonCall(t, ts, "GET", "/api/engine?model=haru", nil)
	if c != 502 || out["code"] != "duplex_refused" {
		t.Fatalf("a body without an envelope falls back to duplex_refused: %d %v", c, out)
	}
}

// #19: a body that breaks off after the status line is a transport failure (unreachable), not an "unusable body".
func TestEngine_ABodyCutOffAfterTheStatusLineIsUnreachable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "500")
		w.WriteHeader(200)
		_, _ = w.Write([]byte(`{"engines":[`)) // promised 500 bytes, sent 12, then the connection closes
	}))
	defer srv.Close()
	_, ts := newTestServer(t, srv.URL, "tok")
	c, out := jsonCall(t, ts, "GET", "/api/engine?model=haru", nil)
	if c != 502 || out["code"] != "duplex_unreachable" {
		t.Fatalf("a dropped connection must read as unreachable: %d %v", c, out)
	}
}

// #18: names are cut on a character boundary.
func TestTruncUTF8NeverSplitsACharacter(t *testing.T) {
	jp := strings.Repeat("あ", 40) // 3 bytes each, 120 bytes
	for _, max := range []int{96, 95, 94, 1, 2, 3} {
		got := truncUTF8(jp, max)
		if len(got) > max || !utf8.ValidString(got) {
			t.Errorf("max %d: %d bytes, valid=%v", max, len(got), utf8.ValidString(got))
		}
	}
	if got := truncUTF8(jp, 95); got != strings.Repeat("あ", 31) {
		t.Errorf("95 bytes should keep 31 whole characters, got %d bytes", len(got))
	}
	if truncUTF8("short", 96) != "short" {
		t.Error("a short name is untouched")
	}
	g := cleanGPU(&gpuInfo{Level: "generating", Sources: []gpuSource{{Kind: "llm", Name: jp, Slot: "a1", Generating: true}}})
	if !utf8.ValidString(g.Sources[0].Name) || len(g.Sources[0].Name) > 96 {
		t.Errorf("cleanGPU must keep a valid name of at most 96 bytes: %d valid=%v", len(g.Sources[0].Name), utf8.ValidString(g.Sources[0].Name))
	}
}
