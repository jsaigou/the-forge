// SPDX-License-Identifier: Apache-2.0

package smith

import (
	"testing"

	"github.com/jsaigou/the-forge/internal/specialist"
)

// catalogConfigKind duplicates specialist.KindCatalogConfig on purpose (Smith does not import the pool in production code). If the pool's constant is
// ever renamed, every enabled duplex occupant would fail duplex_readiness's kind test and the check would warn forever; this pins the two together
// (review finding 27).
func TestCatalogConfigKindMatchesThePool(t *testing.T) {
	if catalogConfigKind != specialist.KindCatalogConfig {
		t.Fatalf("catalogConfigKind = %q but specialist.KindCatalogConfig = %q", catalogConfigKind, specialist.KindCatalogConfig)
	}
}
