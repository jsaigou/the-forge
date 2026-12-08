# A catalog build row names an address, not bytes: in-place engine rebuilds and the fit-gate tuple

Status: **proposed (drafted 2026-12-06 from the Radiance 2.x deploy of `654e3f78`); awaiting the
operator's acceptance.** Nothing here needs a code, schema or deploy change to take effect — it is a
convention plus the documentation that already records it (`docs/adding-a-model.md` "Moving an
existing config to a different build", `docs/pitfalls.md`).

Builds on [ADR-0020](0020-catalog-and-operations-api-contract.md) (F8: the guarded build write API)
and [ADR-0033](0033-radiance-2x-yaml-launch.md) (the build row's `launch_env` is how a 2.x engine
finds its home).

## Context

A build row is `(id, engine_id, name, binary_path, backend, launch_env, reason, retired)`. The
directory it points at holds the engine binary and its whole runtime: `bin/`, `radiance_home/`
(kernels, architectures, quantizers, resource bundles). Nothing in the row or in the database
records *which bytes* are there.

The fit gate measures the other half. A `safe_memory_bytes` benchmark is stored against a tuple
(`benchmarks.tuple_json`), and the gate admits a load only when a benchmark exists for the exact
tuple:

```json
{"build_id":33,"variant_id":65,"weight_artifact_id":80,"n_ctx":1048576,
 "args":["--kv-cache-dtype i8","--max-num-seqs 4","--ngram-placement disk",
         "--num-speculative-tokens 2","--tp 1"]}
```

`build_id` is in there deliberately: a different engine version can plan KV, carve scratch or place
weights differently, so the measured footprint belongs to the engine build as well as to the
container and flags.

On 2026-12-06 that collided with a routine rebuild. A two-line schema fix and a host-side array
change went into `libhalo` and one architecture plugin; the container, the flags and `n_ctx` were
untouched. The obvious move — register the rebuilt engine as a new build and repoint config 91 at
it — was tried and refused:

```
POST /api/v1/load -> 409 wont_fit
```

because the tuple's `build_id` moved from 33 to 34 and no benchmark exists for 34 (reproduced; the
new row was retired and deleted). Re-measuring would have produced the same number by construction —
`safe_memory_bytes` is a function of the container, `n_ctx` and the flags — at the cost of an
exclusive-host measurement session, and the engine would have been down for it.

So there is a real gap: the design has no way to say "this rebuild cannot move the footprint", and
no way to say afterwards which bytes served a request.

## Decision

1. **A build row is an address.** `(id, binary_path, launch_env, backend)` name *where* the engine
   lives and *how* to start it; the id does not identify bytes. Content provenance goes in `reason`:
   the engine commit, and the `sha256` of the binary plus every shared library the launch loads.

2. **A rebuild that cannot move the footprint updates the build's directory in place** and keeps the
   id, the config, and the benchmark. "Cannot move the footprint" means, all at once: same engine
   kind, same container, same `n_ctx` and flags, same plugin set, and no change to KV planning,
   scratch sizing or placement. The operator writes that assertion and the hashes into `reason`, and
   leaves the previous contents on disk.

3. **Any rebuild that could move the footprint gets a new build id and a fresh measurement.** Never
   copy an old `safe_memory_bytes` into a new tuple: a benchmark is a record of a measurement that
   happened, not a value to be filled in.

4. **The previous contents stay until the new ones have served.** Copy the new directory beside the
   old one, swap them, reload, drive a real request through a0, and only then delete the backup
   (`<build>-backup-<tag>`, tag = the old commit or date). Rollback is the reverse swap plus a
   reload; the id and tuple are never part of it.

5. **Verify the process, not the catalogue.** After the reload,
   `grep -o '/opt/[^ ]*\.so' /proc/<pid>/maps | sort -u` must name the expected paths under the
   build directory, and each file's `sha256` must match what `reason` records. `forge status`,
   `/health` and one a0 request complete the check. The catalogue cannot answer this question today,
   so it must not be treated as if it can.

6. **The measurement's validity is the operator's to assert, and the load is the only check.** An
   in-place update that quietly *did* change the footprint shows up as swap use or an OOM on the
   slot, not as a refused load. A rebuild whose footprint is uncertain is a case for (3).

## Consequences

- The 75 GiB measurement for the 4×1M Qwen4 tuple (benchmark 137) survives routine engine rebuilds,
  and a bad rebuild is rolled back by moving a directory rather than by re-measuring.
- One procedure covers any engine whose runtime is fully described by a path — Radiance 1.17 and
  2.x, and a hand-built llama.cpp tree.
- **The database cannot prove, retroactively, which bytes served a given request.** The mitigation is
  `reason` (hashes), the backup directory (the old bytes) and `audit_log` (who and when). That is
  adequate for a single-operator host and weak for a fleet or an audit.
- An in-place update is a mutable artifact: a crash mid-copy leaves a half-written build. The
  copy-then-swap in (4) bounds the window; the symlink form below removes it.
- The assertion in (2) is human judgement. The gate will not catch a footprint regression, and
  nothing today compares a measured value with what a slot actually used after the fact.

## Follow-ups (none of them required for the decision to hold)

- **Record contents at launch.** `forge slot-exec` already writes the launch row; have it also
  capture the `sha256` of the binary and every plugin it resolves, into a `build_contents` record
  (or a `slot_launches.contents_sha256` column). Then "what served this request" is a query, not a
  convention. Needs a migration and a deploy.
- **Prefer the symlink form for the swap.** Point the build's `binary_path` at a stable path that is
  a symlink to `build-<tag>`, so an update is one atomic `rename(2)` and rollback is repointing it.
  `buildguard.CheckBinary` resolves symlinks and accepts a link whose target is under an allowed root
  (`go/internal/buildguard/buildguard.go:59-72`), so this should pass the guard; the `launch_env`
  path check against symlinks was **not** verified. Worth adopting once it is.
- **Consider keying the tuple on content** rather than `build_id` (the hash from the first bullet).
  That is the clean long-term shape, but it invalidates every stored benchmark or needs them
  re-keyed, so it is not a same-day change.

## Alternatives considered

- **New build id + copy the benchmark value.** Rejected: it records a measurement that never
  happened. Whatever checks the database later would be reading a number nobody stood behind.
- **New build id + re-measure.** Correct, and still the rule for (3). Rejected *for a rebuild that
  cannot move the footprint*: it costs an exclusive measurement session to re-derive a value that is
  fixed by the container, and it takes the engine down to do it.
- **Never rebuild in place; every engine change is a new build + measurement.** Rejected: it puts a
  measurement session on every routine engine rebuild and blocks a slot that was serving a minute
  earlier, which invites exactly the shortcut (editing the build path by hand) this ADR is meant to
  replace with a stated rule.
- **Drop `build_id` from the fit tuple.** Rejected for now: the tuple needs *something* that pins the
  engine version, and the content hash that would do it properly does not exist yet (follow-ups).

## Not decided here

Whether `reason` is the right home for hashes (a structured field would be better; this ADR keeps
the convention because `reason` already carries provenance and needs no migration), and whether build
rows should be made immutable by policy (retire instead of edit) once content is recorded.
