#!/usr/bin/env bash
# installer/comfyui.sh — `install.sh --comfyui`: ComfyUI (image, video and 3D generation) as an OPTIONAL service the operator starts by hand. Sourced by
# install.sh, after stt.sh. Like the other optional steps it never fails the base install: whatever cannot be done is skipped by name, with the command that
# finishes it.
#
# THIS STEP TRACKS UPSTREAM. Nothing is pinned and nothing is mirrored: ComfyUI comes from github.com/comfyanonymous/ComfyUI (the newest release tag, found with
# `git ls-remote --tags`; FORGE_COMFYUI_REF names another tag or a branch such as master) and the ROCm PyTorch wheels come from AMD's own per-GPU index
# (https://rocm.nightlies.amd.com/v2/<gfx>/), whatever is newest there on the day of the install. The GPU architecture is read from this machine and the
# index path for it is checked before anything is installed. A re-run never upgrades an existing install.
#
# An existing venv is adopted only if it carries this step's completion marker or its torch imports when run as the service user (which is how an environment
# built by hand is recognised). That import is run with the variables the service would run it with: the environment file's, or, when there is none, the same
# library path built from the venv's own site-packages (the wheels carry their own ROCm libraries, and a host without a system ROCm cannot import them
# otherwise). A venv adopted that way is NOT marked (the marker means "this step built it", and its architecture is used on a re-run), so it is probed again on
# every run, which costs one `import torch`; a dry run does not run it. Any other existing venv (the half of an interrupted run, say) is neither adopted, nor
# removed, nor built over: the step is skipped by name and says what to do. An environment that is adopted needs no network on a re-run, so an offline machine
# can still restore a deleted launcher, unit or environment file. Code of the venv (it is the service user's, and holds downloaded wheels) is only ever run as
# the service user.
#
# What it does, in order (each part is skipped when it is already there, and an existing file or tree is never overwritten):
#   1. the GPU architecture of the host (kernel list, then rocminfo) and AMD's wheel index for it, which must really exist;
#   2. ComfyUI at the newest release in ${COMFYUI_DIR}/app, fetched from upstream;
#   3. a Python venv from the SYSTEM python (never a downloaded one: SELinux would refuse to run an interpreter from a home directory);
#   4. the newest ROCm PyTorch wheels from that index, then ComfyUI's own requirements. The wheels carry their own ROCm libraries, so no ROCm install on the
#      machine is used or needed (and ComfyUI cannot use the ROCm 10.x the Radiance engine builds against);
#   5. the launcher (the text Smith embeds, go/internal/smith/launchers/start-comfyui.sh), an environment file that points the venv's torch at the venv's own
#      libraries, and the forge-comfyui.service unit, whose text is generated here (there is no copy of it in the repository);
#   6. output/ and models/ folders and an extra_model_paths.yaml so large models can live outside the git tree.
# No custom nodes are installed; that is left to the person who uses ComfyUI.
#
# The installer runs as root and the tree belongs to the service user, so git would refuse to read it ("dubious ownership"); every read of the checkout
# names that one path in safe.directory (found by running this step for real in a container; stub tools cannot show it).
#
# What it never does: enable the unit, start it, or touch the daemon. ComfyUI holds a lot of memory, so it is started from the console (`forge services
# start comfyui`, or `systemctl start forge-comfyui`) when it is needed. The unit has no install section, so it cannot be enabled by mistake either.
# It adds no catalog row and sets no setting: the installer does neither for any other step; the exact commands are printed at the end.
#
# On the reference host (the dev target) ComfyUI is installed and started by its own procedure; this step changes nothing there.
#
# Expects install.sh's helpers (ok/warn/info/skip/run_as/pkg_hint/host_has_systemd/label_bin, llama_gpu_targets) and TARGET, DRY_RUN, YES, SERVICE_USER,
# SCRIPT_DIR. It is written to run under `set -euo pipefail`, as install.sh does. Tests: bash installer/test_comfyui.sh

COMFYUI_REPO="${FORGE_COMFYUI_REPO:-https://github.com/comfyanonymous/ComfyUI.git}"
COMFYUI_REF="${FORGE_COMFYUI_REF:-}"          # "" = the newest release tag; a tag or a branch (master) installs that instead
COMFYUI_DIR="${FORGE_COMFYUI_DIR:-/opt/comfyui}"
COMFYUI_PYTHON="${FORGE_COMFYUI_PYTHON:-3.12}"
COMFYUI_GFX_OVERRIDE="${FORGE_COMFYUI_GFX:-}"  # the GPU architecture, for a machine whose GPU cannot be read; also how the tests fake the detection
COMFYUI_INDEX_BASE="${FORGE_COMFYUI_INDEX_BASE:-https://rocm.nightlies.amd.com/v2}"
COMFYUI_TORCH_PACKAGES="torch torchvision torchaudio"
# Measured on the reference host: the venv is 8.4 GiB (6.6 GiB in a fresh install), the checkout 0.15 GiB (no custom nodes). The rest is download headroom.
COMFYUI_MIN_FREE_GIB="${FORGE_COMFYUI_MIN_FREE_GIB:-20}"
COMFYUI_PORT=3001
COMFYUI_UNIT=forge-comfyui

