package duplexremote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// Engine state and a lease-free load (docs/smith-radiance-coverage-plan.md part B). A consumer such as talk-studio asks the user before it loads a
// speech-to-speech engine, so it needs to read the engine's state and to start its load without opening a session. Both go through the Forge daemon's
// duplex-scoped endpoints (GET /api/v1/duplex/engines, POST /api/v1/duplex/load); nothing here decides anything the pool does not.

// EngineBlocker is one occupant that stands in the way of a load.
type EngineBlocker struct {
	Slot     string `json:"slot"`
	Occupant string `json:"occupant"`
	Why      string `json:"why"` // always_on | leased | busy | recently_used | starting
}

// EngineState is one pool engine as the daemon reports it.
type EngineState struct {
	Name        string          `json:"name"`
	Slot        string          `json:"slot,omitempty"`
	State       string          `json:"state"` // off | loading | ready | failed
	MemoryBytes int64           `json:"memory_bytes"`
	CanLoad     bool            `json:"can_load"`
	ReasonCode  string          `json:"reason_code,omitempty"`
	Reason      string          `json:"reason,omitempty"`
	Blockers    []EngineBlocker `json:"blockers"`
	RetryAfterS int             `json:"retry_after_s,omitempty"`
	Leases      int             `json:"leases"`
	Error       string          `json:"error,omitempty"`
}

// GPUSource is one thing the daemon sees using the GPU beside the duplex engines.
type GPUSource struct {
	Kind       string `json:"kind"` // llm | comfyui
	Name       string `json:"name"`
	Slot       string `json:"slot,omitempty"`
	Generating bool   `json:"generating"`
}

// GPUState is what else is using the GPU, as the daemon reports it next to the engine list. A duplex engine keeps real time only while nothing heavy
// runs beside it, so a consumer can warn the user. Level is "idle", "loaded" (a model is loaded but quiet: its effect is untested, so say nothing) or
// "generating". The block is absent when the daemon has no collector snapshot, and an older daemon never sends it: both read as "not known".
type GPUState struct {
	Busy    bool        `json:"busy"`
	Level   string      `json:"level"`
	Sources []GPUSource `json:"sources"`
}

// EngineReport is the engine list together with the GPU block (nil when the daemon did not send one).
type EngineReport struct {
	Engines []EngineState
	GPU     *GPUState
}

// EngineReporter is implemented by an admin that can also report the GPU block. Kept apart from EngineAdmin so a fake that only lists engines stays valid.
type EngineReporter interface {
	Report(ctx context.Context) (EngineReport, error)
}

// EngineAdmin reads engine state and starts a load. DaemonLocator implements it; the Locator interface is unchanged so a locator that only locates
// (a test fake) stays valid.
type EngineAdmin interface {
	// Status lists the daemon's duplex engines.
	Status(ctx context.Context) ([]EngineState, error)
	// Load starts loading the named engine without a lease and returns at once. When the pool cannot place it, the error is a *LoadRefused.
	Load(ctx context.Context, engine string) (EngineState, error)
}

// LoadRefused means the daemon would not start the load; State carries why (and who blocks).
type LoadRefused struct{ State EngineState }

func (e *LoadRefused) Error() string {
	if e.State.Reason != "" {
		return "the engine cannot be loaded now: " + e.State.Reason
	}
	return "the engine cannot be loaded now"
}

// AdminError is any other refusal by the daemon: its HTTP status and stable code (never the key).
type AdminError struct {
	Status  int
	Code    string
	Message string
}

func (e *AdminError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("the Forge daemon refused (%s)", e.Code)
	}
	return fmt.Sprintf("the Forge daemon answered HTTP %d", e.Status)
}

func (d *DaemonLocator) get(ctx context.Context, path string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(d.BaseURL, "/")+path, nil)
	if err != nil {
		return nil, err
	}
	if d.Key != "" {
		req.Header.Set("Authorization", "Bearer "+d.Key)
	}
	return d.client().Do(req)
}

// adminError builds the error for a non-success answer from the daemon's envelope; the body is read through the control-size limit and never echoed whole.
func adminError(status int, data []byte) error {
	var de daemonError
	_ = json.Unmarshal(data, &de)
	return &AdminError{Status: status, Code: de.Code, Message: de.Error}
}

var _ EngineReporter = (*DaemonLocator)(nil)

// Status reads the daemon's duplex engines.
func (d *DaemonLocator) Status(ctx context.Context) ([]EngineState, error) {
	r, err := d.Report(ctx)
	return r.Engines, err
}

// Report reads the daemon's duplex engines and the GPU block that comes with them. The block is optional: a body without it gives a nil GPU.
func (d *DaemonLocator) Report(ctx context.Context) (EngineReport, error) {
	resp, err := d.get(ctx, "/api/v1/duplex/engines")
	if err != nil {
		return EngineReport{}, errors.New("the Forge daemon is unreachable")
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, maxControlSize))
	if resp.StatusCode != http.StatusOK {
		return EngineReport{}, adminError(resp.StatusCode, data)
	}
	var out struct {
		Engines []EngineState `json:"engines"`
		GPU     *GPUState     `json:"gpu"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return EngineReport{}, errors.New("the Forge daemon answered the engine list with an unusable body")
	}
	if out.GPU != nil && out.GPU.Sources == nil {
		out.GPU.Sources = []GPUSource{}
	}
	return EngineReport{Engines: out.Engines, GPU: out.GPU}, nil
}

// Load asks the daemon to start the engine without a lease.
func (d *DaemonLocator) Load(ctx context.Context, engine string) (EngineState, error) {
	resp, err := d.post(ctx, "/api/v1/duplex/load", map[string]string{"engine": engine})
	if err != nil {
		return EngineState{}, errors.New("the Forge daemon is unreachable")
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, maxControlSize))
	switch resp.StatusCode {
	case http.StatusOK, http.StatusAccepted:
		var st EngineState
		if err := json.Unmarshal(data, &st); err != nil || st.Name == "" {
			return EngineState{}, errors.New("the Forge daemon answered the load with an unusable body")
		}
		return st, nil
	case http.StatusConflict:
		var de daemonError
		_ = json.Unmarshal(data, &de)
		if de.Code == "duplex_load_blocked" {
			return EngineState{}, &LoadRefused{State: refusedState(engine, de.Params)}
		}
	}
	return EngineState{}, adminError(resp.StatusCode, data)
}

// refusedState rebuilds the engine state from the params of a duplex_load_blocked error.
func refusedState(engine string, params map[string]any) EngineState {
	st := EngineState{Name: engine, State: "off", Blockers: []EngineBlocker{}}
	if s, ok := params["engine"].(string); ok && s != "" {
		st.Name = s
	}
	st.ReasonCode, _ = params["reason_code"].(string)
	st.Reason, _ = params["reason"].(string)
	if n, ok := params["retry_after_s"].(float64); ok {
		st.RetryAfterS = int(n)
	}
	if raw, err := json.Marshal(params["blockers"]); err == nil {
		var bl []EngineBlocker
		if json.Unmarshal(raw, &bl) == nil && bl != nil {
			st.Blockers = bl
		}
	}
	return st
}

var _ EngineAdmin = (*DaemonLocator)(nil)
