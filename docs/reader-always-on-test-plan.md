# Dedicated always-on web reader — test plan

Status: **started 2026-12-16** (plan + Batch 1 and first live roundtrip). This plan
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

### Batch 3 — latency + contract isolation (next)

- A/B the same reader payload direct to pool port 8102 vs through a0, and
  non-stream vs stream, capturing token usage/reasoning output.
- Compare `gemma4-e4b-qat` on specialist slot vs direct scratch LLM slot; check
  whether router reasoning translation or `stream` accounts for 4.15 s vs
  1.28 s.
- Large-document truncation (`webReaderSourceChars=8000`), Japanese question,
  no-answer refusal, injection/credential fenced document, and reader error
  path (raw page not returned).
- Verify `web:true` concurrent reader path and `web_fetch` tool with the same
  dedicated setting.

### Batch 4 — residency + restart (after Batch 3)

- Leave an always-on test occupant enabled through one daemon restart; verify
  background start at boot (smallest first), slot `running`, no manual action.
- Simulate member failure/restart backoff if safe; verify `always_on` stays
  reserved, `specialist_pool`/Smith check reports problems, and retries follow
  backoff.
- Verify no eviction under LLM load pressure and that declared budget keeps
  Qwen4 load feasible.

### Batch 5 — failure semantics (after Batch 4)

- While occupant is enabled, stop/fail its unit and send a reader request:
  expect clear `503 specialist_unavailable` (or `specialist_pool_full`), no
  fallback to LLM slot, no eviction of Qwen4.
- Client cancellation/timeout mid-stream: lease released, slot returns to idle.
- Disable path only after restoring `smith.web.reader_model`; verify no
  accidental scheduler fallback/load.

### Batch 6 — end-to-end Smith reader + UI/API

- Exercise actual Smith `web_fetch` / `web:true` with `smith.web.reader_model`
  pointing at the dedicated occupant and confirm tool payload citations,
  guard metadata, and logs.
- Confirm Engines tab reflects occupant/slot/budget; note whether Smith
  settings UI should expose `web_reader_model` (currently API/config only).

### Batch 7 — promotion checklist

- [ ] Batch 3 latency explanation resolved (or accepted).
- [ ] Batch 4 cold boot/restart persistence verified.
- [ ] Batch 5 failure semantics verified.
- [ ] Explicit memory declaration chosen (~7 GiB recommended).
- [ ] Operator approval to keep dedicated always-on reader occupant enabled
      and set `smith.web.reader_model = gemma4-e4b-qat` in production.
- [ ] Rollback steps documented: clear reader setting first, then disable/delete
      occupant, verify budget/slots/Qwen4.
