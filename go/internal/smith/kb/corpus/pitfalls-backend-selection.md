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
