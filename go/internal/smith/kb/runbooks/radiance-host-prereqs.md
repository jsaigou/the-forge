ref: runbook:radiance-host-prereqs
doc: runbook
slug: radiance-host-prereqs
title: Radiance host prerequisites (cwsr_enable, ROCm 10.1, plugin directory)
category: config
source: hand-authored runbook (2026-12-02) from docs/radiance-evaluation-2026-11-10.md, docs/radiance-first-class-engine-plan.md, go/internal/smith/checks_radiance.go, go/internal/smith/checks_radiance_rocm.go, go/internal/smith/checks_radiance_elf.go

Use this when `radiance_host_prereqs` warns, or a Radiance engine refuses to start. The check only runs on a host whose catalog has a non-retired Radiance build
or config (`radianceNotInUse` in `go/internal/smith/checks_radiance.go`); both engine kinds count, `radiance` (1.17) and `radiance2` (2.x, ADR-0033).

**What the check verifies (checks_radiance.go, `runRadianceHostPrereqs`):**

1. `/sys/module/amdgpu/parameters/cwsr_enable` reads `1`. A missing or unreadable file is reported as "cannot verify", never as a pass or a failure.
2. Every absolute path in the `launch_env` of an active Radiance build exists and is not group- or world-writable.
3. `RADIANCE_HOME` exists, is not group- or world-writable, and so is every `libhalo*` plugin file in it.

**Where the launch environment comes from (A1, 2026-12-02):** the check reads each active build's `launch_env` straight from the catalog (`store.Build.LaunchEnv`,
migration 0106; `catalogLaunchEnv` in `checks_radiance.go`), and `RADIANCE_HOME` is taken from the builds' own value, never from the daemon's environment. Before
2026-12-02 the reader was never wired, so only item 1 ran; an `ok` from a daemon older than that proves less than its text says.

**Why each prerequisite exists:**

- **`amdgpu.cwsr_enable=1`.** The engine refuses to start without it (`docs/radiance-first-class-engine-plan.md` section 4). It was 0 on purpose, with no recorded
  reason, beside `amdgpu.mcbp=0` (the long-prefill queue-eviction mitigation); it was set to 1 on 2026-11-10 and two cold 90K prefills, the concurrency tests and the
  coexistence stress ran with a clean kernel log (`docs/radiance-evaluation-2026-11-10.md`, finding 6). The parameter cannot be changed at runtime: the installer
  prints the exact boot-parameter line and says a reboot is needed, and does not edit the bootloader (`docs/radiance-installer-and-catalog-plan.md`, section 1 and decision 3).
  Smith never edits the bootloader either; see `runbook:kernel-boot-params` for the GRUB steps and keep `amdgpu.mcbp=0` and `amdgpu.vm_fragment_size=9` in the same line.
- **ROCm 10.1 only.** `/opt/forge/rocm-therock-10.1` is a TheRock-family build (not the 7.x RPM line). The system ROCm 7.1 RPMs fail to compile Radiance's `libr3d`.
  The 7.1 RPMs, `/opt/rocm-nightly` and `/opt/forge/rocm-therock-7.15` were removed because they shadowed 10.1 on `PATH` and in the `ldconfig` cache
  (`docs/radiance-evaluation-2026-11-10.md`, finding 1). Production llama.cpp already links 10.1 through its RUNPATH. The plan says to pin the build to this toolchain
  (`docs/radiance-first-class-engine-plan.md` section 4). Do not put the ROCm root in code (`docs/radiance-phase-1b-overfit-audit.md`, O-11). The old vLLM branch
  named `/opt/rocm-therock-7.13`, which no longer exists on ForgeHost (same audit, O-31).
  The `radiance_rocm` check (`go/internal/smith/checks_radiance_rocm.go`, `checks_radiance_elf.go`) watches for drift. It takes the expected root from the build record:
  the root the build's `launch_env` names (`ROCM_PATH`, `HIP_PATH`, or a ROCm `lib` entry in `LD_LIBRARY_PATH`) or, when `launch_env` names none, the root in the
  **RUNPATH of the build's own binary**, read with Go's `debug/elf` (no `readelf`, no configured path). The Radiance builds' `launch_env` holds only `RADIANCE_HOME` and
  `RADIANCE_KERNELS`, so on ForgeHost the binary is the source: every build's binary carries `RUNPATH [/opt/forge/rocm-therock-10.1/lib]` and needs `libamdhip64.so.7` and
  `libhsa-runtime64.so.1` (read with `readelf -d` on 2026-12-02). The check then warns when that root is gone, when a ROCm library the binary needs is in none of its RUNPATH
  directories (a ROCm upgrade that removed it), or when another ROCm tree is on the daemon's `PATH` or in `/etc/ld.so.conf` and what it includes. The finding's evidence says
  which source gave each root (`root_sources`: `launch_env` or `binary RUNPATH`). A binary that cannot be parsed, or needs no ROCm library, is reported as "cannot verify",
  never as a pass or a failure. It does not read the binary `ld.so.cache` (needs `ldconfig -p`) or per-unit `Environment=` lines; if a build suddenly fails to compile or
  load, also check `ldconfig -p | grep -i rocm` and `echo $PATH`.
- **Plugin directory (`RADIANCE_HOME`).** The engine `dlopen`s every library it finds there, so nothing untrusted may be able to write to it
  (`docs/radiance-first-class-engine-plan.md` section 4). The binary and plugin directory also need `chcon -R -t bin_t` (the operator's interactive sudo, same as llama-server builds).
- **`RADIANCE_KERNELS=libhalo` on its own.** At 1.17.0 the loader refuses `libhalo` beside `libavx` because two op schemas disagree
  (`docs/radiance-evaluation-2026-11-10.md`, finding 2).

**Fixes (a person does these; Smith reports only, operator decision 2026-12-02 in `docs/smith-radiance-coverage-plan.md`):**

1. `cwsr_enable` wrong: edit the kernel command line and reboot (`runbook:kernel-boot-params`); confirm with `cat /sys/module/amdgpu/parameters/cwsr_enable`.
2. A named path missing: fix the build's `launch_env` through the guarded catalog API (Settings → Catalog → Builds), not by creating a directory to satisfy the check.
3. A writable plugin or `RADIANCE_HOME`: `chmod go-w`, then re-run `radiance_host_prereqs` (`POST /api/v1/smith/checks/run` with `check_ids: ["radiance_host_prereqs"]`).
