#!/usr/bin/env bash
# installer/radiance.sh — the Radiance engine (unofficial fork) steps of install.sh.
#
# Sourced by install.sh (and by installer/test_radiance.sh, which drives it with stub tools).
# Design and decisions: docs/radiance-installer-and-catalog-plan.md. What it does, in order:
#
#   rad_step            decide (auto: only on hardware the KGC matcher recognises), check prerequisites,
#                       fetch the PINNED tag, verify the commit hash, build, run the fast tests
#                       (informational: compared with the failures recorded for the tag), fix
#                       permissions and the SELinux label.
#   rad_haru_step       the same for the Haru 4B speech-to-speech engine, on a second PINNED build
#                       (--haru; asks by default). Never the same directory as the first build: the
#                       reference host runs its production Haru build elsewhere and that one is not
#                       rebuilt by an installer.
#   rad_register_build  after the daemon is up: register each built engine in the catalog through
#                       `forge radiance register-build` (the guarded API; a short-lived key it revokes).
#   rad_offer_models    print the optional container downloads (never downloads anything itself).
#
# It never fails the install: every problem is a warning and the llama.cpp/Vulkan stack is complete
# without it. It never adds a unit, a service, a sudo helper or a venv. It does not edit the
# bootloader: when cwsr_enable is off it prints the exact kernel-parameter line and the reboot note.
#
# Expects install.sh's helpers (ok/warn/info/step) and variables (TARGET, DRY_RUN, SCRIPT_DIR,
# ROCM_ROOT, MODELS_DIR, YES) to exist. Every knob is an environment variable so a release moves
# one string.

# ── The first pin: move these three together, in the same commit (and record the fast-test baseline). ──
RADIANCE_REPO="${FORGE_RADIANCE_REPO:-https://github.com/jsaigou/radiance-strix.git}"
# The default pin is the fork's 2.x tag. It supersedes the pre-2.x line (strix-halo-r1/r2, engine
# kind `radiance`, flags on the command line): a 2.x build takes a YAML file and is registered as
# engine kind `radiance2`, which is what `rad_engine_kind` below decides from the ref.
RADIANCE_REF="${FORGE_RADIANCE_REF:-strix-halo-2x-r1}"
RADIANCE_COMMIT="${FORGE_RADIANCE_COMMIT:-e3374ff094979ddf44d8a9e8ed35ba3c12b00956}"
# The fast tests that fail on the pristine 2.x base (f1113ee9) this tag carries, from the base2x
# fast suite recorded in status/ctest-base2x.log. Re-confirm the set on the tag at install time:
# an added failure is reported, never hidden.
RADIANCE_BASELINE_FAILS="${FORGE_RADIANCE_BASELINE_FAILS:-avx_check mm_test shipped_plugins_test spark25_convert_test}"
RADIANCE_GFX="${FORGE_RADIANCE_GFX:-gfx1151}"
RADIANCE_MIN_FREE_GIB="${FORGE_RADIANCE_MIN_FREE_GIB:-15}"

# ── The Haru 4B pin (--haru), a SEPARATE build: the first pin's tree has no Haru plugin. ──────────────
# The container was built and tested at commit 3eafc24 ("Release HS-1b"); later commits on haru/main are
# untested with it. The pin is therefore the commit itself, fetched directly — no tag or branch has to
# exist on the fork and nothing can move under the installer. FORGE_HARU_REF names a tag or branch to
# clone instead, if one is ever preferred.
HARU_REPO="${FORGE_HARU_REPO:-$RADIANCE_REPO}"
HARU_REF="${FORGE_HARU_REF:-}"
HARU_COMMIT="${FORGE_HARU_COMMIT:-3eafc2440bb0794ab62c48ebe47116bd95ea5c49}"
# The name it is known by in messages and in its catalog build name (the commit stays the pin).
HARU_LABEL="${FORGE_HARU_LABEL:-haru-hs1b}"
# No fast-test baseline has been recorded for this tree: every failure is reported, and the build kept.
HARU_BASELINE_FAILS="${FORGE_HARU_BASELINE_FAILS:-}"
HARU_MIN_FREE_GIB="${FORGE_HARU_MIN_FREE_GIB:-15}"
# The reference host's production Haru tree (build 27, HS-1b); the older /opt/radiance/strix-halo-haru is the build-26 rollback.
HARU_PRODUCTION_DIR="${FORGE_HARU_PRODUCTION_DIR:-/opt/radiance/strix-halo-haru-hs1b}"
# on = install it; off = skip; ask = one question on an interactive run (--yes never installs it).
HARU_MODE="${HARU_MODE:-ask}"

