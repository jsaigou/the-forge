// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jsaigou/the-forge/internal/enginekind"
	"github.com/jsaigou/the-forge/internal/store"
)

// SlotProbe is the result of probing a foundry_slot backend's raw
// llama-server port. It mirrors V4 router_catalog._probe_slot's return shape.
// Never carries an error — any failure is reported as healthy=false so the
// router's skip-on-failure logic takes over (the mode-switch dead-window
// fix).
type SlotProbe struct {
	Healthy   bool
	NCtx      int
	ModelPath string
	// SupportsTools is the live slot's own self-reported tool-calling
	// capability (/props' chat_template_caps.supports_tool_calls, falling
	// back to supports_tools — builds vary which key they emit), captured
	// on the same /props fetch as NCtx/ModelPath at zero extra round-trip
	// cost. Ground-truth for capability-tier substitution's tools gate
	// (capability_substitution.go) — no catalog column claims this today, since it's
	// a build/template property, not a stored fact.
	SupportsTools bool
}

// SlotCatalog answers health/busy/wire-model questions about forge-local
// slots. In V4 this is router_catalog.py (TTL-cached HTTP probing of
// /health + /props + /metrics). In V5 the collector (Phase 2, track A) owns
// all probing per design decision 2 — but internal/router is not permitted
// to import internal/collector (Contract 2 ownership table), so this
// interface is the seam. Phase 9 swaps the default ttlCatalog below for a
// collector-snapshot-backed implementation.
type SlotCatalog interface {
	// Probe returns the cached-or-fresh probe for a slot's raw port.
	Probe(port int, ttl time.Duration) SlotProbe
	// IsBusy reports whether the slot is mid-generation
	// (llamacpp:requests_processing > 0 via /metrics). Only consulted when
	// busy_mode == fail_fast.
	IsBusy(port int, ttl time.Duration) bool
}

// ttlCatalog is the default SlotCatalog: V4-style on-demand HTTP probing with
// a short TTL cache so the /v1/models list and the router's per-request gate
// don't double-probe during a mode-switch dead window.
type ttlCatalog struct {
	client *http.Client
	// specOf names the engine Spec of the slot on a port (which probe to use, which busy series to read). Nil reads every slot as llama.cpp, the
	// default kind, so a catalog built without it behaves exactly as before engine kinds existed.
	specOf  func(port int) enginekind.Spec
	cacheMu sync.Mutex
	health  map[int]slotCacheEntry
	busyMu  sync.Mutex
	busy    map[int]busyCacheEntry
}

type slotCacheEntry struct {
	expires time.Time
	probe   SlotProbe
}

type busyCacheEntry struct {
	expires time.Time
	busy    bool
}

const (
	healthTimeout  = 2 * time.Second // matches engine.py's /health poll timeout
	propsTimeout   = 5 * time.Second // matches engine.py's /props timeout
	metricsTimeout = 3 * time.Second // matches monitor.py's /metrics poll timeout
)

// newTTLCatalog returns a SlotCatalog that probes llama-server directly.
func newTTLCatalog(client *http.Client) *ttlCatalog {
	if client == nil {
		client = &http.Client{}
	}
	return &ttlCatalog{
		client: client,
		health: make(map[int]slotCacheEntry),
		busy:   make(map[int]busyCacheEntry),
	}
}

func (c *ttlCatalog) Probe(port int, ttl time.Duration) SlotProbe {
	now := time.Now()
	c.cacheMu.Lock()
	if e, ok := c.health[port]; ok && e.expires.After(now) {
		c.cacheMu.Unlock()
		return e.probe
	}
	c.cacheMu.Unlock()

	probe := c.probeSlot(port)

	c.cacheMu.Lock()
	c.health[port] = slotCacheEntry{expires: now.Add(ttl), probe: probe}
	c.cacheMu.Unlock()
	return probe
}

func (c *ttlCatalog) IsBusy(port int, ttl time.Duration) bool {
	now := time.Now()
	c.busyMu.Lock()
	if e, ok := c.busy[port]; ok && e.expires.After(now) {
		c.busyMu.Unlock()
		return e.busy
	}
	c.busyMu.Unlock()

	busy := c.probeBusy(port)

	c.busyMu.Lock()
	c.busy[port] = busyCacheEntry{expires: now.Add(ttl), busy: busy}
	c.busyMu.Unlock()
	return busy
}

