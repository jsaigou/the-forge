# Smith prompt-injection guard plan

Status: **implemented and deployed** (started 2026-12-15; remaining validation
items noted below). This is the durable plan and
progress log for hardening Smith against prompt injection from web content,
model cards, logs, findings, KB text, and tool output. No a0 payload behavior
is changed; LibreChat/OpenCode remain compatible.

## Decisions

- **Nonce fences**: per-turn random 64-bit hex token declared in the trusted
  system prompt; tool results and untrusted context blocks are wrapped in
  `[start tool_output_<nonce>]` / `[start untrusted_data_<nonce>]` fences.
  Markers inside body text are defanged; the real token is removed from body
  text even under gap/case obfuscation.
- **Trusted system vs untrusted data**: Smith's system message holds only
  trusted instructions, the fence declaration, self-context and fresh local
  check prefetch. Web research, findings, notifications, catalog mentions and
  KB matches move to fenced untrusted data messages.
- **Deterministic guard + redaction**: package `go/internal/guard` screens and
  redacts before text reaches the model; flags injection markers, credentials,
  encoded payloads, adversarial URLs and info disclosure. It annotates and
  redacts; it does not block tool results by itself. Optional LLM guard is
  investigated separately and must never lower a deterministic finding.
- **Guard overhead budget**: the guard's *added* wall-clock time has a hard
  ceiling of **5 seconds** total; lookup time (search, fetch, reader call) is
  tracked separately. Deterministic scan is milliseconds; LLM guard gets only
  remaining budget with timeout fallback.
- **Web reader**: separate no-tools call; question-focused extraction. Reader
  is part of lookup, not guard. Model/memory selection is pending benchmark
  results (existing small models/classifiers first).
- **Audit**: metadata only — risk, flags, annotations, redacted flag, latency,
  model/source; never raw tool output or secrets. Persisted in tool-call
  evidence (`guard` field) and structured logs.
- **Model aliases**: `request_defaults` is an allowlist of sampling/routing
  knobs only; content-bearing keys (`messages`, `input`, `system`, prompts,
  instructions, tools, etc.) are rejected on write and stripped on merge for
  legacy rows.
- **LibreChat**: a0 stays transparent. Guards go into our `webfetch` MCP and
  shared guard/reader service, not into arbitrary a0 payloads.
- **Camofox**: runs the upstream published image
  `ghcr.io/jo-inc/camofox-browser:latest`; Dockhand's existing per-container
  auto-update entry (`camofox`, daily 03:00, `more_than_current` vulnerability
  criterion) handles digest updates/scans/recreate. The custom weekly
  updater/timer was removed. Local v1.10.1 patches archived under `patches/`.
- **Injected system prompts**: separate later design pass. No system prompt
  injection via router/alias request defaults.

## Waves

### Wave 0 — contracts and baselines (done where noted)

- [x] Guard assessment/fence/reader interfaces defined in code.
- [x] Budget clarification recorded (5 s guard-added; lookup separate).
- [x] Live alias inventory checked: one alias
  (`gemma4-26b-a4b-nothink`, `reasoning_effort: none`), two virtual models;
  LibreChat/OpenCode use model names/discovery, not alias defaults.
- [x] Live search-size baseline sampled: SearXNG snippets average ~150–190
  chars, max ~400; Forge asks 3 default / 5 max.

### Wave 1 — independent build tracks

- [x] `go/internal/guard`: nonce fence, token removal, deterministic
  screening/redaction, fixed-vocabulary advisory, conservative Merge, tests.
- [x] Smith context split + fence integration + guard screening/redaction +
  metadata-only tool-call `guard` record; tests.
- [x] `web_search` snippet cap (600 chars) and Firecrawl `onlyMainContent`.
- [x] ModelAlias `request_defaults` allowlist (store helper + HTTP validation
  + router merge defence + tests).
- [x] Braineval adversarial scenarios and production-shaped fenced tool
  results; stale production-model guard updated.
- [x] Optional LLM guard model benchmark: candidates
  (`lfm3-1-7b`, `gemma4-e4b-qat`, `granite-guardian-4.1-8b`,
  `d1-2b`/`d1-omni-2b`, `qwen3-swallow-8b`), memory/latency/injection tests.
  **Result 2026-12-16:** only `gemma4-e4b-qat` fit the
  remaining live model budget (6.8 GiB on scratch slot a3; d1 is specialist-owned,
  the others need 11.6–15.3 GiB and would evict production). On a 4-case guard
  probe it got 3/4 (missed the camouflaged-injection sentence, grading it high
  and mislabelling the flag) at ~0.4s/request. Decision: keep the optional LLM
  guard **off**; deterministic `internal/guard` stays the primary screen.