# on = build even where the matcher does not recognise the hardware; off = skip; auto = matcher decides.
RADIANCE_MODE="${RADIANCE_MODE:-auto}"
RADIANCE_BUILT=0          # set to 1 once a usable build directory exists (registration needs it)
RADIANCE_BUILD_DIR=""
HARU_BUILT=0
HARU_BUILD_DIR=""
HARU_REUSED=0             # 1: an existing Haru build was adopted, so it is not registered again
HARU_REGISTERED=0         # 1: this run registered (or would register) the Haru build in the catalog
# rad_build_pinned's outputs, so the same code can serve both builds.
RAD_LAST_BUILT=0
RAD_LAST_DIR=""
RAD_CWSR_NOTED=0          # 1 once the cwsr_enable note has been printed (both engine steps ask)

rad_default_dir() {
    if [[ "${TARGET:-dev}" == "dev" ]]; then echo "${FORGE_RADIANCE_DIR:-/opt/radiance/${RADIANCE_REF}}"
    else echo "${FORGE_RADIANCE_DIR:-/opt/forge/radiance/${RADIANCE_REF}}"; fi
}

# The Haru build's own directory, never the first pin's. The reference host runs production Haru
# from /opt/radiance/strix-halo-haru-hs1b (catalog build 27, "Release HS-1b"); the older
# /opt/radiance/strix-halo-haru is the build-26 rollback tree. Neither is rebuilt or registered again
# here: an existing build at the pin is reused (FORGE_HARU_DIR names another; FORGE_HARU_NAME its
# catalog name when it has to be registered).
#
# Only a tree whose git metadata proves the pinned commit is adopted automatically: the reference host's
# build-27 tree is a copied build/ directory with no .git, so its commit cannot be checked. Name it with
# FORGE_HARU_DIR to use it deliberately.
rad_haru_existing() {
    [[ "${TARGET:-dev}" == "dev" && -z "${FORGE_HARU_DIR:-}" ]] || return 1
    [[ -d "${HARU_PRODUCTION_DIR}/.git" && -x "${HARU_PRODUCTION_DIR}/build/bin/radiance" ]] || return 1
    [[ "$(git -C "${HARU_PRODUCTION_DIR}" rev-parse HEAD 2>/dev/null)" == "$HARU_COMMIT" ]] || return 1
    echo "${HARU_PRODUCTION_DIR}"
}

rad_haru_dir() {
    if [[ -n "${FORGE_HARU_DIR:-}" ]]; then echo "${FORGE_HARU_DIR}"; return 0; fi
    rad_haru_existing && return 0
    if [[ "${TARGET:-dev}" == "dev" ]]; then echo "/opt/radiance/haru-hs1b"
    else echo "${ENGINE_ROOT:-/opt/forge}/radiance/haru-hs1b"; fi
}

# Run a command, or print it under --dry-run. Output of a real run goes to the log when given.
rad_run() {
    if [[ "${DRY_RUN:-0}" -eq 1 ]]; then info "[dry-run] would run: $*"; return 0; fi
    "$@"
}