// probeSlot queries /health then /props on a forge-local llama.cpp slot.
// Never returns an error — any failure (connection refused during a mode
// switch, timeout, malformed body) is reported as unhealthy so the router's
// skip-on-failure logic takes over.
func (c *ttlCatalog) probeSlot(port int) SlotProbe {
	if !c.slotHealthy(port) {
		return SlotProbe{}
	}
	if spec := c.spec(port); spec.ContextFromModels && !spec.ContextFromProps {
		// This kind does not serve /props (Radiance): the OpenAI /v1/models entry carries the id, max_model_len and capabilities.
		nCtx, id, supportsTools := c.slotModels(port)
		return SlotProbe{Healthy: true, NCtx: nCtx, ModelPath: id, SupportsTools: supportsTools}
	}
	nCtx, modelPath, supportsTools := c.slotProps(port)
	return SlotProbe{Healthy: true, NCtx: nCtx, ModelPath: modelPath, SupportsTools: supportsTools}
}

// slotHealthy returns true if /health responds with {"status": "ok"} (or
// empty body — vLLM returns {} on a 200). Any failure is false.
func (c *ttlCatalog) slotHealthy(port int) bool {
	raw, err := c.getRaw(port, "/health", healthTimeout)
	if err != nil {
		return false
	}
	var status struct {
		Status string `json:"status"`
	}
	_ = json.Unmarshal(raw, &status)
	// Empty/missing status = ok (vLLM); explicit non-ok = unhealthy.
	return status.Status == "" || status.Status == "ok"
}

// spec is the engine Spec of the slot on port; llama.cpp when no lookup is wired.
func (c *ttlCatalog) spec(port int) enginekind.Spec {
	if c.specOf != nil {
		return c.specOf(port)
	}
	spec, _ := enginekind.Lookup("")
	return spec
}