- [x] Reader model benchmark and selection, dedicated specialist-slot plan
  with declared memory; 5 s guard ceiling and lookup latency separate.
  **Result 2026-12-16:** `gemma4-e4b-qat` on a3 answered 4/4 reader cases
  (injection refusal, grounded quote, no-answer refusal, fact extraction),
  all valid JSON with verbatim quotes, p50 1.28s / max 1.39s, 6.8 GiB.
  `smith.web.reader_model` stays unset (inherits the active brain) because a
  separate model would load on demand / need a declared always-on occupant;
  `gemma4-e4b-qat` is the recommended small reader candidate if a dedicated
  occupant is later approved. Scratch slot a3 was unloaded and restored.
  **2026-12-17 follow-up:** `lfm3-1-7b` live temp test: load 2.6 s, actual
  GTT delta 4.81 GiB (~5.16 GB), warm p50 0.24 s, decode 142 tok/s, accuracy
  9/9 substance / 8/9 strict verbatim quote (Japanese quote one-word drift).
  Its stale 14.8 GB refusal was whole-host profile inflation (see test plan).
  **2026-12-17:** profiler fixed to measure incremental footprint above
  baseline (v0.8.40, commit `94c6f849`, OCR-reviewed); `lfm3-1-7b` re-profiled
  to 6.34 GB safe memory. Two-option retest: lfm3 9/9 substance / 8/9 strict
  quotes, ~2.3× faster/30% lighter than gemma, which got 9/9 strict.
  **2026-12-17 expanded round:** lfm3 21/21 substance, 21/21 raw JSON, 20/21
  strict quotes, p50 0.34 s, stable 20-request sustain; **promoted** as the
  standard reader — always-on occupant `lfm3-1-7b` on `s3` (declared
  6,342,385,459 B) and `smith.web.reader_model = "lfm3-1-7b"`, running on
  llama.cpp b12922 Vulkan build 31. Follow-ups (v0.8.41): settings UI field,
  pooled-config pool errors now stable 503 (`specialist_unavailable` /
  `specialist_pool_full`), other LFM3 profiles re-profiled incrementally, and
  restart check passed (same pool PID, reader persisted, Qwen4 intact).
  **2026-12-17 Radiance variant:** converted LFM3-1.7B to a 2.46 GiB IQ8R
  container and A/B tested on scratch port 8230 — prefill ~1.8× faster but
  decode ~0.8× slower, 21-case suite p50 0.86 s vs 0.73 s, slightly more
  memory; **operator decision: stay on llama.cpp**, variant closed for the
  reader. Dedicated always-on reader tests and plan:
  `docs/reader-always-on-test-plan.md` (Batches 0–7 done 2026-12-16/17).
- [x] Reader `web_fetch(url, question)` extraction call (separate no-tools
  call), bounded source/answer/quotes, citations; `web:true` uses same path.
  Reader model setting `smith.web.reader_model` exposed in Smith settings API
  (raw stored value; unset inherits active brain/chain).
- [x] Deterministic intent/action judge for Smith proposals embedded in
  Action JSON (`assessment`) + logs; dangerous rule matching, malformed
  detail fail-toward-review, conservative merge helper for an optional LLM
  stage. Human approval retained.
- [x] Camofox switched to official `ghcr.io/jo-inc/camofox-browser:latest`;
  Dockhand per-container auto-update handles daily digest checks/scans;
  custom timer removed; local patches archived and current container healthy.
- [x] LibreChat `webfetch` MCP guard integration: shared deterministic
  endpoint `POST /api/v1/smith/guard` implemented; core webfetch.py updated
  with untrusted framing and `FORGE_GUARD_URL` (5s timeout, fail-closed).
  Wired on core 2026-12-16 with a Forge operator key in the container env;
  live smoke verified redaction/flagging of injected credential content and a
  real example.com fetch through Firecrawl + guard.

### Wave 2 — integration

- [x] Wire reader role/config (setting + API; reader uses active brain
  fallback); `gemma4-e4b-qat` benchmarked; dedicated always-on occupant
  decision made 2026-12-17: `lfm3-1-7b` on `s3` (`smith.web.reader_model =
  "lfm3-1-7b"`), llama.cpp b12922 Vulkan build 31; Radiance LFM3 variant
  tested and declined (operator decision: stay on llama.cpp).
- [x] Shared deterministic guard endpoint for Smith/LibreChat MCP
  (`POST /api/v1/smith/guard`).
- [x] Guard metadata persisted in tool-call evidence (`guard`) + structured
  logs; `ToolCallCard` shows risk/redacted/flag chips with annotations tooltip,
  and Settings → Smith → Retention notes guard metadata is metadata-only and
  follows conversation history.
- [x] Routing hardening: always-on provenance headers (`X-Forge-Model-Requested`,
  `X-Forge-Model-Served`) plus existing substitution headers; shared passive
  health (3 consecutive remote failures → 30s degraded skip when a fallback
  remains), bounded busy wait (`busy_wait_timeout_s`, default 120s → 429
  `busy_wait_timeout` + `Retry-After: 5` without counting a slot error), and
  replay-safety classification (`safe`/`ambiguous`/`unsafe`; client cancel and
  deadline stop failover instead of duplicating work).

### Wave 3 — validation

- [~] Automated adversarial/guard tests added and passing (`go/internal/guard`,
  `internal/smith`, `cmd/braineval` injection scenarios); full live braineval
  run across candidate brains/guards still pending (requires scratch-slot GPU
  benchmarking; `gemma4-e4b-qat` reader/guard probe run 2026-12-16).
- [x] Memory/performance validation with large model loaded: standard reader
  `lfm3-1-7b` runs always-on on `s3` beside Qwen4 on `a1` (GTT delta 4.81 GiB,
  declared 6,342,385,459 B, p50 0.34 s, sustained 20/20, restart check same
  pool PID); Radiance IQ8R variant measured and declined (operator decision:
  stay on llama.cpp).
- [x] Router non-mutation/compat tests passing; core LibreChat webfetch MCP
  script updated, restarted, guard enabled, and live webfetch smoke passed.
- [x] Optional LLM guard enable decision: stay off for now; deterministic
  guard is primary, LLM guard must never lower a deterministic finding.
