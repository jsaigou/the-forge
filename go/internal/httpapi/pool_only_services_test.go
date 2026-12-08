// SPDX-License-Identifier: Apache-2.0

package httpapi

import (
	"context"
	"testing"

	"github.com/jsaigou/the-forge/internal/authz"
	"github.com/jsaigou/the-forge/internal/engine"
	"github.com/jsaigou/the-forge/internal/store"
)

// unitRecorder records every auxiliary-unit start and stop a handler asks the engine for.
type unitRecorder struct {
	*engine.Stub
	ops []string
}

func (u *unitRecorder) StartUnit(_ context.Context, unit string) error {
	u.ops = append(u.ops, "start "+unit)
	return nil
}

func (u *unitRecorder) StopUnit(_ context.Context, unit string) error {
	u.ops = append(u.ops, "stop "+unit)
	return nil
}

// findInfraRow is infraRow for a row that may be absent.
func findInfraRow(t *testing.T, s *Server, name string) map[string]any {
	t.Helper()
	code, body, _ := spCall(t, s, "GET", "/api/v1/infra-services", "")
	if code != 200 {
		t.Fatalf("infra-services: %d %v", code, body)
	}
	for _, raw := range body["services"].([]any) {
		if row := raw.(map[string]any); row["name"] == name {
			return row
		}
	}
	return nil
}

// STT, embedding and alignment are specialist-pool functions. There is no standalone unit behind their rows or buttons: with no
// default engine there is no row and nothing to start, however the ports are configured, and no systemd unit is ever driven.
func TestSpeechAndEmbeddingServicesExistOnlyThroughThePool(t *testing.T) {
	for _, c := range []struct{ name, row, kind, function, params string }{
		{"stt", "STT", "qwen3-asr-server", store.FnTranscription, `{"model":"/opt/forge/models/a.gguf"}`},
		{"embedding", "Embedding", "llama-server", store.FnEmbeddings, ``},
		{"aligner", "Aligner", "aligner", store.FnAlignment, ``},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, pool := newSpecialistServer(t, authz.RoleAdmin)
			units := &unitRecorder{Stub: &engine.Stub{}}
			s.deps.Engine = units
			ctx := context.Background()

			check := func(state string) {
				t.Helper()
				if row := findInfraRow(t, s, c.row); row != nil {
					t.Errorf("%s: row = %v, want none", state, row)
				}
				for _, verb := range []string{"start", "stop"} {
					if code, out, _ := spCall(t, s, "POST", "/api/v1/"+c.name+"/"+verb, ""); code != 404 || out["code"] != "service_not_configured" {
						t.Errorf("%s: %s = %d %v, want 404 service_not_configured", state, verb, code, out)
					}
				}
			}
			check("no engine")
			if _, err := s.deps.SpecialistWriter.CreateOccupant(ctx, store.Occupant{Name: "member", Kind: c.kind,
				Functions: []string{c.function}, Policy: store.PolicyAlwaysOn, HomeSlot: "s1", Enabled: true}); err != nil {
				t.Fatal(err)
			}
			check("engine without a default")

			if err := s.deps.SpecialistWriter.SetDefault(ctx, c.function, "member"); err != nil {
				t.Fatal(err)
			}
			delete(s.deps.Config().Ports, c.name)
			if row := findInfraRow(t, s, c.row); row == nil || row["unit"] == "forge-"+c.name {
				t.Errorf("row with a default and no port = %v, want the pool member's row", row)
			}
			if code, out, _ := spCall(t, s, "POST", "/api/v1/"+c.name+"/start", ""); code != 200 || len(pool.loaded) != 1 {
				t.Errorf("start with a default = %d %v, loaded %v", code, out, pool.loaded)
			}
			if len(units.ops) != 0 {
				t.Errorf("systemd units were driven: %v", units.ops)
			}
		})
	}
}
