// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"errors"
	"log"
	"strings"
	"testing"

	"github.com/jsaigou/the-forge/internal/store"
)

type fakeSettings struct {
	val []byte
	err error
}

func (f fakeSettings) Get(context.Context, string) ([]byte, error) { return f.val, f.err }
func (fakeSettings) Set(context.Context, string, []byte) error     { return nil }

// captureLog points the process logger at a buffer and restores the original writer afterwards (never nil: a nil writer would panic a later log call).
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	orig := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(orig) })
	settingLog.Lock()
	settingLog.last = map[string]string{}
	settingLog.Unlock()
	return &buf
}

func TestStoredString(t *testing.T) {
	buf := captureLog(t)
	ctx := context.Background()
	cases := []struct {
		name    string
		s       fakeSettings
		want    string
		logWant string // "" = nothing may be logged
	}{
		{"set", fakeSettings{val: []byte(`"forge-duplex"`)}, "forge-duplex", ""},
		{"unset is normal and silent", fakeSettings{err: store.ErrNotFound}, "", ""},
		{"empty", fakeSettings{}, "", ""},
		{"a real read failure is logged, not swallowed", fakeSettings{err: errors.New("database is locked")}, "", "database is locked"},
		{"not a string is logged", fakeSettings{val: []byte(`42`)}, "", "not a JSON string"},
	}
	for _, c := range cases {
		buf.Reset()
		settingLog.Lock()
		settingLog.last = map[string]string{}
		settingLog.Unlock()
		if got := storedString(ctx, c.s, "smith.duplex.unit"); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
		switch out := buf.String(); {
		case c.logWant == "" && out != "":
			t.Errorf("%s: logged %q, want silence", c.name, out)
		case c.logWant != "" && !strings.Contains(out, c.logWant):
			t.Errorf("%s: log %q does not mention %q", c.name, out, c.logWant)
		}
	}
}

// The reader runs every collector probe cycle (about every 2 s), so a failure that persists must be logged once, a different failure again, and the
// same failure again only after the key has read cleanly in between.
func TestStoredStringLogsAPersistingFailureOnce(t *testing.T) {
	buf := captureLog(t)
	ctx := context.Background()
	bad := fakeSettings{err: errors.New("database is locked")}
	for i := 0; i < 50; i++ {
		storedString(ctx, bad, "smith.duplex.unit")
	}
	if n := strings.Count(buf.String(), "database is locked"); n != 1 {
		t.Fatalf("a persisting failure logged %d times over 50 cycles, want 1", n)
	}
	storedString(ctx, fakeSettings{err: errors.New("disk I/O error")}, "smith.duplex.unit")
	if !strings.Contains(buf.String(), "disk I/O error") {
		t.Fatal("a different failure must be logged")
	}
	storedString(ctx, fakeSettings{val: []byte(`"forge-duplex"`)}, "smith.duplex.unit") // reads cleanly: the key recovered
	buf.Reset()
	storedString(ctx, bad, "smith.duplex.unit")
	if !strings.Contains(buf.String(), "database is locked") {
		t.Fatal("the same failure after a clean read must be logged again")
	}
	buf.Reset()
	storedString(ctx, bad, "smith.comfyui.unit")
	if !strings.Contains(buf.String(), "smith.comfyui.unit") {
		t.Fatal("each key is tracked on its own")
	}
}

type mapSettings map[string][]byte

func (m mapSettings) Get(_ context.Context, k string) ([]byte, error) {
	if v, ok := m[k]; ok {
		return v, nil
	}
	return nil, store.ErrNotFound
}
func (mapSettings) Set(context.Context, string, []byte) error { return nil }

func TestSettingUnitsReadsEveryKeyAndSkipsUnsetOnes(t *testing.T) {
	captureLog(t)
	s := mapSettings{"smith.duplex.unit": []byte(`"forge-duplex"`), "smith.comfyui.unit": []byte(`"forge-comfyui"`)}
	got := settingUnits(context.Background(), s, "smith.duplex.unit", "smith.comfyui.unit")
	if len(got) != 2 || got[0] != "forge-duplex" || got[1] != "forge-comfyui" {
		t.Fatalf("both units must be named, in key order: %v", got)
	}
	if got := settingUnits(context.Background(), mapSettings{"smith.comfyui.unit": []byte(`"forge-comfyui"`)}, "smith.duplex.unit", "smith.comfyui.unit"); len(got) != 1 || got[0] != "forge-comfyui" {
		t.Fatalf("an unset key adds nothing: %v", got)
	}
	if got := settingUnits(context.Background(), mapSettings{}, "smith.duplex.unit"); len(got) != 0 {
		t.Fatalf("nothing set, nothing probed: %v", got)
	}
}
