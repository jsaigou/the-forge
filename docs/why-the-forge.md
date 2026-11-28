# Why The Forge

The Forge was built for one situation: a Strix Halo machine with a large pool of memory,
several models worth of demand for it, and one OpenAI-compatible API in front. If that is
your machine, the pieces below are the ones other tools leave to you. If it isn't - one
model, one place, plenty of memory - the simpler tools are genuinely simpler, and the last
section says when not to pick this.

## If you came from Ollama or LM Studio

Both make "get a model running locally" a solved problem, and for a single model in a single
place they stay the better answer. The Forge starts where the arithmetic begins:

- **Several models, one memory pool.** Four slots share the pool under a budget counted in
  bytes. A request loads its model and waits on your connection while it loads; an idle model
  is unloaded only when something else needs its memory. A fit gate checks the real
  footprint against the real pool before a load starts ([scheduler.md](scheduler.md)).
- **You pick the model, The Forge checks the fit.** There is no curated catalogue of weights.
  You search Hugging Face, every file in the repo is ranked against your machine's live
  memory, pre-flight checks run before the first byte downloads, and the download is
  resumable ([adding-a-model.md](adding-a-model.md)).
- **Two engines, one console.** llama.cpp and Radiance run side by side, GGUF and `.rad`
  files behind the same API ([radiance.md](radiance.md)).
- **One API that also reaches the cloud.** The router sits in front of local slots and
  configured providers, with failover and per-request usage and cost accounting; a calling
  app keeps one address and one credential ([llm-router.md](llm-router.md)).

If your workload is one chat model, none of that earns its keep. If it is several large
models sharing one memory pool, those are the parts The Forge is.

## If you came from bare llama.cpp

llama.cpp does not go anywhere - it is the engine The Forge launches. What moves up a level
is everything around it that an operator otherwise carries in a runbook:

- Each slot runs as a service with a stop timeout long enough for an 80 GB unload, so a
  restart does not abort the unload mid-flush.
- `--parallel` and its neighbours are set per Config, never left to the engine's defaults; a
  Vulkan build and a ROCm build can coexist and each Config picks one for its model's size
  ([modes.md](modes.md)).
- After every load the `n_ctx` the engine actually reports (from `/props`) is compared with
  the configured value; a Config is not called `verified` until a profile ran clean, produced
  coherent output, and matched its context.
- Upstream flag renames are tracked as build properties, so a new build and an old recipe are
  reconciled before launch rather than after a crash ([pitfalls.md](pitfalls.md)).
- Profiling runs configs side by side on your own hardware, which beats published benchmarks
  from other machines ([adding-a-model.md](adding-a-model.md)).

If you run one llama-server by hand and never change it, this layer is overhead you don't
need.

## If you came from a chat UI such as Open WebUI

Different layer; use both. The chat UI is what people type into. The Forge is what sits
behind it: one OpenAI-compatible address whose models load on demand and make room for each
other, and which can also route to a cloud provider when a local model doesn't fit the job.
Point the UI at `http://<your-host>:8085/v1`; the models it lists include ones nothing has
loaded yet, and asking for one triggers the load.

The Forge ships no chat app. The pages that do exist are about voices: talk-studio for
live spoken conversations, and Voice Studio - a separate small app - for making the voices
themselves ([speech-to-speech.md](speech-to-speech.md)).

## What The Forge is not

- **Not a chat UI.** It serves APIs; the pages it ships are about voices.
- **Not a model zoo.** No weights and no binaries are shipped. The installer builds from
  source, you download the models you choose, and every model keeps its own licence.
- **Not multi-node.** One machine, one instance. Several Forges coordinating with each other
  is neither designed nor tested.
- **Not tested beyond one Strix Halo machine.** The installer runs pre-flight checks, and
  may work elsewhere llama.cpp runs; "may" is the honest word there.
- **Two languages.** The web console and CLI are English and Japanese.

An early release, built on one machine. Expect rough edges, and check each doc's status line
before trusting a claim in it.
