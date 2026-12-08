# The Forge Installer

This directory contains the host-provisioning track for The Forge v0.8:

```
install.sh                    dual-target installer (dev | public)
installer/preflight.sh        hardware/software pre-flight checks (library + CLI)
installer/assets.manifest.json  model asset manifest (mandatory + optional)
installer/provision.py        asset download/verify/installer
installer/kgc/kgc.json        KGC hardware-profile registry index
installer/kgc/profiles/*.json verified per-hardware profiles + baselines
installer/kgc-match.py        match local hardware to a KGC profile
```

## Whole flow (public target)

```bash
sudo ./install.sh --target=public
```

1. **Pre-flight** (`installer/preflight.sh`) — reports what differs from the reference platform; it warns and never stops the install.
   Checks: Linux kernel ≥ 6.5 (gfx1151 support), `amdgpu` loaded, Vulkan
   loader + at least one ICD json, ROCm ≥ 6.0 (warn-only if absent),
   GTT pool (fail < 32 GB, warn < 48 GB), RAM (fail below the 64 GB minimum),
   ≥ 250 GB free disk, curl/python3/systemctl present.
2. Shared steps: OS/CPU/GPU/ROCm/llama.cpp/prereqs/model inventory.
   Reference-host specifics (Fedora-only gates, BIOS checklist, uv venv)
   are dev-target only.
3. Systemd unit installation (same units on both targets).
4. **KGC match** (`installer/kgc-match.py`) — on a match writes
   `FORGE_KGC_PROFILE=<id>` to `/etc/sysconfig/forge-kgc`. The scheduler's
   runtime auto-tuning is expected to honour this marker and use the
   profile's verified baselines instead of probing (integration stub — no
   consumer wired yet).
5. **Provisioning prompt** — runs `installer/provision.py --mandatory`
   (downloads can be tens of GB; declined under `--yes`, never surprise-downloaded).
