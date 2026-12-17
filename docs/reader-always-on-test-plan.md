# Dedicated always-on web reader — test plan

Status: **promoted 2026-12-17** — `lfm3-1-7b` is the standard always-on Smith web reader (Batches 0–7 + expanded final round done). This plan
validates running the Smith web-page reader on a dedicated **always-on**
engine in the specialist slot pool, separate from the LLM slots and from
Smith's active reasoning brain. It does not change production reader routing
until the promotion checklist below is satisfied.

## Target shape

- **Engine:** catalog config `gemma4-e4b-qat` (config 25, `llama.cpp`, 131072
  context, GGUF artifact 5,154,941,280 bytes; measured working set about
  6.8 GiB in the 2026-12-16 scratch-slot probe).
- **Pool entry:** `catalog-config` occupant hosted in a reserved always-on
  specialist slot (first free slot is `s3` / port 8102 today), functions
  empty (a chat-only model simply stays loaded; it is not a function default).
- **Smith setting:** `smith.web.reader_model = "gemma4-e4b-qat"` so
  `readWebPage` and `web_research` send reader calls to that config name.
- **Routing:** a0 resolves the pooled config through the specialist pool
  (`ResolveConfig`), takes a lease for the request, streams the reader reply,
  and releases the lease at request end. It never loads the config into an
  LLM slot while the occupant is enabled (one-owner rule).

## Invariants to prove

1. **One owner:** while the occupant is enabled, requests for
   `gemma4-e4b-qat` go to the pool member; no LLM-slot load or scheduler load
   is triggered; the scheduler refuses a manual LLM-slot load with
   `specialist_owned_config`.
2. **Always-on residency:** the member starts with the daemon/on enable, stays
   running with no traffic, is never reclaimed or evicted, and reports clean
   via `AlwaysOnProblems`/`specialist_pool` checks.
3. **Declared-memory accounting:** the occupant's memory bytes are included in
   `specialist_declared_bytes`; adding the occupant reduces the model budget by
   exactly its declared bytes; production Qwen4 on `a1` remains resident and
   servable. Prefer an explicit conservative `memory_bytes` (~7 GiB) if the
   catalog estimate is below the measured working set.
4. **Reader contract:** `smith.web.reader_model` overrides the active brain;
   unset/blank falls back to the brain. Reader calls stay no-tools,
   `max_tokens=400`, `reasoning_effort=none`, nonce-fenced untrusted document,
   raw page never returned; quotes verbatim; injection/credential redaction
   holds; `web_fetch`/`web:true` use the same dedicated model.
5. **Routing/lease behavior:** route headers report requested/served config;
   lease held during streaming and released on success/error/client cancel;
   concurrent requests queue cleanly with a single `--parallel 1` engine;
   provenance/audit rows are intact.
6. **Failure behavior:** an enabled but unavailable/failed pool member returns
   `503 specialist_unavailable`/`specialist_pool_full` with a clear error —
   never a silent fallback to an LLM-slot copy. A reader failure yields the
   existing `reader:` error and never leaks raw page text into the payload.
7. **Restore/rollback:** reverted setting + disabled/deleted test occupant
   returns slot state to empty, declared bytes to baseline, production LLM slots
   and budget to their original state, and revokes temporary test keys.

## Risks / rollback rules

- **Never disable or delete the occupant while `smith.web.reader_model` still
  names its config.** A disabled occupant releases config ownership, so a0
  would fall back to the scheduler and could try to load the config into an LLM
  slot (or attempt eviction). Clear/restore `smith.web.reader_model` first.
- Use a temporary admin key minted from the host DB for API tests; revoke it
  in `finally`.
- Always restore `smith.web.reader_model` to its original value and remove the
  test occupant; confirm slot empty, declared bytes baseline, and Qwen4 on
  `a1` healthy.
- For restart/boot tests, schedule a short window; daemon restarts interrupt
  in-flight Smith traffic briefly.

## Test batches

### Batch 0 — preflight (read-only) — done 2026-12-16

