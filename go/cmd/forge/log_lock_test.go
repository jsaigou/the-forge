// SPDX-License-Identifier: Apache-2.0

package main

import (
	"log"
	"sync/atomic"
	"testing"
)

// open-code-review finding #17 of 2026-12-03: settingLog's mutex is shared by every settings reader, so the log line must be written after it is released.

// lockProbeWriter is a log destination that notes whether settingLog's mutex is held while it is being written to (TryLock fails only when it is).
type lockProbeWriter struct {
	writes atomic.Int32
	held   atomic.Int32
}

func (w *lockProbeWriter) Write(p []byte) (int, error) {
	w.writes.Add(1)
	if settingLog.TryLock() {
		settingLog.Unlock()
	} else {
		w.held.Add(1)
	}
	return len(p), nil
}

func TestLogSettingProblem_WritesAfterReleasingTheLock(t *testing.T) {
	w := &lockProbeWriter{}
	orig := log.Writer()
	log.SetOutput(w)
	t.Cleanup(func() { log.SetOutput(orig) })
	settingLog.Lock()
	settingLog.last = map[string]string{}
	settingLog.Unlock()

	logSettingProblem("smith.duplex.unit", "forge: problem one")
	if w.writes.Load() != 1 {
		t.Fatalf("a new problem is logged once, wrote %d", w.writes.Load())
	}
	if n := w.held.Load(); n != 0 {
		t.Fatalf("the log line was written %d times while the shared settings-log lock was held: a stalled stderr would block every settings reader", n)
	}

	// The throttle still works: the same problem again says nothing, a different one is logged, and a recovery makes the same problem news again.
	logSettingProblem("smith.duplex.unit", "forge: problem one")
	if w.writes.Load() != 1 {
		t.Fatalf("the same problem twice must log once, wrote %d", w.writes.Load())
	}
	logSettingProblem("smith.duplex.unit", "forge: problem two")
	if w.writes.Load() != 2 {
		t.Fatalf("a different problem is logged, wrote %d", w.writes.Load())
	}
	logSettingProblem("smith.duplex.unit", "") // the key reads cleanly again
	logSettingProblem("smith.duplex.unit", "forge: problem two")
	if w.writes.Load() != 3 {
		t.Fatalf("the same problem after a recovery is logged again, wrote %d", w.writes.Load())
	}
	if n := w.held.Load(); n != 0 {
		t.Fatalf("the lock was held during %d log writes", n)
	}
}
