// SPDX-License-Identifier: Apache-2.0

package store

import (
	"reflect"
	"testing"
)

func TestVideoIsNotInheritedByAProjectorEngine(t *testing.T) {
	mdl := Model{Modalities: []string{"text", "vision", "video"}}
	if got := ResolveModalitiesForEngine(Config{}, mdl, false, false).Enabled; !reflect.DeepEqual(got, []string{"text", "vision", "video"}) {
		t.Errorf("engine with built-in encoders = %v", got)
	}
	if got := ResolveModalitiesForEngine(Config{MMProjArtifactID: 1}, mdl, false, true).Enabled; !reflect.DeepEqual(got, []string{"text", "vision"}) {
		t.Errorf("projector engine = %v, want video left out", got)
	}
	if got := ResolveModalitiesForEngine(Config{}, mdl, false, true).Unavailable; !reflect.DeepEqual(got, []string{"vision"}) {
		t.Errorf("projector engine without mmproj: unavailable = %v, want vision only", got)
	}
	if !reflect.DeepEqual(mdl.Modalities, []string{"text", "vision", "video"}) {
		t.Errorf("the model's own list was modified: %v", mdl.Modalities)
	}
	override := []string{"video"}
	if got := ResolveModalitiesForEngine(Config{Modalities: &override}, mdl, false, true).Enabled; !reflect.DeepEqual(got, []string{"text", "video"}) {
		t.Errorf("explicit override = %v, want it verbatim", got)
	}
}