# 0 = this host should get the engine. auto asks the KGC matcher (the same one that picks the hardware
# profile): it recognises gfx1151 today.
rad_wanted() {
    case "${RADIANCE_MODE}" in
        off) info "Radiance engine skipped (--no-radiance)"; return 1 ;;
        on)  return 0 ;;
    esac
    local out rc matcher="${RAD_KGC_MATCH_CMD:-python3 ${SCRIPT_DIR:-.}/installer/kgc-match.py}"
    out="$(${matcher} 2>/dev/null)" && rc=0 || rc=$?
    if [[ $rc -eq 0 && -n "$out" ]]; then
        info "Hardware profile ${out}: the Radiance engine is built by default here"
        return 0
    fi
    info "Radiance engine skipped: this hardware is not one the fork supports (${RADIANCE_GFX}); pass --radiance to build anyway"
    return 1
}

# 0 = install the Haru build too. ask only ever installs it when someone says yes to the question:
# --yes, --dry-run and a non-interactive run never download or build it unasked.
rad_haru_wanted() {
    case "${HARU_MODE}" in
        on) return 0 ;;
        off) return 1 ;;
    esac
    [[ "${DRY_RUN:-0}" -eq 0 && "${YES:-0}" -ne 1 && -t 0 ]] || return 1
    # Do not offer something that cannot run here: ask only where the matcher recognises the hardware.
    local matcher="${RAD_KGC_MATCH_CMD:-python3 ${SCRIPT_DIR:-.}/installer/kgc-match.py}" profile
    profile="$(${matcher} 2>/dev/null)" || return 1
    [[ -n "$profile" ]] || return 1
    echo -e "\n    ${BOLD:-}Speech-to-speech (Haru 4B, optional)${NC:-}"
    info "A full-duplex voice model: a 9.8 GiB container, about 13 minutes of engine build, and about 13 GiB of memory while it is loaded."
    info "It runs beside the language slots and needs ROCm and amdgpu.cwsr_enable=1."
    echo -en "\n  Install Haru 4B? [y/N]: "
    local answer; read -r answer || answer="n"
    if [[ "${answer,,}" == "y" ]]; then HARU_MODE=on; return 0; fi
    return 1
}

# The ROCm root to build against: ROCM_ROOT if set, else what pf_find_rocm found ("path version").
rad_rocm() {
    if [[ -n "${FORGE_RADIANCE_ROCM:-}" && -d "${FORGE_RADIANCE_ROCM}" ]]; then echo "${FORGE_RADIANCE_ROCM}"; return 0; fi
    if [[ -n "${ROCM_ROOT:-}" && -d "${ROCM_ROOT}" ]]; then echo "${ROCM_ROOT}"; return 0; fi
    if declare -F pf_find_rocm >/dev/null; then
        local loc; loc="$(pf_find_rocm 2>/dev/null)" || return 1
        [[ -n "$loc" ]] && { echo "${loc%% *}"; return 0; }
    fi
    return 1
}

rad_hip_compiler() {
    local r="$1"
    for c in "${r}/lib/llvm/bin/clang++" "${r}/llvm/bin/clang++" "${r}/bin/hipcc"; do
        [[ -x "$c" ]] && { echo "$c"; return 0; }
    done
    return 1
}

# Free GiB on the filesystem that will hold `path` (its nearest existing parent).
rad_free_gib() {
    local p="$1"
    while [[ ! -d "$p" && "$p" != "/" ]]; do p="$(dirname "$p")"; done
    df -Pk "$p" 2>/dev/null | awk 'NR==2 { printf "%d\n", $4/1048576 }'
}

# Names of the fast tests that failed, from `ctest` output ("  51 - mm_test (Failed)").
rad_failed_tests() {
    sed -n -E 's/^[[:space:]]*[0-9]+ - ([A-Za-z0-9_.-]+) \((Failed|Timeout|SEGFAULT|Exception).*/\1/p' | sort -u
}

# Failures that are not in the recorded baseline (one per line); the argument names another baseline.
rad_new_failures() {
    local baseline=" ${1-$RADIANCE_BASELINE_FAILS} " t
    while read -r t; do
        [[ -z "$t" ]] && continue
        [[ "$baseline" == *" $t "* ]] || echo "$t"
    done
}

