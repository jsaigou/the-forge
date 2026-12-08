// SPDX-License-Identifier: Apache-2.0

package main

// forge duplex register: creates the catalog rows (model, variant, artifact, config) and the
// specialist-pool occupant for a full-duplex speech-to-speech container, so a new install ends with a
// loadable, on-demand engine instead of a config someone has to add by hand (ADR-0029). The first
// consumer is Haru 4B (install.sh --haru), but nothing here is Haru-specific beyond the defaults.
//
// It is idempotent: the config is the identity. An existing config is accepted when its build, engine
// and context agree (its variant and artifact are whatever that deployment chose); the occupant is
// created only when missing. An existing row that differs is an error naming what to change; nothing
// is overwritten.
//
// The descriptive metadata written with a new model row is Haru's (creator, licence, upstream repo), so
// only the Haru model can be created here; another model needs its own metadata in the catalog first.
//
// Authentication: FORGE_API_KEY if set, otherwise a ten-minute unscoped admin key minted in the state
// database and revoked before returning (the same helper `forge radiance register-build` uses; no key
// scope covers both the catalog writes and the pool occupant). -dry-run writes nothing: without a key
// it prints the plan and contacts nothing; with FORGE_API_KEY it reads the catalog to say what exists.

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/jsaigou/the-forge/internal/cli"
	"github.com/jsaigou/the-forge/internal/enginekind"
	"github.com/jsaigou/the-forge/internal/store"
)

// haru 4B defaults: the flags production runs (docs/duplex/forgehost-plan.md section 6, config 82) and the
// memory its benchmark recorded. The launch builder owns --model/--port/--host/--max-model-len.
var duplexDefaultArgs = []string{
	"--max-num-seqs", "2", "--num-speculative-tokens", "0", "--tp", "1",
	"--duplex-max-lanes", "2", "--duplex-max-ctx", "14500",
	"--duplex-temperature", "0.55", "--duplex-eop-bias", "1",
}

const (
	duplexDefaultName  = "haru-4b"
	duplexDefaultModel = "Haru 4B"
	duplexDefaultCtx   = 14500
	// The reference host's variant name for this container; matching it keeps a re-run a no-op.
	duplexVariantName = "bf16 (Radiance .rad)"
	// 12.75 GiB: the HS-1b deployment's measured figure (benchmark 129 after HS-1b), not the older 13 GiB.
	duplexDefaultMemory = 13690208256
)

func runDuplexCLI(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] != "register" {
		return errors.New("usage: forge duplex register -model FILE -build NAME [-name haru-4b] [-model-name \"Haru 4B\"] [-ctx 14500] [-memory BYTES] [-sha256 HEX] [-db FILE] [-dry-run]")
	}
	return runDuplexRegister(args[1:], stdout, stderr)
}

func runDuplexRegister(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("duplex register", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		modelPath  = fs.String("model", "", "the .rad container on this host (must be under the models directory)")
		modelsRoot = fs.String("models-root", "", "the models directory; a container under it is recorded by its relative path, as the catalog does (one outside it is refused)")
		buildName  = fs.String("build", "", "the catalog build that runs it, e.g. radiance-unofficial/haru-hs1b-rocm-10.1")
		name       = fs.String("name", duplexDefaultName, "config name, which is also the served alias and the pool occupant name")
		modelName  = fs.String("model-name", duplexDefaultModel, "catalog model name")
		ctxLen     = fs.Int("ctx", duplexDefaultCtx, "context (n_ctx)")
		memory     = fs.Int64("memory", duplexDefaultMemory, "resident memory the pool budgets for the engine, in bytes")
		sha        = fs.String("sha256", "", "the container's SHA-256 (optional; the catalog reads the size itself)")
		dbPath     = fs.String("db", "/var/lib/forge/forge.db", "state database, used only to mint the short-lived key when FORGE_API_KEY is not set")
		dryRun     = fs.Bool("dry-run", false, "validate and print what would be created; contact nothing")
	)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *modelPath == "" || *buildName == "" {
		return errors.New("-model and -build are required")
	}
	if *ctxLen <= 0 {
		return errors.New("-ctx must be positive")
	}
	if *memory <= 0 {
		return errors.New("-memory must be positive")
	}
	abs, err := filepath.Abs(*modelPath)
	if err != nil {
		return err
	}
	if fi, err := os.Stat(abs); err != nil {
		return fmt.Errorf("the container is not readable: %w", err)
	} else if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", abs)
	}
	// The catalog records a container by its path relative to the models directory (that is how the
	// reference host's rows read); the file itself is checked at its absolute path.
	catalogPath := abs
	if root := strings.TrimSpace(*modelsRoot); root != "" {
		absRoot, err := filepath.Abs(root)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(absRoot, abs)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			// The daemon would reject the artifact anyway; say it here, where the cause is obvious.
			return fmt.Errorf("%s is not under -models-root %s; the catalog records a container by its path relative to the models directory", abs, absRoot)
		}
		catalogPath = rel
	}
	plan := duplexPlan{ModelPath: catalogPath, BuildName: *buildName, Name: *name, ModelName: *modelName,
		Ctx: *ctxLen, MemoryBytes: *memory, SHA256: strings.ToLower(*sha), DryRun: *dryRun}
	// A dry run without a key must not touch the daemon or the state database (it used to mint a key):
	// print the plan from local facts and stop.
	if plan.DryRun && os.Getenv("FORGE_API_KEY") == "" {
		fmt.Fprintf(stdout, "dry run: would register %q on build %q as config %q (n_ctx %d) with an on-demand duplex pool occupant; the daemon was not contacted (set FORGE_API_KEY to compare against the catalog)\n",
			plan.ModelPath, plan.BuildName, plan.Name, plan.Ctx)
		return nil
	}

	var api catalogAPI
	c, revoke, err := duplexClient(*dbPath)
	if err != nil {
		return err
	}
	api = c
	defer revoke()
	return registerDuplex(api, plan, stdout)
}

