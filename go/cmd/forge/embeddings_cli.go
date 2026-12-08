// SPDX-License-Identifier: Apache-2.0

package main

// `forge embeddings register` gives a host its embeddings engine: an Always on llama-server in the specialist pool, made the default
// for the embeddings function. install.sh --embeddings runs it. It changes nothing when any pool engine already serves embeddings,
// apart from finishing an earlier run of its own that stopped before the default was set. It writes pool slots, occupants and
// defaults, which no scoped key covers, so without FORGE_API_KEY it uses a ten-minute admin key like `forge duplex register`.

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"

	"github.com/jsaigou/the-forge/internal/store"
)

const (
	embeddingsDefaultName  = "qwen3-embedding-0.6b"
	embeddingsDefaultLabel = "Qwen3-Embedding-0.6B"
	// What the pool budgets for the engine: the figure the reference host registered it with (1.4 GiB).
	embeddingsDefaultMemory = 1503238554
)

// poolAPI is the daemon surface the command needs.
type poolAPI interface {
	GetJSON(path string, v any) error
	PostJSON(path string, body, v any) error
	PutJSON(path string, body, v any) error
}

type poolSlot struct {
	Slot     string `json:"slot"`
	Occupant string `json:"occupant"`
}

type poolOccupant struct {
	Name      string            `json:"name"`
	Kind      string            `json:"kind"`
	Params    map[string]string `json:"params"`
	Functions []string          `json:"functions"`
	Policy    string            `json:"policy"`
	HomeSlot  string            `json:"home_slot"`
	Enabled   bool              `json:"enabled"`
}

type poolListing struct {
	Slots     []poolSlot        `json:"slots"`
	Occupants []poolOccupant    `json:"occupants"`
	Defaults  map[string]string `json:"defaults"`
}

type embeddingsPlan struct {
	Binary, Model, Name     string
	Ctx, Threads, GPULayers int
	MemoryBytes             int64
	DryRun                  bool
}

func runEmbeddingsCLI(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] != "register" {
		return errors.New("usage: forge embeddings register -binary LLAMA_SERVER -model FILE [-name qwen3-embedding-0.6b] [-ctx 8192] [-threads 4] [-gpu-layers 0] [-memory BYTES] [-db FILE] [-dry-run]")
	}
	fs := flag.NewFlagSet("embeddings register", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var p embeddingsPlan
	fs.StringVar(&p.Binary, "binary", "", "the llama-server program (under the engine root and the catalog's build roots)")
	fs.StringVar(&p.Model, "model", "", "the embedding model (.gguf) on this host")
	fs.StringVar(&p.Name, "name", embeddingsDefaultName, "pool engine name")
	fs.IntVar(&p.Ctx, "ctx", 8192, "context, also used as the batch sizes")
	fs.IntVar(&p.Threads, "threads", 4, "processor threads")
	fs.IntVar(&p.GPULayers, "gpu-layers", 0, "layers on the GPU (0 runs it on the processor)")
	fs.Int64Var(&p.MemoryBytes, "memory", embeddingsDefaultMemory, "memory the pool budgets for the engine, in bytes")
	fs.BoolVar(&p.DryRun, "dry-run", false, "validate and print what would be created; write nothing")
	dbPath := fs.String("db", "/var/lib/forge/forge.db", "state database, used only to mint the short-lived key when FORGE_API_KEY is not set")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if p.Binary == "" || p.Model == "" {
		return errors.New("-binary and -model are required")
	}
	if p.Ctx <= 0 || p.Threads <= 0 || p.GPULayers < 0 || p.MemoryBytes <= 0 {
		return errors.New("-ctx, -threads and -memory must be positive, -gpu-layers not negative")
	}
	for _, f := range []*string{&p.Binary, &p.Model} {
		abs, err := filepath.Abs(*f)
		if err != nil {
			return err
		}
		if fi, err := os.Stat(abs); err != nil {
			return fmt.Errorf("not readable: %w", err)
		} else if !fi.Mode().IsRegular() {
			return fmt.Errorf("%s is not a regular file", abs)
		}
		*f = abs
	}
	// A dry run without a key must not mint one or contact the daemon.
	if p.DryRun && os.Getenv("FORGE_API_KEY") == "" {
		say(stdout, "dry run: would register %q (%s) as an Always on embeddings engine and make it the default unless an engine already serves embeddings; the daemon was not contacted\n", p.Name, p.Model)
		return nil
	}
	client, revoke, err := scopedClient(*dbPath, "", "embeddings-register")
	if err != nil {
		return err
	}
	defer revoke()
	return registerEmbeddings(client, p, stdout)
}

