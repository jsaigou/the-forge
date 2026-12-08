package duplexremote

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const adminTestKey = "fixture-duplex-key-aaaa1111"

// fakeAdminDaemon answers the two admin endpoints and records the Authorization header it saw.
func fakeAdminDaemon(t *testing.T, status int, body string) (*DaemonLocator, *string, *string) {
	t.Helper()
	var auth, path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth, path = r.Header.Get("Authorization"), r.Method+" "+r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return &DaemonLocator{BaseURL: srv.URL, Key: adminTestKey}, &auth, &path
}

func TestStatus_ReadsTheEngineList(t *testing.T) {
	d, auth, path := fakeAdminDaemon(t, 200, `{"engines":[{"name":"haru-4b","state":"off","memory_bytes":13958643712,"can_load":true,"blockers":[],"leases":0}]}`)
	got, err := d.Status(context.Background())
	if err != nil || len(got) != 1 || got[0].Name != "haru-4b" || got[0].State != "off" || !got[0].CanLoad || got[0].MemoryBytes != 13958643712 {
		t.Fatalf("%+v %v", got, err)
	}
	if *path != "GET /api/v1/duplex/engines" || *auth != "Bearer "+adminTestKey {
		t.Fatalf("the key goes only as a bearer header on the engines read: %q %q", *path, *auth)
	}
}

func TestReport_CarriesTheOptionalGPUBlock(t *testing.T) {
	d, _, _ := fakeAdminDaemon(t, 200, `{"engines":[{"name":"haru-4b","state":"ready","can_load":true,"blockers":[],"leases":0}],"gpu":{"busy":true,"level":"generating","sources":[{"kind":"llm","name":"qwen3-swallow-8b","slot":"a3","generating":true},{"kind":"comfyui","name":"ComfyUI","generating":false}]}}`)
	r, err := d.Report(context.Background())
	if err != nil || len(r.Engines) != 1 || r.GPU == nil || !r.GPU.Busy || r.GPU.Level != "generating" || len(r.GPU.Sources) != 2 ||
		r.GPU.Sources[0].Name != "qwen3-swallow-8b" || r.GPU.Sources[0].Slot != "a3" || !r.GPU.Sources[0].Generating || r.GPU.Sources[1].Kind != "comfyui" {
		t.Fatalf("%+v %v", r, err)
	}
	// Status is the same list without the block.
	if st, err := d.Status(context.Background()); err != nil || len(st) != 1 {
		t.Fatalf("Status must keep working: %+v %v", st, err)
	}
	// An older daemon sends no block: nil, not an error and not a made-up idle.
	d, _, _ = fakeAdminDaemon(t, 200, `{"engines":[{"name":"haru-4b","state":"off","blockers":[],"leases":0}]}`)
	if r, err = d.Report(context.Background()); err != nil || r.GPU != nil || len(r.Engines) != 1 {
		t.Fatalf("no block must read as nil: %+v %v", r, err)
	}
	// A block with no source list still gives a list a caller can range over.
	d, _, _ = fakeAdminDaemon(t, 200, `{"engines":[],"gpu":{"busy":false,"level":"idle"}}`)
	if r, err = d.Report(context.Background()); err != nil || r.GPU == nil || r.GPU.Sources == nil || r.GPU.Level != "idle" {
		t.Fatalf("%+v %v", r, err)
	}
	// Failures are the same as Status: the daemon's code, never the key.
	d, _, _ = fakeAdminDaemon(t, 403, `{"error":"x","code":"scope_denied"}`)
	var ae *AdminError
	if _, err = d.Report(context.Background()); !errors.As(err, &ae) || ae.Code != "scope_denied" || strings.Contains(err.Error(), adminTestKey) {
		t.Fatalf("%v", err)
	}
}

func TestLoad_StartsAndReportsLoading(t *testing.T) {
	d, auth, path := fakeAdminDaemon(t, 202, `{"name":"haru-4b","state":"loading","can_load":true,"blockers":[],"leases":0}`)
	st, err := d.Load(context.Background(), "haru-4b")
	if err != nil || st.State != "loading" {
		t.Fatalf("%+v %v", st, err)
	}
	if *path != "POST /api/v1/duplex/load" || *auth != "Bearer "+adminTestKey {
		t.Fatalf("%q %q", *path, *auth)
	}
}

func TestLoad_ARefusalCarriesTheBlockers(t *testing.T) {
	d, _, _ := fakeAdminDaemon(t, 409, `{"error":"cannot load","code":"duplex_load_blocked","params":{"engine":"haru-4b","reason":"no room","reason_code":"no_room",
		"retry_after_s":5,"blockers":[{"slot":"s1","occupant":"kokoro","why":"always_on"},{"slot":"s3","occupant":"worker","why":"leased"}]}}`)
	_, err := d.Load(context.Background(), "haru-4b")
	var refused *LoadRefused
	if !errors.As(err, &refused) {
		t.Fatalf("want *LoadRefused, got %v", err)
	}
	s := refused.State
	if s.Name != "haru-4b" || s.ReasonCode != "no_room" || s.RetryAfterS != 5 || len(s.Blockers) != 2 || s.Blockers[1].Why != "leased" || s.CanLoad {
		t.Fatalf("%+v", s)
	}
}

func TestAdmin_ErrorsNeverCarryTheKey(t *testing.T) {
	for name, status := range map[string]int{"forbidden": 403, "server error": 500, "unauthorized": 401} {
		d, _, _ := fakeAdminDaemon(t, status, `{"error":"echo `+adminTestKey+`","code":"forbidden"}`)
		for what, err := range map[string]error{"status": func() error { _, e := d.Status(context.Background()); return e }(),
			"load": func() error { _, e := d.Load(context.Background(), "x"); return e }()} {
			if err == nil {
				t.Fatalf("%s/%s: want an error", name, what)
			}
			if strings.Contains(err.Error(), adminTestKey) {
				t.Errorf("%s/%s: the key is in the error text: %v", name, what, err)
			}
			var ae *AdminError
			if !errors.As(err, &ae) || ae.Status != status {
				t.Errorf("%s/%s: want an *AdminError with the status, got %v", name, what, err)
			}
		}
	}
}

func TestAdmin_UnreachableDaemonDoesNotLeakTheKey(t *testing.T) {
	d := &DaemonLocator{BaseURL: "http://127.0.0.1:1", Key: adminTestKey}
	if _, err := d.Status(context.Background()); err == nil || strings.Contains(err.Error(), adminTestKey) {
		t.Fatalf("%v", err)
	}
	if _, err := d.Load(context.Background(), "x"); err == nil || strings.Contains(err.Error(), adminTestKey) {
		t.Fatalf("%v", err)
	}
}

func TestLoad_AnUnusableAnswerIsAnError(t *testing.T) {
	d, _, _ := fakeAdminDaemon(t, 200, `not json`)
	if _, err := d.Load(context.Background(), "x"); err == nil {
		t.Fatal("an answer that cannot be read must not be taken as a started load")
	}
}
