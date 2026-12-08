#!/usr/bin/env bash
# installer/test_stt.sh — tests for installer/stt.sh with stub tools (no root, no network, no systemd).
#   bash installer/test_stt.sh

# The harness sets globals for the sourced installer script and the stubs below, which shellcheck cannot see.
# shellcheck disable=SC2034
set -u
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PASS=0; FAILN=0
T="$(mktemp -d)"; trap 'rm -rf "$T"' EXIT

OUT=""
ok()   { OUT+="ok: $*"$'\n'; }
warn() { OUT+="warn: $*"$'\n'; }
info() { OUT+="info: $*"$'\n'; }
skip() { OUT+="skip: $1: $2"$'\n'; }
BOLD=""; NC=""

check() { if [[ "$2" -eq 0 ]]; then PASS=$((PASS+1)); else FAILN=$((FAILN+1)); echo "FAIL: $1"; echo "--- output ---"; echo "$OUT"; cat "$STUB_LOG" 2>/dev/null; echo "--------------"; fi; }
has() { [[ "$OUT" == *"$1"* ]]; }
ran() { grep -qF -- "$1" "$STUB_LOG"; }

BIN="$T/bin"; mkdir -p "$BIN"
cat >"$BIN/forge" <<'EOS'
#!/bin/sh
echo "forge $*" >>"$STUB_LOG"
exit "${STUB_FORGE_RC:-0}"
EOS
cat >"$BIN/python3" <<'EOS'
#!/bin/sh
echo "python3 $*" >>"$STUB_LOG"
[ "${STUB_PROVISION_RC:-0}" = 0 ] || exit "$STUB_PROVISION_RC"
root=""
while [ $# -gt 0 ]; do [ "$1" = --root ] && root="$2"; shift; done
mkdir -p "$root/models/Qwen3-ASR-0.6B" && : >"$root/models/Qwen3-ASR-0.6B/Qwen3-ASR-0.6B-Q8_0.gguf" && : >"$root/models/Qwen3-ASR-0.6B/mmproj-Qwen3-ASR-0.6B-Q8_0.gguf"
EOS
cat >"$BIN/ffmpeg" <<'EOS'
#!/bin/sh
exit 0
EOS
cat >"$BIN/systemctl" <<'EOS'
#!/bin/sh
for u in $STUB_ENABLED_UNITS; do case "$*" in *"$u"*) exit 0;; esac; done
exit 1
EOS
chmod 755 "$BIN"/*
export PATH="$BIN:$PATH"
export STUB_LOG="$T/calls.log" STUB_ENABLED_UNITS=""

run_as() { local u="$1"; shift; "$@"; }
host_has_systemd() { return 0; }
pkg_hint() { echo "Install: sudo dnf install $1  (or: sudo apt install $2)"; }

SCRIPT_DIR="$(cd "$HERE/.." && pwd)"
FORGE_BIN="$BIN/forge"; SERVICE_USER="$(id -un)"
reset() {
    OUT=""; : >"$STUB_LOG"; STUB_ENABLED_UNITS=""; unset STUB_FORGE_RC STUB_PROVISION_RC
    rm -rf "$T/engine"; ENGINE_ROOT="$T/engine"; mkdir -p "$ENGINE_ROOT/llama.cpp/build-vulkan/bin" "$ENGINE_ROOT/llama.cpp/build-rocm/bin"
    LLAMA_VULKAN_BIN="$ENGINE_ROOT/llama.cpp/build-vulkan/bin/llama-server"; LLAMA_ROCM_BIN="$ENGINE_ROOT/llama.cpp/build-rocm/bin/llama-server"
    : >"$LLAMA_VULKAN_BIN"; chmod 755 "$LLAMA_VULKAN_BIN"
    TARGET=public; DRY_RUN=0; YES=0; STT_MODE=on
}

# shellcheck source=installer/stt.sh
source "$HERE/stt.sh"

model()  { echo "$ENGINE_ROOT/models/Qwen3-ASR-0.6B/Qwen3-ASR-0.6B-Q8_0.gguf"; }
mmproj() { echo "$ENGINE_ROOT/models/Qwen3-ASR-0.6B/mmproj-Qwen3-ASR-0.6B-Q8_0.gguf"; }

reset; STT_MODE=off; stt_setup
[[ ! -s "$STUB_LOG" ]]; check "not asked for: nothing runs" $?

reset; YES=1; STT_MODE=ask; stt_ask </dev/null; stt_setup
[[ "$STT_MODE" != on && ! -s "$STUB_LOG" ]]; check "--yes never installs what it was not told to" $?

reset; stt_setup
ran "provision.py --only qwen3-asr-0.6b --root $ENGINE_ROOT" && ran "forge stt register -binary $LLAMA_VULKAN_BIN -model $(model) -mmproj $(mmproj)" && has "ok: "
check "downloads the model and its encoder under the engine root, then registers the Vulkan server" $?
first="$(cat "$STUB_LOG")"; : >"$STUB_LOG"; stt_setup
[[ "$(cat "$STUB_LOG")" == "$first" ]]; check "a second run asks for the same two idempotent steps" $?

reset; rm "$LLAMA_VULKAN_BIN"; : >"$LLAMA_ROCM_BIN"; chmod 755 "$LLAMA_ROCM_BIN"; stt_setup
ran "register -binary $LLAMA_ROCM_BIN"; check "without a Vulkan server the ROCm one is used" $?

reset; rm "$LLAMA_VULKAN_BIN"; stt_setup
[[ ! -s "$STUB_LOG" ]] && has "skip: speech-to-text" && has "llama-server"; check "no server: skipped by name, nothing downloaded" $?

reset; LLAMA_VULKAN_BIN="$BIN/forge"; stt_setup
[[ ! -s "$STUB_LOG" ]] && has "only programs under $ENGINE_ROOT"; check "a server outside the engine root is refused before downloading" $?

reset; export STUB_PROVISION_RC=1; stt_setup
! ran "forge stt" && has "skip: speech-to-text"; check "a failed download registers nothing" $?

reset; export STUB_FORGE_RC=1; stt_setup; rc=$?
[[ $rc -eq 0 ]] && has "skip: speech-to-text" && has "forge stt register"; check "a failed registration never fails the install and says how to finish" $?

reset; DRY_RUN=1; stt_setup
[[ ! -s "$STUB_LOG" ]] && has "[dry-run]"; check "a dry run only says what it would do" $?

reset; stt_setup
! has "ffmpeg is not installed"; check "with ffmpeg there is no warning" $?

reset; PATH="/usr/bin:/bin"; [[ -x /usr/bin/ffmpeg || -x /bin/ffmpeg ]] && skip_ff=1 || skip_ff=0
if [[ $skip_ff -eq 0 ]]; then
    # a PATH with the stubs but no ffmpeg
    NOFF="$T/noff"; mkdir -p "$NOFF"; for f in "$BIN"/*; do [[ "$(basename "$f")" == ffmpeg ]] || ln -s "$f" "$NOFF/"; done
    PATH="$NOFF:/usr/bin:/bin"; reset; stt_setup
    has "warn: ffmpeg is not installed" && has "WAV, MP3 and FLAC" && has "dnf install ffmpeg-free"; check "without ffmpeg the install says which recordings will be refused, and how to fix it" $?
    PATH="$BIN:$PATH"
fi

echo "speech-to-text installer tests: ${PASS} passed, ${FAILN} failed"
[[ $FAILN -eq 0 ]]
