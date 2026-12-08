#!/usr/bin/env bash
# installer/test_comfyui.sh — tests for installer/comfyui.sh with stub tools (no root, no network, no GPU, no systemd, nothing real is cloned or installed).
#   bash installer/test_comfyui.sh
# The real host.sh (label_bin, skip) and llama.sh (GPU detection from a fake /sys tree) are sourced; git (including ls-remote), uv, curl (the index check),
# rocminfo, systemctl and chcon are stubs that log their calls, and uv "creates" a venv whose python answers the questions the step asks it.

# The harness sets globals for the sourced installer scripts and the stubs below, which shellcheck cannot see.
# shellcheck disable=SC2034
set -u
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO="$(cd "$HERE/.." && pwd)"
PASS=0; FAILN=0
T="$(mktemp -d)"; trap 'rm -rf "$T"' EXIT

OUT=""
ok()   { OUT+="ok: $*"$'\n'; }
warn() { OUT+="warn: $*"$'\n'; }
info() { OUT+="info: $*"$'\n'; }
fail() { OUT+="fail: $*"$'\n'; }
BOLD=""; NC=""

check() { if [[ "$2" -eq 0 ]]; then PASS=$((PASS+1)); else FAILN=$((FAILN+1)); echo "FAIL: $1"; echo "--- output ---"; echo "$OUT"; cat "$STUB_LOG" 2>/dev/null; echo "--------------"; fi; }
has()  { [[ "$OUT" == *"$1"* ]]; }
ran()  { grep -qF -- "$1" "$STUB_LOG"; }
nocalls() { [[ ! -s "$STUB_LOG" ]]; }

BIN="$T/bin"; mkdir -p "$BIN"
cat >"$BIN/git" <<'EOS'
#!/bin/sh
echo "git $*" >>"$STUB_LOG"
dir=""; prev=""
for a in "$@"; do [ "$prev" = "-C" ] && dir="$a"; prev="$a"; done
case "$*" in
  *"ls-remote --tags --refs"*)
    [ "${STUB_LSREMOTE_RC:-0}" = 0 ] || { echo "fatal: unable to access 'https://github.com/x/': Could not resolve host: github.com" >&2; exit "$STUB_LSREMOTE_RC"; }
    printf '%s\n' "${STUB_TAGS-1111111111111111111111111111111111111111	refs/tags/v0.9.0
2222222222222222222222222222222222222222	refs/tags/v0.10.0
3333333333333333333333333333333333333333	refs/tags/v0.47.0
4444444444444444444444444444444444444444	refs/tags/v0.48.0
5555555555555555555555555555555555555555	refs/tags/v0.49.0rc1
6666666666666666666666666666666666666666	refs/tags/nightly}" ;;
  "init -q "*) mkdir -p "$3/.git" ;;
  *" fetch "*) [ "${STUB_FETCH_RC:-0}" = 0 ] || echo "fatal: unable to access 'https://github.com/x/': Could not resolve host: github.com" >&2; exit "${STUB_FETCH_RC:-0}" ;;
  *" checkout "*) [ -d "$dir/.git" ] && : >"$dir/requirements.txt"; exit 0 ;;
  *"rev-parse HEAD"*) [ -d "$dir/.git" ] || exit 128; echo "${STUB_HEAD:-abcdef0123456789abcdef0123456789abcdef01}" ;;
esac
exit 0
EOS
cat >"$BIN/uv" <<'EOS'
#!/bin/sh
echo "uv $*" >>"$STUB_LOG"
case "$1 $2" in
  "venv "*)
    [ "${STUB_UV_FAIL:-}" = venv ] && exit 1
    for a in "$@"; do dir="$a"; done
    sp="$dir/lib/python3.12/site-packages"
    mkdir -p "$dir/bin" "$sp/_rocm_sdk_core/lib" "$sp/_rocm_sdk_libraries_${STUB_ARCH_DIR:-gfx1151}/lib"
    cat >"$dir/bin/python" <<'PY'
#!/bin/sh
case "$*" in
  *sysconfig*) echo "$(dirname "$(dirname "$0")")/lib/python3.12/site-packages" ;;
  *"import torch"*) echo "LDP=$LD_LIBRARY_PATH" >>"$STUB_LOG"; echo "${STUB_TORCH_OUT:-2.99.0+rocm9.9.0a20990101 True True}" ;;
esac
PY
    chmod 755 "$dir/bin/python" ;;
  "pip install")
    case "$*" in
      *" -r "*) [ "${STUB_UV_FAIL:-}" = requirements ] && exit 1 ;;
      *) [ "${STUB_UV_FAIL:-}" = torch ] && exit 1 ;;
    esac ;;
  "pip freeze") echo "numpy==9.9.9"; echo "torch==2.99.0+rocm9.9.0a20990101"; echo "torchvision==0.99.0+rocm9.9.0a20990101" ;;
esac
exit 0
EOS
cat >"$BIN/curl" <<'EOS'
#!/bin/sh
echo "curl $*" >>"$STUB_LOG"
for a in "$@"; do url="$a"; done
for g in ${STUB_INDEX_ARCHS-gfx1151 gfx1100 gfx1030x}; do
  [ "$url" = "https://rocm.nightlies.amd.com/v2/$g/torch/" ] && exit 0