COMFYUI_MODE="${COMFYUI_MODE:-ask}"   # ask: one question on an interactive public run; on/off from --comfyui/--no-comfyui
COMFYUI_READY=0                       # 1: ComfyUI is installed and its launcher, unit and environment are in place (install.sh's summary reads it)
COMFYUI_GFX=""                        # the architecture whose index was found (set by comfyui_pick_index)
COMFYUI_INDEX=""                      # AMD's wheel index for it
COMFYUI_WHY=""                        # why a lookup failed (git's last error line, or what was found and tried)
COMFYUI_LATEST=""                     # the newest release tag, once found

# Without --comfyui an interactive public install asks; --yes never installs anything it was not told to.
comfyui_ask() {
    [[ "${COMFYUI_MODE}" == ask && "$TARGET" == "public" && $YES -ne 1 && -t 0 && $DRY_RUN -eq 0 ]] || return 0
    echo -e "\n    ${BOLD}ComfyUI${NC}"
    info "Image, video and 3D generation. Installs the latest ComfyUI release with its own ROCm PyTorch: about 7 GB on disk, models extra."
    info "It is never started automatically (it holds a lot of memory); you start it from the console when you need it."
    echo -en "\n  Install it? [y/N]: "
    local answer; read -r answer || answer="n"
    if [[ "${answer,,}" == "y" ]]; then COMFYUI_MODE=on; else COMFYUI_MODE=off; fi
    return 0
}

comfyui_wanted() { [[ "${COMFYUI_MODE}" == on ]]; }

# Free GiB on the filesystem that holds (or will hold) a path.
comfyui_free_gib() {
    local p="$1"
    while [[ ! -d "$p" && "$p" != "/" ]]; do p="$(dirname "$p")"; done
    df -Pk "$p" 2>/dev/null | awk 'NR==2 { printf "%d\n", $4/1048576 }' || true
}

# Whether a tool is on PATH (one place, so a test can say a tool is missing on a machine that has it).
comfyui_have() { command -v "$1" &>/dev/null; }

# The commit a checkout is at ("" when it cannot be read). Read as root, so the one path is named in safe.directory (git refuses a tree another user owns).
comfyui_head() { git -c safe.directory="$1" -C "$1" rev-parse HEAD 2>/dev/null || true; }

# Removes a temporary file this step made, and nothing else: "" (mktemp failed) and anything that is not a regular file (/dev/null is a device) are left alone.
# The installer runs as root, so a bare `rm -f "$x"` with x=/dev/null would delete the device.
comfyui_rm_tmp() { if [[ -n "${1:-}" && -f "$1" ]]; then rm -f -- "$1"; fi; return 0; }

# Whether a shared library is installed (the loader cache, then the usual places). One place, so a test can say one is missing. The cache listing is read
# into a variable first: `ldconfig -p | grep -q` under pipefail reports failure when grep leaves early and ldconfig takes SIGPIPE, even though the library is there.
comfyui_have_lib() {
    local lib="$1" d cache=""
    if command -v ldconfig &>/dev/null; then
        cache="$(ldconfig -p 2>/dev/null || true)"
        if grep -qF -- "$lib" <<<"$cache"; then return 0; fi
    fi
    for d in /usr/lib64 /usr/lib /usr/lib/x86_64-linux-gnu /lib64 /lib; do [[ -e "$d/$lib" ]] && return 0; done
    return 1
}