// slotModels reads the first /v1/models entry: max_model_len, id (the name the engine answers to) and capabilities.tools. Best-effort like
// slotProps: /health already confirmed the slot is up, a failure leaves everything zero/empty/false.
func (c *ttlCatalog) slotModels(port int) (nCtx int, id string, supportsTools bool) {
	raw, err := c.getRaw(port, "/v1/models", propsTimeout)
	if err != nil {
		return 0, "", false
	}
	var top struct {
		Data []struct {
			ID           string                     `json:"id"`
			MaxModelLen  int                        `json:"max_model_len"`
			Capabilities map[string]json.RawMessage `json:"capabilities"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &top) != nil || len(top.Data) == 0 {
		return 0, "", false
	}
	d := top.Data[0]
	_ = json.Unmarshal(d.Capabilities["tools"], &supportsTools) // absent or non-boolean stays false
	return d.MaxModelLen, d.ID, supportsTools
}

// slotProps reads /props for n_ctx + model_path + chat_template_caps.
// Best-effort: /health already confirmed the slot is up; /props failure
// leaves everything zero/empty/false.
func (c *ttlCatalog) slotProps(port int) (nCtx int, modelPath string, supportsTools bool) {
	raw, err := c.getRaw(port, "/props", propsTimeout)
	if err != nil {
		return 0, "", false
	}
	var top struct {
		NCtx       int    `json:"n_ctx"`
		ModelPath  string `json:"model_path"`
		DefaultGen struct {
			NCtx int `json:"n_ctx"`
		} `json:"default_generation_settings"`
		ChatTemplateCaps struct {
			SupportsToolCalls bool `json:"supports_tool_calls"`
			SupportsTools     bool `json:"supports_tools"`
		} `json:"chat_template_caps"`
	}
	_ = json.Unmarshal(raw, &top)
	if top.NCtx == 0 {
		nCtx = top.DefaultGen.NCtx
	} else {
		nCtx = top.NCtx
	}
	supportsTools = top.ChatTemplateCaps.SupportsToolCalls || top.ChatTemplateCaps.SupportsTools
	return nCtx, top.ModelPath, supportsTools
}

// probeBusy returns true if the slot's engine is currently processing a request.
// The series comes from the kind's Spec (llamacpp:requests_processing, or
// vllm:num_requests_running for Radiance). Any failure is reported as "not busy" (fail toward the
// existing wait-mode behavior) — a probe failure here is a /health problem,
// already handled separately.
func (c *ttlCatalog) probeBusy(port int) bool {
	raw, err := c.getRaw(port, "/metrics", metricsTimeout)
	if err != nil {
		return false
	}
	series := c.spec(port).BusySeries
	if series == "" {
		series = enginekind.SeriesLlamaCppBusy
	}
	return parsePromScalar(string(raw), series) > 0
}

func (c *ttlCatalog) getRaw(port int, path string, timeout time.Duration) ([]byte, error) {
	// Use a shallow copy so we don't mutate the shared client's Timeout.
	cl := *c.client
	cl.Timeout = timeout
	resp, err := cl.Get("http://127.0.0.1:" + strconv.Itoa(port) + path)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errStatus(resp.StatusCode)
	}
	return io.ReadAll(resp.Body)
}

// errStatus wraps a non-200 status code from a probe.
type errStatus int

func (e errStatus) Error() string { return "router: probe HTTP " + strconv.Itoa(int(e)) }

// parsePromScalar returns the first scalar value for a metric name in
// Prometheus text output. Identical to monitor.py's _parse_prom_scalar and
// router_catalog._parse_prom_scalar — duplicated rather than imported since
// the monitor pulls in dashboard-only state.
func parsePromScalar(text, name string) float64 {
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, name+" ") || strings.HasPrefix(line, name+"{") {
			fields := strings.Fields(line)
			if len(fields) == 0 {
				continue
			}
			if v, err := strconv.ParseFloat(fields[len(fields)-1], 64); err == nil {
				return v
			}
		}
	}
	return 0
}

// ModelsResponse is the OpenAI-shaped /v1/models payload.
type ModelsResponse struct {
	Object string       `json:"object"`
	Data   []ModelEntry `json:"data"`
}

// ModelArchitecture is an OpenRouter/llama-swap-style inline modality block
// (2026-09-13), shaped specifically for the OpenCode discovery plugin's
// "llama-swap" modelInfoFormat, which reads architecture.input_modalities /
// architecture.output_modalities off this same /v1/models response with no
// second request.
//
// VOCABULARY TRAP: that reader only recognizes
// text|image|audio|video|pdf and silently drops anything else — the
// catalog's own vocabulary is text|vision|audio|video, so "vision" MUST be
// mapped to "image" here (see openCodeModalities) or vision support
// disappears from OpenCode with no error anywhere.
type ModelArchitecture struct {
	InputModalities  []string `json:"input_modalities,omitempty"`
	OutputModalities []string `json:"output_modalities,omitempty"`
}

// ModelEntry is one entry in the /v1/models list.
type ModelEntry struct {
	ID            string `json:"id"`
	Object        string `json:"object"`
	Created       int64  `json:"created"`
	OwnedBy       string `json:"owned_by"`
	ContextLength int    `json:"context_length,omitempty"`

	// Name is the catalog Model's display name, emitted ONLY when it is
	// unambiguous across the whole listing — two Configs of one Model
	// (e.g. gemma4-26b-a4b / gemma4-26b-a4b-nothink) would otherwise render
	// as two identically-named entries in a consumer's model picker. Empty
	// means the consumer falls back to formatting the id itself. See
	// assignUniqueDisplayNames.
	Name string `json:"name,omitempty"`

	// Architecture carries input/output modalities for this entry. nil
	// (omitted from the JSON) means "unknown", NOT "text only" — a catalog
	// read failure must never make a0 actively claim a vision-capable
	// model can't see. See modalitySnapshot.
	Architecture *ModelArchitecture `json:"architecture,omitempty"`
}

// modalitySnapshot holds the extra catalog reads /v1/models needs to answer
// "what input can this entry actually accept" — separate from the
// offerings/configs reads BuildModelsResponse already does, since neither
// of those rows carries a Model directly (an Offering has ModelID; a
// Config has VariantID, one hop further from Model via Variant). ok is
// false if ANY read failed — callers then omit `architecture` entirely
// (a read failure must never be read as "text only", see ModelEntry.Architecture).
type modalitySnapshot struct {
	ok           bool
	modelByID    map[int64]store.Model
	modelIDByVar map[int64]int64    // Variant.ID -> Variant.ModelID
	lk           store.ConfigLookup // the same rows as an in-memory lookup, for store.ResolveConfig
}

// loadModalitySnapshot reads ListModels + ListVariants + ListArtifacts +
// ListEngines — four small full-table reads (tens of rows each, live) inside
// BuildModelsResponse's existing 2s context budget. /v1/models is a listing
// endpoint, not the chat hot path. The engine rows make Radiance configs
// inherit their model's modalities without an mmproj (enginekind.Spec.
// RequiresMMProj).
func loadModalitySnapshot(ctx context.Context, storeCat store.Catalog) modalitySnapshot {
	models, err := storeCat.ListModels(ctx)
	if err != nil {
		log.Printf("router: /v1/models: list models: %v (architecture omitted)", err)
		return modalitySnapshot{}
	}
	variants, err := storeCat.ListVariants(ctx)
	if err != nil {
		log.Printf("router: /v1/models: list variants: %v (architecture omitted)", err)
		return modalitySnapshot{}
	}
	artifacts, err := storeCat.ListArtifacts(ctx)
	if err != nil {
		log.Printf("router: /v1/models: list artifacts: %v (architecture omitted)", err)
		return modalitySnapshot{}
	}
	engines, err := storeCat.ListEngines(ctx)
	if err != nil {
		// Best effort: without engine rows store.ResolveConfig keeps the llama.cpp projector rule (the safe,
		// pre-RequiresMMProj answer); voiding the snapshot would hide every entry's architecture for a read that
		// only relaxes that rule.
		log.Printf("router: /v1/models: list engines: %v (llama.cpp projector rule)", err)
		engines = nil
	}

	s := modalitySnapshot{
		ok:           true,
		modelByID:    make(map[int64]store.Model, len(models)),
		modelIDByVar: make(map[int64]int64, len(variants)),
		lk:           store.SnapshotLookupWithEngines(variants, models, artifacts, engines),
	}
	for _, m := range models {
		s.modelByID[m.ID] = m
	}
	for _, v := range variants {
		s.modelIDByVar[v.ID] = v.ModelID
	}
	return s
}

// offeringModalities returns the model-level architectural modalities for a
// remote offering. store.Offering has no modality column of its own —
// remote-provider vision can only come from the joined Model via o.ModelID;
// there is no mmproj narrowing for a remote provider (that's a local-config
// concept). nil when the snapshot is unusable or the model is unknown.
func (s modalitySnapshot) offeringModalities(o store.Offering) []string {
	if !s.ok {
		return nil
	}
	mdl, ok := s.modelByID[o.ModelID]
	if !ok {
		return nil
	}
	return append([]string{"text"}, nonTextModalities(mdl.Modalities)...)
}

// configModalities returns what this specific Config can actually deliver,
// via store.ResolveModalities — the same precedence the PWA's ConfigCard
// shows (registry.resolveModalities), so a0 and the dashboard can never
// disagree. nil when the snapshot is unusable or the config's model can't
// be resolved.
func (s modalitySnapshot) configModalities(c store.Config) []string {
	res, ok := s.resolve(c)
	if !ok {
		return nil
	}
	return res.Input.Enabled
}

// configOutputs returns what this specific Config can actually produce, via store.ResolveOutputModalities (the same rule
// the dashboard uses). nil when the snapshot is unusable or the config's model can't be resolved ("unknown").
func (s modalitySnapshot) configOutputs(c store.Config) []string {
	res, ok := s.resolve(c)
	if !ok {
		return nil
	}
	return res.Output.Enabled
}

// resolve is store.ResolveConfig over the snapshot's rows. ok is false when the snapshot is unusable or the Config's model can't be resolved
// ("unknown": the entry then omits its architecture rather than claim text-only).
func (s modalitySnapshot) resolve(c store.Config) (store.ResolvedConfig, bool) {
	if !s.ok {
		return store.ResolvedConfig{}, false
	}
	res, err := store.ResolveConfig(context.Background(), s.lk, c)
	if err != nil {
		log.Printf("router: /v1/models: %v (architecture omitted)", err)
		return store.ResolvedConfig{}, false
	}
	return res, true
}

// keepForOutput decides whether an entry with these resolved outputs belongs in a listing filtered by output. outs == nil
// means unknown. See BuildModelsResponseFor.
func keepForOutput(outs []string, output string) bool {
	if output == "" || output == store.OutputText {
		return outs == nil || hasOutput(outs, store.OutputText)
	}
	return outs != nil && hasOutput(outs, output)
}

// nonTextModalities drops "text" out of a modality list (offeringModalities
// re-adds it explicitly first, mirroring store.ResolveModalities' own
// convention of always leading with "text").
func nonTextModalities(mods []string) []string {
	out := make([]string, 0, len(mods))
	for _, m := range mods {
		if m != "text" {
			out = append(out, m)
		}
	}
	return out
}

// openCodeModalities maps the catalog's own vocabulary (text|vision|audio|video)
// to the input-modality names the OpenCode discovery plugin's "llama-swap"
// enricher actually recognizes (text|image|audio|video|pdf — verified
// against the plugin's real source, not just its docs). "vision" becomes
// "image"; anything unrecognized is dropped rather than passed through, so
// a future catalog modality can't silently leak an unrecognized token onto
// the wire. nil in -> nil out.
func openCodeModalities(storeMods []string) []string {
	if storeMods == nil {
		return nil
	}
	out := make([]string, 0, len(storeMods))
	for _, m := range storeMods {
		switch m {
		case "text", "audio", "video":
			out = append(out, m)
		case "vision":
			out = append(out, "image")
		}
	}
	return out
}

// architectureFor wraps openCodeModalities into the wire type. Output
// modalities are always ["text"] — nothing a0 routes emits image or audio
// on the chat-completions path. nil in -> nil out (propagates "unknown").
func architectureFor(storeMods []string) *ModelArchitecture {
	return architectureWithOutputs(storeMods, nil)
}

// architectureWithOutputs is architectureFor with the entry's resolved output modalities (store vocabulary text|audio|
// decisions, the same words llama-server uses). nil outputs means "text", the only thing a0 ever advertised before decision
// and speech models existed, so an entry that produces text is byte-identical to the old listing. Unknown words are dropped
// rather than leaked onto the wire, same rule as openCodeModalities.
func architectureWithOutputs(storeMods, outs []string) *ModelArchitecture {
	input := openCodeModalities(storeMods)
	if input == nil {
		return nil
	}
	out := make([]string, 0, len(outs))
	for _, o := range outs {
		switch o {
		case store.OutputText, store.OutputAudio, store.OutputDecisions:
			out = append(out, o)
		}
	}
	if len(out) == 0 {
		out = []string{store.OutputText}
	}
	return &ModelArchitecture{InputModalities: input, OutputModalities: out}
}

// assignUniqueDisplayNames sets Name on each entry whose candidate name is
// both non-empty and unique across the whole listing, and leaves entries
// whose candidate collides (or is empty/unknown) at their zero value so the
// consumer falls back to formatting the id itself (D4 — see
// ModelEntry.Name). candidates is index-parallel to data.
func assignUniqueDisplayNames(data []ModelEntry, candidates []string) {
	counts := make(map[string]int, len(candidates))
	for _, name := range candidates {
		if name != "" {
			counts[name]++
		}
	}
	for i, name := range candidates {
		if name != "" && counts[name] == 1 {
			data[i].Name = name
		}
	}
}

// BuildModelsResponse builds an OpenAI-shaped /v1/models payload — one entry
// per model/Config, regardless of current load/health state (F1 fix: a
// consumer must be able to *see* a configured-but-unloaded model in order to
// request it and trigger the on-demand load path — see ensureBackendLoaded
// in routing.go). Entirely store-backed (TOML decommission Phase 3,
// docs/v5-toml-decommission.md §6): the file-route listing (RouterConfig.Routes
// + a live slot probe for each one) was deleted once `routing_routes` became
// the one source of local/remote model identity — there's no second source
// left to dedup against. storeCat nil (store unwired) yields an empty list.
//
// Multi-provider dedup (2026-08-06): offerings of the same catalog Model are
// ONE entry — the same model on two providers must not show up twice (the
// glm-5.2-on-aiand-and-qwen case). The entry is the group's PRIMARY: the
// enabled offering of an enabled provider with the lowest priority value,
// mirroring offeringChain exactly, so what's listed and what gets served
// never disagree (the primary's wire_model is the listed ID; the other
// providers' wire names still route as aliases converging on the same
// primary). providers nil (provider store unwired) skips the enablement
// filter — pre-0032 behavior for skeleton mode.
//
// Modalities (2026-09-13): each entry's Architecture is single-sourced from
// store.ResolveModalities (the same rule the PWA's cards use), never
// computed twice. A read failure anywhere in loadModalitySnapshot means
// every entry ships with Architecture == nil ("unknown") rather than a0
// actively asserting a vision-capable model is text-only — see
// modalitySnapshot and ModelEntry.Architecture.
func BuildModelsResponse(ctx context.Context, storeCat store.Catalog, providers []store.ProviderRow) ModelsResponse {
	return BuildModelsResponseFor(ctx, storeCat, providers, "")
}

// BuildModelsResponseFor is BuildModelsResponse with the ?output= filter (docs/lfm3-capability-plan.md, D17):
//
//   - "" or "text" (the default every existing consumer gets): everything that produces text. A config that produces
//     decisions and no text (a d1 model) is HIDDEN, so LibreChat's and OpenCode's pickers never offer a model that cannot chat.
//   - "decisions" / "audio": only entries that produce that output (entries whose outputs are unknown are left out).
//
// Every returned entry still carries its real architecture.output_modalities. When the catalog cannot say what an entry
// produces (a snapshot read failure), the default listing keeps it, same fail-open stance as the input gates.
func BuildModelsResponseFor(ctx context.Context, storeCat store.Catalog, providers []store.ProviderRow, output string) ModelsResponse {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	data := make([]ModelEntry, 0)
	var nameCandidates []string
	seen := map[string]bool{}

	var modSnap modalitySnapshot
	if storeCat != nil {
		modSnap = loadModalitySnapshot(ctx, storeCat)
	}

	// Store-backed Offerings (MODEL CATALOG Phase 2). Selection (which
	// offering is each model group's primary) is shared with offeringChain
	// and the routing-preview endpoint — see select.go — so what's listed
	// here and what actually gets served can never disagree.
	if storeCat != nil {
		offerings, err := storeCat.ListOfferings(ctx)
		if err == nil {
			enabledByID := map[int64]bool{}
			if providers == nil {
				// Skeleton/test mode: no provider store wired — pre-0032
				// behavior was to skip the enablement filter entirely.
				// SelectOfferingChain has no permissive default (it fails
				// closed, correctly, for live routing), so this caller
				// builds its own "everyone enabled" map instead.
				for _, o := range offerings {
					enabledByID[o.ProviderID] = true
				}
			} else {
				for _, p := range providers {
					if p.Enabled {
						enabledByID[p.ID] = true
					}
				}
			}

			groups := GroupOfferingsByModel(offerings)
			// Model listing order: first-encountered model id in
			// ListOfferings' own row order (lowest-priority-offering-first
			// globally) — preserves the pre-extraction listing order.
			var groupOrder []int64
			seenGroup := map[int64]bool{}
			for _, o := range offerings {
				if !seenGroup[o.ModelID] {
					seenGroup[o.ModelID] = true
					groupOrder = append(groupOrder, o.ModelID)
				}
			}

			now := time.Now().Unix()
			for _, modelID := range groupOrder {
				primary := SelectOfferingChain(groups[modelID], enabledByID, false)
				if len(primary) == 0 {
					continue
				}
				o := primary[0]
				if seen[o.WireModel] {
					continue
				}
				entry := ModelEntry{
					ID:      o.WireModel,
					Object:  "model",
					Created: now,
					OwnedBy: o.ProviderName,
				}
				if o.ContextLength > 0 {
					entry.ContextLength = o.ContextLength
				}
				if !keepForOutput([]string{store.OutputText}, output) {
					continue
				}
				entry.Architecture = architectureFor(modSnap.offeringModalities(o))
				data = append(data, entry)
				nameCandidates = append(nameCandidates, modSnap.modelByID[o.ModelID].Name)
				seen[o.WireModel] = true
			}
		}
	}

	// Store-backed local Configs (a0 local-config visibility fix). Every
	// visible catalog Config is listed by name regardless of load state —
	// the F1 on-demand-load intent applies here too: a consumer must be
	// able to see a configured-but-unloaded local model to request it and
	// trigger the on-demand load path (see catalogChain in routing.go).
	// ContextLength comes straight from the Config (not a slot probe) since
	// the config may not be loaded anywhere right now.
	if storeCat != nil {
		configs, err := storeCat.ListConfigs(ctx)
		if err == nil {
			now := time.Now().Unix()
			for _, c := range configs {
				if c.Visibility == "hidden" {
					continue
				}
				if seen[c.Name] {
					continue
				}
				entry := ModelEntry{
					ID:      c.Name,
					Object:  "model",
					Created: now,
					OwnedBy: "forge-local",
				}
				if c.NCtx > 0 {
					entry.ContextLength = c.NCtx
				}
				outs := modSnap.configOutputs(c)
				if !keepForOutput(outs, output) {
					continue
				}
				entry.Architecture = architectureWithOutputs(modSnap.configModalities(c), outs)
				data = append(data, entry)
				modelID := modSnap.modelIDByVar[c.VariantID]
				nameCandidates = append(nameCandidates, modSnap.modelByID[modelID].Name)
				seen[c.Name] = true
			}
		}
	}

	// Store-backed model aliases (T3, per-request thinking control,
	// 2026-09-14): a wire-visible name that resolves to a real Config plus
	// forced request defaults (catalogChain in routing.go). Listed under
	// its own name — separately from that Config's own entry above — so an
	// existing consumer that can only be pointed at one fixed model string
	// (e.g. podcast_creator, which cannot send custom chat_template_kwargs
	// per request) keeps working unchanged after its dedicated duplicate
	// Config is retired in favor of an alias. ContextLength/Architecture
	// mirror the target Config's own, since that's what actually serves
	// the request.
	if storeCat != nil {
		aliases, err := storeCat.ListModelAliases(ctx)
		if err == nil {
			now := time.Now().Unix()
			for _, a := range aliases {
				if a.Visibility == "hidden" {
					continue
				}
				if seen[a.Name] {
					continue
				}
				target, terr := storeCat.GetConfig(ctx, a.ConfigID)
				if terr != nil || target.Visibility == "hidden" {
					continue
				}
				entry := ModelEntry{
					ID:      a.Name,
					Object:  "model",
					Created: now,
					OwnedBy: "forge-local",
				}
				if target.NCtx > 0 {
					entry.ContextLength = target.NCtx
				}
				outs := modSnap.configOutputs(target)
				if !keepForOutput(outs, output) {
					continue
				}
				entry.Architecture = architectureWithOutputs(modSnap.configModalities(target), outs)
				data = append(data, entry)
				modelID := modSnap.modelIDByVar[target.VariantID]
				nameCandidates = append(nameCandidates, modSnap.modelByID[modelID].Name)
				seen[a.Name] = true
			}
		}
	}

	// Virtual models (2026-09-15): a wire-visible name that resolves to a
	// real Config dynamically per-request (virtual_models.go), not a fixed
	// one — so unlike a ModelAlias above, there is no single target Config
	// to read ContextLength/Architecture from here. Listed with best-effort
	// metadata from a capability_tier virtual model's own rank-1 member
	// (a real, stable fact about that tier); a throughput virtual model's
	// target can be any profiled config, so it's listed with no context
	// length claim rather than guessing one that may not hold for whichever
	// config actually serves a given request.
	if storeCat != nil {
		vms, err := storeCat.ListVirtualModels(ctx)
		if err == nil {
			now := time.Now().Unix()
			for _, vm := range vms {
				if vm.Visibility == "hidden" || seen[vm.Name] {
					continue
				}
				entry := ModelEntry{ID: vm.Name, Object: "model", Created: now, OwnedBy: "forge-local"}
				var vmOuts []string // unknown unless a tier member tells us
				if vm.Kind == "capability_tier" && vm.CapabilityTierID != 0 {
					if members, merr := storeCat.ListConfigsForCapabilityTier(ctx, vm.CapabilityTierID); merr == nil && len(members) > 0 {
						top := members[0]
						for _, m := range members[1:] {
							if m.CapabilityRank < top.CapabilityRank {
								top = m
							}
						}
						if top.NCtx > 0 {
							entry.ContextLength = top.NCtx
						}
						vmOuts = modSnap.configOutputs(top)
						entry.Architecture = architectureWithOutputs(modSnap.configModalities(top), vmOuts)
					}
				}
				// A virtual model always resolves to a chat model (route_opts / systemone.go), so it never belongs in a
				// decisions or audio listing even when its outputs are unknown.
				if !keepForOutput(vmOuts, output) || (output != "" && output != store.OutputText) {
					continue
				}
				data = append(data, entry)
				seen[vm.Name] = true
			}
		}
	}

	assignUniqueDisplayNames(data, nameCandidates)
	return ModelsResponse{Object: "list", Data: data}
}

// probePort is the port that reflects a foundry_slot backend's actual slot
// liveness — the raw llama-server port.
func probePort(b *Backend) int {
	if b == nil {
		return 0
	}
	switch b.Kind {
	case "foundry_slot":
		return b.Port
	default:
		return 0 // remote — no probe
	}
}
