# How it works

The layer below the homepage: how memory is budgeted, how a request finds its model, what
each engine needs, and the numbers we measured on our own machine. The deeper pages are
[scheduler.md](scheduler.md), [llm-router.md](llm-router.md), [modes.md](modes.md) and
[pitfalls.md](pitfalls.md).

## Memory, slots and the GTT ceiling

A unified-memory APU (AMD Strix Halo) has no separate GPU memory. CPU and GPU share one DRAM
pool, and model weights allocate from **GTT** - GPU-addressable system RAM. The reference
machine has 128 GB of unified RAM and about 120 GB of addressable GTT. The binding constraint
is not that total: it is *contiguous* GTT allocation, where the kernel can fail to find a
large enough contiguous block even when the arithmetic looks comfortable
([pitfalls.md](pitfalls.md)).

Four inference slots share the pool. Nothing loads, unloads or moves except in response to a
real request: a request for a model that is loaded nowhere triggers its load, and an idle
model is evicted only when something else needs the memory it holds. There is no timer
unloading idle models in the background ([scheduler.md](scheduler.md)).

The budget is counted in bytes. Every load passes a fit gate that adds GTT usage and the
resident memory of every loaded slot's process - across all engines - and checks the sum
against the pool. It double-counts overlap on purpose rather than under-count it, and a load
that has started but not yet materialised reserves its full estimated footprint, so two
back-to-back requests can't be admitted against memory only one of them will get.

Silent context reduction is the failure mode this machine punishes. llama.cpp can initialise
with a smaller context than configured when a contiguous GTT allocation fails - it does not
error. The Forge reads the actual `n_ctx` from the engine's `/props` after every load and
compares it with the configured value. A Config is only marked `verified` after a profiling
run that started without crashing, produced coherent output, and ended with `n_ctx` matching
the configuration. Anything else stays unverified, and the console says so.

One slot-reuse rule: a slot freed within the last 90 seconds is passed over while another
slot sits free. Its port can still be held by closed connections, and an inference server
starting there then fails to bind it.

Two engine defaults need replacing on this hardware:

- `--parallel` is always set explicitly. llama-server's default (4) runs four KV caches,
  which fill the pool at large contexts - and a value above 1 *splits* the configured context
  across workers rather than multiplying capacity, so each slot gets
  `configured_context / parallel` ([modes.md](modes.md)).
- A slot's service stop timeout must be generous - at least 300 s. Unloading an 80 GB+ model
  takes minutes; a short timeout aborts the unload and turns the service into a restart loop
  ([pitfalls.md](pitfalls.md)).

## The router: identity, not address

Everything goes through one OpenAI-compatible address, `a0`. Behind it sit the four slots and
any remote providers you configure. The rule that makes this safe: a request resolves by
**identity** - a catalog Config name locally, a provider's offering remotely - never by a
physical address.

Slots and ports get reused, and any label saying "this slot holds X" goes stale the moment a
switch happens. Routing keyed to a physical slot can then serve a request with a model other
than the one asked for - silently, no error. Resolving by identity removes the class instead
of managing it: every request resolves fresh against the live catalog, so there is no label
that has to be kept in sync
([ADR-0007](adr/0007-routing-resolves-by-identity-not-address.md)).

The invariant runs below the name too: a backend bundles its address, its credential and the
wire model name as one unit, so a failover switch always moves all three together. The
classic client-side mistake - right key, wrong model name, wrong endpoint - has no way to be
expressed here.

The model-switch dead window (a slot refuses connections for a few seconds while it changes
model) is absorbed rather than surfaced: a request that arrives during a load is held, on its
own HTTP connection, until the load completes or times out (default 320 s), and a slot that
is still loading is never reported as loaded. Which slot takes the load is the scheduler's
decision - whichever free one fits. [llm-router.md](llm-router.md) covers request flow, auth
and provider failover.

## Engines and what each one needs

A Config names the engine Build that launches each model, and one console runs several
engines side by side.

| Engine | Model files | What it needs | Notes |
|---|---|---|---|
| llama.cpp | GGUF | nothing extra: the installer builds it with Vulkan, and with ROCm where ROCm's development files are found | Vulkan is the default backend; ROCm is the path above roughly 63 GB, where Vulkan hits a hard allocation ceiling ([modes.md](modes.md)) |
| Radiance | `.rad` | an AMD Strix Halo machine, ROCm 10.x, kernel parameter `amdgpu.cwsr_enable=1` | an engine by Deadcode (Apache-2.0); on Strix Halo the installer builds our unofficial fork ([radiance.md](radiance.md)) |

The engines do not read each other's files: Radiance does not load GGUF, llama.cpp does not
load `.rad`. A Vulkan llama.cpp build and a ROCm one can sit side by side; each Config
selects one ([deployment.md](deployment.md)).

Beside the four slots run small services. Embeddings and speech-to-text are CPU-only and
always on - slot switches never touch them. Text-to-speech runs as `forge-tts`, and the
installer sets up preset voices with it. Full-duplex speech-to-speech runs as `forge-duplex`
with a Radiance speech engine; it works, it is early, and the installer does not set it up -
the guide walks it through by hand ([speech-to-speech.md](speech-to-speech.md)).

## Numbers we measured

All measured by us on one Ryzen AI Max+ 395 with 128 GB, through the normal load path. These
are reference points from running the machine, not a benchmark suite. Your results will
differ.

| What | Measured | Condition |
|---|---|---|
| Qwen3.8-Flash-Next on Radiance: 84 GiB `.rad`, about 93 GiB in use | 91 tokens/s | 3 concurrent requests, 131K context each |
| Qwen3.6-35B-A3B W4W5 on Radiance: 21 GiB `.rad`, about 34 GiB in use | 64 tokens/s | one request; an early test |
| GPT-OSS-Swallow 120B on llama.cpp (Vulkan, 32K context) | about 54 tok/s decode, about 940 tok/s prefill | one 10K-token request; a first-day test |
| LFM3 1.7B Q4 on the ROCm binary the installer built (8K context) | about 132 tok/s decode | a build-check run, not a model benchmark |
| Haru-4B full-duplex speech | 68 to 78 ms median per model step | one conversation; the budget per frame is 133 ms |

Context behaviour, same machine, nine configs: appending a turn costs almost nothing -
99.6-99.7% of the previous prefix is reused. One edit 50% into earlier history forces a full
re-prefill on the hybrid/SWA models we run: about 30 seconds per 8K tokens on the 84 GiB
model in the table above, and minutes for a 50K-token history. Plain-attention models
recover about 45% of the prefix. The practical rule is to append, or start a new conversation
instead of editing
([pitfalls.md](pitfalls.md) has the mechanism).

Radiance against llama.cpp on the same prompts: at a 90K-token prefill Radiance was about
2.4x faster (50 s against 122 s). The two were not running identical weights (FP8 against
Q4), so that figure is context, not a controlled comparison.

One measured decision, recorded because it changed behaviour: a prompt-compression proxy
(`forge-compress`) ran in front of remote providers. On real traffic it averaged about 20 s
of added latency per request on a provider whose requests average about 31K tokens, while
saving about 31 cents a week. It was retired; remote proxies are bypassed by default, and
messages reach the engine exactly as sent.