rad_cwsr_note() {
    [[ "${RAD_CWSR_NOTED:-0}" -eq 1 ]] && return 0   # both engine steps ask; say it once
    RAD_CWSR_NOTED=1
    local f=/sys/module/amdgpu/parameters/cwsr_enable v
    if [[ -r "$f" ]]; then v="$(cat "$f")"; else v="unreadable"; fi
    if [[ "$v" == "1" ]]; then ok "amdgpu cwsr_enable is 1 (the engine's host check passes)"; return; fi
    warn "amdgpu cwsr_enable is '${v}', and the engine refuses to serve without it. It cannot be changed at runtime: add"
    warn "  amdgpu.cwsr_enable=1"
    warn "to the kernel command line (your bootloader's config), then reboot once. This installer does not edit the bootloader."
}

# The build tools and a ROCm with a HIP compiler, checked once per engine step. Sets RAD_ROCM/RAD_HIPCC.
#   rad_prereqs <engine label> <the flag that silences this step>
rad_prereqs() {
    local label="$1" hint="$2" missing=() t rocm hipcc=""
    for t in git cmake ninja c++; do command -v "$t" >/dev/null 2>&1 || missing+=("$t"); done
    rocm="$(rad_rocm)" || rocm=""
    if [[ -z "$rocm" ]]; then missing+=("a ROCm install (set ROCM_ROOT)")
    else hipcc="$(rad_hip_compiler "$rocm")" || missing+=("a HIP compiler under ${rocm}"); fi
    if (( ${#missing[@]} > 0 )); then
        warn "${label} not built: missing ${missing[*]}. Install them and re-run, or pass ${hint} to silence this."
        return 1
    fi
    RAD_ROCM="$rocm"; RAD_HIPCC="$hipcc"
}

# Everything before the daemon exists for ONE pinned build: free space, fetch, verify, build, test,
# permissions. Sets RAD_LAST_BUILT/RAD_LAST_DIR; warns and returns 0 on every failure (never aborts).
#   rad_build_pinned <label> <repo> <ref> <commit> <dir> <baseline fails> <min free GiB>
rad_build_pinned() {
    local label="$1" repo="$2" ref="$3" commit="$4" dir="$5" baseline="$6" min_free="$7"
    RAD_LAST_BUILT=0; RAD_LAST_DIR=""

    local free
    free="$(rad_free_gib "$dir")"
    if [[ -n "$free" && "$free" -lt "$min_free" ]]; then
        warn "${label} not built: ${free} GiB free for ${dir}, ${min_free} needed for the tree and build"
        return 0
    fi

    # Already built at the pinned commit? Then there is nothing to do but register it.
    if [[ -d "${dir}/.git" && -x "${dir}/build/bin/radiance" ]] &&
       [[ "$(git -C "$dir" rev-parse HEAD 2>/dev/null)" == "$commit" ]]; then
        ok "${label} ${ref:-${commit:0:12}} already built at ${dir}/build (commit ${commit:0:7})"
        RAD_LAST_BUILT=1; RAD_LAST_DIR="${dir}/build"
        return 0
    fi

    # A ref name is cloned; an empty ref means the commit is the pin and is fetched directly (no tag or
    # branch has to exist for it, and it cannot be retagged).
    local use_ref=1
    [[ -z "$ref" ]] && use_ref=0

    if [[ $use_ref -eq 1 ]]; then info "Fetching ${repo} @ ${ref} into ${dir}"
    else info "Fetching ${repo} @ commit ${commit:0:12} into ${dir}"; fi
    if [[ "${DRY_RUN:-0}" -eq 1 ]]; then
        if [[ $use_ref -eq 1 ]]; then
            info "[dry-run] would run: git clone --branch ${ref} --depth 1 ${repo} ${dir}"
        else
            info "[dry-run] would run: git init ${dir} && git remote add origin ${repo} && git fetch --depth 1 origin ${commit} && git checkout --detach FETCH_HEAD"
        fi
        info "[dry-run] would verify HEAD is ${commit}"
        info "[dry-run] would run: cmake -S ${dir} -B ${dir}/build -G Ninja -DCMAKE_BUILD_TYPE=Release -DRAD_GPU_TARGETS=${RADIANCE_GFX} -DCMAKE_PREFIX_PATH=${RAD_ROCM:-} -DCMAKE_HIP_COMPILER=${RAD_HIPCC:-} -DCMAKE_HIP_ARCHITECTURES=${RADIANCE_GFX}"
        info "[dry-run] would run: cmake --build ${dir}/build  (about 13 minutes at 12 jobs), then ctest -L fast (informational)"
        info "[dry-run] would set the plugin directory non-writable by group/other, label bin/ and radiance_home/ bin_t when SELinux is on, and register the build after the daemon starts"
        RAD_LAST_DIR="${dir}/build"
        return 0
    fi

    mkdir -p "$(dirname "$dir")" || { warn "${label} not built: cannot create $(dirname "$dir")"; return 0; }
    if [[ -e "$dir" ]]; then
        warn "${label} not built: ${dir} exists but is not a build of ${commit:0:7}; move it aside and re-run"
        return 0
    fi
    local got=""
    if [[ $use_ref -eq 1 ]]; then
        if ! git -c advice.detachedHead=false clone --quiet --branch "$ref" --depth 1 "$repo" "$dir"; then
            warn "${label} not built: could not fetch ${repo} @ ${ref} (offline? tag missing?)"
            return 0
        fi
        got="$(git -C "$dir" rev-parse HEAD)"
        if [[ "$got" != "$commit" ]]; then
            warn "${label} not built: ${ref} resolved to ${got:0:12}, not the pinned ${commit:0:12}. A retagged ref is refused; ${dir} is left for inspection."
            return 0
        fi
        ok "Fetched ${ref} (commit ${got:0:7}, matches the pin)"
    else
        if ! { mkdir -p "$dir" && git -C "$dir" init -q && git -C "$dir" remote add origin "$repo" \
               && git -C "$dir" fetch -q --depth 1 origin "$commit" \
               && git -C "$dir" checkout -q --detach FETCH_HEAD; }; then
            rm -rf "$dir"   # this branch created it; a half tree would trip the exists-guard next run
            warn "${label} not built: could not fetch commit ${commit:0:12} from ${repo} (offline? the remote will not serve that commit?) Set FORGE_HARU_REF (or FORGE_RADIANCE_REF) to a tag or branch that contains it."
            return 0
        fi
        got="$(git -C "$dir" rev-parse HEAD)"
        if [[ "$got" != "$commit" ]]; then
            warn "${label} not built: fetched ${got:0:12}, not the pinned ${commit:0:12}; ${dir} is left for inspection."
            return 0
        fi
        ok "Fetched commit ${got:0:7} (the pin itself: nothing to retag)"
    fi

    info "Configuring and building (this takes a while) ..."
    local log="${dir}/install-build.log"
    if ! { cmake -S "$dir" -B "${dir}/build" -G Ninja -DCMAKE_BUILD_TYPE=Release \
              -DRAD_GPU_TARGETS="${RADIANCE_GFX}" -DCMAKE_PREFIX_PATH="${RAD_ROCM:-}" \
              -DCMAKE_HIP_COMPILER="${RAD_HIPCC:-}" -DCMAKE_HIP_ARCHITECTURES="${RADIANCE_GFX}" \
          && cmake --build "${dir}/build" -j"$(nproc)"; } >"$log" 2>&1; then
        warn "${label} build failed; see ${log} (the rest of the install is unaffected)"
        return 0
    fi
    ok "${label} built: ${dir}/build/bin/radiance"

    # The fast suite is informational. Compare the failing set with this build's recorded baseline.
    local tlog="${dir}/install-tests.log" newf
    ( cd "${dir}/build" && ctest -L fast -j"$(nproc)" ) >"$tlog" 2>&1 || true
    newf="$(rad_failed_tests <"$tlog" | rad_new_failures "$baseline" | tr '\n' ' ')"
    if [[ -z "${newf// /}" ]]; then
        if [[ -n "${baseline// /}" ]]; then
            ok "Fast tests: no failures beyond the recorded stock-upstream baseline (${baseline// /, })"
        else
            ok "Fast tests: no failures"
        fi
    else
        warn "Fast tests: failures not in the recorded baseline: ${newf}(see ${tlog}); the build is kept, but treat it as unverified"
    fi

    # The engine dlopens whatever it finds under radiance_home: nothing untrusted may write there.
    chown -R "${RADIANCE_OWNER:-testuser:testuser}" "$dir" 2>/dev/null || true
    chmod -R go-w "${dir}/build/radiance_home" "${dir}/build/bin" 2>/dev/null || true
    if command -v chcon >/dev/null 2>&1 && [[ "$(getenforce 2>/dev/null)" != "Disabled" ]]; then
        chcon -R -t bin_t "${dir}/build/bin" "${dir}/build/radiance_home" 2>/dev/null \
            && ok "SELinux: engine binaries and plugins labelled bin_t" \
            || warn "Could not label ${dir}/build for SELinux; run: chcon -R -t bin_t ${dir}/build/bin ${dir}/build/radiance_home"
    fi
    RAD_LAST_BUILT=1; RAD_LAST_DIR="${dir}/build"
}

# The first engine: the current release tag, on any host the matcher recognises.
rad_step() {
    step "Radiance engine (unofficial fork, pinned ${RADIANCE_REF})"
    rad_wanted || return 0
    rad_prereqs "Radiance engine" "--no-radiance" || return 0
    rad_cwsr_note
    rad_build_pinned "Radiance engine" "$RADIANCE_REPO" "$RADIANCE_REF" "$RADIANCE_COMMIT" \
        "$(rad_default_dir)" "$RADIANCE_BASELINE_FAILS" "$RADIANCE_MIN_FREE_GIB"
    RADIANCE_BUILT="$RAD_LAST_BUILT"; RADIANCE_BUILD_DIR="$RAD_LAST_DIR"
}

# The Haru 4B engine: a second, separately pinned build (it has the duplex plugin; the first pin does not).
rad_haru_step() {
    step "Haru 4B speech-to-speech engine (Radiance fork, pinned ${HARU_LABEL} ${HARU_COMMIT:0:7})"
    if ! rad_haru_wanted; then
        info "Haru 4B is not installed (not selected)"
        return 0
    fi
    rad_cwsr_note
    local dir adopted=0
    HARU_REUSED=0
    if dir="$(rad_haru_existing)"; then
        HARU_REUSED=1; adopted=1
        info "Using the Haru build already on this host: ${dir}/build (set FORGE_HARU_DIR to build another)"
    else
        dir="$(rad_haru_dir)"
        if [[ -n "${FORGE_HARU_DIR:-}" && ! -d "${dir}/.git" && -x "${dir}/build/bin/radiance" ]]; then
            # Explicit operator choice, unverifiable commit: say so, and do not register it again.
            warn "${dir} carries no git metadata, so its commit cannot be checked; using it because FORGE_HARU_DIR names it. Set FORGE_HARU_NAME to its catalog build name if it must be registered."
            HARU_REUSED=1; adopted=1
        fi
        if [[ $adopted -eq 0 && -e "${HARU_PRODUCTION_DIR}" && ! -d "${HARU_PRODUCTION_DIR}/.git" ]]; then
            info "A Haru build is at ${HARU_PRODUCTION_DIR} without git metadata; it is not adopted automatically (FORGE_HARU_DIR names it if you want it used)."
        fi
    fi
    if [[ $adopted -eq 1 ]]; then
        HARU_BUILT=1; HARU_BUILD_DIR="${dir}/build"
    elif rad_prereqs "Haru Radiance engine" "--no-haru"; then
        rad_build_pinned "Haru Radiance engine" "$HARU_REPO" "$HARU_REF" "$HARU_COMMIT" \
            "$dir" "$HARU_BASELINE_FAILS" "$HARU_MIN_FREE_GIB"
        HARU_BUILT="$RAD_LAST_BUILT"; HARU_BUILD_DIR="$RAD_LAST_DIR"
    fi
    rad_haru_offer_model
}

# The container is 9.8 GiB: ask, never fetch it under --yes or on a non-interactive run.
rad_haru_offer_model() {
    local models="${MODELS_DIR:-/var/lib/forge/models}"
    local root; root="$(dirname "$models")"
    local dest="${models}/Haru-4B/haru-bf16.rad"
    if [[ -f "$dest" ]]; then
        ok "Haru 4B container already present: ${dest}"
        return 0
    fi
    # No engine, no container: only offer the 9.8 GiB download once the build is usable.
    [[ "$HARU_BUILT" -eq 1 || "${DRY_RUN:-0}" -eq 1 ]] || return 0
    local cmd=(python3 "${SCRIPT_DIR:-.}/installer/provision.py" --only haru-4b-bf16-rad --root "$root")
    if [[ "${DRY_RUN:-0}" -eq 1 ]]; then
        info "[dry-run] would offer: ${cmd[*]}  (9.8 GiB)"
        return 0
    fi
    if [[ "${YES:-0}" -eq 1 || "${SKIP_MODELS:-0}" -eq 1 || ! -t 0 ]] || ! command -v python3 >/dev/null 2>&1; then
        info "Haru 4B container not downloaded. Later: sudo ${cmd[*]}"
        return 0
    fi
    echo -en "\n  Download the 9.8 GiB Haru 4B container now? [y/N]: "
    local answer; read -r answer || answer="n"
    if [[ "${answer,,}" != "y" ]]; then
        info "Skipped. Later: sudo ${cmd[*]}"
        return 0
    fi
    if "${cmd[@]}"; then
        ok "Haru 4B container installed"
        [[ -n "${SERVICE_USER:-}" && -f "$dest" ]] && chown "${SERVICE_USER}:" "$dest" 2>/dev/null || true
    else
        warn "provision.py reported a failure; run it again later: sudo ${cmd[*]}"
    fi
}

# The engine kind a pinned ref is registered as: `radiance2` for the 2.x line (a YAML file per
# launch), `radiance` for the pre-2.x line (flags on the command line).
rad_engine_kind() {
    case "$1" in
        strix-halo-2x-*) echo radiance2 ;;
        *)               echo radiance ;;
    esac
}

# The catalog name for a build. The pre-2.x line publishes under radiance-unofficial/<ref>; the
# 2.x line publishes under radiance-strix/<tag without its strix- prefix>, as catalog build 29
# (`radiance-strix/halo-2x-r1-rocm-10.1`) does.
rad_build_name() {
    local ref="$1" ver="$2" prefix="radiance-unofficial"
    case "$ref" in
        strix-halo-2x-*) prefix="radiance-strix"; ref="${ref#strix-}" ;;
    esac
    echo "${prefix}/${ref}-rocm${ver:+-${ver}}"
}

