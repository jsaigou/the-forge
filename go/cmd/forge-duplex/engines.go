package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"

	"github.com/jsaigou/the-forge/internal/duplexremote"
)

// Engine state and a lease-free load for a consumer that asks the user before it loads a speech-to-speech engine (talk-studio;
// docs/smith-radiance-coverage-plan.md part B). The service already knows which tenant is which pool engine and holds the only duplex key, so it is the
// one place that can answer "is the engine behind tenant X loaded?" and start that load. It decides nothing: every answer comes from the Forge daemon.

// TenantEngine is the state of the pool engine behind one tenant.
type TenantEngine struct {
	Tenant string `json:"tenant"`
	duplexremote.EngineState
}

// EngineControl reads and starts the engines behind the tenants. Nil in the modes that have no pool (loopback, mock, a fixed remote engine).
type EngineControl interface {
	// Engines reports the engine behind every tenant this service offers, in tenant order.
	Engines(ctx context.Context) ([]TenantEngine, error)
	// Load starts the engine behind tenant without a lease and returns at once. A refusal by the pool is a *duplexremote.LoadRefused whose State says why.
	Load(ctx context.Context, tenant string) (TenantEngine, error)
}

// gpuControl is an EngineControl that can also say what else is using the GPU (the daemon's optional `gpu` block). A control without it just leaves the
// block out of the answer, which a client reads as "not known".
type gpuControl interface {
	EnginesAndGPU(ctx context.Context) ([]TenantEngine, *duplexremote.GPUState, error)
}

// errUnknownTenant is returned for a tenant this service does not offer.
var errUnknownTenant = errors.New("unknown tenant")

// poolEngines is the EngineControl backed by the Forge daemon.
type poolEngines struct {
	admin   duplexremote.EngineAdmin
	tenants map[string]string // tenant -> pool engine name
}

func (p *poolEngines) names() []string {
	out := make([]string, 0, len(p.tenants))
	for n := range p.tenants {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

func unregistered(tenant, engine string) TenantEngine {
	return TenantEngine{Tenant: tenant, EngineState: duplexremote.EngineState{Name: engine, State: "unavailable", ReasonCode: "not_registered",
		Reason: fmt.Sprintf("the Forge has no speech-to-speech engine named %q", engine), Blockers: []duplexremote.EngineBlocker{}}}
}

func (p *poolEngines) Engines(ctx context.Context) ([]TenantEngine, error) {
	list, _, err := p.EnginesAndGPU(ctx)
	return list, err
}

// EnginesAndGPU is Engines plus the daemon's GPU block when the admin can report it (nil otherwise, and nil when the daemon sent none).
func (p *poolEngines) EnginesAndGPU(ctx context.Context) ([]TenantEngine, *duplexremote.GPUState, error) {
	var states []duplexremote.EngineState
	var gpu *duplexremote.GPUState
	if rep, ok := p.admin.(duplexremote.EngineReporter); ok {
		r, err := rep.Report(ctx)
		if err != nil {
			return nil, nil, err
		}
		states, gpu = r.Engines, r.GPU
	} else {
		var err error
		if states, err = p.admin.Status(ctx); err != nil {
			return nil, nil, err
		}
	}
	byName := map[string]duplexremote.EngineState{}
	for _, s := range states {
		byName[s.Name] = s
	}
	out := []TenantEngine{}
	for _, tenant := range p.names() {
		engine := p.tenants[tenant]
		if s, ok := byName[engine]; ok {
			if s.Blockers == nil {
				s.Blockers = []duplexremote.EngineBlocker{}
			}
			out = append(out, TenantEngine{Tenant: tenant, EngineState: s})
			continue
		}
		out = append(out, unregistered(tenant, engine))
	}
	return out, gpu, nil
}

func (p *poolEngines) Load(ctx context.Context, tenant string) (TenantEngine, error) {
	engine, ok := p.tenants[tenant]
	if !ok {
		return TenantEngine{}, errUnknownTenant
	}
	st, err := p.admin.Load(ctx, engine)
	var refused *duplexremote.LoadRefused
	if errors.As(err, &refused) {
		return TenantEngine{Tenant: tenant, EngineState: refused.State}, err
	}
	if err != nil {
		return TenantEngine{}, err
	}
	if st.Blockers == nil {
		st.Blockers = []duplexremote.EngineBlocker{}
	}
	return TenantEngine{Tenant: tenant, EngineState: st}, nil
}

// controlAuth is the gate of the two engine endpoints: the same peer, origin and bearer-token rules as the ticket endpoint. It writes the refusal.
func (s *Server) controlAuth(w http.ResponseWriter, r *http.Request) bool {
	if s.isKilled() {
		http.Error(w, "service disabled", http.StatusServiceUnavailable)
		return false
	}
	if !s.peerAllowed(r) || !s.originAllowed(r) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return false
	}
	if len(s.opts.Tokens) > 0 {
		tok, ok := bearerHeader(r)
		if !ok || !s.tokenOK(tok) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return false
		}
	}
	return true
}

func writeEngineJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeEngineError reports a failure of the daemon call. The text is the client library's own (it never contains the daemon key); the daemon's stable
// code is passed along so a client can tell a refusal from an outage.
func writeEngineError(w http.ResponseWriter, err error) {
	var ae *duplexremote.AdminError
	switch {
	case errors.As(err, &ae):
		writeEngineJSON(w, http.StatusBadGateway, map[string]any{"error": ae.Error(), "code": ae.Code})
	case errors.Is(err, errUnknownTenant):
		writeEngineJSON(w, http.StatusNotFound, map[string]any{"error": "this service does not offer that tenant", "code": "unknown_tenant"})
	default:
		writeEngineJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error(), "code": "daemon_unreachable"})
	}
}

// handleEngines: GET /v1/audio/duplex/engines.
func (s *Server) handleEngines(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.controlAuth(w, r) {
		return
	}
	if s.opts.Engines == nil {
		writeEngineJSON(w, http.StatusNotImplemented, map[string]any{"error": "this service has no engine pool behind it", "code": "no_engine_control"})
		return
	}
	var list []TenantEngine
	var gpu *duplexremote.GPUState
	var err error
	if gc, ok := s.opts.Engines.(gpuControl); ok {
		list, gpu, err = gc.EnginesAndGPU(r.Context())
	} else {
		list, err = s.opts.Engines.Engines(r.Context())
	}
	if err != nil {
		writeEngineError(w, err)
		return
	}
	resp := map[string]any{"engines": list}
	if gpu != nil {
		resp["gpu"] = gpu // what else is using the GPU: advisory, absent when the daemon did not say
	}
	writeEngineJSON(w, http.StatusOK, resp)
}

// handleEnginesLoad: POST /v1/audio/duplex/engines/load {"tenant": "..."}.
func (s *Server) handleEnginesLoad(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.controlAuth(w, r) {
		return
	}
	if s.opts.Engines == nil {
		writeEngineJSON(w, http.StatusNotImplemented, map[string]any{"error": "this service has no engine pool behind it", "code": "no_engine_control"})
		return
	}
	var body struct {
		Tenant string `json:"tenant"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&body); err != nil || body.Tenant == "" {
		writeEngineJSON(w, http.StatusBadRequest, map[string]any{"error": "the body must be {\"tenant\": \"...\"}", "code": "bad_request"})
		return
	}
	te, err := s.opts.Engines.Load(r.Context(), body.Tenant)
	var refused *duplexremote.LoadRefused
	switch {
	case errors.As(err, &refused):
		writeEngineJSON(w, http.StatusConflict, map[string]any{"code": "duplex_load_blocked", "error": refused.Error(), "engine": te})
	case err != nil:
		writeEngineError(w, err)
	case te.State == "ready":
		writeEngineJSON(w, http.StatusOK, map[string]any{"engine": te})
	default:
		writeEngineJSON(w, http.StatusAccepted, map[string]any{"engine": te})
	}
}