6. **Radiance engine (unofficial fork)** — `installer/radiance.sh`, a step after the llama.cpp
   check, **on by default where the KGC matcher recognises the hardware** (gfx1151 today; `--no-radiance`
   skips it, `--radiance` builds on any host). It fetches the **pinned** tag of
   `github.com/jsaigou/radiance-strix`, refuses a ref that resolves to another commit, builds against
   ROCm 10.x (about 13 minutes), runs the fast tests (informational: failures are compared with the six
   recorded for stock upstream) and fixes permissions and the SELinux label. After the daemon is up it
   registers the build with `forge radiance register-build` (the guarded catalog API, with a 10-minute key
   it revokes). It never fails the install, adds no unit or service, and does not edit the bootloader:
   when `amdgpu.cwsr_enable` is off it prints the exact kernel parameter and the reboot note. It then
   *suggests* the optional `.rad` containers (the manifest's `*-rad` entries) and downloads nothing.
   The pin (`FORGE_RADIANCE_REF`, `FORGE_RADIANCE_COMMIT`, `FORGE_RADIANCE_BASELINE_FAILS`) lives at the top
   of `installer/radiance.sh`; a release moves those together. Tests: `bash installer/test_radiance.sh`.
   **Haru 4B speech-to-speech** (`--haru`; asked for by default on an interactive run) is a
   *second*, separately pinned Radiance build (the fork at commit `3eafc24`, fetched by commit — no tag
   has to exist — in its own directory; the first pin's tree has no duplex plugin) plus the 9.8 GiB container
   (`jsaigou/Haru-4B-bf16-radiance`). The installer registers the build, offers the download, creates
   the catalog config and the On-demand pool occupant (`forge duplex register`) and, on the public
   target, installs and starts `forge-duplex` on 8086 with a duplex-scoped key. talk-studio is not
   installed: it is a separate container on Core.
7. **ComfyUI** (`--comfyui`; asked on an interactive public run, `--yes` never installs it) — see "ComfyUI (optional)" below.
8. Health check + next-steps summary (mint key, open dashboard, `forge tui`).

## Language models

On the public target the installer creates the four model slots (`a1` to `a4`) with their launch scripts, sets the models folder, **builds
llama.cpp** when no `llama-server` is there, and registers it. A model added on the Models page appears at once; load it from the Console.

- The build is a pinned upstream commit with Vulkan (it also runs on the processor), in `/opt/forge/llama.cpp`; it takes several minutes. It needs
  `git cmake gcc-c++ make glslc vulkan-headers vulkan-loader-devel spirv-headers-devel` (Debian/Ubuntu: `git cmake g++ make glslc libvulkan-dev
  spirv-headers`); the installer names what is missing, finishes, and builds on the next run. `--no-llama` leaves it out. A server that is there is
  never replaced (`FORGE_LLAMA_VULKAN_BIN` for another place).
- Models above about 63 GB need a **ROCm** build (Vulkan cannot load them). The installer adds one in `build-rocm` where it finds an AMD GPU and
  the ROCm development files (`rocm-hip-devel hipblas-devel rocblas-devel`; Debian/Ubuntu: `hipcc libamdhip64-dev libhipblas-dev librocblas-dev`;
  or AMD's own packages in `/opt/rocm*`). It takes much longer than the Vulkan build. Without them the install finishes and says what to add.
  `FORGE_ROCM_TARGET=gfx1151` names the GPU type when it cannot be read.
- Downloads appear at once because a new install sets `catalog.show_new_downloads`; set it to `false` to review them first.
- The smallest supported machine has 64 GB of memory. The default reserves (`infra.memory`: OS floor 2, growth margin 4, host floor 8 GB) leave
  about 49 GB for models there, provided the GPU's memory pool (`amdgpu.gttsize`) is at least that large.

## Speech and Voice Studio

```bash
sudo ./install.sh --target=public --speech=default            # kokoro, zonos, qwen-voicedesign (only kokoro can be built so far)
sudo ./install.sh --target=public --speech=kokoro             # preset voices: about 0.35 GB of weights and 1 GB of packages
sudo -u forge /opt/forge/forge speech install kokoro          # the same engine step on its own (--dry-run, --stage, --replace)
```

- Needed for Kokoro: `uv`, `cmake`, a C++ compiler and `make` (the Japanese front end is compiled). The installer never runs a package manager: it
  says which packages to install, skips the step, and finishes. Run it again afterwards; a re-run changes nothing that is already in place.
- The speech service's key is written to a mode-0600 file and never printed. `forge speech key rotate` replaces it; restart `forge-tts` after.
- Voice Studio is installed with speech (`--no-voice-studio` leaves it out) once a release is pinned in `installer/voice-studio.sh`. It runs on
  `127.0.0.1:8090` and **has no sign-in**.
- Platform differences (another GPU, another distribution, little memory) are warnings. Without systemd (WSL with it off) files are installed and no
  service is started.

## Models in the engine slots

The slots' launcher (`/usr/local/lib/forge/start-pool.sh`) runs model files from the engine root and from this host's models folder,
which the installer writes into its copy. After moving the models folder in Settings, run the installer again.

## Speech-to-text

```bash
sudo ./install.sh --target=public --stt    # Qwen3-ASR 0.6B in the specialist pool, answering a0's /v1/audio/transcriptions
```

- `--stt`, or the question an interactive public run asks; `--yes` alone never installs it.
- Downloads two files (about 1 GB: the model and its audio encoder, pinned to a revision and a hash) under the engine root, then runs
  `forge stt register`: an Always on `llama-server` engine **on the processor** (about 3 GB of memory, 16k context, which takes recordings up to
  about ten minutes), in a free pool slot or a new one, made the default for transcription. It needs a llama-server under the engine root.
- The processor, not the graphics chip, so it does not slow the language models; measured against the engine it replaced in
  `docs/installer-pool-stt-embedding-proposal.md`.
- WAV, MP3 and FLAC are read directly. Ogg, WebM, MP4/M4A and AAC (phone and browser recordings) are converted by the router with ffmpeg; the
  installer warns when ffmpeg is missing.
- A re-run changes nothing. When another pool engine already serves transcription, nothing is added.

## Embeddings

```bash
sudo ./install.sh --target=public --embeddings    # Qwen3-Embedding 0.6B in the specialist pool, answering a0's /v1/embeddings
```

- `--embeddings`, or the question an interactive public run asks; `--yes` alone never installs it.
- Downloads one 0.6 GB file (pinned by size and SHA-256 in the manifest) into the engine root's `models/`, then runs
  `forge embeddings register`: an Always on `llama-server` engine on the processor (about 1.4 GB of memory), in a free pool slot or a
  new one, made the default for embeddings. It needs a llama-server under the engine root (the one this installer builds).
- A re-run changes nothing. When another pool engine already serves embeddings, nothing is added.
- A standalone `forge-embedding` or `forge-stt` unit that is still enabled is reported with the command to disable it, and left alone.
- Speech-to-text is not installed yet (see `docs/installer-pool-stt-embedding-proposal.md` in the source repository).

## Speech-to-speech (Haru 4B)

```bash
sudo ./install.sh --target=public --haru     # engine build + 9.8 GiB container + catalog rows + forge-duplex
```

- A second Radiance build from commit `3eafc24` of the fork (the commit the published container was
  built and tested at; it is fetched directly, so no tag or branch has to exist) in
  `/opt/forge/radiance/haru-hs1b`, plus `jsaigou/Haru-4B-bf16-radiance`'s
  `haru-bf16.rad`. `--dry-run` prints the plan and downloads nothing; `--yes` never installs it; a run
  without `--haru` asks once, on an interactive terminal.
- `forge duplex register` (called after the daemon is healthy) creates the catalog model, variant,
  BF16 weight artifact and `haru-4b` config, then the On-demand pool occupant with function `duplex`.
  It is idempotent and refuses to change an existing row that differs.
- `forge-duplex` (port 8086) is built, installed into the engine root, enabled and started, with
  `/opt/forge/forge-duplex.env` at mode 0600 holding a duplex-scoped key (minted once; delete the
  `DAEMON_KEY` line to rotate it). Tenant `haru` maps to the pool engine `haru-4b`: it loads on
  demand (about a minute cold) and is leased for the whole session.
- Port 8086 belongs to `forge-duplex`. The old standalone `forge-aligner` unit also used it; that unit
  is retired (forced alignment is the pool's `alignment` function on a slot port) and the installer no
  longer installs or enables it. A hand-installed one still stops the duplex service by name.
- Not installed: talk-studio (the page you talk in), a separate container on Core. Point it at the
  duplex service with `TALK_STUDIO_DUPLEX_URL`.
- On the reference host (dev target) an existing production Haru build is adopted rather than rebuilt,
  and the service is left to its own procedure; nothing under `/opt/radiance/strix-halo-haru*` is
  touched. That tree is a copied `build/` directory with **no `.git`**, so its commit cannot be
  verified and it is not adopted automatically — name it to use it:
  `FORGE_HARU_DIR=/opt/radiance/strix-halo-haru-hs1b FORGE_HARU_NAME=radiance-unofficial/strix-halo-haru-hs1b-rocm-10.1`.
- The rows are created to match the reference host's: model `Haru 4B`, variant
  `bf16 (Radiance .rad)`, the container by its path relative to the models directory, config
  `haru-4b` on the Haru build, occupant `haru-4b`. On a deployment that already has them, a run
  adopts the existing config (same build and context) and changes nothing.

## ComfyUI (optional)

```bash
sudo ./install.sh --target=public --comfyui        # the latest ComfyUI release with its own ROCm PyTorch, a launcher, an environment file and a unit
sudo ./install.sh --target=public --comfyui --dry-run   # what it would do, and the refusals it would make; nothing is changed
```

- `--comfyui`, or the question an interactive public run asks (default no); `--yes` alone never installs it, `--no-comfyui` skips it. On the reference
  host (the dev target) ComfyUI is installed and started by its own procedure and this step changes nothing.
- **It tracks upstream. Nothing is pinned and nothing is mirrored:** ComfyUI and the PyTorch wheels come from the upstream servers on the day of the install,
  so two installs on different days can differ. A re-run never upgrades an existing install; to upgrade, update `app/` yourself.
- **It is never started and never enabled by the installer.** ComfyUI holds a lot of memory, so you start it when you need it (`sudo systemctl start
  forge-comfyui`, the dashboard's Services panel once the service is added, or `forge services start comfyui`). The unit has no install section, so
  `systemctl enable` is refused and `systemctl is-enabled` reports `static`. The unit text is generated by `installer/comfyui.sh`; the repository carries no
  copy of it.
- What it builds, in `/opt/comfyui` (`FORGE_COMFYUI_DIR` for another place; the folder is written into the launcher, unit and settings):
  - the GPU: its **architecture is read from the machine** (the kernel's GPU list, then `rocminfo`; `FORGE_COMFYUI_GFX=gfx1151` names one it cannot read),
    and AMD's wheel index for it, `https://rocm.nightlies.amd.com/v2/<gfx>/`, is **checked to exist** before anything is installed.
  - `app/`: ComfyUI fetched from `github.com/comfyanonymous/ComfyUI`. By default the **newest release tag** found with `git ls-remote --tags` (by version
    number; pre-release tags are skipped); `FORGE_COMFYUI_REF=<tag or branch>` installs that instead, `master` included. A checkout already there is never moved.
  - `venv/`: from the **system** `python3.12` (never a downloaded one: SELinux refuses an interpreter in a home directory), then the newest `torch`,
    `torchvision` and `torchaudio` wheels on that index (uv's normal choice: the newest release series, not alpha builds), then ComfyUI's `requirements.txt`.
    The wheels carry their own ROCm libraries (the venv is about 7 GB): no ROCm install on the machine is used, and ComfyUI cannot use the ROCm 10.x the
    Radiance engine builds against. **An existing venv is never removed, rebuilt or built over.** It is adopted only if it carries this step's completion
    marker (`venv/.forge-comfyui-installed`) or its `torch` imports when run as the service user (which is how a venv built by hand is recognised). That import
    runs with the library variables the service would use: the environment file's, or, if there is no file, the same `LD_LIBRARY_PATH` and
    `HIPBLASLT_TENSILE_LIBPATH` built from the venv's own site-packages (the wheels carry their ROCm libraries; a host with no system ROCm could not import
    them otherwise). **A venv adopted this way is never marked** (the marker means "this step built it"; nothing is written into someone's own venv), so it is
    probed again, one `import torch`, on every run; a dry run does not run that probe and says so. On a re-run the architecture comes from
    `FORGE_COMFYUI_GFX` if set, else from the marker (what the venv was built for), else from this machine's GPU list. Any other
    existing venv (the half of an interrupted run, say) is refused: the step is skipped by name, the venv is untouched, and the message says to repair it or
    move it aside. A venv that is adopted needs no network on a re-run: a deleted launcher, unit or environment file is restored even when GitHub and AMD's index
    cannot be reached. The venv is the service user's and holds code from downloaded wheels, so its interpreter and `uv` are only ever run as the service user.
  - `forge-comfyui.env`: points torch at the venv's own libraries (`LD_LIBRARY_PATH`, `HIPBLASLT_TENSILE_LIBPATH`; the folder names are read from the venv).
    **On the gfx1151 family (Strix Halo) it also writes four settings**, exactly these lines:

    ```
    ROCBLAS_USE_HIPBLASLT=1
    HSA_OVERRIDE_GFX_VERSION=11.5.1
    HSA_ENABLE_SDMA=0
    GPU_MAX_HW_QUEUES=4
    ```

    They are the workarounds the reference Strix Halo host needed to run ComfyUI stably (hipBLASLt on, the architecture forced to 11.5.1, SDMA off, at most four
    hardware queues). Every gfx1151 machine gets them; no other architecture does. The file is safe to edit and is **never overwritten** by a re-run: to change a
    value, edit its line; to drop a setting, delete its line (then `sudo systemctl restart forge-comfyui` if it is running). A machine where one of them hurts
    should remove it there; the installer will not put it back.
  - `/usr/local/lib/forge/start-comfyui.sh` (the text Smith embeds, labelled `bin_t`) and `/etc/systemd/system/forge-comfyui.service`. A different file
    already there is kept and reported.
  - `output/`, `models/` (with the usual sub-folders) and `app/extra_model_paths.yaml`, so large models live outside the git tree as on the reference host.
    **No custom nodes are installed**; that is left to whoever uses ComfyUI.
- Refuses, by name and before anything is changed: **no GPU architecture can be read, or AMD's index has no path for the one found** (it says which
  architecture was found and which index URL was tried), less than 20 GiB free, or `git`, `curl`, `uv`, `python3.12` or the `libatomic` library missing (it
  never runs a package manager; it names the packages; PyTorch cannot even be imported without `libatomic`, which a minimal image lacks). It also refuses if
  GitHub cannot be asked for the newest release. A failed fetch or wheel install removes what that run half-made and says how to retry (including git's own
  last error line); a finished venv is marked (`venv/.forge-comfyui-installed`, with the release, commit, architecture, index and torch version), and a venv
  without that marker is only adopted if its torch really imports (above). The install summary says ComfyUI is ready to start only when the unit, the launcher
  and the environment file are all in place; if one could not be written the step is listed among the skipped ones, naming what is missing. A launcher text
  that cannot be read from the checkout is reported and no launcher is written (the step never fails the install, and never installs an empty launcher).
- It sets no setting and creates no catalog row (no installer step does; the Go side has no `forge comfyui register`). It prints the commands: the four
  `smith.comfyui.*` settings, and the Services-panel entry (name `comfyui`, unit `forge-comfyui`, health check `systemd_unit forge-comfyui`).
- Tests: `bash installer/test_comfyui.sh`.

## Pre-flight

```bash
installer/preflight.sh              # human-readable PASS/WARN/FAIL table
installer/preflight.sh --json       # machine-readable
```

Exit codes: 0 = pass (warnings allowed), 1 = any FAIL, 2 = usage error.
Sourced by `install.sh` (`preflight_run`, `pf_print_table`, `pf_summary`).

## Provisioning models

Manifest schema (`assets.manifest.json`): entries carry `id`, `role`
(`mandatory`|`optional`), optional `type: "service"` (no files — deployed as a
unit instead), `hf_repo` (null = TBD upstream), `gguf` flag, `dest_rel_path`
(resolved against `--root`, mirroring the reference host's
`models/<family>/<model>/<file>` layout) and a `files` array of
`{filename, sha256|null, size_bytes|null}`.

```bash
sudo installer/provision.py                       # mandatory entries only
sudo installer/provision.py --all                 # everything
sudo installer/provision.py --only gemma4-26b-a4b
sudo installer/provision.py --root /var/lib/forge # where models/<...> lands
installer/provision.py --dry-run                  # show plan, touch nothing
sudo installer/provision.py --force               # re-download verified files
```

Behaviour: downloads from
`https://huggingface.co/<repo>/resolve/main/<file>` with HTTP Range resume +
exponential-backoff retry; verifies sha256 (streamed, when non-null) and the
`GGUF` magic (first 4 bytes) for gguf entries; installs atomically
(`*.part` then rename); idempotent — complete+verified files are SKIPped
unless `--force`. Entries with null `hf_repo`/`filename` report PENDING and
are skipped. Exit codes: 0 OK/skipped, 1 failures, 2 usage/manifest error.

The Radiance containers (`qwen36-35b-a3b-w4w5-rtn-rad`, `qwen36-35b-a3b-w4w5-gptq-rad`,
`qwen38-flash-next-ud-size-rad`, `haru-4b-bf16-rad`) are `optional` entries with pinned hashes,
fetched with `--only <id>`; after the download add a config for the file in Settings → Catalog.
Haru is the exception: it needs the separate `haru-hs1b` engine build (`install.sh --haru`) and a
duplex config, not a chat config.

> **TBD:** most `sha256` / `size_bytes` / some `hf_repo` values are `null`
> pending first verified downloads — pin them in the manifest as they land.

## KGC profiles

`kgc-match.py` detects CPU (`/proc/cpuinfo`, fallback `lscpu`) and GPU
(KFD topology gfx id, fallback `lspci` AMD vendor scan) and matches them
against the regexes in `kgc/kgc.json`. Exit codes: **0** match (profile id on
stdout), **1** no match, **2** environment/error. Set `KGC_DEBUG=1` to print
the detected signals on stderr.

`profiles/strix-halo-gfx1151.json` is the live-verified Strix Halo profile:
recommended kernel params (`amdgpu.mcbp=0 amdgpu.vm_fragment_size=9`), GTT
ceiling, and per-model performance baselines. Baselines marked
`"source": "pending-benchmark"` have not been measured yet.

## Dev target

`sudo ./install.sh` (default) preserves the historical reference-host flow:
strict Fedora/kernel gates, BIOS checklist, `/opt/forge` paths, SELinux
relabels, uv strict-mode package verification.
