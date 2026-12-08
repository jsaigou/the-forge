// SPDX-License-Identifier: Apache-2.0

package httpapi

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jsaigou/the-forge/internal/authz"
	"github.com/jsaigou/the-forge/internal/specialist"
	"github.com/jsaigou/the-forge/internal/store"
)

var _ DuplexAdmin = (*specialist.Manager)(nil) // the real pool must satisfy what the admin endpoints ask of it

// adminFakePool is a duplex pool with scripted engine states and a scripted load result.
type adminFakePool struct {
	*duplexFakePool
	engines []specialist.EngineStatus
	load    specialist.EngineStatus
	loadErr error
	loaded  []string
}

func (p *adminFakePool) DuplexEngines(context.Context) ([]specialist.EngineStatus, error) {
	return p.engines, nil
}
func (p *adminFakePool) LoadDuplex(_ context.Context, name string) (specialist.EngineStatus, error) {
	p.loaded = append(p.loaded, name)
	return p.load, p.loadErr
}

type recordingBus struct {
	mu     sync.Mutex
	events []map[string]any
}

func (b *recordingBus) Publish(name string, data any) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if m, ok := data.(map[string]any); ok && name == EventNotificationNew {
		b.events = append(b.events, m)
	}
}

func newAdminServer(t *testing.T) (*Server, *adminFakePool, *store.DB, *recordingBus) {
	t.Helper()
	s, base := newDuplexServer(t)
	p := &adminFakePool{duplexFakePool: base}
	s.deps.Specialists = p
	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	b := &recordingBus{}
	s.deps.Notifications, s.deps.Publish = db.Notifications(), b
	return s, p, db, b
}

func TestDuplexEngines_ReportsStateAndBlockers(t *testing.T) {
	s, p, _, _ := newAdminServer(t)
	p.engines = []specialist.EngineStatus{
		{Name: "haru-4b", State: specialist.EngineOff, MemoryBytes: 13 << 30, CanLoad: true},
		{Name: "other", State: specialist.EngineOff, MemoryBytes: 8 << 30, ReasonCode: specialist.ReasonCodeNoRoom, Reason: "no room",
			Blockers: []specialist.EngineBlocker{{Slot: "s1", Occupant: "kokoro", Why: specialist.BlockAlwaysOn}}, RetryAfter: 5 * time.Second},
	}
	code, out, hdr := spCall(t, s, "GET", "/api/v1/duplex/engines", "")
	if code != 200 || hdr.Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %v %v", code, out, hdr)
	}
	list := out["engines"].([]any)
	if len(list) != 2 {
		t.Fatalf("engines: %v", list)
	}
	haru := list[0].(map[string]any)
	if haru["name"] != "haru-4b" || haru["state"] != "off" || haru["can_load"] != true || haru["memory_bytes"].(float64) != float64(13<<30) {
		t.Errorf("haru: %v", haru)
	}
	if b, ok := haru["blockers"].([]any); !ok || len(b) != 0 {
		t.Errorf("blockers must be an empty list, not null: %v", haru["blockers"])
	}
	other := list[1].(map[string]any)
	bl := other["blockers"].([]any)
	if other["can_load"] != false || other["reason_code"] != "no_room" || len(bl) != 1 || bl[0].(map[string]any)["why"] != "always_on" || other["retry_after_s"].(float64) != 5 {
		t.Errorf("a blocked engine: %v", other)
	}
	if len(p.loaded) != 0 {
		t.Errorf("the read must never load anything: %v", p.loaded)
	}
}

func TestDuplexLoad_StartsWithoutALeaseAndReturnsAtOnce(t *testing.T) {
	s, p, _, _ := newAdminServer(t)
	p.load = specialist.EngineStatus{Name: "haru-4b", State: specialist.EngineLoading, CanLoad: true}
	code, out, _ := spCall(t, s, "POST", "/api/v1/duplex/load", `{"engine":"haru-4b"}`)
	if code != 202 || out["state"] != "loading" || len(p.loaded) != 1 || p.loaded[0] != "haru-4b" {
		t.Fatalf("a started load: %d %v (asked %v)", code, out, p.loaded)
	}
	if len(p.asked) != 0 {
		t.Fatalf("a load must not resolve (resolve takes a lease): %v", p.asked)
	}
	p.load = specialist.EngineStatus{Name: "haru-4b", State: specialist.EngineReady, CanLoad: true, Leases: 0}
	if code, out, _ := spCall(t, s, "POST", "/api/v1/duplex/load", `{"engine":"haru-4b"}`); code != 200 || out["state"] != "ready" {
		t.Fatalf("an engine that is already up: %d %v", code, out)
	}
}