# The Haru build's catalog name (FORGE_HARU_NAME names an existing registration instead).
rad_haru_catalog_name() {
    local ver; ver="$(basename "$(rad_rocm 2>/dev/null || echo rocm)" | sed -E 's/^rocm-?(therock-)?//')"
    echo "${FORGE_HARU_NAME:-$(rad_build_name "$HARU_LABEL" "$ver")}"
}

# After the daemon is healthy: register each build. Idempotent (the command reports an existing identical row).
#   rad_register_one <label> <build dir> <built 0|1> <name> <kind>   → 0 when registered (or would be, under --dry-run)
rad_register_one() {
    local label="$1" dir="$2" built="$3" name="$4" kind="${5:-radiance}" forge="${FORGE_BIN:-/opt/forge/forge}"
    [[ -n "$dir" ]] || return 1
    if [[ "${DRY_RUN:-0}" -eq 1 ]]; then
        info "[dry-run] would run: ${forge} radiance register-build -path ${dir} -name ${name} -kind ${kind}"
        return 0
    fi
    [[ "$built" -eq 1 ]] || return 1
    if "$forge" radiance register-build -path "$dir" -name "$name" -kind "$kind" -db "${FORGE_DB:-/var/lib/forge/forge.db}"; then
        ok "${label} build registered in the catalog as '${name}'"
        return 0
    fi
    warn "Could not register the ${label} build; once the daemon is up run: ${forge} radiance register-build -path ${dir} -name ${name} -kind ${kind}"
    return 1
}