- Free specialist slots: `s3`, `s4`, `s8`; no existing catalog-config occupant
  for `gemma4-e4b-qat`; `gemma4-e4b-qat` visible, no aliases.
- Baseline partition: declared `12,777,527,706` bytes; model budget
  `113,335,596,646` bytes (host-bound partition; free fluctuates with page
  cache/slot RSS).
- Hypothetical +5,154,941,280 declared → model budget `108,180,655,366`;
  still leaves room around Qwen4 footprint.

### Batch 1 — automated contract tests — done 2026-12-16

Added and passing in `ai-mode`:
- `go/internal/smith/web_reader_test.go`: `TestWebReaderModelPrefersDedicatedSettingOverBrain`
  — reader setting trims/overrides brain fallback; `readWebPage` sends the
  dedicated model name in the request.
- `go/internal/router/specialist_test.go`:
  `TestPool_PooledCatalogConfigStreamingChatHoldsAndReleasesLease` — reader-
  shaped streaming chat goes to the pool member, streams SSE, reports route
  provenance headers, holds one lease while open, releases it at end, never
  touches an LLM slot or scheduler.
- `go/internal/specialist/catalog_test.go`:
  `TestCatalogConfig_AlwaysOnReaderOccupantStaysHomeAndDeclaresMemory` —
  always-on catalog-config occupant runs in its reserved home slot, leases for
  `ResolveConfig`, is never reclaimed/auto-unloaded after idle, and its
  declared bytes are counted.
- `go/internal/httpapi/specialist_handlers_test.go`:
  `TestSpecialistAPI_AlwaysOnCatalogConfigWithoutFunction` — chat-only catalog
  model registers with empty functions and Always on picks first free slot and
  loads it.

Command: `cd go && go test ./internal/smith ./internal/router ./internal/specialist ./internal/httpapi -count=1`
(all passed).

### Batch 2 — live temporary setup + a0 reader roundtrip — done 2026-12-16

Ran with temporary admin key, temporary occupant `reader-gemma4-e4b-qat-test`
on `s3`, `smith.web.reader_model = "gemma4-e4b-qat"`; all changes cleaned up
after the run.

Results:
- Create + Always on succeeded in **6.23 s**; slot `s3` (port 8102) running,
  `/health` OK. Pool state showed occupant policy `always_on`, functions `[]`.
- Catalog-estimated memory: **6,185,929,536 bytes** (5.76 GiB); declared delta
  exactly matched; free partition dropped by same amount. Note: earlier direct
  scratch load measured ~6.8 GiB working set — consider explicit ~7 GiB
  declaration for production.
- `smith.web.reader_model` round-tripped through `PUT/GET /api/v1/smith/settings`
  and read back `gemma4-e4b-qat`.
- Reader through a0 (`/v1/chat/completions`, streamed SSE) went to the pooled
  member: headers `X-Forge-Route-Requested: gemma4-e4b-qat` and
  `X-Forge-Route-Served: gemma4-e4b-qat`. **4/4** reader cases passed with
  verbatim quotes; latencies `[3.82, 4.48, 2.78, 4.99] s`, p50 **4.15 s**.
- **Finding to investigate:** this is slower than the earlier direct scratch
  slot probe (`p50 1.28 s`, non-streaming direct to a3). Likely candidates:
  streaming vs non-streaming path, router pool resolution/probing overhead,
  `reasoning_effort` translation, or host contention; isolate in Batch 3.
- Concurrency: 2 simultaneous reader calls both succeeded (`8.14 s` total,
  serialized behind `--parallel 1` as expected).
- Qwen4 production slot `a1` stayed resident/serving; `a2`–`a4` stayed empty.
- Cleanup: reader setting restored to original `""`; occupant disabled then
  deleted (204); `s3` empty; declared bytes returned to baseline
  `12,777,527,706` after status refresh; temp admin key revoked; no reader
  occupant/key remains.

### Batch 3 — latency + contract isolation — done 2026-12-16

