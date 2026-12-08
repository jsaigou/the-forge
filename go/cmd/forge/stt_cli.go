// SPDX-License-Identifier: Apache-2.0

package main

// `forge stt register` gives a host its speech-to-text engine: an Always on llama-server in the specialist pool that runs Qwen3-ASR on the
// processor, made the default for the transcription function. install.sh --stt runs it. The values are the setup measured on the reference
// host (docs/installer-pool-stt-embedding-proposal.md): processor only so it does not compete with the language models, a 16k context (about
// ten minutes of audio), one request at a time, and no prompt cache (it otherwise grows to many GiB and is never reused). Like
// `forge embeddings register` it changes nothing when an engine already serves the function and uses a ten-minute admin key.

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
	sttDefaultName  = "qwen3-asr-0.6b"
	sttDefaultLabel = "Qwen3-ASR-0.6B"
	// What the pool budgets for the engine: 3 GiB, against 2.7 GiB measured with a 16k context.
	sttDefaultMemory = 3 * 1024 * 1024 * 1024
)

type sttSetup struct {
	Binary, Model, MMProj, Name string
	Ctx, Threads                int
	MemoryBytes                 int64
	DryRun                      bool
}

func runSTTCLI(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] != "register" {
		return errors.New("usage: forge stt register -binary LLAMA_SERVER -model FILE -mmproj FILE [-name qwen3-asr-0.6b] [-ctx 16384] [-threads 4] [-memory BYTES] [-db FILE] [-dry-run]")
	}
	fs := flag.NewFlagSet("stt register", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var p sttSetup
	fs.StringVar(&p.Binary, "binary", "", "the llama-server program (under the engine root and the catalog's build roots)")
	fs.StringVar(&p.Model, "model", "", "the Qwen3-ASR model (.gguf) on this host")
	fs.StringVar(&p.MMProj, "mmproj", "", "the model's audio encoder (mmproj .gguf) on this host")
	fs.StringVar(&p.Name, "name", sttDefaultName, "pool engine name")
	fs.IntVar(&p.Ctx, "ctx", 16384, "context; about 16 tokens per second of audio, so 16384 takes ten minutes and not twenty")
	fs.IntVar(&p.Threads, "threads", 4, "processor threads")
	fs.Int64Var(&p.MemoryBytes, "memory", sttDefaultMemory, "memory the pool budgets for the engine, in bytes")
	fs.BoolVar(&p.DryRun, "dry-run", false, "validate and print what would be created; write nothing")
	dbPath := fs.String("db", "/var/lib/forge/forge.db", "state database, used only to mint the short-lived key when FORGE_API_KEY is not set")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if p.Binary == "" || p.Model == "" || p.MMProj == "" {
		return errors.New("-binary, -model and -mmproj are required")
	}
	if p.Ctx <= 0 || p.Threads <= 0 || p.MemoryBytes <= 0 {
		return errors.New("-ctx, -threads and -memory must be positive")
	}
	for _, f := range []*string{&p.Binary, &p.Model, &p.MMProj} {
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
	if p.DryRun && os.Getenv("FORGE_API_KEY") == "" {
		say(stdout, "dry run: would register %q (%s) as an Always on speech-to-text engine and make it the default unless an engine already serves it; the daemon was not contacted\n", p.Name, p.Model)
		return nil
	}
	client, revoke, err := scopedClient(*dbPath, "", "stt-register")
	if err != nil {
		return err
	}
	defer revoke()
	return registerSTT(client, p, stdout)
}

// registerSTT is the whole command against an API (the fake in tests, the daemon in production).
func registerSTT(api poolAPI, p sttSetup, out io.Writer) error {
	return registerPoolEngine(api, poolEngine{
		Function: store.FnTranscription, Noun: "speech-to-text", Be: "is", Name: p.Name, Label: sttDefaultLabel, MemoryBytes: p.MemoryBytes, DryRun: p.DryRun,
		Params: map[string]string{"bin": p.Binary, "model": p.Model, "mmproj": p.MMProj, "alias": p.Name, "ctx": strconv.Itoa(p.Ctx), "parallel": "1",
			"threads": strconv.Itoa(p.Threads), "ngl": "99", "cache_ram": "0", "cpu_only": "true"},
		Notes: "Speech-to-text engine (installed by install.sh --stt): llama.cpp, processor only.",
	}, out)
}
