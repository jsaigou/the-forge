package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"
	"unicode/utf8"
)

// The engine behind a model: is it loaded, and can the user load it? (docs/smith-radiance-coverage-plan.md part B.) The page asks before it starts a
// conversation, so a cold start of about a minute and roughly 13 GB of memory is a choice the user makes, not a surprise. talk-studio only relays:
// forge-duplex knows which pool engine is behind each tenant and holds the only credentials for the Forge daemon, so nothing here decides anything.
//
// POST /api/session is unchanged. A tab that skips this gate (an old page, another client) still gets the silent load it always got.

// engineInfo is what the page needs about one engine. It mirrors forge-duplex's engine object.
type engineInfo struct {
	Tenant      string          `json:"tenant"`
	Name        string          `json:"name"`
	State       string          `json:"state"` // off | loading | ready | failed | unavailable
	MemoryBytes int64           `json:"memory_bytes"`
	CanLoad     bool            `json:"can_load"`
	ReasonCode  string          `json:"reason_code,omitempty"`
	Reason      string          `json:"reason,omitempty"`
	Blockers    json.RawMessage `json:"blockers,omitempty"`
	RetryAfterS int             `json:"retry_after_s,omitempty"`
	Leases      int             `json:"leases"`
	Error       string          `json:"error,omitempty"`
}

// duplexCall sends one control request to forge-duplex with the long-lived token, which never leaves this server.
func (s *Server) duplexCall(ctx context.Context, method, path string, body any) (int, []byte, error) {
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		rd = bytes.NewReader(raw)
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, s.o.DuplexURL+path, rd)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if s.o.DuplexToken != "" {
		req.Header.Set("Authorization", "Bearer "+s.o.DuplexToken)
	}
	resp, err := s.o.Client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		// A connection that drops after the status line is a transport failure, not an unusable answer: the caller reports it as unreachable.
		return 0, nil, err
	}
	return resp.StatusCode, data, nil
}

// gpuSource is one thing using the GPU beside the engine; gpuInfo is the daemon's advisory block relayed through forge-duplex. The page warns only on level
// "generating": Haru alone keeps real time, but a model generating on the same GPU makes it stutter (a dense 8B put 89% of its frames over budget). An idle
// loaded model was not measured, so level "loaded" is shown as nothing. The block is optional: an older daemon or forge-duplex sends none.
type gpuSource struct {
	Kind       string `json:"kind"` // llm | comfyui
	Name       string `json:"name"`
	Slot       string `json:"slot,omitempty"`
	Generating bool   `json:"generating"`
}

type gpuInfo struct {
	Busy    bool        `json:"busy"`
	Level   string      `json:"level"` // idle | loaded | generating
	Sources []gpuSource `json:"sources"`
}

// maxGPUSources bounds what is relayed to the page; the host has four inference slots and one ComfyUI.
const maxGPUSources = 8

// cleanGPU keeps only what the page can use: a known level and a bounded source list with bounded names. An unknown level is dropped as no block, so a
// future daemon's new word can never turn into a warning.
func cleanGPU(g *gpuInfo) *gpuInfo {
	if g == nil || (g.Level != "idle" && g.Level != "loaded" && g.Level != "generating") {
		return nil
	}
	out := &gpuInfo{Busy: g.Level == "generating", Level: g.Level, Sources: []gpuSource{}}
	for _, s := range g.Sources {
		if len(out.Sources) == maxGPUSources {
			break
		}
		if s.Kind != "llm" && s.Kind != "comfyui" {
			continue
		}
		s.Name = truncUTF8(s.Name, 96)
		s.Slot = truncUTF8(s.Slot, 32)
		out.Sources = append(out.Sources, s)
	}
	return out
}

// truncUTF8 cuts s to at most max bytes without splitting a multi-byte character (a Japanese model alias would otherwise end in a replacement glyph).
func truncUTF8(s string, max int) string {
	if len(s) <= max {
		return s
	}
	i := max
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return s[:i]
}