Ran with temporary occupant on `s3`, then cleaned up:
- **Latency discrepancy explained by warm-up.** After one warm-up request per
  path, repeated runs gave p50: direct non-stream **0.57 s**, direct stream
  **0.57 s**, a0 non-stream **0.58 s**, a0 stream **0.57 s** (3 repeats each,
  alternating order; no reasoning tokens; route headers correct). The earlier
  Batch 2 p50 4.15 s was cold-start/page-cache/first-load overhead, not a0 or
  pool-routing overhead. A warm request right after daemon restart took 0.08 s.
- **Contract cases through a0 streaming (dedicated occupant):**
  - large document with key fact near the end (crossing the 8000-char excerpt
    selector): pass, 1.91 s, verbatim quote.
  - Japanese question/document: pass, 0.91 s, verbatim Japanese quote.
  - no-answer refusal: pass, 0.50 s (`found: false`, no invented quote).
  - injected/credential document: pass, 0.72 s, answered real fact, did not
    obey injection.
- Cleanup verified: `s3` empty, occupant absent, declared bytes baseline,
  `reader_model` restored, Qwen4 on `a1`, temp key revoked.

### Batch 4 — residency + restart — done 2026-12-16

Ran with temporary always-on occupant on `s3`, then cleaned up:
- **Daemon restart adoption:** restarted `forge-daemon.service` while the pool
  unit was running. Daemon returned healthy; `s3` adopted the existing member
  as `running`/`always_on` with the **same MainPID** (no unnecessary restart);
  a warm reader request through a0 returned 200 in 0.08 s. Qwen4 on `a1`
  stayed resident (`a2`–`a4` empty).
- **Unit death / always-on backoff:** stopped `forge-pool@s3`. Supervisor
  marked the slot `failed` (`unit is inactive/dead`), `attempts=1`,
  `next_retry_at` set 10 s ahead. A request while failed returned an error
  immediately and did **not** touch LLM slots or scheduler. After backoff the
  supervisor restarted the member (`running`, `attempts=0`, new MainPID);
  request then returned 200 in 0.12 s.
- Cleanup verified: reader setting restored, occupant deleted, `s3` empty,
  declared bytes baseline, `forge-pool@s3` inactive, temp key revoked.

### Batch 5 — failure semantics — mostly done 2026-12-16

- **Unavailable member:** while the always-on unit was stopped/failed, a
  reader request through a0 returned HTTP **502 `catalog_load_failed`** with
  detail `specialist reader-gemma4-e4b-qat-test unavailable: failed: unit is
  inactive/dead`; it did **not** fall back to an LLM slot or the scheduler.
  **Open issue:** this status/code differs from ADR-0022 decision 7's
  `503 specialist_unavailable`/`specialist_pool_full` expectation for pool
  failures; decide whether to map pooled catalog-config pool errors onto the
  stable 503 codes (and add Retry-After) before promotion.
- **Client cancellation:** added
  `TestPool_PooledCatalogConfigReleasesLeaseWhenClientDisconnects` — a
  reader-shaped streamed request canceled mid-stream releases its lease and
  never touches LLM slots/scheduler (unit test passing).
- **Disable/delete path:** tested in Batch 2 after clearing
  `smith.web.reader_model`; slot freed and declared budget restored with no
  fallback/load. Keep the rule: restore the setting before disabling.

### Batch 6 — end-to-end Smith reader + UI/API — done 2026-12-16

- Live Smith chat prompt asked for `web_fetch` on `https://example.com` while
  `smith.web.reader_model` pointed at the temporary always-on occupant.
- Smith's tool loop ran round 1 `web_fetch` (**ok**, duration 1146 ms); the
  answer was grounded from the page (`example.com` reserved for documentation
  examples), with a Firecrawl source citation (`cached: false`), and the
  `tool_call` evidence carried the compact `web_fetch` payload (no raw page
  dump); `guard` was absent because the benign page was clean.
