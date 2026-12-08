#!/usr/bin/env bash
# installer/test_embeddings.sh — tests for installer/embeddings.sh with stub tools (no root, no network, no systemd).
#   bash installer/test_embeddings.sh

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
mkdir -p "$root/models/Qwen3-Embedding-0.6B" && : >"$root/models/Qwen3-Embedding-0.6B/Qwen3-Embedding-0.6B-Q8_0.gguf"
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

SCRIPT_DIR="$(cd "$HERE/.." && pwd)"
FORGE_BIN="$BIN/forge"; SERVICE_USER="$(id -un)"
reset() {
    OUT=""; : >"$STUB_LOG"; STUB_ENABLED_UNITS=""; unset STUB_FORGE_RC STUB_PROVISION_RC
    rm -rf "$T/engine"; ENGINE_ROOT="$T/engine"; mkdir -p "$ENGINE_ROOT/llama.cpp/build-vulkan/bin" "$ENGINE_ROOT/llama.cpp/build-rocm/bin"
    LLAMA_VULKAN_BIN="$ENGINE_ROOT/llama.cpp/build-vulkan/bin/llama-server"; LLAMA_ROCM_BIN="$ENGINE_ROOT/llama.cpp/build-rocm/bin/llama-server"
    : >"$LLAMA_VULKAN_BIN"; chmod 755 "$LLAMA_VULKAN_BIN"
    TARGET=public; DRY_RUN=0; YES=0; EMBEDDINGS_MODE=on
}

# shellcheck source=installer/embeddings.sh
source "$HERE/embeddings.sh"

model() { echo "$ENGINE_ROOT/models/Qwen3-Embedding-0.6B/Qwen3-Embedding-0.6B-Q8_0.gguf"; }

reset; EMBEDDINGS_MODE=off; embeddings_setup
[[ ! -s "$STUB_LOG" ]]; check "not asked for: nothing runs" $?

reset; YES=1; EMBEDDINGS_MODE=ask; embeddings_ask </dev/null; embeddings_setup
[[ "$EMBEDDINGS_MODE" != on && ! -s "$STUB_LOG" ]]; check "--yes never installs what it was not told to" $?

reset; embeddings_setup
ran "provision.py --only qwen3-embedding-0.6b --root $ENGINE_ROOT" && ran "forge embeddings register -binary $LLAMA_VULKAN_BIN -model $(model)" && has "ok: "
check "downloads under the engine root, then registers the Vulkan server" $?
first="$(cat "$STUB_LOG")"; : >"$STUB_LOG"; embeddings_setup
[[ "$(cat "$STUB_LOG")" == "$first" ]]; check "a second run asks for the same two idempotent steps" $?

reset; rm "$LLAMA_VULKAN_BIN"; : >"$LLAMA_ROCM_BIN"; chmod 755 "$LLAMA_ROCM_BIN"; embeddings_setup
ran "register -binary $LLAMA_ROCM_BIN"; check "without a Vulkan server the ROCm one is used" $?

reset; rm "$LLAMA_VULKAN_BIN"; embeddings_setup
[[ ! -s "$STUB_LOG" ]] && has "skip: embeddings" && has "llama-server"; check "no server: skipped by name, nothing downloaded" $?

reset; LLAMA_VULKAN_BIN="$BIN/forge"; embeddings_setup
[[ ! -s "$STUB_LOG" ]] && has "only programs under $ENGINE_ROOT"; check "a server outside the engine root is refused before downloading" $?

reset; export STUB_PROVISION_RC=1; embeddings_setup
! ran "forge embeddings" && has "skip: embeddings"; check "a failed download registers nothing" $?

reset; export STUB_FORGE_RC=1; embeddings_setup; rc=$?
[[ $rc -eq 0 ]] && has "skip: embeddings" && has "forge embeddings register"; check "a failed registration never fails the install and says how to finish" $?

reset; DRY_RUN=1; embeddings_setup
[[ ! -s "$STUB_LOG" ]] && has "[dry-run]"; check "a dry run only says what it would do" $?

reset; EMBEDDINGS_MODE=off; STUB_ENABLED_UNITS="forge-embedding.service"; embeddings_setup
has "systemctl disable --now forge-embedding.service" && ! has "forge-stt"; check "an enabled retired unit is reported with the command, and left alone" $?

echo "embeddings installer tests: ${PASS} passed, ${FAILN} failed"
[[ $FAILN -eq 0 ]]