func TestDuplexLoad_RefusalNamesTheBlockersAndRaisesANotification(t *testing.T) {
	s, p, db, bus := newAdminServer(t)
	st := specialist.EngineStatus{Name: "haru-4b", State: specialist.EngineOff, ReasonCode: specialist.ReasonCodeNoRoom,
		Reason: "there is no free slot and nothing in the pool may be unloaded to make room", RetryAfter: 4 * time.Second,
		Blockers: []specialist.EngineBlocker{{Slot: "s1", Occupant: "kokoro", Why: specialist.BlockAlwaysOn}, {Slot: "s3", Occupant: "worker", Why: specialist.BlockLeased}}}
	p.load, p.loadErr = st, &specialist.LoadBlockedError{Status: st}
	code, out, hdr := spCall(t, s, "POST", "/api/v1/duplex/load", `{"engine":"haru-4b"}`)
	if code != 409 || out["code"] != "duplex_load_blocked" || hdr.Get("Retry-After") == "" {
		t.Fatalf("a refused load: %d %v %v", code, out, hdr)
	}
	params := out["params"].(map[string]any)
	bl := params["blockers"].([]any)
	if params["engine"] != "haru-4b" || params["reason_code"] != "no_room" || len(bl) != 2 || params["transient"] != true {
		t.Fatalf("params: %v", params)
	}
	ns, err := db.Notifications().List(context.Background(), false)
	if err != nil || len(ns) != 1 {
		t.Fatalf("notifications: %v %v", ns, err)
	}
	n := ns[0]
	if n.Code != DuplexLoadBlockedCode || n.Severity != "warn" || n.Subject != "haru-4b" {
		t.Errorf("notification: %+v", n)
	}
	for _, want := range []string{"haru-4b", "s1 kokoro: always on", "s3 worker: leased"} {
		if !strings.Contains(n.Message, want) {
			t.Errorf("the message must say %q: %q", want, n.Message)
		}
	}
	if len(bus.events) != 1 || bus.events[0]["code"] != DuplexLoadBlockedCode {
		t.Errorf("the dashboard event: %v", bus.events)
	}
	// Asking again is the same notification counted again, not a second row.
	spCall(t, s, "POST", "/api/v1/duplex/load", `{"engine":"haru-4b"}`)
	if ns, _ := db.Notifications().List(context.Background(), false); len(ns) != 1 || ns[0].Occurrences != 2 {
		t.Errorf("a repeat must be deduplicated: %+v", ns)
	}
	// Smith opens investigations only for crit-class codes; a refused load must not wake it.
	if n.Severity == "crit" {
		t.Error("a refused load must be warn")
	}
}

func TestDuplexLoad_ErrorsHaveStableCodes(t *testing.T) {
	cases := map[string]struct {
		err  error
		code string
		http int
	}{
		"no such engine": {specialist.ErrNotFound, "duplex_no_engine", 503},
		"no default":     {specialist.ErrNoMatch, "duplex_no_engine", 503},
		"disabled":       {&specialist.UnavailableError{Occupant: "haru-4b", Reason: specialist.ReasonDisabled}, "duplex_engine_off", 503},
		"stopped":        {&specialist.UnavailableError{Occupant: "haru-4b", Reason: specialist.ReasonStopped}, "duplex_engine_off", 503},
	}
	for name, tc := range cases {
		s, p, db, _ := newAdminServer(t)
		p.loadErr = tc.err
		code, out, _ := spCall(t, s, "POST", "/api/v1/duplex/load", `{"engine":"haru-4b"}`)
		if code != tc.http || out["code"] != tc.code {
			t.Errorf("%s: HTTP %d code %v, want %d %s", name, code, out["code"], tc.http, tc.code)
		}
		if ns, _ := db.Notifications().List(context.Background(), false); len(ns) != 0 {
			t.Errorf("%s: only a refusal for lack of room is a notification: %+v", name, ns)
		}
	}
}