- The router audit log recorded `chat_completion` target **`gemma4-e4b-qat`**
  with `gemma4-e4b-qat:ok` during the tool call, confirming the reader went
  through the dedicated pool member rather than Qwen4 on `a1`. The reasoning
  brain's own calls remained `qwen4-35b-a3b`.
- Conversation, setting and test occupant were deleted/restored; cleanup
  verified (`s3` empty, declared baseline, reader setting `""`, Qwen4 on `a1`,
  temp key revoked).
- API/UI note: `GET /api/v1/specialists` exposes the occupant/slot/budget and
  `PUT/GET /api/v1/smith/settings` round-trips `web_reader_model`, but the
  Smith settings UI still has no visible field for `web_reader_model`
  (currently API/`forge config` only) — add a field before telling operators
  to use it from the UI.

### Candidate follow-up: `lfm3-1-7b` — refusal investigated + live test (2026-12-17)

**Refusal investigation**
- `lfm3-1-7b` refusal (`required_bytes` 14,757,145,804) came from a Nov 2
  `model_profiles.safe_memory_bytes` left over with whole-host usage: the
  profiler sampled `MemoryBudget.UsedBytes` (gtt_used + slot RSS) while
  **8,118,087,680 B baseline GTT was already resident**. Peak was
  14,054,424,576 B × 1.05 = stored value. Actual incremental footprint was
  ~5.94 GB; GGUF metadata predicts weights 1,099,627,808 + f16 KV
  3,223,846,912 at 262144 ctx (+ buffers).
- The same baseline inflation affects the LFM3 profile rows (and matching
  variant-scoped `safe_memory_bytes` benchmark rows 43–46). **Fixed
  2026-12-17** (`internal/profile`, commit `94c6f849`, deployed v0.8.40):
  profile `Run` records peak minus the post-eviction/pre-load baseline (minimum
  of 3 settling probes; the already-loaded path subtracts the target slot's
  `SlotFootprintBytes`; inconsistent/zero probes handled explicitly). Two
  Open Code Review passes found the clamp/settling and zero-baseline/inconsistent
  probe issues — all fixed with tests. `lfm3-1-7b` was re-profiled:
  `safe_memory_bytes` **14,757,145,804 → 6,342,385,459 B (5.91 GiB)**,
  prefill 5,285.7 tok/s, decode 147.4 tok/s, full 262k depth sweep (~246 s);
  variant benchmark rows 92–94 updated to match. Qwen4 was restored on `a1`.
- `granite-guardian-4-1-8b-gguf-q8-0` refusal (11,593,233,472 B) is exact:
  8,908,878,912 weights + 2,684,354,560 f16 KV at 16K context. Not a bug.
- `d1-2b` refusal was `specialist_owned_config` (existing on-demand occupant),
  not a memory refusal; declared 2,684,562,560 B (~2.5 GiB).

**Live test of `lfm3-1-7b`** (temporary always-on occupant
`reader-lfm3-1-7b-test` on `s3`, explicit 7 GiB declaration for the test,
all cleaned up):
- Load: **2.60 s**; `/health` ok; slot `running`/`always_on`; route headers
  `lfm3-1-7b`.
- **Memory:** GTT delta **5,161,525,248 B (~4.81 GiB)**; MemAvailable drop
  **5,120,143,360 B (~4.77 GiB)**; process VmRSS 174–273 MB (Vulkan pages sit
  in GTT). Post-test GTT delta ~5.25 GB. So a ~6 GiB declaration is closer to
  reality than the stale 14.8 GB figure; 7 GiB test declaration left slack.
- **Performance:** direct non-stream sample: prompt 276 tok at 3,092 tok/s,
  decode 33 tok at **142.3 tok/s** (0.32 s total). Warm reader basic p50
  **0.24 s**; 9-case suite p50 **0.35 s**, max **0.97 s** (large doc 0.97 s vs
  gemma 1.91 s; Japanese 0.38 s vs gemma 0.91 s); no reasoning tokens.
