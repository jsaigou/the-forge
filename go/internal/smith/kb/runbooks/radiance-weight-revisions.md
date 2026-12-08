ref: runbook:radiance-weight-revisions
doc: runbook
slug: radiance-weight-revisions
title: Which revision of a Radiance weight file is served (radiance_artifacts, radiance_artifact_hash, smith.artifact_revisions)
category: storage
source: hand-authored runbook (2026-12-02) from go/internal/smith/checks_artifacts.go, docs/smith-radiance-coverage-plan.md, progress.md

Use this when `radiance_artifacts` warns, or after a `.rad` file is replaced, re-downloaded or repaired.

**Why size is not enough.** Two revisions of one `.rad` can be the same size: the Q2_0 fix for Flash-Next rewrote tensors in place, revision 1 (`flash-size.rad`, sha256 `6b0887a7…`)
became revision 2 (`flash-size-q20fix.rad`, `27fadd11…`), and config 81 served revision 1 for a while after the fixed file was on disk (`progress.md`, "Flash-Next moved to the
fixed container"; comparison plan `docs/radiance-poc/flashnext-q20fix-plan.md`). Only a hash tells them apart.

**Two checks, on purpose** (`go/internal/smith/checks_artifacts.go`):

- `radiance_artifacts` (scheduled, slow sweep): for each weight file of a Radiance config it checks the file exists, has the catalog's size, and, from a *cached* hash, matches the
  catalog `sha256` and is not on the operator's superseded list. It never reads file contents. Relative catalog paths are resolved under the models directory by the same rule the
  registry and engine use (`config.Paths.ResolveModelPath`). A cached hash counts only while the file's size and modification time are unchanged; a changed file reads as "not
  hashed", never as its old revision.
- `radiance_artifact_hash` (manual only): hashes every Radiance weight file with no valid cached hash, saving after each file, then judges. It reads each file end to end
  (about 137 GB for the four files on ForgeHost on 2026-12-02), so run it when the host is idle: no slot loading, no long prefill. It is sequential, hands pages back to the kernel as it goes,
  and does not record a hash of a file that changed while being read.

**The superseded list is operator knowledge, never seeded by code:**

```
forge config set -db /var/lib/forge/forge.db smith.artifact_revisions \
  '[{"sha256":"6b0887a7","status":"superseded","replacement_path":"<path>","note":"<why>"}]'
```

A `sha256` prefix shorter than 8 hex characters, or a status other than `superseded`, is ignored (a short prefix would match everything). The hash cache is `smith.artifact_hashes`;
Smith writes it, do not edit it by hand.

**When it warns:** "does not exist" / "is N bytes, the catalog says M": the file is missing, partial or replaced, so re-fetch it or fix the catalog row, then run `radiance_artifact_hash`.
"has sha256 X, the catalog says Y": the file is not what the catalog row recorded (corruption, or an unrecorded replacement). "serves superseded revision": a config serves a revision the operator marked
replaced; the message names the replacement. **Switching a config to the replacement is a separate, operator-approved catalog change with its own quality comparison; this check only reports.**