rad_register_build() {
    local rocm_ver
    rocm_ver="$(basename "$(rad_rocm 2>/dev/null || echo rocm)" | sed -E 's/^rocm-?(therock-)?//')"
    rad_register_one "Radiance" "$RADIANCE_BUILD_DIR" "$RADIANCE_BUILT" "$(rad_build_name "$RADIANCE_REF" "$rocm_ver")" "$(rad_engine_kind "$RADIANCE_REF")" || true
    if [[ "${HARU_REUSED:-0}" -eq 1 && -z "${FORGE_HARU_NAME:-}" ]]; then
        # Registering an adopted tree under a new name could duplicate a row; without a name we cannot know
        # which one is its own. Say what to set rather than claim the rows are already there.
        info "Haru build ${HARU_BUILD_DIR} was adopted; set FORGE_HARU_NAME=<its catalog build name> so it can be (idempotently) registered and its catalog rows created"
        return 0
    fi
    if rad_register_one "Haru Radiance" "$HARU_BUILD_DIR" "$HARU_BUILT" "$(rad_haru_catalog_name)" "radiance"; then
        # shellcheck disable=SC2034  # read by installer/duplex.sh: nothing to register means nothing to add to the catalog
        HARU_REGISTERED=1
    fi
}

# Suggest (never download) the published containers; the user picks what fits their memory.
rad_offer_models() {
    [[ "$RADIANCE_BUILT" -eq 1 || "${HARU_BUILT:-0}" -eq 1 || "${DRY_RUN:-0}" -eq 1 ]] || return 0
    [[ -n "$RADIANCE_BUILD_DIR" || -n "${HARU_BUILD_DIR:-}" ]] || return 0
    local root; root="$(dirname "${MODELS_DIR:-/var/lib/forge/models}")"
    echo -e "\n    ${BOLD:-}Radiance containers (optional, published on Hugging Face by jsaigou)${NC:-}"
    if [[ "$RADIANCE_BUILT" -eq 1 || "${DRY_RUN:-0}" -eq 1 ]]; then
        info "Qwen3.6-35B-A3B W4/W5 (RTN)  21 GiB:  python3 installer/provision.py --only qwen36-35b-a3b-w4w5-rtn-rad  --root ${root}"
        info "Qwen3.6-35B-A3B W4/W5 (GPTQ) 21 GiB:  python3 installer/provision.py --only qwen36-35b-a3b-w4w5-gptq-rad --root ${root}"
        info "Qwen3.8-Flash-Next (UD size) 84 GiB:  python3 installer/provision.py --only qwen38-flash-next-ud-size-rad --root ${root}"
    fi
    if [[ "$HARU_BUILT" -eq 1 || ( "${HARU_MODE}" == "on" && "${DRY_RUN:-0}" -eq 1 ) ]]; then
        info "Haru 4B speech-to-speech  9.8 GiB:  python3 installer/provision.py --only haru-4b-bf16-rad          --root ${root}"
    fi
    info "Then add a config for the file in Settings → Catalog (Add Model); the engine is already registered."
}