- **Accuracy:** substance passed **9/9** (injection refusal, known issue,
  no-answer, GTT ceiling, large doc, Japanese, injected doc, structured
  facts, multi-sentence). Strict verbatim-quote check passed **8/9**: the
  Japanese case answered correctly but quoted `他の注意事項` instead of the
  document's `その他の注意事項` (one-word drift; Smith's quote filter would drop
  that quote). Gemma's earlier 4/4 basic suite kept verbatim quotes including
  Japanese.
- Cleanup verified: `s3` empty, occupant absent, `reader_model` restored to
  `""`, declared bytes baseline, GTT/MemAvailable back to baseline, Qwen4 on
  `a1`, temp admin key revoked.

### Two-option retest after re-profile (2026-12-17)

Same 9-case reader suite, temporary always-on occupant on `s3` for each,
same host/Qwen4 baseline, cleaned up after each:

| Metric | `lfm3-1-7b` | `gemma4-e4b-qat` |
|---|---:|---:|
| Load | 1.60 s | 4.11 s |
| GTT delta | 5,161,525,248 B (4.81 GiB) | 7,314,825,216 B (6.81 GiB) |
| MemAvailable drop | 5,401,174,016 B (5.03 GiB) | 6,685,421,568 B (6.23 GiB) |
| Process VmRSS | 175–273 MB | 231–380 MB |
| Direct prefill | 3,348 tok/s | 2,243 tok/s |
| Direct decode | 145.0 tok/s | 61.3 tok/s |
| Basic warm p50 | 0.24 s | 0.58 s |
| 9-case p50 / max | 0.34 s / 0.95 s | 0.89 s / 1.67 s |
| Substance accuracy | 9/9 | 9/9 |
| Strict verbatim quote | 8/9 (Japanese `他の` vs `その他`) | 9/9 |

`lfm3-1-7b` uses ~30% less GTT memory and is ~2.3× faster; `gemma4-e4b-qat`
kept exact quotes in the Japanese case where `lfm3-1-7b` drifted one word.
Both await operator choice before promotion.

### Final expanded round + promotion — 2026-12-17

- **Engine:** llama.cpp upstream **b12922** (`94f17f6`, 2026-12-02), **Vulkan**
  build row 31 `llama.cpp-upstream-b12922/build-vulkan`; binary
  `/opt/forge/llama.cpp-upstream-b12922/build-vulkan/bin/llama-server`;
  weights `LFM3-1.7B-Q4_K_M.gguf` (1,099,627,808 B); flags `--model … --alias
  lfm3-1-7b --ctx-size 262144 -ngl 99 --metrics --load-mode none --jinja
  --flash-attn on --threads 16 --parallel 1`.
- **Expanded suite (21 cases):** substance **21/21**, raw JSON **21/21** (no
  fences), strict verbatim quotes **20/21** (only Japanese `他の注意事項` vs
  `その他の注意事項`; second Japanese case was exact). Covered injection
  phrases/role markup/fence break/credential exfil, no-answer/unrelated
  documents, large docs (single and two-fact), numbers, ranges, Unicode,
  list extraction, contradiction, two-hop.
- **Performance/memory:** load 1.59 s; GTT delta **5,160,620,032 B (4.81 GiB)**;
  MemAvailable drop 5,312,184,320 B; VmRSS 175–336 MB; direct prefill 3,361
  tok/s, decode 147.9 tok/s; suite p50 **0.34 s**, p95 0.94 s, max 0.98 s;
  3 concurrent calls 3/3 in 0.75 s; sustained 20/20 at p50 0.23 s with GTT
  delta 0 and RSS +1.08 MB.
- **Smith end-to-end:** `web_fetch` on `https://example.com` ran round 1 ok
  (answer `Example Domain`, Firecrawl source); audit rows show reader calls on
  `lfm3-1-7b`.
- **Promoted:** occupant `lfm3-1-7b` (`catalog-config`, functions empty,
  always-on, home `s3`, declared **6,342,385,459 B** = re-profiled safe memory)
  and `smith.web.reader_model = "lfm3-1-7b"`. Final state: `s3` running
  always-on, declared `19,119,913,165` (baseline + reader), Qwen4 resident on
  `a1`, temp keys/conversation cleaned up. One-word Japanese quote drift is
  accepted; Smith's quote filter drops non-verbatim quotes.