// engineAndGPU finds the engine behind a model's tenant in forge-duplex's list, plus the optional GPU block (nil when the service sent none or sent one this
// server does not understand). known is false when the service has no engine pool behind it (a development mode answers 501) or no engine for the tenant:
// the page then skips the gate and starts as before. An error means the check itself failed; the page must not read that as "not loaded" or as "loaded",
// and asks the user before starting, because a start may load the model.
func (s *Server) engineAndGPU(ctx context.Context, tenant string) (info engineInfo, gpu *gpuInfo, known bool, err error) {
	status, data, err := s.duplexCall(ctx, http.MethodGet, "/v1/audio/duplex/engines", nil)
	if err != nil {
		return engineInfo{}, nil, false, err
	}
	switch status {
	case http.StatusOK:
	case http.StatusNotImplemented, http.StatusNotFound:
		return engineInfo{}, nil, false, nil
	default:
		return engineInfo{}, nil, false, refusalFromBody(status, data)
	}
	var out struct {
		Engines []engineInfo `json:"engines"`
		GPU     *gpuInfo     `json:"gpu"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return engineInfo{}, nil, false, errDuplexBadAnswer
	}
	for _, e := range out.Engines {
		if e.Tenant == tenant {
			return e, cleanGPU(out.GPU), true, nil
		}
	}
	return engineInfo{}, nil, false, nil
}

type duplexError string

func (e duplexError) Error() string { return string(e) }

// duplexRefusal is a non-success answer from forge-duplex with its own {error, code} envelope (for example 502 daemon_unreachable when the Forge daemon is
// down). The page gets that cause, not a generic "refused". The upstream status is not kept: every refusal reaches the page as a 502 (bad gateway), and
// the code and message carry the cause.
type duplexRefusal struct {
	code string
	msg  string
}

func (e *duplexRefusal) Error() string { return e.msg }

// refusalFromBody reads forge-duplex's {error, code} envelope the way the load path does, falling back to the status text when the body is not one.
func refusalFromBody(status int, data []byte) error {
	var env struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	_ = json.Unmarshal(data, &env) // a body that is not JSON is simply no envelope
	r := &duplexRefusal{code: env.Code, msg: env.Error}
	if r.code == "" {
		r.code = "duplex_refused"
	}
	if r.msg == "" {
		r.msg = errDuplexRefused(status).Error()
	}
	return r
}

const errDuplexBadAnswer = duplexError("the duplex service answered the engine list with an unusable body")

func errDuplexRefused(status int) error {
	return duplexError("the duplex service refused the engine request (HTTP " + http.StatusText(status) + ")")
}

// handleEngine: GET /api/engine?model=<id>.
func (s *Server) handleEngine(w http.ResponseWriter, r *http.Request) {
	m, err := s.o.Store.Model(r.URL.Query().Get("model"))
	if err != nil {
		writeErr(w, 404, "unknown_model", "no such model is registered")
		return
	}
	if s.o.DuplexURL == "" {
		writeErr(w, 503, "duplex_not_configured", "no duplex service is configured (TALK_STUDIO_DUPLEX_URL)")
		return
	}
	info, gpu, known, err := s.engineAndGPU(r.Context(), m.Tenant)
	if err != nil {
		writeEngineErr(w, err)
		return
	}
	if !known {
		writeJSON(w, 200, map[string]any{"known": false, "model": m.ID, "tenant": m.Tenant})
		return
	}
	resp := map[string]any{"known": true, "model": m.ID, "tenant": m.Tenant, "engine": info}
	if gpu != nil {
		resp["gpu"] = gpu
	}
	writeJSON(w, 200, resp)
}

// handleEngineLoad: POST /api/engine/load {"model": "<id>"}. It starts the load without opening a session and returns at once; the page polls GET.
func (s *Server) handleEngineLoad(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Model string `json:"model"`
	}
	if err := decode(r, &req, 4<<10); err != nil {
		writeErr(w, 400, "bad_request", err.Error())
		return
	}
	m, err := s.o.Store.Model(req.Model)
	if err != nil {
		writeErr(w, 404, "unknown_model", "no such model is registered")
		return
	}
	if s.o.DuplexURL == "" {
		writeErr(w, 503, "duplex_not_configured", "no duplex service is configured (TALK_STUDIO_DUPLEX_URL)")
		return
	}
	status, data, err := s.duplexCall(r.Context(), http.MethodPost, "/v1/audio/duplex/engines/load", map[string]string{"tenant": m.Tenant})
	if err != nil {
		writeEngineErr(w, err)
		return
	}
	var out struct {
		Code   string     `json:"code"`
		Error  string     `json:"error"`
		Engine engineInfo `json:"engine"`
	}
	if err := json.Unmarshal(data, &out); err != nil && (status == 200 || status == 202 || status == 409) {
		writeEngineErr(w, errDuplexBadAnswer)
		return
	}
	switch status {
	case http.StatusOK, http.StatusAccepted:
		writeJSON(w, status, map[string]any{"known": true, "model": m.ID, "tenant": m.Tenant, "engine": out.Engine})
	case http.StatusConflict:
		// The pool would not make room. The page shows why and who blocks, and offers no Load button.
		writeJSON(w, http.StatusConflict, map[string]any{"code": "duplex_load_blocked", "error": out.Error, "known": true, "model": m.ID, "tenant": m.Tenant, "engine": out.Engine})
	case http.StatusNotImplemented:
		writeErr(w, http.StatusNotImplemented, "no_engine_control", "this duplex service cannot load engines on request")
	default:
		code, msg := out.Code, out.Error
		if code == "" {
			code = "duplex_refused"
		}
		if msg == "" {
			msg = errDuplexRefused(status).Error()
		}
		writeErr(w, http.StatusBadGateway, code, msg)
	}
}

func writeEngineErr(w http.ResponseWriter, err error) {
	var dr *duplexRefusal
	if errors.As(err, &dr) {
		writeErr(w, 502, dr.code, dr.msg)
		return
	}
	var de duplexError
	if errors.As(err, &de) {
		writeErr(w, 502, "duplex_refused", de.Error())
		return
	}
	writeErr(w, 502, "duplex_unreachable", "the duplex service is not reachable")
}
