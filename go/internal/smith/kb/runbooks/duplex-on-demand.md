ref: runbook:duplex-on-demand
doc: runbook
slug: duplex-on-demand
title: Duplex (Haru 4B) is an on-demand pool engine: "not loaded" is normal; leases and cold starts
category: services
source: hand-authored runbook (2026-12-02) from docs/adr/0029-duplex-engines-load-on-demand-and-talk-studio.md, docs/adr/0022-specialist-slot-pool.md, CLAUDE.md

Use this when someone says speech-to-speech (talk-studio) does not work, or when you see `forge-duplex` or the `haru-4b` engine in a finding.

**What is always on and what is not** (ADR-0029): `forge-duplex.service` (port 8086, `systemd/forge-duplex.service`) is the transport and is enabled on ForgeHost. The model engine
`haru-4b` is a catalog config on a Radiance build, hosted as a pool engine with Behavior **On demand**, function `duplex`. It is loaded when a session asks for it and
unloaded when its slot or memory is needed. **An unloaded `haru-4b` is the normal state, not an outage.** Do not propose starting it "to fix" a finding.

**How a session loads it:** `forge-duplex` asks the daemon to resolve and lease the engine (`POST /api/v1/duplex/{resolve,renew,release}`, duplex-scoped key), waits for the
load, renews the lease while the session lives and releases it at close. A cold start measured about a minute (4.4 to 4.9 s when the weights are in the page cache);
the browser only sees "starting" meanwhile. A renew answers 410 `duplex_lease_gone` when the engine under a session is no longer protected; error codes `duplex_no_engine`,
`duplex_engine_off`, `duplex_lease_limit` (ADR-0029, "Step (a) as built").

**The engine does not report an open duplex session as busy.** During a live conversation `/health` `in_flight`, `vllm:num_requests_running` and
`radiance:engine_steps_total` all stayed 0 (ADR-0029, "Correction"). So a loaded, idle-looking Haru can be mid-conversation: only the lease says so. Never judge "idle, safe to
unload or restart" from the engine's own metrics; check the pool's leases.

**Memory:** about 12.4 GiB measured (benchmark recorded at 13 GiB); the memory partition (ADR-0027) must count it before a load.

**Launch path:** the pool writes a `slot_launches` row, then `start-pool.sh` kind `catalog-launch` runs `forge slot-exec <slot>` (see `runbook:radiance-engine-launch`).
Unload stops the unit and disarms the row; a failed disarm is logged, not swallowed.

**Do not rebuild Haru in place.** Production Haru (catalog build 27) runs from `/opt/radiance/strix-halo-haru-hs1b/build`; never rebuild there, nor in
`/opt/radiance/strix-halo-haru/build` (build 26, the rollback) (`CLAUDE.md`, Haru speed plan).

**Known caution:** silent output corruption under contention (B7: two or more long sequences in Radiance while llama.cpp prefills) has not been tested for Haru
(ADR-0029, Risks). During a conversation prefer one lane and no heavy production use.

**What Smith covers (`duplex_readiness`, `go/internal/smith/checks_duplex.go`):** `specialist_pool` looks at **always-on** members only (`runSpecialistPool` in `checks.go`), so it never
examines `haru-4b`. `duplex_readiness` treats "not loaded" as healthy and reports only what would stop a load: the duplex occupant's config missing or not on a Radiance engine kind, a retired or
unwritable build binary, a missing or wrong-size `.rad` file, an armed `slot_launches` row with no running engine under it, and the `forge-duplex` transport unit not active.
The transport is judged by its **systemd unit**, named by the setting `smith.duplex.unit` (`forge config set smith.duplex.unit '"forge-duplex"'`; the write is checked: a JSON string, the bare unit name with no `.service` suffix, no spaces or shell characters, `""` clears it), not by a port. The collector re-reads that setting on
every probe cycle, so a value set or changed while the daemon runs is probed from the next cycle, with no restart. While the setting is unset, the unit has not been probed yet, systemd has no unit of that name (systemd still answers, `inactive` and `dead`, with
`LoadState=not-found`, so a mistyped name is not a stopped unit), or the collector could not read the unit at all (it then records a bare `inactive`), the check says the transport
"cannot be verified" and does not fail. `not-found` alone is not enough to ignore a unit: systemd also reports it for a unit whose file was deleted while its process kept running
and for a failed unit awaiting `reset-failed`, and the check still judges those by their state. a unit systemd really reports as stopped or failed is a warning. Not checked: a lease with no engine under it (the pool already drops those) and whether memory would allow the load (the scheduler decides at load time).
To diagnose by hand: `systemctl is-active forge-duplex`, `curl -s localhost:5000/api/v1/health`, then try a session; the daemon's resolve error code names the reason.