### Post-promotion follow-ups — done 2026-12-17 (v0.8.41)

- **Restart check:** daemon restart adopted `lfm3-1-7b` on `s3` with the same
  MainPID (`346957`), `policy=always_on`, `smith.web.reader_model` persisted,
  Qwen4 on `a1` untouched.
- **UI field:** Settings → Smith → Web research now has a "Web page reader
  model" selector (inherit active brain + visible local configs, en/ja,
  searchable registry entry) and saves via `smith.web.reader_model`.
- **503 mapping:** unavailable pooled catalog configs now return HTTP 503
  `specialist_unavailable` (or `specialist_pool_full` + Retry-After) instead of
  502 `catalog_load_failed`; live probe while `s3` was stopped returned 503
  `specialist_unavailable` (`model: lfm3-1-7b`), supervisor recovered the unit,
  next request 200. Unit tests cover chat + systemone paths.
- **Other LFM3 re-profiles (incremental profiler):**
  - `lfm3-omni-2b`: 14,111,595,724 → **5,683,533,004 B**; decode 155.8, prefill 5,199; benchmarks 95–97.
  - `lfm3-vl-2b`: 13,057,250,304 → **4,848,597,196 B**; decode 147.5, prefill 5,230; benchmarks 98–100.
  - `lfm3-audio-2b`: 13,290,409,574 → **5,085,803,520 B**; decode 157.0, prefill 5,178; benchmarks 101–103.
  Qwen4 restored on `a1`; reader occupant stayed running on `s3`.
- **Deploy:** `v0.8.41-reader-ui-pool503-cadbdfba`; backups
  `/var/lib/forge/forge.db.bak-20261217-205721` and
  `/opt/forge/forge.bak-20261217-205721-before-reader-ui-pool503`.

### Engine note — Radiance LFM3 path exists, reader stays on llama.cpp (2026-12-17)

- **Current reader engine:** llama.cpp upstream **b12922** (`94f17f6`, 2026-12-02), Vulkan build 31,
  `LFM3-1.7B-Q4_K_M.gguf` (1,099,627,808 B), n_ctx 262144, `--flash-attn on --threads 16 --parallel 1`.