# What the step needs from the machine and does not have, one item per word group; empty when it can go ahead.
comfyui_missing_tools() {
    local missing=()
    comfyui_have git || missing+=("git")
    comfyui_have curl || missing+=("curl")
    comfyui_have uv || missing+=("uv (https://docs.astral.sh/uv/; Fedora: sudo dnf install uv)")
    comfyui_have "python${COMFYUI_PYTHON}" || missing+=("python${COMFYUI_PYTHON} ($(pkg_hint "python${COMFYUI_PYTHON}" "python${COMFYUI_PYTHON} python${COMFYUI_PYTHON}-venv"))")
    # PyTorch's wheel loads it; a minimal image lacks it and ComfyUI then cannot even import torch (found by running this step in a minimal container).
    comfyui_have_lib libatomic.so.1 || missing+=("libatomic.so.1 ($(pkg_hint libatomic libatomic1))")
    (( ${#missing[@]} == 0 )) && return 0
    local IFS=';'; echo "${missing[*]}"
}

# The GPU architectures of this host, one per line ("gfx1151"): FORGE_COMFYUI_GFX if it is set, else the kernel's list (the same read the llama.cpp step
# uses; nothing is started on the GPU), else rocminfo. Empty when none can be read.
comfyui_gpu_archs() {
    if [[ -n "${COMFYUI_GFX_OVERRIDE}" ]]; then echo "${COMFYUI_GFX_OVERRIDE}"; return 0; fi
    local targets; targets="$(llama_gpu_targets || true)"
    if [[ -n "$targets" ]]; then tr ';' '\n' <<<"$targets"; return 0; fi
    if comfyui_have rocminfo; then
        rocminfo 2>/dev/null | awk '{ for (i = 1; i <= NF; i++) if ($i ~ /^gfx[0-9a-f]+$/ && $i != "gfx000" && !seen[$i]++) print $i }' || true
    fi
    return 0
}

# Whether AMD's index really has a path for an architecture: its project page for torch answers. One place, so a test can stand in for the network.
comfyui_index_ok() { curl -fsS -o /dev/null --max-time 30 "${1}torch/" 2>/dev/null; }

# Picks the first detected architecture whose index exists; sets COMFYUI_GFX and COMFYUI_INDEX. Returns 1 with COMFYUI_WHY saying what was found and tried.
comfyui_pick_index() {
    local archs arch url tried=""
    archs="$(comfyui_gpu_archs)"
    COMFYUI_GFX=""; COMFYUI_INDEX=""
    if [[ -z "$archs" ]]; then
        COMFYUI_WHY="no AMD GPU architecture could be read (the kernel's GPU list and rocminfo found none); if this machine has one, name it (FORGE_COMFYUI_GFX=gfx1151, for example)"
        return 1
    fi
    while IFS= read -r arch; do
        [[ -n "$arch" ]] || continue
        url="${COMFYUI_INDEX_BASE%/}/${arch}/"
        if comfyui_index_ok "$url"; then COMFYUI_GFX="$arch"; COMFYUI_INDEX="$url"; return 0; fi
        tried+="${tried:+, }${url}"
    done <<<"$archs"
    COMFYUI_WHY="the GPU architecture found is $(tr '\n' ' ' <<<"$archs" | sed 's/ *$//'), and AMD's wheel index has no path for it (tried: ${tried}); the GPU may be too new or too old for AMD's ROCm PyTorch wheels"
    return 1
}

# The newest release tag of ComfyUI ("v0.48.0"), by version number, not by text; pre-release tags (anything but dotted numbers) are skipped. Sets
# COMFYUI_LATEST (a variable, not output: the reason below would be lost in a command substitution's subshell). Returns 1 with COMFYUI_WHY when the server
# cannot be asked or has no release tag.
comfyui_latest_tag() {
    local err out tag
    err="$(mktemp 2>/dev/null)" || err=""      # "" when mktemp fails: git's error text is then simply not captured
    COMFYUI_WHY=""; COMFYUI_LATEST=""
    if ! out="$(git ls-remote --tags --refs "$COMFYUI_REPO" 2>"${err:-/dev/null}")"; then
        [[ -n "$err" && -s "$err" ]] && COMFYUI_WHY="$(tail -1 "$err")"
        comfyui_rm_tmp "$err"; return 1
    fi
    comfyui_rm_tmp "$err"
    tag="$(awk '
        $2 ~ /^refs\/tags\// {
            t = substr($2, 11); k = t; sub(/^v/, "", k)
            if (k !~ /^[0-9]+(\.[0-9]+)+$/) next
            n = split(k, a, "."); key = sprintf("%06d%06d%06d%06d", a[1], a[2], a[3], a[4])
            print key, t
        }' <<<"$out" | sort | tail -n 1 | awk '{ print $2 }')"
    [[ -n "$tag" ]] || { COMFYUI_WHY="${COMFYUI_REPO} lists no release tag"; return 1; }
    COMFYUI_LATEST="$tag"
}

# comfyui_place <what> <source file> <destination> <mode> [owner]: creates the file; the same file already there is fine; a different one is left alone.
# Returns 0 when the destination now holds the source, 1 when a different file was kept.
comfyui_place() {
    local what="$1" src="$2" dst="$3" mode="$4" owner="${5:-}"
    if [[ -e "$dst" ]]; then
        # cksum is coreutils; cmp and diff (diffutils) are NOT on a minimal image (found by a real run in a Fedora container: with cmp missing every re-run
        # called identical files "different" and left them as they were).
        if [[ -f "$dst" && "$(cksum <"$src")" == "$(cksum <"$dst")" ]]; then return 0; fi
        warn "${what}: a different ${dst} is already there and was left as it is (compare it with ${src})"
        return 1
    fi
    mkdir -p "$(dirname "$dst")" && install -m "$mode" "$src" "$dst" || { warn "${what}: could not write ${dst}"; return 1; }
    if [[ -n "$owner" ]]; then chown "${owner}:" "$dst" 2>/dev/null || true; fi
    return 0
}

# The launcher is Smith's embedded text. A different install folder is written into a copy (the text then differs from what Smith embeds, which only
# matters if Smith has to restore a missing launcher).
comfyui_render_launcher() {
    local src="${SCRIPT_DIR}/go/internal/smith/launchers/start-comfyui.sh"
    [[ -r "$src" ]] || return 1      # a missing asset is a failure the caller reports, never an empty launcher
    if [[ "${COMFYUI_DIR}" == /opt/comfyui ]]; then cat "$src"; else sed "s#/opt/comfyui#${COMFYUI_DIR}#g" "$src"; fi
}

# The environment file the unit reads: ComfyUI's torch is bound to the ROCm libraries inside its own venv. (A path to a ROCm install elsewhere breaks it:
# the Radiance engine's ROCm 10.x lacks a symbol the venv's amdsmi needs, and hipBLASLt must read its own tensile library.) The folder names come from the
# venv itself, not from the architecture. The extra settings are what the reference host (gfx1151) runs the service with; no other architecture gets them.
# Returns 1 when the venv has no ROCm SDK folders.
comfyui_render_env() {
    local purelib="$1" core="$1/_rocm_sdk_core" libs=""
    libs="$(ls -d "${purelib}"/_rocm_sdk_libraries_* 2>/dev/null | head -n 1 || true)"
    [[ -d "$core" && -n "$libs" ]] || return 1
    cat <<EOF
# forge-comfyui environment. Written by install.sh --comfyui; safe to edit, never overwritten by it.
# ComfyUI's PyTorch uses the ROCm libraries inside its own venv, not a ROCm install on this machine.
LD_LIBRARY_PATH=${core}/lib:${libs}/lib
HIPBLASLT_TENSILE_LIBPATH=${libs}/lib/hipblaslt/library
EOF
    # Q52 (operator decision, kept as is): these four are the settings the reference Strix Halo host (gfx1151) needed for a stable run (hipBLASLt on, the
    # architecture forced to 11.5.1, SDMA off, at most 4 hardware queues). Every gfx1151 machine gets them. The file is safe to edit and is never overwritten
    # on a re-run, so a host that does not want one deletes the line; installer/README.md ("ComfyUI (optional)") documents each one.
    if [[ "${COMFYUI_GFX}" == gfx1151 ]]; then
        cat <<EOF
ROCBLAS_USE_HIPBLASLT=1
HSA_OVERRIDE_GFX_VERSION=11.5.1
HSA_ENABLE_SDMA=0
GPU_MAX_HW_QUEUES=4
EOF
    fi
}

# extra_model_paths.yaml as the reference host has it: large models live in ${COMFYUI_DIR}/models, outside the git tree.
comfyui_render_model_paths() {
    cat <<EOF
forge:
  base_path: ${COMFYUI_DIR}/models
  checkpoints: checkpoints/
  clip: clip/
  clip_vision: clip_vision/
  configs: configs/
  controlnet: controlnet/
  diffusion_models: diffusion_models/
  embeddings: embeddings/
  loras: loras/
  text_encoders: text_encoders/
  unet: unet/
  upscale_models: upscale_models/
  vae: vae/
  vae_approx: vae_approx/
  video_models: diffusion_models/
EOF
}

# The unit, generated here: the repository carries no copy of it. There is no install section, on purpose: ComfyUI holds a lot of memory, so it is started by
# hand when it is needed and cannot be enabled at boot (`systemctl is-enabled` says "static").
comfyui_render_unit() {
    local launcher_dir="$1"
    cat <<EOF
# ${COMFYUI_UNIT}.service — ComfyUI (image, video and 3D generation), port ${COMFYUI_PORT}. Written by install.sh --comfyui.
# There is no install section, on purpose: ComfyUI holds a lot of memory, so it is started by hand when it is needed (the dashboard's Services panel,
# \`forge services start comfyui\`, or \`systemctl start ${COMFYUI_UNIT}\`) and is never enabled at boot.
[Unit]
Description=The Forge — ComfyUI Image/Video Generation
After=network.target

[Service]
Type=simple
User=${SERVICE_USER}
Group=${SERVICE_GROUP:-${SERVICE_USER}}
EnvironmentFile=-${COMFYUI_DIR}/forge-comfyui.env
ExecStart=${launcher_dir}/start-comfyui.sh
Restart=on-failure
RestartSec=5
TimeoutStopSec=60
StandardOutput=journal
StandardError=journal
SyslogIdentifier=${COMFYUI_UNIT}
EOF
}

# The version of a package installed in the venv ("" when it cannot be read). uv runs the venv's interpreter to read its environment, and the venv belongs to
# the service user and holds code from downloaded wheels (.pth files, sitecustomize), so it runs as that user, never as root.
comfyui_pkg_version() { run_as "${SERVICE_USER}" uv pip freeze --python "$1/bin/python" 2>/dev/null | sed -n "s/^${2}==//p" | head -n 1 || true; }

# Whether an existing venv may be adopted: it carries this step's completion marker, or its torch imports when run as the service user, with the variables the
# service would run it with, which is how an environment someone built by hand is recognised. Those variables are the environment file's when there is one.
# When there is none (a venv built by hand, or the file was deleted) they are built from the venv's own site-packages exactly as comfyui_render_env writes them:
# the wheels carry their own ROCm libraries, and without this path a host that has no system ROCm cannot import torch, so a perfectly good venv would be refused.
# (The architecture-specific settings are left out of the probe: importing torch does not need them.) Anything else (a run that was interrupted between
# creating the venv and installing the wheels, say) is neither adopted nor touched. Never removes or changes anything.
comfyui_venv_usable() {
    local venv="$1" envf="$2" l purelib envs=()
    [[ -f "${venv}/.forge-comfyui-installed" ]] && return 0
    [[ -x "${venv}/bin/python" ]] || return 1
    if [[ -f "$envf" ]]; then
        while IFS= read -r l; do [[ -n "$l" && "$l" != \#* ]] && envs+=("$l"); done <"$envf"
    else
        purelib="$(run_as "${SERVICE_USER}" "${venv}/bin/python" -c 'import sysconfig; print(sysconfig.get_paths()["purelib"])' 2>/dev/null || true)"
        if [[ -n "$purelib" ]]; then
            while IFS= read -r l; do [[ -n "$l" && "$l" != \#* ]] && envs+=("$l"); done < <(COMFYUI_GFX="" comfyui_render_env "$purelib" 2>/dev/null || true)
        fi
    fi
    run_as "${SERVICE_USER}" env ${envs[@]+"${envs[@]}"} "${venv}/bin/python" -c 'import torch' >/dev/null 2>&1
}

# The architecture when the index is not asked (an environment already exists, so nothing is downloaded and an offline re-run must still work). In this order:
# the one FORGE_COMFYUI_GFX names; the one the finished install recorded in its marker, which is the architecture the venv was BUILT for (its bundled libraries are
# fixed at build time, so a changed GPU order or a second GPU must not change the settings written for it); this machine's own list (a venv built by hand has no
# marker). May stay empty; then only the architecture-specific settings are left out.
comfyui_local_gfx() {
    local marker="$1/.forge-comfyui-installed" first=""
    COMFYUI_INDEX=""
    if [[ -n "${COMFYUI_GFX_OVERRIDE}" ]]; then first="${COMFYUI_GFX_OVERRIDE}"
    elif [[ -f "$marker" ]]; then first="$(sed -n 's/^gpu=//p' "$marker" | head -n 1 || true)"; fi
    [[ -n "$first" ]] || first="$(comfyui_gpu_archs | head -n 1 || true)"
    COMFYUI_GFX="$first"
}

# What to do next by hand: the installer sets no Smith setting and creates no catalog row for any step, so the commands are printed.
comfyui_print_next_steps() {
    local forge="${FORGE_BIN:-/opt/forge/forge}" db="${FORGE_DB:-/var/lib/forge/forge.db}"
    info "ComfyUI is installed in ${COMFYUI_DIR} and is NOT running and NOT enabled. Start it when you need it:  sudo systemctl start ${COMFYUI_UNIT}   (it listens on 127.0.0.1:${COMFYUI_PORT})"
    info "To start and stop it from the dashboard's Services panel, add the service (Settings, Model catalog, Services): name comfyui, unit ${COMFYUI_UNIT}, health check systemd_unit ${COMFYUI_UNIT}."
    info "So Smith can watch and tidy it (all four are optional; smith.comfyui.enabled is already true on a new install):"
    info "  sudo -u ${SERVICE_USER} ${forge} config set -db ${db} smith.comfyui.unit '\"${COMFYUI_UNIT}\"'"
    info "  sudo -u ${SERVICE_USER} ${forge} config set -db ${db} smith.comfyui.url '\"http://127.0.0.1:${COMFYUI_PORT}\"'"
    info "  sudo -u ${SERVICE_USER} ${forge} config set -db ${db} smith.comfyui.model_roots '[\"${COMFYUI_DIR}/app/models\",\"${COMFYUI_DIR}/models\"]'"
    info "  sudo -u ${SERVICE_USER} ${forge} config set -db ${db} smith.comfyui.workflow_dirs '[\"${COMFYUI_DIR}/app/user/default/workflows\"]'"
    info "It tracks upstream: this install is the newest release on the day it ran. A re-run never upgrades it; to upgrade, update ${COMFYUI_DIR}/app yourself."
}

# comfyui_setup: everything above. Never fails the install.
comfyui_setup() {
    comfyui_wanted || return 0
    local retry="sudo ./install.sh --comfyui"
    if [[ "$TARGET" != "public" ]]; then
        info "ComfyUI on the reference host is installed and started by its own procedure (${COMFYUI_DIR}, ${COMFYUI_UNIT}.service); nothing is changed here"
        return 0
    fi

    local app="${COMFYUI_DIR}/app" venv="${COMFYUI_DIR}/venv" marker="${COMFYUI_DIR}/venv/.forge-comfyui-installed"
    local have_app=0 have_venv=0 launcher_dir="${FORGE_LAUNCHER_DIR:-/usr/local/lib/forge}" unit_dir="${FORGE_UNIT_DIR:-/etc/systemd/system}"
    [[ -d "$app" ]] && have_app=1
    [[ -d "$venv" ]] && have_venv=1

    # Refusals, before anything is changed.
    local missing; missing="$(comfyui_missing_tools)"
    if [[ -n "$missing" && ( $have_app -eq 0 || $have_venv -eq 0 ) ]]; then
        skip "ComfyUI" "it needs: ${missing}. Install them, then run: ${retry}"
        return 0
    fi
    local venv_adopted=0 venv_unprobed=0
    if [[ $have_venv -eq 1 ]]; then
        # An existing environment is only taken for a finished one when it is (see comfyui_venv_usable); otherwise it is left exactly as it is and nothing is built
        # over it: it may be somebody's own, or the half of an interrupted run. The check runs code of the venv, so a dry run does not make it (and says so).
        if [[ $DRY_RUN -eq 1 && ! -f "$marker" ]]; then
            venv_unprobed=1
        elif ! comfyui_venv_usable "$venv" "${COMFYUI_DIR}/forge-comfyui.env"; then
            skip "ComfyUI" "${venv} exists but is not a finished ComfyUI environment (it has no completion marker, and torch does not import when run as ${SERVICE_USER}); it was left untouched and nothing was built over it. Repair it, or move it aside so a new one is built, then run: ${retry}"
            return 0
        fi
        venv_adopted=1
        comfyui_local_gfx "$venv"            # no network: nothing is downloaded for an environment that exists, so an offline re-run still restores its files
    elif ! comfyui_pick_index; then
        skip "ComfyUI" "${COMFYUI_WHY}. Run again once it can be found: ${retry}"
        return 0
    fi
    if [[ $have_app -eq 0 || $have_venv -eq 0 ]]; then
        local free; free="$(comfyui_free_gib "$COMFYUI_DIR")"
        if [[ -n "$free" && "$free" -lt "$COMFYUI_MIN_FREE_GIB" ]]; then
            skip "ComfyUI" "${free} GiB free for ${COMFYUI_DIR}, ${COMFYUI_MIN_FREE_GIB} needed (the environment is about 7 GiB plus downloads; models are extra)"
            return 0
        fi
    fi
    local ref="" ref_kind=""
    if [[ $have_app -eq 0 ]]; then
        if [[ -n "${COMFYUI_REF}" ]]; then ref="${COMFYUI_REF}"; ref_kind="the ref you named (FORGE_COMFYUI_REF)"
        else
            if ! comfyui_latest_tag; then
                skip "ComfyUI" "could not find ComfyUI's newest release at ${COMFYUI_REPO}${COMFYUI_WHY:+ (${COMFYUI_WHY})}; run again: ${retry}"
                return 0
            fi
            ref="${COMFYUI_LATEST}"; ref_kind="the newest release tag"
        fi
    fi

    if [[ $DRY_RUN -eq 1 ]]; then
        if [[ $venv_adopted -eq 1 ]]; then info "[dry-run] GPU architecture ${COMFYUI_GFX:-not known} (read from this machine; AMD's index is not asked because the environment exists)"
        else info "[dry-run] GPU architecture ${COMFYUI_GFX}; AMD's wheel index ${COMFYUI_INDEX} exists"; fi
        if [[ $have_app -eq 1 ]]; then info "[dry-run] ${app} is already there and would be left as it is"
        else info "[dry-run] would fetch ${COMFYUI_REPO} @ ${ref} (${ref_kind}) into ${app} (git init, remote add, fetch --depth 1, checkout --detach)"; fi
        if [[ $have_venv -eq 1 ]]; then
            info "[dry-run] ${venv} is already there and would be left as it is"
            [[ $venv_unprobed -eq 0 ]] || info "[dry-run] it has no completion marker: a real run adopts it only if its torch imports as ${SERVICE_USER}, and refuses it otherwise; that check runs code from the venv, so a dry run does not make it"
        else
            info "[dry-run] would run: uv venv --python-preference only-system --python ${COMFYUI_PYTHON} ${venv}"
            info "[dry-run] would run: uv pip install --python ${venv}/bin/python --no-cache --index-url ${COMFYUI_INDEX} ${COMFYUI_TORCH_PACKAGES}   (the newest wheels there)"
            info "[dry-run] would run: uv pip install --python ${venv}/bin/python --no-cache --extra-index-url ${COMFYUI_INDEX} -r ${app}/requirements.txt"
        fi
        info "[dry-run] would write (never over an existing file): ${launcher_dir}/start-comfyui.sh, ${unit_dir}/${COMFYUI_UNIT}.service (generated; not enabled, not started), ${COMFYUI_DIR}/forge-comfyui.env, ${app}/extra_model_paths.yaml, and create ${COMFYUI_DIR}/output and ${COMFYUI_DIR}/models"
        comfyui_print_next_steps
        return 0
    fi

    # The tree belongs to the service user: it runs ComfyUI, writes its output and installs custom nodes.
    mkdir -p "$COMFYUI_DIR" && chown "${SERVICE_USER}:" "$COMFYUI_DIR" 2>/dev/null || { skip "ComfyUI" "cannot create ${COMFYUI_DIR}"; return 0; }
    local created_app=0 commit=""

    if [[ $have_app -eq 1 ]]; then
        commit="$(comfyui_head "$app")"
        if [[ -n "$commit" ]]; then info "ComfyUI is already in ${app} (at ${commit:0:7}) and is left as it is; this step never upgrades it"
        else info "${app} is not a git checkout of ComfyUI that this step can read; it is left as it is"; fi
    else
        info "Fetching ${COMFYUI_REPO} @ ${ref} (${ref_kind}) into ${app}"
        created_app=1
        local errf why=""
        errf="$(mktemp 2>/dev/null)" || errf=""      # "" when mktemp fails: git's error text is then simply not captured (never /dev/null: it is removed below)
        if { run_as "${SERVICE_USER}" git init -q "$app" \
             && run_as "${SERVICE_USER}" git -C "$app" remote add origin "$COMFYUI_REPO" \
             && run_as "${SERVICE_USER}" git -C "$app" fetch -q --depth 1 origin "$ref" \
             && run_as "${SERVICE_USER}" git -c advice.detachedHead=false -C "$app" checkout -q --detach FETCH_HEAD; } 2>"${errf:-/dev/null}"; then
            commit="$(comfyui_head "$app")"
        fi
        [[ -n "$errf" && -s "$errf" ]] && why="$(tail -n 1 "$errf")"
        comfyui_rm_tmp "$errf"
        if [[ -z "$commit" ]]; then
            rm -rf "$app"
            skip "ComfyUI" "could not fetch ${COMFYUI_REPO} at ${ref}${why:+ (git said: ${why})}; run again: ${retry}"
            return 0
        fi
        ok "ComfyUI ${ref} fetched (commit ${commit:0:7})"
    fi

    local torch_version=""
    if [[ $have_venv -eq 1 ]]; then
        ok "The Python environment ${venv} is already there and is left as it is"
    else
        info "Creating ${venv} (the system python${COMFYUI_PYTHON}) and installing the newest ROCm PyTorch wheels from ${COMFYUI_INDEX}"
        # shellcheck disable=SC2086  # COMFYUI_TORCH_PACKAGES is a list of package names, split on purpose
        if ! { run_as "${SERVICE_USER}" uv venv --quiet --python-preference only-system --python "${COMFYUI_PYTHON}" "$venv" \
               && run_as "${SERVICE_USER}" uv pip install --quiet --python "${venv}/bin/python" --no-cache --index-url "${COMFYUI_INDEX}" ${COMFYUI_TORCH_PACKAGES} \
               && run_as "${SERVICE_USER}" uv pip install --quiet --python "${venv}/bin/python" --no-cache --extra-index-url "${COMFYUI_INDEX}" -r "${app}/requirements.txt"; }; then
            # A half-made environment must not be taken for a finished one by the next run.
            rm -rf "$venv"
            [[ $created_app -eq 1 ]] && info "The ComfyUI checkout in ${app} is kept; the next run only repeats the environment"
            skip "ComfyUI" "the Python environment could not be built (see above); run again: ${retry}"
            return 0
        fi
        torch_version="$(comfyui_pkg_version "$venv" torch)"
        printf 'ref=%s\ncommit=%s\ngpu=%s\nindex=%s\ntorch=%s\n' "${ref:-existing}" "$commit" "${COMFYUI_GFX}" "${COMFYUI_INDEX}" "${torch_version}" \
            | run_as "${SERVICE_USER}" tee "$marker" >/dev/null 2>&1 || true
        ok "ComfyUI's Python environment is built (torch ${torch_version:-unknown} from ${COMFYUI_INDEX})"
    fi

    # Folders: output, and models outside the git tree with an extra_model_paths.yaml that names them.
    local d
    for d in output models models/checkpoints models/clip models/clip_vision models/configs models/controlnet models/diffusion_models models/embeddings \
             models/loras models/text_encoders models/unet models/upscale_models models/vae models/vae_approx; do
        [[ -d "${COMFYUI_DIR}/${d}" ]] || run_as "${SERVICE_USER}" mkdir -p "${COMFYUI_DIR}/${d}" || warn "ComfyUI: could not create ${COMFYUI_DIR}/${d}"
    done
    local tmp; tmp="$(mktemp -d)" || { skip "ComfyUI" "no temporary folder"; return 0; }
    local kept=0
    if comfyui_render_model_paths >"${tmp}/extra_model_paths.yaml"; then
        comfyui_place "ComfyUI model paths" "${tmp}/extra_model_paths.yaml" "${app}/extra_model_paths.yaml" 0644 "${SERVICE_USER}" || kept=1
    else
        warn "ComfyUI: could not write the model paths text to a temporary file; extra_model_paths.yaml was not written"; kept=1
    fi

    # The environment file, the launcher and the unit.
    local purelib envf="${COMFYUI_DIR}/forge-comfyui.env" have_env=0
    # As the service user: the venv is theirs and holds code from downloaded wheels (.pth files, sitecustomize) that must never run as root.
    purelib="$(run_as "${SERVICE_USER}" "${venv}/bin/python" -c 'import sysconfig; print(sysconfig.get_paths()["purelib"])' 2>/dev/null || true)"
    if [[ -z "$purelib" ]]; then
        warn "ComfyUI: could not read the venv's package folder from ${venv}/bin/python; the environment file was not written"
        kept=1
    elif ! comfyui_render_env "$purelib" >"${tmp}/forge-comfyui.env"; then
        warn "ComfyUI: the venv has no ROCm SDK folders under ${purelib}; the environment file was not written (the wheels may not be ROCm builds)"
        kept=1
    else
        comfyui_place "ComfyUI environment" "${tmp}/forge-comfyui.env" "$envf" 0644 "${SERVICE_USER}" || kept=1
    fi
    [[ -f "$envf" ]] && have_env=1
    # The launcher text is read from the repository checkout. A missing asset is reported and the launcher left unwritten: under `set -e` an unguarded read would
    # abort the whole install (this step never fails it), and the redirect would already have created an empty file to install.
    if comfyui_render_launcher >"${tmp}/start-comfyui.sh" 2>/dev/null && [[ -s "${tmp}/start-comfyui.sh" ]]; then
        if comfyui_place "ComfyUI launcher" "${tmp}/start-comfyui.sh" "${launcher_dir}/start-comfyui.sh" 0755; then label_bin "${launcher_dir}/start-comfyui.sh"; else kept=1; fi
    else
        warn "ComfyUI: the launcher text could not be read from ${SCRIPT_DIR}/go/internal/smith/launchers/start-comfyui.sh (missing or empty); no launcher was written"
        kept=1
    fi
    local unit_new=0; [[ -e "${unit_dir}/${COMFYUI_UNIT}.service" ]] || unit_new=1
    if comfyui_render_unit "$launcher_dir" >"${tmp}/${COMFYUI_UNIT}.service"; then
        comfyui_place "ComfyUI unit" "${tmp}/${COMFYUI_UNIT}.service" "${unit_dir}/${COMFYUI_UNIT}.service" 0644 || kept=1
    else
        warn "ComfyUI: could not write the unit text to a temporary file; the unit was not written"; kept=1
    fi
    rm -rf "$tmp"
    # A new unit file is read by systemd; it is never enabled and never started here.
    if [[ $unit_new -eq 1 ]] && host_has_systemd; then systemctl daemon-reload || warn "systemctl daemon-reload failed"; fi

    # A check that does not fail the install: does the venv's torch import, and see the GPU, with the environment the service uses (the environment file)?
    if [[ $have_env -eq 1 ]]; then
        local seen envs=()
        while IFS= read -r d; do [[ -n "$d" && "$d" != \#* ]] && envs+=("$d"); done <"$envf"
        seen="$(run_as "${SERVICE_USER}" env ${envs[@]+"${envs[@]}"} "${venv}/bin/python" -c 'import torch; print(torch.__version__, bool(torch.version.hip), torch.cuda.is_available())' 2>&1 | tail -n 1 || true)"
        if [[ "$seen" == *" True True" ]]; then ok "PyTorch ${seen%% *} sees the GPU through ROCm"
        else warn "ComfyUI's PyTorch did not report a usable GPU (the venv's python said: ${seen:-nothing}); check with: ${venv}/bin/python -c 'import torch; print(torch.cuda.is_available())'"; fi
    fi

    # Ready means the three things the service needs are really there: a file kept because it differs from ours counts (it is in place), one that could not be
    # written does not. install.sh's summary tells the operator to start the service only when this is 1.
    local lacking="" lacking_n=0
    [[ -f "${unit_dir}/${COMFYUI_UNIT}.service" ]] || { lacking+="${lacking:+, }the unit"; lacking_n=$((lacking_n+1)); }
    [[ -f "${launcher_dir}/start-comfyui.sh" ]]    || { lacking+="${lacking:+, }the launcher"; lacking_n=$((lacking_n+1)); }
    [[ $have_env -eq 1 ]]                          || { lacking+="${lacking:+, }the environment file"; lacking_n=$((lacking_n+1)); }
    if (( lacking_n > 0 )); then
        COMFYUI_READY=0
        skip "ComfyUI" "installed in ${COMFYUI_DIR}, but ${lacking} could not be put in place (see above), so it cannot be started yet. Fix that, then run: ${retry}"
        return 0
    fi
    COMFYUI_READY=1
    if (( kept == 0 )); then ok "ComfyUI is set up: launcher, unit (not enabled, not started) and environment are in place"
    else warn "ComfyUI is installed, but some of its files were kept or could not be written (see above)"; fi
    comfyui_print_next_steps
    return 0
}
