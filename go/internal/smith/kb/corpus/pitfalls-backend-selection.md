ref: pitfalls:backend-selection
doc: pitfalls
slug: backend-selection
title: Backend Selection: Vulkan vs ROCm
category: gpu
source: docs/pitfalls.md

## Backend Selection: Vulkan vs ROCm

Vulkan (RADV STRIX_HALO) is the default backend and outperforms ROCm on token generation across all tested model sizes. Benchmarks on Strix Halo (gfx1151, May 2026):

| Model | Size | ROCm tg128 | Vulkan tg128 | Vulkan pp advantage |
|---|---|---|---|---|
| Qwen2.5-Coder 7B Q4_K_M | 4.4 GB | 42.8 t/s | 46.2 t/s (+8%) | ROCm +11% pp |
| Qwen3.6 35B MoE Q4_K_XL | 20.8 GB | 49.2 t/s | 55.0 t/s (+12%) | tied |
| GPT-OSS 120B Q6_K | 58.9 GB | 47.7 t/s | 48.3 t/s (tied) | Vulkan +12% pp |

**Hard ceiling:** Vulkan cannot load models > ~63 GB (`radv: Not enough memory for command submission`). Use a ROCm build for those; it reaches ~120 GB of GTT with no extra environment variable (do not set `GGML_CUDA_ENABLE_UNIFIED_MEMORY`, see "ROCm & GTT Memory").

**Backend is per config.** Each catalog config points at a build, and the build row carries the backend (`vulkan` or `rocm`) and the binary. There is no TOML file or sysconfig env file to edit: the engine writes the launch to the `slot_launches` database row and `forge slot-exec` runs it (ADR-0026).

**The fit gate's tuple includes `build_id`, so a new build means a new benchmark (2026-12-06).** `benchmarks.tuple_json` records `{build_id, variant_id, weight_artifact_id, n_ctx, args}`, so repointing a config at a freshly registered build of the same weights answers `409 wont_fit` on the next load — the weights and context did not change, the tuple did. Rule and rationale: [ADR-0036](adr/0036-build-row-is-an-address.md). In short: record a `safe_memory_bytes` for the new tuple when the rebuild could move the footprint, or — for a rebuild that cannot (same engine, container, flags and plugin set) — replace the contents of the build's own directory in place, keep the `build_id`, and record the commit plus the `sha256` of the binary and every plugin it loads in the build's `reason`. Either way, verify the running process (`grep -o '/opt/[^ ]*\.so' /proc/<pid>/maps`) rather than trusting the catalogue. Details: `docs/adding-a-model.md`, "Moving an existing config to a different build".