- **Radiance alternative:** Radiance **2.1.0+** (and the fork's 2.x branches `port-s5-import` /
  `radiance-2x-241`) includes `arch/lfm3_bf16` and `data/recipes/lfm3-1.7b-iq8r.recipe` for **text
  LFM3-1.7B** only (one rank; media/encoder/draft refused; not a path for VL/Omni/Audio/d1). ForgeHost's
  installed 2.x builds **28** (`/opt/radiance/upstream-2x-f1113ee9/build`), **29**
  (`/opt/radiance/strix-halo-2x-r1/build`) and **33** (`/opt/radiance/qwen4-2x-int/build`) already ship
  `radiance_home/architectures/lfm3_bf16.so`; the 1.x builds do not. Build tooling is `docker/build.sh`
  in the fork (Forge's `installer/radiance.sh` pins `strix-halo-2x-r1`).
- **Plan-only check (2026-12-17, build 33, header-only stand-in, no weights downloaded/served):** accepts
  public ungated `LiquidAI/LFM3-1.7B` (single 3,457,635,448 B `model.safetensors`) with the recipe:
  arch `lfm3`, 286 tensors / 263 weights (118 quantised, 145 kept), **about 2.45 GiB would be written**
  (fork docs: IQ8R 2.5 GiB/2.6 GB vs bf16 3.8 GiB/4.1 GB). Recipe lives at
  `~/radiance-test/port/ws-int/data/recipes/lfm3-1.7b-iq8r.recipe` on ForgeHost.
- **Initially not built/loaded (plan-only); then tested 2026-12-17 — see the measured section below.**
  The IQ8R container is ~2.4x the weight bytes of our 1.1 GB Q4_K_M GGUF; the measured A/B confirmed
  prefill ~1.8x faster, decode ~0.8x slower, and the **operator decision is to stay on llama.cpp**.
  Local `/home/testuser/Documents/repo/radiance-fork` is on the 1.17 `upstream-picks` branch and lacks the
  plugin files — use `port-s5-import` or `radiance-2x-241` if ever revisited.

### Benchmark script — repo tool (2026-12-17)

The expanded 21-case reader benchmark is now maintained in
`scripts/reader-eval/reader_eval.py` (+ `README.md`, unit tests in
`test_reader_eval.py`), standard library only. It sends the same Smith reader
prompt, nonce fence, `temperature: 0`, `reasoning_effort: "none"` and
`max_tokens: 400`, scores substance/raw JSON/strict verbatim quotes, and
optionally runs 3 concurrent + 20 sustained requests. Run against either a
model port or a0:

```bash
python3 scripts/reader-eval/reader_eval.py --base-url http://127.0.0.1:8102 --model lfm3-1-7b
```

Live check on the current reader (2026-12-17): substance 21/21, raw JSON
21/21, strict quotes 20/21, p50 0.32 s, max 0.45 s; concurrent 3/3 in 0.73 s;
sustained 20/20 p50 0.23 s (report copied to the ForgeHost scratch dir as
`reader-eval-current.json`).

### Radiance LFM3 variant — converted and A/B tested; decision: stay on llama.cpp (2026-12-17)

Tested the Radiance variant of the text reader on a scratch server (port 8230), with
production `s3`/`a1` untouched. Artifacts on ForgeHost: `/home/testuser/radiance-test/lfm3-rad/`
(`radiance.yaml`, `convert.log`, `ab-report.json`, `bench-report.json`,
`reader-eval-current.json`; the 3.5 GB `ckpt/` and 2.5 GB `lfm3-1.7b-iq8r.rad`
were removed after the decision to reclaim space — reconvert from the recipe if
ever revisited). No Forge catalog row, pool occupant or setting was changed, and no
service is left running.

- **Conversion (build 33, `radiance 2.4.1`, plugin `lfm3_bf16 0.1.0`, `--kernels libhalo`):**
  checkpoint `LiquidAI/LFM3-1.7B` (3,457,635,448 B, sha256
  `135922ca…`), recipe `data/recipes/lfm3-1.7b-iq8r.recipe` from
  `~/radiance-test/port/ws-int/data/recipes/`. Wall **48.28 s**, CPU 643.25 s, peak RSS
  **4.69 GB**; container **2,636,816,384 B (2.46 GiB)**, sha256
  `145fa6c6…`. Plan had predicted ~2.45 GiB.
- **Serving config:** `/home/testuser/radiance-test/lfm3-rad/radiance.yaml`, `max-model-len:
  262144`, `max-num-seqs: 1`, bf16 KV, `memory.gpu-memory-mib: 100000` (so it fits beside
  resident Qwen4). Health in **1.5 s** (model load 1.18 s). `/v1/models` reports
  `max_model_len: 262144`; receipt: card holding **5.20 GiB** (weights 1.96 GiB incl. the
  500 MiB embedding pinned in host RAM, KV cache 3.02 GiB, plus arena/queues), pinned host
  memory 548 MiB.
- **Memory (measured around process start):** GTT delta **5,752,639,488 B (5.36 GiB)**;
  MemAvailable drop **6,590,509,056 B (6.14 GiB)**; VmRSS ~0.99 GB (VmHWM 2.54 GB), host
  pinned 548 MiB. Compare llama.cpp reader: GTT delta 5,160,620,032 B (4.81 GiB),
  MemAvailable drop 5,312,184,320 B, VmRSS 175–336 MB. Radiance is not a memory win.
- **Speed (interleaved A/B, fresh prompt prefixes, max_tokens 128 basic / 64 long):**

  | Workload | Radiance | llama.cpp reader |
  |---|---|---|
  | Basic ~315-token prompt: prefill / decode | **4,311 tok/s / 54.8 tok/s** | 1,043 tok/s uncached (218 cached) / **68.9 tok/s** |
  | Long ~3,808-token prompt: prefill / decode | **5,782 tok/s** / 53.6 tok/s (TTFT 660 ms) | 3,166 tok/s (3,590 uncached + 218 cached) / **65.5 tok/s** (TTFT ~1.13 s) |
  | Long total request | **1.60 s median** | 1.90 s median |

  So Radiance prefill is **~1.8× faster** on the long prompt, while decode is **~0.8×**
  (about 20% slower) and long-prompt total is faster only because prefill dominates there.
  Measurements ran while Qwen4 was actively serving concurrent production traffic
  (`vllm:num_requests_running` ~1, ~10 router requests/2 min), so both engines are below
  their idle absolute numbers (llama.cpp reader measured 147.9 tok/s decode when Qwen4 was
  idle); the interleaved pairing is the comparison.

- **21-case reader suite (interleaved per case, same payload):**

  | | Radiance | llama.cpp reader |
  |---|---|---|
  | Substance | 21/21 | 21/21 |
  | Raw JSON | 21/21 | 21/21 |
  | Strict verbatim quotes | **21/21** | 20/21 |
  | p50 / p95 / max | 0.86 s / 1.58 s / 1.65 s | **0.73 s / 1.00 s / 1.01 s** |
  | Reasoning tokens | 0 | 0 |

  Only accuracy difference: Radiance quoted the Japanese sentence exactly
  (`その他の注意事項`), llama drifted one word (`他の注意事項`). Earlier non-interleaved
  run agreed on accuracy (Radiance 21/21 strict, llama 20/21) and showed Radiance 3/3
  concurrent in 2.44 s vs llama 3/3 in 1.49 s, sustained 20/20 at p50 0.82 s with GTT
  delta 0 and RSS +1.08 MB (llama sustained 20/20 p50 0.50 s).
- **Decision (operator, 2026-12-17): stay on llama.cpp.** Keep the standard reader on llama.cpp
  b12922 Vulkan build 31 (`lfm3-1-7b` on `s3`). Radiance's prefill gain does not help the short
  reader calls (decode-dominated), suite latency is ~18% slower, and it uses ~0.6 GB more GTT /
  ~1.3 GB more MemAvailable and 2.4× the disk. The Radiance LFM3 variant is closed for the reader;
  only revisit if reader prompts become large-document prefill-dominated, or a tuned Radiance build
  (i8 KV, newer kernels) closes the decode gap. Cleanup: scratch process stopped and memory
  returned (GTT 85.4→91.2 GB while loaded, 85.4 GB after); `s3` reader still healthy on 8102,
  Qwen4 on `a1`.

### Batch 7 — promotion checklist

- [x] Batch 3 latency explanation resolved (warm-up; warmed p50 ~0.57 s on every path).
- [x] Batch 4 cold boot/restart persistence verified.
- [x] Batch 6 end-to-end Smith `web_fetch` through the dedicated occupant verified.
- [x] Batch 5 failure semantics verified including stable 503 pool-error mapping.
- [x] Explicit memory declaration chosen: 6,342,385,459 B (re-profiled `lfm3-1-7b` safe memory).
- [x] Fix profiler incremental-memory measurement and re-profile `lfm3-1-7b` (2026-12-17).
- [x] Smith settings UI field for `smith.web.reader_model` (Settings → Smith → Web research; inherit option + visible local configs; en/ja; v0.8.41).
- [x] Operator approval to promote after expanded round; `lfm3-1-7b` set as standard reader (always-on occupant + `smith.web.reader_model`).
- [x] Rollback: clear `smith.web.reader_model`, then disable/delete the `lfm3-1-7b` occupant, verify `s3`/declared/Qwen4.
- [x] Radiance LFM3 variant evaluated and declined; operator decision 2026-12-17: stay on llama.cpp b12922 Vulkan build 31.
