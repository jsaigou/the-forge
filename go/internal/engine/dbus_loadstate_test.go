// SPDX-License-Identifier: Apache-2.0

package engine

import "testing"

// A unit name systemd has no file for still gets an answer: inactive, dead, and LoadState "not-found" (seen on ForgeHost, 2026-12-02). LoadState is the
// only property that tells it from a unit that is really stopped, so it must reach the collector.
func TestUnitStateFromPropsKeepsLoadState(t *testing.T) {
	missing := unitStateFromProps(map[string]interface{}{"ActiveState": "inactive", "SubState": "dead", "LoadState": "not-found"})
	if missing.LoadState != "not-found" || missing.ActiveState != "inactive" {
		t.Fatalf("missing unit: %+v", missing)
	}
	stopped := unitStateFromProps(map[string]interface{}{"ActiveState": "inactive", "SubState": "dead", "LoadState": "loaded"})
	if stopped.LoadState != "loaded" {
		t.Fatalf("stopped unit: %+v", stopped)
	}
	if unread := unitStateFromProps(map[string]interface{}{"ActiveState": "active"}); unread.LoadState != "" {
		t.Fatalf("a property that was not read stays empty: %+v", unread)
	}
}