// duplexClient returns a client for the local daemon and a function that revokes the credential it
// created. An empty scope asks scopedClient for an unscoped, ten-minute admin key: this command writes
// both catalog rows and a pool occupant, which no narrower scope covers.
func duplexClient(dbPath string) (*cli.Client, func(), error) {
	return scopedClient(dbPath, "", "duplex-register")
}

// duplexPlan is what the command was asked for.
type duplexPlan struct {
	ModelPath   string // the path recorded in the catalog (relative to the models directory when one is given)
	BuildName   string
	Name        string
	ModelName   string
	Ctx         int
	MemoryBytes int64
	SHA256      string
	DryRun      bool
}

// duplexArgsFor is the engine's flag list with its duplex context bound to the config's own context,
// so --max-model-len (from n_ctx) and --duplex-max-ctx can never disagree.
func duplexArgsFor(ctx int) []string {
	args := append([]string(nil), duplexDefaultArgs...)
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--duplex-max-ctx" {
			args[i+1] = strconv.Itoa(ctx)
		}
	}
	return args
}

// catalog refs the command reads. Field names are the API's JSON.
type catalogModel struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

type catalogVariant struct {
	ID      int64  `json:"id"`
	ModelID int64  `json:"model_id"`
	Name    string `json:"name"`
}

type catalogArtifact struct {
	ID        int64  `json:"id"`
	VariantID int64  `json:"variant_id"`
	FilePath  string `json:"file_path"`
}

type catalogConfig struct {
	ID               int64  `json:"id"`
	Name             string `json:"name"`
	VariantID        int64  `json:"variant_id"`
	WeightArtifactID int64  `json:"weight_artifact_id"`
	EngineID         int64  `json:"engine_id"`
	BuildID          int64  `json:"build_id"`
	NCtx             int    `json:"n_ctx"`
}

type nameID struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

type specialistOccupant struct {
	Name      string            `json:"name"`
	Kind      string            `json:"kind"`
	Params    map[string]string `json:"params"`
	Functions []string          `json:"functions"`
	Policy    string            `json:"policy"`
	Enabled   bool              `json:"enabled"`
}

type specialistListing struct {
	Occupants []specialistOccupant `json:"occupants"`
}