func TestDuplexLoad_Validation(t *testing.T) {
	s, _, _, _ := newAdminServer(t)
	long := make([]byte, 200)
	for i := range long {
		long[i] = 'a'
	}
	for name, body := range map[string]string{"too long": `{"engine":"` + string(long) + `"}`, "not json": `{`} {
		if code, out, _ := spCall(t, s, "POST", "/api/v1/duplex/load", body); code < 400 || code >= 500 {
			t.Errorf("%s: %d %v, want a 4xx", name, code, out)
		}
	}
}

func TestDuplexAdmin_NeedsAPoolThatCan(t *testing.T) {
	s, _ := newDuplexServer(t) // resolves, but has no DuplexEngines/LoadDuplex
	for _, call := range [][2]string{{"GET", "/api/v1/duplex/engines"}, {"POST", "/api/v1/duplex/load"}} {
		if code, out, _ := spCall(t, s, call[0], call[1], `{}`); code != 503 || out["code"] != "not_wired" {
			t.Errorf("%s %s: %d %v, want 503 not_wired", call[0], call[1], code, out)
		}
	}
}

func TestDuplexScope_AdmitsTheTwoNewCallsAndNothingElseNew(t *testing.T) {
	for _, tc := range []struct {
		method, path string
		want         bool
	}{
		{"GET", "/api/v1/duplex/engines", true},
		{"POST", "/api/v1/duplex/load", true},
		{"POST", "/api/v1/duplex/resolve", true},
		{"POST", "/api/v1/duplex/engines", false},
		{"GET", "/api/v1/duplex/load", false},
		{"GET", "/api/v1/duplex/resolve", false},
		{"GET", "/api/v1/specialists", false},
		{"POST", "/api/v1/specialists/occupants", false},
		{"POST", "/api/v1/load", false},
	} {
		if got := scopeAllows(authz.ScopeDuplex, tc.method, tc.path); got != tc.want {
			t.Errorf("duplex scope %s %s = %v, want %v", tc.method, tc.path, got, tc.want)
		}
	}
	for _, scope := range []string{authz.ScopeSpeech, authz.ScopeSpeechSetup, authz.ScopeCatalog} {
		if scopeAllows(scope, "GET", "/api/v1/duplex/engines") || scopeAllows(scope, "POST", "/api/v1/duplex/load") {
			t.Errorf("the %s scope must not reach the duplex engine calls", scope)
		}
	}
}

// A load that this call began is audited once. Repeated clicks while the engine is already loading start nothing and must not leave phantom
// "duplex_load" entries; a ready engine needs nothing either (open-code-review finding #22 of 2026-12-03).
func TestDuplexLoad_AuditsOnlyALoadThatWasActuallyStarted(t *testing.T) {
	s, p, db, _ := newAdminServer(t)
	s.deps.Audit = db.Audit()
	count := func() int {
		t.Helper()
		rows, err := db.Audit().List(context.Background(), "duplex_load", "haru-4b", 20)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, r := range rows {
			if r.Action == "duplex_load" {
				n++
			}
		}
		return n
	}
	post := func() int {
		t.Helper()
		code, _, _ := spCall(t, s, "POST", "/api/v1/duplex/load", `{"engine":"haru-4b"}`)
		return code
	}

	p.load = specialist.EngineStatus{Name: "haru-4b", State: specialist.EngineLoading, CanLoad: true, Started: true}
	if code := post(); code != 202 || count() != 1 {
		t.Fatalf("the click that starts the load: HTTP %d, %d audit entries (want 202 and 1)", code, count())
	}
	p.load = specialist.EngineStatus{Name: "haru-4b", State: specialist.EngineLoading, CanLoad: true} // already loading: nothing started
	for i := 0; i < 3; i++ {
		if code := post(); code != 202 {
			t.Fatalf("repeated click %d: HTTP %d, want 202", i, code)
		}
	}
	if n := count(); n != 1 {
		t.Fatalf("repeated clicks while loading wrote %d audit entries in total, want the single one for the real start", n)
	}
	p.load = specialist.EngineStatus{Name: "haru-4b", State: specialist.EngineReady, CanLoad: true}
	if code := post(); code != 200 || count() != 1 {
		t.Fatalf("an engine that is already up: HTTP %d, %d audit entries (want 200 and still 1)", code, count())
	}
}