done
exit 22
EOS
cat >"$BIN/rocminfo" <<'EOS'
#!/bin/sh
echo "rocminfo" >>"$STUB_LOG"
printf '%s' "${STUB_ROCMINFO:-}"
EOS
cat >"$BIN/systemctl" <<'EOS'
#!/bin/sh
echo "systemctl $*" >>"$STUB_LOG"
exit 0
EOS
cat >"$BIN/chcon" <<'EOS'
#!/bin/sh
echo "chcon $*" >>"$STUB_LOG"
exit 0
EOS
cat >"$BIN/ldconfig" <<'EOS'
#!/bin/sh
exec awk 'BEGIN { print "\tlibatomic.so.1 (libc6,x86-64) => /usr/lib64/libatomic.so.1"; for (i = 0; i < 200000; i++) print "\tlibfiller.so.1 (libc6,x86-64) => /usr/lib64/libfiller.so.1" }'
EOS
chmod 755 "$BIN"/*
export PATH="$BIN:$PATH"
export STUB_LOG="$T/calls.log"
RUNAS_LOG="$T/runas.log"; RM_LOG="$T/rm.log"; : >"$RUNAS_LOG"; : >"$RM_LOG"

SCRIPT_DIR="$REPO"; SERVICE_USER="$(id -un)"; SERVICE_GROUP="$(id -gn)"
# shellcheck source=host.sh
source "$HERE/host.sh"
# shellcheck source=llama.sh
source "$HERE/llama.sh"
# shellcheck source=comfyui.sh
source "$HERE/comfyui.sh"
# After the real host.sh, which would otherwise replace them: a machine with systemd and a known package manager.
pkg_hint() { echo "Install: sudo dnf install $1  (or: sudo apt install $2)"; }
host_has_systemd() { return 0; }
eval "$(declare -f run_as | sed '1s/^run_as /real_run_as /')"
run_as() { echo "$*" >>"$RUNAS_LOG"; real_run_as "$@"; }
rm() { local a; for a in "$@"; do if [[ "$a" == /dev/null ]]; then echo "rm /dev/null" >>"$RM_LOG"; return 0; fi; done; command rm "$@"; }

# A fake kernel GPU list: one processor node (gfx_target_version 0) and one AMD GPU per version given ("none" = no GPU).
gpu() { # gpu <gfx_target_version|none>...
    rm -rf "$T/kfd"; mkdir -p "$T/kfd/0"
    printf 'vendor_id 0\ngfx_target_version 0\n' >"$T/kfd/0/properties"
    local n=1 v
    for v in "$@"; do
        [[ "$v" == none ]] && continue
        mkdir -p "$T/kfd/$n"; printf 'vendor_id 4098\ngfx_target_version %s\n' "$v" >"$T/kfd/$n/properties"; n=$((n+1))
    done
    export FORGE_KFD_NODES="$T/kfd"
}

N=0
reset() {
    N=$((N+1)); OUT=""; SKIPPED=(); : >"$STUB_LOG"; : >"$RUNAS_LOG"; : >"$RM_LOG"
    unset -f mktemp 2>/dev/null; SCRIPT_DIR="$REPO"
    unset STUB_FETCH_RC STUB_HEAD STUB_UV_FAIL STUB_TORCH_OUT STUB_LSREMOTE_RC STUB_TAGS STUB_INDEX_ARCHS STUB_ROCMINFO STUB_ARCH_DIR FORGE_ROCM_TARGET
    TARGET=public; DRY_RUN=0; YES=0; COMFYUI_MODE=on; COMFYUI_READY=0; COMFYUI_REF=""; COMFYUI_GFX_OVERRIDE=""
    COMFYUI_DIR="$T/c$N"; export FORGE_LAUNCHER_DIR="$T/launchers$N" FORGE_UNIT_DIR="$T/units$N"
    LAUNCHER="$FORGE_LAUNCHER_DIR/start-comfyui.sh"; UNIT="$FORGE_UNIT_DIR/forge-comfyui.service"
    gpu 110501
    comfyui_have() { return 0; }
    comfyui_have_lib() { return 0; }
    comfyui_free_gib() { echo 500; }
}
sums() { find "$COMFYUI_DIR" "$FORGE_LAUNCHER_DIR" "$FORGE_UNIT_DIR" -type f 2>/dev/null | sort | xargs cksum 2>/dev/null; }
mkvenv_broken() { # a venv that was left half-built: the interpreter is there, torch is not
    mkdir -p "$1/bin" "$1/lib/python3.12/site-packages/_rocm_sdk_core/lib" "$1/lib/python3.12/site-packages/_rocm_sdk_libraries_gfx1151/lib"
    printf '#!/bin/sh\ncase "$*" in *sysconfig*) echo "%s/lib/python3.12/site-packages";; *"import torch"*) echo "ModuleNotFoundError: No module named torch" >&2; exit 1;; esac\n' "$1" >"$1/bin/python"; chmod 755 "$1/bin/python"
}
mkvenv() { # a hand-made venv: its python answers the sysconfig question, has the ROCm SDK folders, and imports torch ONLY when the venv's own ROCm library folder is on
    # LD_LIBRARY_PATH, as the real wheels need on a host with no system ROCm (a stub that always succeeded could not have caught review finding #4)
    mkdir -p "$1/bin" "$1/lib/python3.12/site-packages/_rocm_sdk_core/lib" "$1/lib/python3.12/site-packages/_rocm_sdk_libraries_gfx1151/lib"
    printf '#!/bin/sh\ncase "$*" in *sysconfig*) echo "%s/lib/python3.12/site-packages";; *"import torch"*) case ":${LD_LIBRARY_PATH:-}:" in *"/_rocm_sdk_core/lib"*) exit 0;; *) echo "OSError: libamdhip64.so.7: cannot open shared object file" >&2; exit 1;; esac;; esac\n' "$1" >"$1/bin/python"; chmod 755 "$1/bin/python"
}
IDX=https://rocm.nightlies.amd.com/v2

# ── not asked for, and the questions ─────────────────────────────────────────────────────────────────────────────────────────────────────────────────
reset; COMFYUI_MODE=off; comfyui_setup
nocalls && [[ ! -e "$COMFYUI_DIR" ]]; check "not asked for: nothing runs and nothing is created" $?

reset; YES=1; COMFYUI_MODE=ask; comfyui_ask </dev/null; comfyui_setup
[[ "$COMFYUI_MODE" != on ]] && nocalls; check "--yes never installs what it was not told to" $?

reset; COMFYUI_MODE=ask; comfyui_ask </dev/null
[[ "$COMFYUI_MODE" == ask ]] && ! has "Install it?"; check "no terminal: the question is not asked" $?

reset; TARGET=dev; comfyui_setup
nocalls && has "own procedure" && [[ ! -e "$COMFYUI_DIR" ]]; check "the reference host is left to its own procedure" $?

# ── the install: latest release, detected GPU, latest wheels ─────────────────────────────────────────────────────────────────────────────────────────
reset; comfyui_setup; rc=$?
app="$COMFYUI_DIR/app"; venv="$COMFYUI_DIR/venv"
[[ $rc -eq 0 && $COMFYUI_READY -eq 1 ]]; check "a full install succeeds and reports itself ready" $?
ran "git ls-remote --tags --refs https://github.com/comfyanonymous/ComfyUI.git"; check "the newest release is looked up on the upstream server" $?
ran "git -C $app fetch -q --depth 1 origin v0.48.0"; check "the newest release tag is installed: by version number (0.48.0 beats 0.10.0 and 0.9.0), pre-release and non-version tags skipped" $?
ran "git init -q $app" && ran "git -C $app remote add origin https://github.com/comfyanonymous/ComfyUI.git" && ran "checkout -q --detach FETCH_HEAD"; check "ComfyUI is fetched from the upstream repository and checked out" $?
ran "curl -fsS -o /dev/null --max-time 30 $IDX/gfx1151/torch/"; check "AMD's index for the detected architecture is checked to exist before anything is installed" $?
ran "uv venv --quiet --python-preference only-system --python 3.12 $venv"; check "the venv comes from the system python, never a downloaded one" $?
ran "uv pip install --quiet --python $venv/bin/python --no-cache --index-url $IDX/gfx1151/ torch torchvision torchaudio"; check "the newest ROCm torch wheels are asked for by name, from the index built from the detected GPU" $?
ran "uv pip install --quiet --python $venv/bin/python --no-cache --extra-index-url $IDX/gfx1151/ -r $app/requirements.txt"; check "ComfyUI's own requirements are installed after torch, from the same extra index" $?
! grep -qE 'torch(vision|audio)?==' "$STUB_LOG"; check "no wheel version is named anywhere in the uv calls" $?
ran "-c safe.directory=$app -C $app rev-parse HEAD"; check "the checkout is read with safe.directory for that one path (root reading a service-user tree is refused by git otherwise)" $?
mk="$venv/.forge-comfyui-installed"
[[ -f "$mk" ]] && grep -qx "ref=v0.48.0" "$mk" && grep -qx "commit=abcdef0123456789abcdef0123456789abcdef01" "$mk" && grep -qx "gpu=gfx1151" "$mk" \
  && grep -qx "index=$IDX/gfx1151/" "$mk" && grep -qx "torch=2.99.0+rocm9.9.0a20990101" "$mk"; check "a finished environment is marked with what actually resolved: release, commit, architecture, index and torch version" $?
has "ComfyUI v0.48.0 fetched" && has "torch 2.99.0+rocm9.9.0a20990101"; check "the install says which release and which torch it got" $?

purelib="$venv/lib/python3.12/site-packages"
envf="$COMFYUI_DIR/forge-comfyui.env"
grep -qxF "LD_LIBRARY_PATH=$purelib/_rocm_sdk_core/lib:$purelib/_rocm_sdk_libraries_gfx1151/lib" "$envf" \
  && grep -qxF "HIPBLASLT_TENSILE_LIBPATH=$purelib/_rocm_sdk_libraries_gfx1151/lib/hipblaslt/library" "$envf" \
  && grep -qxF "HSA_OVERRIDE_GFX_VERSION=11.5.1" "$envf" && ! grep -q '/opt/rocm' "$envf"; check "the environment file points torch at the venv's own ROCm libraries and at no ROCm install; gfx1151 gets its settings" $?
grep -q "^LDP=$purelib/_rocm_sdk_core/lib" "$STUB_LOG"; check "the final torch check runs with the environment file's variables, the ones the service uses" $?
[[ -x "$LAUNCHER" ]] && grep -qF "$venv/bin/python" "$LAUNCHER" && grep -qF "COMFYUI_DIR=\"$app\"" "$LAUNCHER" && grep -qF -- "--output-directory $COMFYUI_DIR/output" "$LAUNCHER"; check "the launcher is executable and runs this install's venv from this install's app folder" $?
ran "chcon" && ran "start-comfyui.sh"; check "the launcher is labelled for SELinux like every other launcher" $?
[[ -f "$UNIT" ]] && grep -qx "ExecStart=$FORGE_LAUNCHER_DIR/start-comfyui.sh" "$UNIT" && grep -qx "User=$SERVICE_USER" "$UNIT" && grep -qx "Group=$SERVICE_GROUP" "$UNIT" \
  && grep -qxF "EnvironmentFile=-$COMFYUI_DIR/forge-comfyui.env" "$UNIT"; check "the unit is generated at install time: it runs the launcher it was told about, as the service user, with this install's environment file" $?
! grep -qE '^\[Install\]|WantedBy' "$UNIT"; check "the generated unit has no install section: it cannot be enabled" $?
ran "systemctl daemon-reload" && ! grep -qE 'systemctl (enable|disable|start|stop|restart|try-restart|reload-or-restart|mask)' "$STUB_LOG"; check "systemd reads the new unit; it is never enabled and never started" $?
[[ -d "$COMFYUI_DIR/output" && -d "$COMFYUI_DIR/models/checkpoints" && -d "$COMFYUI_DIR/models/diffusion_models" && -d "$COMFYUI_DIR/models/vae" && ! -e "$app/custom_nodes/ComfyUI-Manager" ]]; check "output and the model folders are created, and no custom node is installed" $?
grep -qxF "  base_path: $COMFYUI_DIR/models" "$app/extra_model_paths.yaml" && grep -q '^forge:' "$app/extra_model_paths.yaml"; check "extra_model_paths.yaml names the models folder outside the git tree" $?
has "NOT running and NOT enabled" && has "sudo systemctl start forge-comfyui" && has "smith.comfyui.unit '\"forge-comfyui\"'" && has "smith.comfyui.url" \
  && has "smith.comfyui.model_roots '[\"$COMFYUI_DIR/app/models\",\"$COMFYUI_DIR/models\"]'" && has "Services" && has "tracks upstream"; check "it says how to start it, prints the Smith and Services commands instead of running them, and says it tracks upstream" $?
! grep -qE 'forge(\.sh)? (config|catalog|services)' "$STUB_LOG"; check "no setting is written and no catalog row is created" $?
has "sees the GPU"; check "a GPU the venv's torch can see is reported" $?

# ── which release, which GPU ─────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────
reset; COMFYUI_REF=master; comfyui_setup
! ran "ls-remote" && ran "fetch -q --depth 1 origin master" && has "FORGE_COMFYUI_REF"; check "FORGE_COMFYUI_REF=master installs master and asks nobody for the newest tag" $?

reset; COMFYUI_REF=v0.10.0; comfyui_setup
! ran "ls-remote" && ran "fetch -q --depth 1 origin v0.10.0"; check "FORGE_COMFYUI_REF also accepts a tag" $?

reset; export STUB_LSREMOTE_RC=128; comfyui_setup; rc=$?
[[ $rc -eq 0 && ! -e "$COMFYUI_DIR" ]] && ! ran "init" && ! ran "uv " && has "Skipped ComfyUI" && has "newest release" && has "(fatal: unable to access" && has "Could not resolve host"; check "GitHub cannot be asked: skipped by name with git's own error, nothing created" $?

reset; export STUB_TAGS="5555555555555555555555555555555555555555	refs/tags/v0.49.0rc1
6666666666666666666666666666666666666666	refs/tags/nightly"; comfyui_setup
[[ ! -e "$COMFYUI_DIR" ]] && has "lists no release tag"; check "no release tag at all: skipped, nothing created" $?

reset; gpu none; comfyui_setup
! ran "curl" && ! ran "git" && ! ran "uv " && [[ ! -e "$COMFYUI_DIR" ]] && has "Skipped ComfyUI" && has "no AMD GPU architecture could be read" && has "FORGE_COMFYUI_GFX"; check "no GPU: a clean refusal that says nothing could be read and how to name one; nothing contacted, nothing created" $?
! ran "curl" && ! ran "ls-remote"; check "no GPU: the network is not even asked" $?

reset; gpu none; export STUB_ROCMINFO=$'  Name:  AMD Ryzen\n  Name:  gfx000\n  Name:  gfx1100\n'; comfyui_setup
ran "rocminfo" && ran "--index-url $IDX/gfx1100/ torch torchvision torchaudio" && ! grep -q 'gfx000' "$STUB_LOG"; check "when the kernel list cannot be read rocminfo is used (the processor's gfx000 is ignored)" $?

reset; gpu 100300; comfyui_setup
nocalls_net=1; ! ran "init" && ! ran "uv " && [[ ! -e "$COMFYUI_DIR" ]] && has "gfx1030" && has "tried: $IDX/gfx1030/" && has "no path for it"; check "an architecture AMD has no index for: refused, saying which architecture was found and which index URL was tried" $?

reset; gpu 100300 110501; comfyui_setup
ran "--index-url $IDX/gfx1151/ torch" && ! has "Skipped ComfyUI"; check "two GPUs: the first architecture whose index exists is used" $?

reset; gpu 110501; COMFYUI_GFX_OVERRIDE=gfx1100; comfyui_setup
ran "--index-url $IDX/gfx1100/ torch" && ! ran "$IDX/gfx1151/"; check "FORGE_COMFYUI_GFX overrides what is detected" $?

reset; gpu 110000; export STUB_ARCH_DIR=gfx1100; comfyui_setup
envf="$COMFYUI_DIR/forge-comfyui.env"; sp="$COMFYUI_DIR/venv/lib/python3.12/site-packages"
grep -qxF "LD_LIBRARY_PATH=$sp/_rocm_sdk_core/lib:$sp/_rocm_sdk_libraries_gfx1100/lib" "$envf" && ! grep -q 'HSA_OVERRIDE\|HSA_ENABLE_SDMA\|GPU_MAX_HW_QUEUES' "$envf"; check "another architecture: the library folders come from the venv, and the gfx1151-only settings are not written" $?

# ── re-running, and what is already there ────────────────────────────────────────────────────────────────────────────────────────────────────────────
reset; comfyui_setup >/dev/null 2>&1
before="$(sums)"; : >"$STUB_LOG"; OUT=""; comfyui_setup
after="$(sums)"
! ran "git init" && ! ran "ls-remote" && ! ran "fetch" && ! ran "uv venv" && ! ran "uv pip" && ! ran "curl"; check "a second run asks nobody for a release or for AMD's index, clones nothing and installs nothing" $?
[[ "$before" == "$after" ]]; check "a second run changes no file" $?
has "never upgrades"; check "a second run says it leaves the existing install alone" $?

# Found by a real run in a minimal Fedora container: it has no cmp and no diff (diffutils), so a `cmp -s` made every re-run call identical files "different".
reset; comfyui_setup >/dev/null 2>&1
cmp() { return 127; }; diff() { return 127; }; : >"$STUB_LOG"; OUT=""; SKIPPED=(); comfyui_setup; unset -f cmp diff
! has "a different" && [[ $COMFYUI_READY -eq 1 ]] && has "ComfyUI is set up"; check "a second run works without cmp and diff installed: identical files are recognised, nothing is called 'different' and the run ends 'set up'" $?
! grep -qE '(^|[^a-z_])(cmp|diff) -' "$HERE/comfyui.sh"; check "comfyui.sh does not call cmp or diff (not on a minimal image)" $?

reset; mkdir -p "$COMFYUI_DIR/app/.git"; export STUB_HEAD=0123456789abcdef0123456789abcdef01234567; comfyui_setup
! ran "fetch" && ! ran "checkout" && ! ran "ls-remote" && has "left as it is" && has "0123456"; check "an existing checkout is never moved, whatever it is at" $?
unset STUB_HEAD

reset; mkvenv "$COMFYUI_DIR/venv"; mkdir -p "$COMFYUI_DIR/app/.git"; comfyui_setup
! ran "uv venv" && ! ran "uv pip" && [[ ! -e "$COMFYUI_DIR/venv/.forge-comfyui-installed" ]] && [[ -f "$COMFYUI_DIR/forge-comfyui.env" ]]; check "an existing environment is adopted untouched (no marker added) and still gets its launcher, unit and environment file" $?

reset; mkdir -p "$FORGE_LAUNCHER_DIR" "$FORGE_UNIT_DIR"; echo "# my launcher" >"$LAUNCHER"; echo "[Service]" >"$UNIT"; comfyui_setup
[[ "$(cat "$LAUNCHER")" == "# my launcher" && "$(cat "$UNIT")" == "[Service]" ]] && has "left as it is"; check "a different launcher or unit already there is never overwritten" $?

reset; mkdir -p "$COMFYUI_DIR/app"; mkvenv "$COMFYUI_DIR/venv"; comfyui_free_gib() { echo 1; }; comfyui_setup
! has "Skipped ComfyUI"; check "nothing to build means the disk check does not apply" $?

# ── refusals, before anything is changed ─────────────────────────────────────────────────────────────────────────────────────────────────────────────
reset; comfyui_free_gib() { echo 7; }; comfyui_setup
! ran "init" && [[ ! -e "$COMFYUI_DIR" ]] && has "7 GiB free" && has "20 needed"; check "too little disk: skipped with the numbers, nothing created" $?

for tool_off in git curl uv python3.12; do   # not named "missing": comfyui_setup has a local of that name, which a function it calls would see
    reset; comfyui_have() { [[ "$1" != "$tool_off" ]]; }; comfyui_setup
    nocalls && [[ ! -e "$COMFYUI_DIR" ]] && has "Skipped ComfyUI" && has "$tool_off"; check "without $tool_off: skipped by name, nothing created" $?
done
reset; comfyui_have() { [[ "$1" != python3.12 ]]; }; comfyui_setup
has "dnf install python3.12"; check "a missing python names the package to install" $?

reset; comfyui_have_lib() { [[ "$1" != libatomic.so.1 ]]; }; comfyui_setup
nocalls && [[ ! -e "$COMFYUI_DIR" ]] && has "Skipped ComfyUI" && has "libatomic.so.1" && has "dnf install libatomic" && has "apt install libatomic1"; check "without libatomic (PyTorch cannot load without it) it is skipped by name, with the package, before anything is built" $?

reset; mkdir -p "$COMFYUI_DIR/app"; mkvenv "$COMFYUI_DIR/venv"; comfyui_have_lib() { return 1; }; comfyui_setup
! has "libatomic"; check "an existing app and venv are adopted without asking for build prerequisites" $?

# ── failures never fail the install and never leave a half-made tree behind ────────────────────────────────────────────────────────────────────────────
reset; export STUB_FETCH_RC=1; comfyui_setup; rc=$?
[[ $rc -eq 0 && ! -e "$COMFYUI_DIR/app" ]] && ! ran "uv " && has "Skipped ComfyUI" && has "sudo ./install.sh --comfyui"; check "a failed fetch removes the half-made checkout, installs nothing and says how to retry" $?
has "git said: fatal: unable to access" && has "Could not resolve host"; check "a failed fetch shows git's own last error line, not just a guess about the network" $?

for what in venv torch requirements; do
    reset; export STUB_UV_FAIL=$what; comfyui_setup; rc=$?
    [[ $rc -eq 0 && ! -e "$COMFYUI_DIR/venv" && -d "$COMFYUI_DIR/app" && ! -e "$LAUNCHER" && ! -e "$UNIT" && $COMFYUI_READY -eq 0 ]] && has "Skipped ComfyUI"; check "a failed uv step ($what) removes the half-built venv, keeps the checkout and writes no launcher or unit" $?
    unset STUB_UV_FAIL; : >"$STUB_LOG"; OUT=""; SKIPPED=(); comfyui_setup
    ran "uv venv" && ! ran "git init" && [[ -f "$COMFYUI_DIR/venv/.forge-comfyui-installed" && $COMFYUI_READY -eq 1 ]]; check "after a failed uv step ($what) the next run builds the environment and does not clone again" $?
done

reset; export STUB_TORCH_OUT="2.99.0+rocm9.9.0a20990101 True False"; comfyui_setup; rc=$?
[[ $rc -eq 0 && $COMFYUI_READY -eq 1 ]] && has "warn: ComfyUI's PyTorch did not report a usable GPU" && has "python said: 2.99.0+rocm9.9.0a20990101 True False"; check "a torch that cannot see the GPU is a warning, not a failure, and shows what python said" $?

reset; export STUB_TORCH_OUT="OSError: libatomic.so.1: cannot open shared object file: No such file or directory"; comfyui_setup
has "python said: OSError: libatomic.so.1"; check "a torch that cannot even be imported shows the error line, not 'no answer'" $?

# ── a dry run ────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────
reset; DRY_RUN=1; comfyui_setup
! ran "init" && ! ran "uv " && ! ran "systemctl" && [[ ! -e "$COMFYUI_DIR" && ! -e "$UNIT" ]] && has "[dry-run]" && has "@ v0.48.0 (the newest release tag)" && has "$IDX/gfx1151/ exists" \
  && has "torch torchvision torchaudio" && has "generated; not enabled, not started"; check "a dry run changes nothing and says the release, the index and the packages it would use" $?

reset; DRY_RUN=1; gpu none; comfyui_setup
! ran "curl" && ! ran "git" && has "Skipped ComfyUI" && has "no AMD GPU architecture"; check "a dry run reports the refusal a real run would make" $?

# ── the same flow under set -euo pipefail, as install.sh runs it ────────────────────────────────────────────────────────────────────────────────────
strict() { # strict <setup lines>: runs comfyui_setup in a subshell with install.sh's shell options and reports whether it reached the end
    ( set -euo pipefail
      ok() { echo "ok: $*"; }; warn() { echo "warn: $*"; }; info() { echo "info: $*"; }; skip() { echo "skip: $1: $2"; }
      eval "$1"
      comfyui_setup
      echo "REACHED_THE_END" ) 2>&1
}
reset; o="$(strict ':')";                                     [[ "$o" == *REACHED_THE_END* && "$COMFYUI_READY" -eq 0 && -f "$COMFYUI_DIR/forge-comfyui.env" ]]; check "set -euo pipefail: a full install runs to the end" $?
reset; o="$(strict 'gpu none')";                              [[ "$o" == *REACHED_THE_END* && "$o" == *"no AMD GPU architecture"* ]]; check "set -euo pipefail: the no-GPU refusal does not abort the shell" $?
reset; o="$(strict 'export STUB_LSREMOTE_RC=128')";           [[ "$o" == *REACHED_THE_END* && "$o" == *"newest release"* ]]; check "set -euo pipefail: a failed release lookup does not abort the shell" $?
reset; o="$(strict 'export STUB_UV_FAIL=torch')";             [[ "$o" == *REACHED_THE_END* && "$o" == *"could not be built"* ]]; check "set -euo pipefail: a failed wheel install does not abort the shell" $?
reset; o="$(strict 'export STUB_TAGS=""')";                   [[ "$o" == *REACHED_THE_END* && "$o" == *"no release tag"* ]]; check "set -euo pipefail: an empty tag list does not abort the shell" $?
reset; o="$(strict 'export STUB_INDEX_ARCHS=""')";            [[ "$o" == *REACHED_THE_END* && "$o" == *"no path for it"* ]]; check "set -euo pipefail: a missing index does not abort the shell" $?


# ── the review's findings (2026-12-03) ───────────────────────────────────────────────────────────────────────────────────────────────────────────────
# #35: a failed mktemp must never turn into `rm -f /dev/null` (the installer runs as root)
reset; mktemp() { [[ "${1:-}" == -d ]] && command mktemp -d; }; export STUB_LSREMOTE_RC=128; comfyui_setup; rc=$?
[[ $rc -eq 0 && ! -s "$RM_LOG" ]] && has "newest release"; check "#35: mktemp fails while the release is looked up: nothing removes /dev/null, and the step still skips by name" $?
reset; mktemp() { [[ "${1:-}" == -d ]] && command mktemp -d; }; export STUB_FETCH_RC=1; comfyui_setup; rc=$?
[[ $rc -eq 0 && ! -s "$RM_LOG" && ! -e "$COMFYUI_DIR/app" ]] && has "Skipped ComfyUI"; check "#35: mktemp fails around the git fetch: nothing removes /dev/null, the half-made checkout is still removed" $?
reset; export STUB_LSREMOTE_RC=128; comfyui_setup
[[ ! -s "$RM_LOG" ]] && has "Could not resolve host"; check "#35: with a working mktemp the error file is still removed after use and git's own error is still shown" $?
! grep -qE 'mktemp[^#]*[|][|][[:space:]]*[a-z_]+=/dev/null' "$HERE/comfyui.sh"; check "#35: no mktemp in comfyui.sh falls back to /dev/null" $?

# #37: `ldconfig -p | grep -q` under pipefail reports failure when the library IS there (grep leaves early, ldconfig takes SIGPIPE)
old_probe() { set -o pipefail; ldconfig -p 2>/dev/null | grep -qF libatomic.so.1; }
( old_probe ) 2>/dev/null; old_rc=$?
( source "$HERE/comfyui.sh"; set -o pipefail; comfyui_have_lib libatomic.so.1 ); check "#37: a library in the loader cache is found under pipefail, even with a very long cache listing" $?
[[ $old_rc -ne 0 ]]; check "#37: (the test's stand-in really does make the old pipeline fail under pipefail: rc $old_rc)" $?
( source "$HERE/comfyui.sh"; set -o pipefail; ! comfyui_have_lib libnotthere.so.9 ); check "#37: a library that is not there is still reported missing" $?

# #36: the venv's interpreter and uv run as the service user, never as root
reset; comfyui_setup >/dev/null 2>&1
grep -qF "bin/python -c import sysconfig" "$RUNAS_LOG" && grep -qF "uv pip freeze" "$RUNAS_LOG"; check "#36: the package-folder probe and the torch-version read both run through run_as (the service user)" $?
grep -qF "bin/python -c import torch; print" "$RUNAS_LOG"; check "#36: the final torch probe still runs as the service user" $?

# #14: an existing venv is adopted only if finished (marker) or working (torch imports as the service user); otherwise left alone
reset; mkvenv_broken "$COMFYUI_DIR/venv"; mkdir -p "$COMFYUI_DIR/app/.git"; before="$(sums)"; comfyui_setup; rc=$?; after="$(sums)"
[[ $rc -eq 0 && "$before" == "$after" && -d "$COMFYUI_DIR/venv" && $COMFYUI_READY -eq 0 && ! -e "$LAUNCHER" && ! -e "$UNIT" ]] && ! ran "uv " && has "Skipped ComfyUI" && has "not a finished ComfyUI environment" && has "torch does not import"; check "#14: a venv with no marker and no working torch is refused: left untouched (every file the same), nothing built over it, nothing removed, nothing written, the step says why" $?
has "Repair it, or move it aside" && has "sudo ./install.sh --comfyui"; check "#14: the refusal says what to do" $?
reset; mkvenv_broken "$COMFYUI_DIR/venv"; mkdir -p "$COMFYUI_DIR/app/.git"; : >"$COMFYUI_DIR/venv/.forge-comfyui-installed"; comfyui_setup
! ran "uv " && [[ $COMFYUI_READY -eq 1 && -f "$LAUNCHER" ]] && ! has "Skipped ComfyUI"; check "#14: a venv that carries the completion marker is adopted" $?
reset; mkvenv "$COMFYUI_DIR/venv"; mkdir -p "$COMFYUI_DIR/app/.git"; comfyui_setup
! ran "uv " && [[ $COMFYUI_READY -eq 1 && ! -e "$COMFYUI_DIR/venv/.forge-comfyui-installed" ]]; check "#14: a venv built by hand (no marker) whose torch imports is still adopted, and is not marked" $?
reset; DRY_RUN=1; mkvenv_broken "$COMFYUI_DIR/venv"; mkdir -p "$COMFYUI_DIR/app/.git"; comfyui_setup
! grep -qF "import torch" "$RUNAS_LOG" && ! grep -qF "sysconfig" "$RUNAS_LOG" && ! has "Skipped ComfyUI" && has "a dry run does not make it" && [[ ! -e "$LAUNCHER" && ! -e "$UNIT" ]] && ! ran "uv "; check "#14/#4: a dry run over an unmarked venv runs no code of the venv (no probe), does not refuse, says that check is skipped and what a real run does, and writes nothing" $?

# #15: ready means the unit, the launcher and the environment file are really there
reset; : >"$T/afile$N"; export FORGE_UNIT_DIR="$T/afile$N/units"; UNIT="$FORGE_UNIT_DIR/forge-comfyui.service"   # UNIT recomputed AFTER the override (#10 of the second review)
[[ "$UNIT" == "$FORGE_UNIT_DIR/forge-comfyui.service" ]]; check "#15: (UNIT names the file comfyui_setup would write under the overridden folder, so the absence check below is not vacuous)" $?
comfyui_setup
[[ $COMFYUI_READY -eq 0 && ! -e "$UNIT" ]] && has "could not be put in place" && has "the unit"; check "#15: the unit could not be written: not ready, and the end-of-run list says which piece is missing" $?
reset; mkdir -p "$COMFYUI_DIR/forge-comfyui.env"; comfyui_setup
[[ $COMFYUI_READY -eq 0 ]] && has "the environment file"; check "#15: the environment file could not be written: not ready" $?
reset; mkdir -p "$FORGE_LAUNCHER_DIR" "$FORGE_UNIT_DIR"; echo "# my launcher" >"$LAUNCHER"; echo "[Service]" >"$UNIT"; comfyui_setup
[[ $COMFYUI_READY -eq 1 && "$(cat "$LAUNCHER")" == "# my launcher" ]]; check "#15: a launcher or unit that differs from ours but is in place counts as in place" $?

# #10: a missing launcher asset never aborts the install and never installs an empty launcher
reset; SCRIPT_DIR="$T/no-such-checkout"; comfyui_setup; rc=$?
[[ $rc -eq 0 && ! -e "$LAUNCHER" && $COMFYUI_READY -eq 0 ]] && has "launcher text could not be read" && has "the launcher"; check "#10: the launcher text is missing: warned, no (empty) launcher written, not ready, the step returns normally" $?
reset; o="$(strict 'SCRIPT_DIR=/no/such/checkout')"; [[ "$o" == *REACHED_THE_END* && "$o" == *"launcher text could not be read"* ]]; check "#10: under set -euo pipefail the missing launcher text does not abort the shell" $?
SCRIPT_DIR="$REPO"

# #11: an existing environment needs no network on a re-run
reset; comfyui_setup >/dev/null 2>&1
rm -f "$LAUNCHER" "$UNIT" "$COMFYUI_DIR/forge-comfyui.env"; : >"$STUB_LOG"; OUT=""; SKIPPED=(); export STUB_INDEX_ARCHS=""; comfyui_setup
! ran "curl" && ! ran "ls-remote" && [[ -f "$LAUNCHER" && -f "$UNIT" && -f "$COMFYUI_DIR/forge-comfyui.env" && $COMFYUI_READY -eq 1 ]] && ! has "Skipped ComfyUI"; check "#11: offline (AMD's index unreachable): an adopted environment still gets its deleted launcher, unit and environment file back, and no curl is made" $?
reset; comfyui_setup >/dev/null 2>&1
rm -f "$LAUNCHER" "$UNIT" "$COMFYUI_DIR/forge-comfyui.env"; gpu none; : >"$STUB_LOG"; OUT=""; SKIPPED=(); comfyui_setup
[[ $COMFYUI_READY -eq 1 ]] && grep -qx "HSA_OVERRIDE_GFX_VERSION=11.5.1" "$COMFYUI_DIR/forge-comfyui.env" && ! has "Skipped ComfyUI"; check "#11: no GPU visible on a re-run: the architecture recorded in the marker is used, so the environment file is restored as it was" $?
reset; DRY_RUN=1; mkvenv "$COMFYUI_DIR/venv"; mkdir -p "$COMFYUI_DIR/app/.git"; comfyui_setup
! ran "curl" && has "AMD's index is not asked because the environment exists"; check "#11: a dry run over an existing environment does not ask AMD's index either" $?
reset; comfyui_setup >/dev/null 2>&1; rm -rf "$COMFYUI_DIR/venv"; : >"$STUB_LOG"; OUT=""; SKIPPED=(); export STUB_INDEX_ARCHS=""; comfyui_setup
has "no path for it" && has "Skipped ComfyUI"; check "#11: when a venv has to be BUILT the index is still checked first, and an unreachable index still refuses" $?

# #33 and #34 in install.sh
! grep -qE 'DAEMON_FAILED[^]]*\]\][[:space:]]*&&[[:space:]]*comfyui_setup' "$REPO/install.sh" && grep -qE '^    comfyui_setup$' "$REPO/install.sh"; check "#33: comfyui_setup is not dropped when the daemon failed" $?
usage_out="$(bash "$REPO/install.sh" --help 2>&1)"
[[ "$usage_out" == *"after units are installed and the operator is asked about models."* && "$usage_out" != *"set -euo pipefail"* ]]; check "#34: --help prints the whole header comment, up to its last line and no further" $?

# ── the second review pass (2026-12-04) ──────────────────────────────────────────────────────────────────────────────────────────────────────────────
# #4: the adoption probe needs the venv's own ROCm library path when there is no environment file
reset; mkvenv "$COMFYUI_DIR/venv"; purelib="$COMFYUI_DIR/venv/lib/python3.12/site-packages"
! "$COMFYUI_DIR/venv/bin/python" -c 'import torch' 2>/dev/null && LD_LIBRARY_PATH="$purelib/_rocm_sdk_core/lib" "$COMFYUI_DIR/venv/bin/python" -c 'import torch' 2>/dev/null; check "#4: (the test's venv really cannot import torch without the library path, and can with it: so a probe without it would refuse a good venv)" $?
mkdir -p "$COMFYUI_DIR/app/.git"; comfyui_setup
[[ $COMFYUI_READY -eq 1 ]] && ! has "Skipped ComfyUI" && [[ ! -e "$COMFYUI_DIR/venv/.forge-comfyui-installed" ]]; check "#4: a working hand-built venv with NO environment file is adopted (the probe gets the library path built from the venv's own site-packages), not refused, and not marked" $?
grep -F "HIPBLASLT_TENSILE_LIBPATH=" "$RUNAS_LOG" | grep -E ' -c import torch$' | grep -qF "env LD_LIBRARY_PATH=$purelib/_rocm_sdk_core/lib:$purelib/_rocm_sdk_libraries_gfx1151/lib HIPBLASLT_TENSILE_LIBPATH=$purelib/_rocm_sdk_libraries_gfx1151/lib/hipblaslt/library "; check "#4: the adoption probe runs as the service user with exactly the library variables the environment file would hold" $?
! grep -E ' -c import torch$' "$RUNAS_LOG" | grep -q 'HSA_OVERRIDE'; check "#4: the adoption probe is not given the architecture-specific settings (importing torch does not need them)" $?
: >"$RUNAS_LOG"; OUT=""; SKIPPED=(); comfyui_setup
grep -qE ' -c import torch$' "$RUNAS_LOG" && [[ ! -e "$COMFYUI_DIR/venv/.forge-comfyui-installed" && $COMFYUI_READY -eq 1 ]]; check "#4: a hand-built venv is probed again on every run and is never marked (the marker means 'this step built it'; nothing is written into somebody's own venv)" $?

# an environment file that exists is the one the probe uses (it is what the service runs with)
reset; mkvenv "$COMFYUI_DIR/venv"; mkdir -p "$COMFYUI_DIR/app/.git"; purelib="$COMFYUI_DIR/venv/lib/python3.12/site-packages"
printf 'LD_LIBRARY_PATH=/nowhere\n' >"$COMFYUI_DIR/forge-comfyui.env"; before="$(sums)"; comfyui_setup
[[ $COMFYUI_READY -eq 0 && "$before" == "$(sums)" ]] && has "not a finished ComfyUI environment"; check "#4: when an environment file exists the probe uses IT, not a rebuilt path: a file that does not give torch its libraries gets the venv refused, and nothing is touched" $?
reset; mkvenv "$COMFYUI_DIR/venv"; mkdir -p "$COMFYUI_DIR/app/.git"; purelib="$COMFYUI_DIR/venv/lib/python3.12/site-packages"
printf '# my file\nLD_LIBRARY_PATH=%s/_rocm_sdk_core/lib:/custom/lib\n' "$purelib" >"$COMFYUI_DIR/forge-comfyui.env"; comfyui_setup
[[ $COMFYUI_READY -eq 1 ]] && grep -E ' -c import torch$' "$RUNAS_LOG" | grep -qF "env LD_LIBRARY_PATH=$purelib/_rocm_sdk_core/lib:/custom/lib "; check "#4: an environment file that gives torch its libraries is the one the probe runs with, and the file itself is left as it is" $?

# #5: the architecture on a re-run: FORGE_COMFYUI_GFX, then the marker (what the venv was built for), then this machine's list
reset; comfyui_setup >/dev/null 2>&1
rm -f "$LAUNCHER" "$UNIT" "$COMFYUI_DIR/forge-comfyui.env"; gpu 110000; : >"$STUB_LOG"; OUT=""; SKIPPED=(); comfyui_setup
grep -qx "gpu=gfx1151" "$COMFYUI_DIR/venv/.forge-comfyui-installed" && grep -qx "HSA_OVERRIDE_GFX_VERSION=11.5.1" "$COMFYUI_DIR/forge-comfyui.env" && [[ $COMFYUI_READY -eq 1 ]]; check "#5: a venv this step built for gfx1151: its recorded architecture decides the settings on a re-run, even though the machine now lists gfx1100 first" $?
reset; comfyui_setup >/dev/null 2>&1
rm -f "$LAUNCHER" "$UNIT" "$COMFYUI_DIR/forge-comfyui.env"; COMFYUI_GFX_OVERRIDE=gfx1100; : >"$STUB_LOG"; OUT=""; SKIPPED=(); comfyui_setup
! grep -q 'HSA_OVERRIDE' "$COMFYUI_DIR/forge-comfyui.env" && [[ $COMFYUI_READY -eq 1 ]]; check "#5: an explicit FORGE_COMFYUI_GFX still wins over the marker" $?
reset; mkvenv "$COMFYUI_DIR/venv"; mkdir -p "$COMFYUI_DIR/app/.git"; gpu 110501; comfyui_setup
grep -qx "HSA_OVERRIDE_GFX_VERSION=11.5.1" "$COMFYUI_DIR/forge-comfyui.env"; check "#5: a venv built by hand (no marker) takes the architecture from this machine: gfx1151 gets its settings" $?
reset; mkvenv "$COMFYUI_DIR/venv"; mkdir -p "$COMFYUI_DIR/app/.git"; gpu 110000; comfyui_setup
[[ $COMFYUI_READY -eq 1 ]] && ! grep -q 'HSA_OVERRIDE' "$COMFYUI_DIR/forge-comfyui.env"; check "#5: a venv built by hand on another architecture does not get the gfx1151-only settings" $?

# #9: install.sh --help stops at the first line that is neither a comment nor blank, so a blank line inside the header does not cut it
{ printf '#!/usr/bin/env bash\n# Title\n#\n# Usage:\n#   one\n\n#   two, after a blank line\n#\n# Targets:\n#   last line\n\nset -euo pipefail\necho body\n'
  awk '/^usage\(\) \{/{f=1} f{print} f&&/^}/{exit}' "$REPO/install.sh"; echo usage; } >"$T/hdr.sh"
hdr_out="$(bash "$T/hdr.sh" 2>&1)"
[[ "$hdr_out" == *$'  one\n\n  two, after a blank line'* && "$hdr_out" == *"last line" && "$hdr_out" != *"set -euo"* && "$hdr_out" != *"echo body"* ]]; check "#9: a blank line inside the header is printed and does not cut the help; the blank before the first real line and the code are not printed" $?
old_out="$(awk 'NR > 1 { if ($0 !~ /^#/) exit; sub(/^# ?/, ""); print }' "$T/hdr.sh")"
[[ "$old_out" != *"last line"* ]]; check "#9: (the previous reader really does cut this header at the blank line, so the test can fail)" $?

# #10: UNIT names the file comfyui_setup really writes, so an absence check on it can fail
reset; comfyui_setup >/dev/null 2>&1
[[ -f "$UNIT" && "$UNIT" == "$FORGE_UNIT_DIR/forge-comfyui.service" ]]; check "#10: after a normal run the file UNIT names exists (so '! -e \$UNIT' is a real assertion that can fail)" $?

# ── the pure parts, and what must not be in the repository ───────────────────────────────────────────────────────────────────────────────────────────
COMFYUI_DIR=/opt/comfyui
[[ "$(comfyui_render_launcher)" == "$(cat "$REPO/go/internal/smith/launchers/start-comfyui.sh")" ]]; check "with the default folder the launcher is byte-identical to the text Smith embeds" $?
COMFYUI_DIR=/srv/comfy; ! comfyui_render_launcher | grep -q '/opt/comfyui' && comfyui_render_launcher | grep -q '/srv/comfy/venv/bin/python'; check "another folder is written into the launcher everywhere" $?
COMFYUI_DIR=/opt/comfyui
v="$(comfyui_free_gib "$T/does/not/exist/yet")"; [[ "$v" =~ ^[0-9]+$ ]]; check "free disk is read from the nearest folder that exists" $?

# Patterns are built from pieces so that this file does not contain them.
pin1="3b91""77116"; pin2="rocm7.13.0a""20260325"; pin3="torch""=="; pin4="0.25"".0"; pin5="FORGE_COMFYUI_""COMMIT"; pin6="FORGE_COMFYUI_TORCH""_SPEC"; pin7="2.10"".0"
pins_found=""
for f in "$HERE/comfyui.sh" "$HERE/assets.manifest.json" "$REPO/install.sh"; do
    for p in "$pin1" "$pin2" "$pin3" "$pin4" "$pin5" "$pin6" "$pin7"; do grep -qF -- "$p" "$f" && pins_found+="$f:$p "; done
done
sec="$(awk '/^## ComfyUI \(optional\)/{f=1;next} /^## /{f=0} f' "$HERE/README.md")"
for p in "$pin1" "$pin2" "$pin3" "$pin4" "$pin5" "$pin6" "$pin7"; do [[ "$sec" == *"$p"* ]] && pins_found+="README:$p "; done
[[ -z "$pins_found" ]]; check "no pin anywhere: no commit, no wheel version, no pin variable in the script, install.sh, the manifest or the README section ($pins_found)" $?
doc_ok=1; for v in "ROCBLAS_USE_HIPBLASLT=1" "HSA_OVERRIDE_GFX_VERSION=11.5.1" "HSA_ENABLE_SDMA=0" "GPU_MAX_HW_QUEUES=4"; do [[ "$sec" == *"$v"* ]] || doc_ok=0; done
[[ $doc_ok -eq 1 && "$sec" == *"never overwritten"* ]]; check "Q52: the README's ComfyUI section names each gfx1151 setting as the script writes it, and says the file is never overwritten" $?
for v in ROCBLAS_USE_HIPBLASLT=1 HSA_OVERRIDE_GFX_VERSION=11.5.1 HSA_ENABLE_SDMA=0 GPU_MAX_HW_QUEUES=4; do grep -qF "$v" "$HERE/comfyui.sh" || doc_ok=0; done
[[ $doc_ok -eq 1 ]]; check "Q52: the README's setting lines match what comfyui.sh really writes" $?
[[ "$sec" == *"tracks upstream"* && "$(grep -c 'tracks upstream' "$HERE/comfyui.sh")" -ge 1 ]] && grep -q 'tracks upstream' "$HERE/assets.manifest.json"; check "the docs say the install tracks upstream" $?
[[ ! -e "$REPO/systemd/forge-comfyui.service" ]]; check "the repository carries no copy of the unit" $?
unitdoc="$(grep -rIl 'systemd/forge-comfyui.service' "$REPO/docs" "$REPO/installer" "$REPO/install.sh" "$REPO/scripts/public-export" 2>/dev/null | grep -v 'test_comfyui.sh' || true)"
[[ -z "$unitdoc" ]]; check "nothing in the docs, installer or public-export scaffold points at a unit file in the repository ($unitdoc)" $?
grep -q '"id": "comfyui"' "$REPO/installer/assets.manifest.json" && grep -q -- '--comfyui' "$REPO/installer/assets.manifest.json"; check "the manifest entry points at the install step" $?
usage_out="$(bash "$REPO/install.sh" --help 2>&1)"; [[ "$usage_out" == *"--comfyui"* && "$usage_out" == *"--no-comfyui"* ]]; check "install.sh --help lists the flags" $?

echo "ComfyUI installer tests: ${PASS} passed, ${FAILN} failed"
[[ $FAILN -eq 0 ]]