// registerDuplex is the whole command against an API (the fake in tests, the daemon in production).
func registerDuplex(api catalogAPI, p duplexPlan, out io.Writer) error {
	if api == nil {
		return errors.New("no daemon client")
	}
	// 1. The build must already be registered, on a Radiance engine.
	var engines []catalogEngine
	if err := api.GetJSON("/api/v1/catalog/engines", &engines); err != nil {
		return fmt.Errorf("list engines: %w", err)
	}
	var radianceID int64
	for _, e := range engines {
		if e.Kind == enginekind.Radiance {
			radianceID = e.ID
		}
	}
	if radianceID == 0 {
		return fmt.Errorf("the catalog has no %q engine; this daemon cannot host a duplex engine", enginekind.Radiance)
	}
	var builds []catalogBuild
	if err := api.GetJSON("/api/v1/catalog/builds", &builds); err != nil {
		return fmt.Errorf("list builds: %w", err)
	}
	var build catalogBuild
	for _, b := range builds {
		if b.Name == p.BuildName {
			build = b
		}
	}
	if build.ID == 0 {
		return fmt.Errorf("no catalog build named %q: register it first (forge radiance register-build -path <build dir> -name %q)", p.BuildName, p.BuildName)
	}
	if build.EngineID != radianceID {
		return fmt.Errorf("build %q is not a Radiance (%q) build; refusing to attach a duplex model to it", p.BuildName, enginekind.Radiance)
	}

	// 2. The config is this engine's identity: when it already exists, only its build, engine and
	// context must agree. Its variant and artifact are whatever the existing deployment chose, so a
	// re-run never creates a second variant or a second artifact beside them.
	var configs []catalogConfig
	if err := api.GetJSON("/api/v1/catalog/configs", &configs); err != nil {
		return fmt.Errorf("list configs: %w", err)
	}
	var config catalogConfig
	for _, c := range configs {
		if c.Name == p.Name {
			config = c
		}
	}
	if config.ID != 0 {
		if config.BuildID != build.ID || config.EngineID != radianceID || config.NCtx != p.Ctx {
			return fmt.Errorf("a config named %q already exists on build %d (engine %d, n_ctx %d); this run would put it on build %d (engine %d, n_ctx %d). Change it in Settings → Model catalog, or remove it and run this again",
				p.Name, config.BuildID, config.EngineID, config.NCtx, build.ID, radianceID, p.Ctx)
		}
		fmt.Fprintf(out, "config %q already points at this build (id %d); nothing changed\n", p.Name, config.ID)
	} else {
		// Fresh install: the precision and container-format rows, then model -> variant -> artifact -> config.
		var quants []nameID
		if err := api.GetJSON("/api/v1/catalog/quantizations", &quants); err != nil {
			return fmt.Errorf("list quantizations: %w", err)
		}
		var formats []nameID
		if err := api.GetJSON("/api/v1/catalog/formats", &formats); err != nil {
			return fmt.Errorf("list formats: %w", err)
		}
		quantID := idByName(quants, "BF16")
		formatID := idByName(formats, "rad")
		if quantID == 0 || formatID == 0 {
			return errors.New("the catalog is missing the BF16 quantization or the rad format row; this daemon is too old")
		}

		var models []catalogModel
		if err := api.GetJSON("/api/v1/catalog/models", &models); err != nil {
			return fmt.Errorf("list models: %w", err)
		}
		var modelID int64
		for _, m := range models {
			if m.Name == p.ModelName {
				modelID = m.ID
			}
		}
		if modelID == 0 {
			if p.ModelName != duplexDefaultModel {
				return fmt.Errorf("this command only creates the Haru 4B model row (its creator, licence and upstream repository are Haru's); %q has no metadata here. Create that model in Settings → Model catalog first, then run this again", p.ModelName)
			}
			if p.DryRun {
				fmt.Fprintf(out, "dry run: would create model %q, variant %q, artifact %s, config %q and pool occupant %q on build %q\n",
					p.ModelName, duplexVariantName, p.ModelPath, p.Name, p.Name, p.BuildName)
				return nil
			}
			var created catalogModel
			if err := api.PostJSON("/api/v1/catalog/models", map[string]any{
				"name":              p.ModelName,
				"architecture":      "haru",
				"parameter_count":   "4B",
				"description":       "Low-latency full-duplex speech-to-speech (listens and speaks at the same time). Speaks in the voice of a reference clip.",
				"creator":           "higurashi-ai",
				"license_name":      "Apache-2.0",
				"license_url":       "https://huggingface.co/higurashi-ai/Haru-4B",
				"hf_repo":           "higurashi-ai/Haru-4B",
				"key_features":      []string{"full-duplex", "speech-to-speech", "voice cloning", "English", "Japanese"},
				"modalities":        []string{"text", "audio"},
				"output_modalities": []string{"text", "audio"},
				"visibility":        "hidden",
				"reason":            "installed by forge duplex register",
			}, &created); err != nil {
				return fmt.Errorf("create model %q: %w", p.ModelName, err)
			}
			modelID = created.ID
			fmt.Fprintf(out, "created model %q (id %d)\n", p.ModelName, modelID)
		}

		var variants []catalogVariant
		if err := api.GetJSON("/api/v1/catalog/variants", &variants); err != nil {
			return fmt.Errorf("list variants: %w", err)
		}
		var variantID int64
		for _, v := range variants {
			if v.ModelID == modelID && v.Name == duplexVariantName {
				variantID = v.ID
			}
		}
		if variantID == 0 {
			if p.DryRun {
				fmt.Fprintf(out, "dry run: would create variant %q under model %d, artifact %s, config %q and pool occupant %q\n", duplexVariantName, modelID, p.ModelPath, p.Name, p.Name)
				return nil
			}
			var created catalogVariant
			if err := api.PostJSON("/api/v1/catalog/variants", map[string]any{
				"model_id": modelID, "name": duplexVariantName,
			}, &created); err != nil {
				return fmt.Errorf("create variant: %w", err)
			}
			variantID = created.ID
			fmt.Fprintf(out, "created variant %q (id %d)\n", duplexVariantName, variantID)
		}

		var artifacts []catalogArtifact
		if err := api.GetJSON("/api/v1/catalog/artifacts", &artifacts); err != nil {
			return fmt.Errorf("list artifacts: %w", err)
		}
		var artifactID int64
		for _, a := range artifacts {
			if a.VariantID == variantID && a.FilePath == p.ModelPath {
				artifactID = a.ID
			}
		}
		if artifactID == 0 {
			if p.DryRun {
				fmt.Fprintf(out, "dry run: would create the weight artifact %s, config %q and pool occupant %q\n", p.ModelPath, p.Name, p.Name)
				return nil
			}
			var created catalogArtifact
			body := map[string]any{
				"variant_id": variantID, "quantization_id": quantID, "format_id": formatID,
				"file_path": p.ModelPath, "artifact_type": "weight",
			}
			if p.SHA256 != "" {
				body["sha256"] = p.SHA256
			}
			if err := api.PostJSON("/api/v1/catalog/artifacts", body, &created); err != nil {
				return fmt.Errorf("create weight artifact: %w", err)
			}
			artifactID = created.ID
			fmt.Fprintf(out, "created weight artifact %s (id %d)\n", p.ModelPath, artifactID)
		}

		if p.DryRun {
			fmt.Fprintf(out, "dry run: would create config %q (n_ctx %d) and pool occupant %q\n", p.Name, p.Ctx, p.Name)
			return nil
		}
		if err := api.PostJSON("/api/v1/catalog/configs", map[string]any{
			"name": p.Name, "variant_id": variantID, "weight_artifact_id": artifactID,
			"engine_id": radianceID, "build_id": build.ID, "n_ctx": p.Ctx,
			"extra_args": duplexArgsFor(p.Ctx), "status": "unverified", "visibility": "hidden",
			"reason": "installed by forge duplex register",
		}, &config); err != nil {
			return fmt.Errorf("create config %q: %w", p.Name, err)
		}
		fmt.Fprintf(out, "created config %q (id %d)\n", p.Name, config.ID)
	}

	// 4. The pool occupant: On demand, function duplex, so forge-duplex can resolve and lease it.
	var listing specialistListing
	if err := api.GetJSON("/api/v1/specialists", &listing); err != nil {
		return fmt.Errorf("list the specialist pool: %w", err)
	}
	var occupant specialistOccupant
	for _, o := range listing.Occupants {
		if o.Name == p.Name {
			occupant = o
		}
	}
	if occupant.Name == "" {
		if p.DryRun {
			fmt.Fprintf(out, "dry run: would create pool occupant %q (catalog-config → %s, duplex, on_demand)\n", p.Name, p.Name)
			return nil
		}
		if err := api.PostJSON("/api/v1/specialists/occupants", map[string]any{
			"name": p.Name, "label": p.ModelName, "kind": "catalog-config",
			"params": map[string]string{"config": p.Name}, "functions": []string{store.FnDuplex},
			"memory_bytes": p.MemoryBytes, "policy": store.PolicyOnDemand, "enabled": true,
			"notes": "Full-duplex speech-to-speech (installed by install.sh --haru).",
		}, &occupant); err != nil {
			return fmt.Errorf("create pool occupant %q: %w", p.Name, err)
		}
		fmt.Fprintf(out, "created pool occupant %q (on demand, duplex)\n", p.Name)
		return nil
	}
	// It exists: it must be the right kind of occupant, or the engine would never be found.
	if occupant.Kind != "catalog-config" || occupant.Params["config"] != p.Name ||
		!hasFunction(occupant.Functions, store.FnDuplex) || occupant.Policy != store.PolicyOnDemand || !occupant.Enabled {
		return fmt.Errorf("a pool occupant named %q already exists but is not this engine (kind %q, config %q, functions %v, policy %q, enabled %t); change it in Settings → Voice & Speech or remove it and run this again",
			p.Name, occupant.Kind, occupant.Params["config"], occupant.Functions, occupant.Policy, occupant.Enabled)
	}
	fmt.Fprintf(out, "pool occupant %q already serves function duplex, on demand; nothing changed\n", p.Name)
	return nil
}

func idByName(rows []nameID, name string) int64 {
	for _, r := range rows {
		if strings.EqualFold(r.Name, name) {
			return r.ID
		}
	}
	return 0
}

func hasFunction(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}