// registerEmbeddings is the whole command against an API (the fake in tests, the daemon in production).
func registerEmbeddings(api poolAPI, p embeddingsPlan, out io.Writer) error {
	ctx := strconv.Itoa(p.Ctx)
	return registerPoolEngine(api, poolEngine{
		Function: store.FnEmbeddings, Noun: "embeddings", Be: "are", Name: p.Name, Label: embeddingsDefaultLabel, MemoryBytes: p.MemoryBytes, DryRun: p.DryRun,
		Params: map[string]string{"bin": p.Binary, "model": p.Model, "embedding": "true", "ngl": strconv.Itoa(p.GPULayers),
			"ctx": ctx, "batch": ctx, "ubatch": ctx, "threads": strconv.Itoa(p.Threads)},
		Notes: "Embeddings engine (installed by install.sh --embeddings).",
	}, out)
}

// poolEngine is what a host-setup command wants to exist in the pool: one Always on llama-server for one function, made that function's default.
type poolEngine struct {
	Function    string // store.FnEmbeddings, store.FnTranscription
	Noun, Be    string // "embeddings" "are", "speech-to-text" "is": for the report
	Name, Label string
	Params      map[string]string
	MemoryBytes int64
	Notes       string
	DryRun      bool
}

// registerPoolEngine creates the engine when no engine serves its function, and makes it the default when none is. A run that stopped half way
// is finished; an engine under the same name that is something else is refused; anything else already in place is left alone.
func registerPoolEngine(api poolAPI, e poolEngine, out io.Writer) error {
	var pool poolListing
	if err := api.GetJSON("/api/v1/specialists", &pool); err != nil {
		return fmt.Errorf("list the specialist pool: %w", err)
	}
	var ours *poolOccupant
	var others []string
	for i, o := range pool.Occupants {
		switch {
		case o.Name == e.Name:
			ours = &pool.Occupants[i]
		case hasFunction(o.Functions, e.Function):
			others = append(others, o.Name)
		}
	}
	if ours == nil && len(others) > 0 {
		say(out, "%s %s already served by pool engine %q; nothing changed\n", e.Noun, e.Be, others[0])
		return nil
	}
	if ours != nil && (ours.Kind != "llama-server" || !hasFunction(ours.Functions, e.Function) || ours.Policy != store.PolicyAlwaysOn || !ours.Enabled) {
		return fmt.Errorf("a pool engine named %q already exists but is not an enabled Always on llama-server for %s (kind %q, functions %v, policy %q, enabled %t); change it in Settings → Voice & Speech or remove it and run this again",
			e.Name, e.Noun, ours.Kind, ours.Functions, ours.Policy, ours.Enabled)
	}

	if ours == nil {
		slot := freePoolSlot(pool)
		if e.DryRun {
			where := slot
			if where == "" {
				where = "a new slot"
			}
			say(out, "dry run: would create pool engine %q (Always on, %s) in %s and make it the default\n", e.Name, e.Noun, where)
			return nil
		}
		if slot == "" {
			var added poolSlot
			if err := api.PostJSON("/api/v1/specialists/slots", map[string]any{}, &added); err != nil {
				return fmt.Errorf("add a pool slot: %w", err)
			}
			slot = added.Slot
			say(out, "added pool slot %s\n", slot)
		}
		if err := api.PostJSON("/api/v1/specialists/occupants", map[string]any{
			"name": e.Name, "label": e.Label, "kind": "llama-server", "params": e.Params,
			"functions": []string{e.Function}, "memory_bytes": e.MemoryBytes,
			"policy": store.PolicyAlwaysOn, "home_slot": slot, "enabled": true, "notes": e.Notes,
		}, nil); err != nil {
			return fmt.Errorf("create pool engine %q: %w", e.Name, err)
		}
		say(out, "created pool engine %q (Always on, %s) in %s\n", e.Name, e.Noun, slot)
	}

	switch current := pool.Defaults[e.Function]; {
	case current == e.Name:
		say(out, "pool engine %q already serves %s by default; nothing changed\n", e.Name, e.Noun)
	case current != "":
		say(out, "the default for %s is %q and was left as it is\n", e.Noun, current)
	case e.DryRun:
		say(out, "dry run: would make %q the default for %s\n", e.Name, e.Noun)
	default:
		if err := api.PutJSON("/api/v1/specialists/defaults/"+e.Function, map[string]string{"occupant": e.Name}, nil); err != nil {
			return fmt.Errorf("make %q the default for %s: %w", e.Name, e.Noun, err)
		}
		say(out, "%q is now the default for %s\n", e.Name, e.Noun)
	}
	return nil
}

// freePoolSlot is a slot that holds nothing and is no Always on engine's home, "" when there is none.
func freePoolSlot(pool poolListing) string {
	reserved := map[string]bool{}
	for _, o := range pool.Occupants {
		if o.Enabled && o.Policy == store.PolicyAlwaysOn {
			reserved[o.HomeSlot] = true
		}
	}
	for _, s := range pool.Slots {
		if s.Occupant == "" && !reserved[s.Slot] {
			return s.Slot
		}
	}
	return ""
}

// say writes one line of the command's report; a report that cannot be written changes nothing the command did.
func say(w io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(w, format, args...)
}
