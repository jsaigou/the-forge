// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"

	"github.com/jsaigou/the-forge/internal/store"
)

// open-code-review finding #1 of 2026-12-03: the collector probes exactly the unit names it is given, so a transient failure to READ smith.duplex.unit or
// smith.comfyui.unit must not drop a unit from the probe set for a cycle (comfyui_health would call a running unit "isn't running").

// flakySettings is a settings store whose reads can be made to fail.
type flakySettings struct {
	mu   sync.Mutex
	vals map[string][]byte
	err  error
}

func (f *flakySettings) Get(_ context.Context, key string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	v, ok := f.vals[key]
	if !ok {
		return nil, store.ErrNotFound
	}
	return v, nil
}
func (f *flakySettings) Set(_ context.Context, key string, v []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.vals[key] = v
	return nil
}
func (f *flakySettings) fail(err error) { f.mu.Lock(); f.err = err; f.mu.Unlock() }
func (f *flakySettings) del(key string) { f.mu.Lock(); delete(f.vals, key); f.mu.Unlock() }

func TestSettingUnitsMemo_ATransientReadFailureKeepsTheLastGoodUnit(t *testing.T) {
	captureLog(t)
	ctx := context.Background()
	s := &flakySettings{vals: map[string][]byte{
		"smith.duplex.unit":  []byte(`"forge-duplex"`),
		"smith.comfyui.unit": []byte(`"forge-comfyui"`),
	}}
	keys := []string{"smith.duplex.unit", "smith.comfyui.unit"}
	memo := &settingUnitsMemo{}
	want := []string{"forge-duplex", "forge-comfyui"}

	if got := memo.read(ctx, s, keys...); !reflect.DeepEqual(got, want) {
		t.Fatalf("a good read: %v, want %v", got, want)
	}
	s.fail(errors.New("database is locked"))
	for i := 0; i < 3; i++ {
		if got := memo.read(ctx, s, keys...); !reflect.DeepEqual(got, want) {
			t.Fatalf("read %d during a read failure dropped a unit from the probe set: %v, want %v", i, got, want)
		}
	}

	// A key that is genuinely cleared is an answer, not a failure: it must go, and stay gone through a later failure.
	s.fail(nil)
	s.del("smith.duplex.unit")
	if got := memo.read(ctx, s, keys...); !reflect.DeepEqual(got, []string{"forge-comfyui"}) {
		t.Fatalf("a cleared setting must stop being probed: %v", got)
	}
	s.fail(errors.New("database is locked"))
	if got := memo.read(ctx, s, keys...); !reflect.DeepEqual(got, []string{"forge-comfyui"}) {
		t.Fatalf("a cleared setting must not come back after a read failure: %v", got)
	}

	// A malformed value is an answer too (it reads as unset); it must not resurrect an older good value.
	s.fail(nil)
	if err := s.Set(ctx, "smith.duplex.unit", []byte(`"forge-duplex"`)); err != nil {
		t.Fatal(err)
	}
	if got := memo.read(ctx, s, keys...); !reflect.DeepEqual(got, want) {
		t.Fatalf("set again: %v, want %v", got, want)
	}
	if err := s.Set(ctx, "smith.duplex.unit", []byte(`42`)); err != nil {
		t.Fatal(err)
	}
	if got := memo.read(ctx, s, keys...); !reflect.DeepEqual(got, []string{"forge-comfyui"}) {
		t.Fatalf("a malformed value reads as unset, not as the old unit: %v", got)
	}
}

func TestSettingUnitsMemo_NothingToReuseBeforeTheFirstGoodRead(t *testing.T) {
	captureLog(t)
	s := &flakySettings{vals: map[string][]byte{"smith.duplex.unit": []byte(`"forge-duplex"`)}}
	s.fail(errors.New("database is locked"))
	if got := (&settingUnitsMemo{}).read(context.Background(), s, "smith.duplex.unit"); len(got) != 0 {
		t.Fatalf("with no earlier good read there is nothing to keep: %v", got)
	}
}
