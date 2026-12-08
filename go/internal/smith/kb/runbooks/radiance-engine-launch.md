ref: runbook:radiance-engine-launch
doc: runbook
slug: radiance-engine-launch
title: How a Radiance engine is launched (slot_launches row, slot-exec shim, 2.x YAML) and what drifts
category: slots
source: hand-authored runbook (2026-12-02) from docs/adr/0026-radiance-engine-and-generic-slot-launch.md, docs/adr/0033-radiance-2x-yaml-launch.md, go/internal/smith/checks_launch.go

Use this when a Radiance slot will not start, restarts every 10 s, or `slot_launch_matches_process`, `slot_launch_matches_catalog` or `launcher_matches_embedded` report drift.

**The launch is a database row, not a script or an env file** (ADR-0026). The engine manager writes one `slot_launches` row per slot (executable, argv, environment,
port, `spec_hash`, `generation`, `armed`) while the slot's unit is inactive, then starts the unit. The unit runs the shim
`/usr/local/lib/forge/start-aN.sh`, which is three lines: `exec /opt/forge/forge slot-exec aN` (`go/internal/smith/launchers/start-a1.sh`). `slot-exec` reads the row
through a read-only connection, checks the executable lies under `catalog.build_roots`, and `exec`s it, so the engine becomes the unit's main process
(ADR-0026, "forge slot-exec"). The old `/etc/sysconfig/forge-aN-env` and `-args` files are no longer written or read; stale copies are inert
(`CLAUDE.md`, "Deploying"). Never edit them to change a launch, and never hand-start an engine: a disarmed row makes `slot-exec` refuse (exit 75).

**Pool engines launch the same way.** A pool member whose engine kind is Radiance runs `start-pool.sh` kind `catalog-launch`, which runs exactly
`/opt/forge/forge slot-exec <slot>` (`systemd/start-pool.sh`, branch `catalog-launch`; ADR-0029, "Option A as built"). A drifted installed `start-pool.sh` is reported by
`launcher_matches_embedded` (a byte-identical reference copy, `go/internal/smith/launchers/start-pool.sh.reference`, is compared; the installer's one rendered line, the host's models
folder `EXTRA_MODEL_ROOT='...'`, is not drift). Smith only reports it: the pool launcher is deliberately **not** restorable by `restore_unit_launcher`, so a person copies the right file
(`cp systemd/start-pool.sh /usr/local/lib/forge/start-pool.sh`, then `chmod 755` and `chcon -t bin_t`), and a missing one shows up in `binary_paths` as before.

**`slot-exec` exit codes** (ADR-0026): 64 usage; 66 no row for the slot; 69 database unavailable (the unit retries every 10 s); 73 executable fails the guard; 75 row
disarmed; 78 unknown `format_version` or malformed row; 126/127 exec failures. A crash restart reuses the same row (same `generation`). An unload disarms the row after
the unit is confirmed down (compare-and-set on `generation`).

**Radiance 2.x (engine kind `radiance2`, ADR-0033).** Radiance 2.0 takes only `radiance --config FILE`; the old flag form is refused. The stored row keeps the flag form;
for a `radiance2` row `forge slot-exec` converts the flags with `internal/radianceyaml`, writes `/var/lib/forge/slot-config/<slot>.yaml` (directory 0700, file 0600,
temporary file plus rename), and execs `radiance --config` on it. A row that cannot be converted exits 78 (the unit does not restart); a file that cannot be written exits 69.
`forge slot-exec --dry-run` prints the file and writes nothing. The engine's own `--config FILE --check` is the authority on whether a generated file is valid
(ADR-0033, Consequences). The file is replaced at every launch, so it is not evidence of what is running now.

**What the three Smith checks compare** (`go/internal/smith/checks_launch.go`; each skips with an info finding when its prerequisite is absent, none writes anything,
and none ever prints an argument or environment value, only the index of the first differing argument):

| Check | Means | Usual cause | What to do |
|---|---|---|---|
| `slot_launch_matches_process` | `/proc/<pid>/cmdline` differs from the armed row | the engine was started by hand, or the database was restored from a backup (ADR-0026, lifecycle table) | reload the slot through the scheduler so a fresh row is written |
| `slot_launch_matches_catalog` | the catalog now builds a different launch than the one running (info) | the config or build was edited after load | expected; reload when convenient |
| `launcher_matches_embedded` | the installed `start-aN.sh` differs from the shim embedded in this binary, or the installed `start-pool.sh` differs from the embedded reference copy (ignoring the models-folder line) | a stale pre-shim script, or a binary older than the shim; for the pool launcher, a hand edit or a launcher older than the `catalog-launch` branch | install the embedded shim (the content is in `go/internal/smith/launchers/`); rollback to a pre-shim script is not valid (`CLAUDE.md`); for `start-pool.sh` copy it from `systemd/start-pool.sh` by hand (Smith never rewrites it) |

**Other Radiance signals:** `gpu_hang` is progress-keyed for Radiance (the engine's step counter; the tokens-per-second gauges are deliberately not used) and acts on the engine's own
`/health` 503 "stuck" answer after the device advanced nothing for 60 s (`go/internal/collector/hang.go`). Context is verified through `/v1/models` `max_model_len`, which
Radiance reports as the *requested* `--max-model-len`, so it proves the flag took effect and not that memory allowed it (`go/internal/collector/models_probe.go`);
there is no `/props` on Radiance.

**Smith reports; it does not repair Radiance launches** (operator decision 2026-12-02, `docs/smith-radiance-coverage-plan.md`). The audit of what the existing procedures
would do on a Radiance slot is in that file's "A8 audit result".
