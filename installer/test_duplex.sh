#!/usr/bin/env bash
# installer/test_duplex.sh — tests for installer/duplex.sh with stub tools (no root, no network, no systemd).
#   bash installer/test_duplex.sh

# The harness sets globals for the sourced installer scripts and the stubs below, which shellcheck cannot see.
# shellcheck disable=SC2034
set -u
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PASS=0; FAILN=0
T="$(mktemp -d)"; trap 'rm -rf "$T"' EXIT

OUT=""
ok()   { OUT+="ok: $*"$'\n'; }
warn() { OUT+="warn: $*"$'\n'; }
info() { OUT+="info: $*"$'\n'; }
step() { OUT+="step: $*"$'\n'; }
SKIPPED=()
skip() { SKIPPED+=("$1: $2"); OUT+="skip: $1: $2"$'\n'; }
BOLD=""; NC=""

check() { if [[ "$2" -eq 0 ]]; then PASS=$((PASS+1)); else FAILN=$((FAILN+1)); echo "FAIL: $1"; echo "--- output ---"; echo "$OUT"; echo "--------------"; fi; }
has() { [[ "$OUT" == *"$1"* ]]; }

BIN="$T/bin"; mkdir -p "$BIN"
cat >"$BIN/forge" <<'EOF'
#!/bin/sh
echo "forge $*" >>"$STUB_FORGE_LOG"
case "$1" in
  mint-key) echo "sk-forge-testkey";;
  duplex)   echo "duplex register ran";;
esac
exit "${STUB_FORGE_RC:-0}"
EOF
cat >"$BIN/systemctl" <<'EOF'
#!/bin/sh
echo "systemctl $*" >>"$STUB_SYSTEMCTL_LOG"
case "$1" in
  is-enabled|is-active) [ "${STUB_UNIT_ACTIVE:-0}" = "1" ] && exit 0 || exit 1;;
esac
exit "${STUB_SYSTEMCTL_RC:-0}"
EOF
cat >"$BIN/ss" <<'EOF'
#!/bin/sh
echo "State Recv-Q Send-Q Local"
printf '%s' "${STUB_SS_OUT:-}"
EOF
chmod 755 "$BIN"/*
export PATH="$BIN:$PATH"
export STUB_FORGE_LOG="$T/forge.log" STUB_SYSTEMCTL_LOG="$T/systemctl.log"

run_as() { local u="$1"; shift; "$@"; }
host_has_systemd() { [[ "${STUB_NO_SYSTEMD:-0}" = "1" ]] && return 1; return 0; }
wait_for() { return "${STUB_WAIT_RC:-0}"; }
rad_haru_catalog_name() { echo "radiance-unofficial/haru-hs1b-rocm-10.1"; }

ENGINE_ROOT="$T/engine"; mkdir -p "$ENGINE_ROOT"
MODELS_DIR="$T/data/models"; mkdir -p "$MODELS_DIR"
FORGE_BIN="$BIN/forge"; FORGE_DB="$T/forge.db"; FORGE_UNIT_DIR="$T/units"; mkdir -p "$FORGE_UNIT_DIR"
SERVICE_USER="$(id -un)"; SERVICE_GROUP="$(id -gn)"
TARGET=public; DRY_RUN=0; HARU_MODE=on; HARU_BUILT=1; HARU_BUILD_DIR="$T/build"; HARU_REGISTERED=1
# shellcheck source=duplex.sh
source "$HERE/duplex.sh"

reset() {
    OUT=""; SKIPPED=(); DUPLEX_RUNNING=0; DUPLEX_REGISTERED=0
    TARGET=public; DRY_RUN=0; HARU_MODE=on; HARU_BUILT=1; HARU_BUILD_DIR="$T/build"; HARU_REGISTERED=1
    rm -rf "$ENGINE_ROOT" "$MODELS_DIR" "$FORGE_UNIT_DIR"; mkdir -p "$ENGINE_ROOT" "$MODELS_DIR" "$FORGE_UNIT_DIR"
    : >"$STUB_FORGE_LOG"; : >"$STUB_SYSTEMCTL_LOG"
    unset STUB_UNIT_ACTIVE STUB_FORGE_RC STUB_SYSTEMCTL_RC STUB_WAIT_RC STUB_NO_SYSTEMD STUB_SS_OUT
}

# ── when it runs ─────────────────────────────────────────────────────────────────────────────────
reset; HARU_MODE=off; duplex_wanted; r=$?
[[ $r -ne 0 ]]; check "off: no duplex work" $?
reset; HARU_BUILT=0; duplex_wanted; r=$?
[[ $r -ne 0 ]]; check "no usable build: no duplex work" $?
reset; DRY_RUN=1; HARU_BUILT=0; duplex_wanted; check "dry run with a planned build shows the duplex plan" $?

# ── the environment file and its key ─────────────────────────────────────────────────────────────
reset; duplex_write_env
envf="$ENGINE_ROOT/forge-duplex.env"
[[ -f "$envf" && "$(grep -c '^FORGE_DUPLEX_DAEMON_KEY=sk-forge-testkey$' "$envf")" -eq 1 ]]
check "the env file carries the minted key" $?
[[ "$(stat -c %a "$envf" 2>/dev/null || stat -f %Lp "$envf")" == "600" ]]; check "the env file is mode 0600" $?
grep -q '^FORGE_DUPLEX_TENANTS=haru=haru-4b$' "$envf" && grep -q '^FORGE_DUPLEX_CARD_RENDER=haru$' "$envf"
check "the env file names the tenant, the pool engine and the card renderer" $?
[[ "$OUT" != *"sk-forge-testkey"* ]]; check "the key is never echoed" $?
: >"$STUB_FORGE_LOG"; OUT=""; duplex_write_env
[[ ! -s "$STUB_FORGE_LOG" && "$(grep -c '^FORGE_DUPLEX_DAEMON_KEY=' "$envf")" -eq 1 ]]
check "a second run keeps the existing key instead of minting another" $?
# An operator's own key in the file survives an upgrade too.
printf '%s\n' "FORGE_DUPLEX_MAX_LANES=2" >>"$envf"; OUT=""; duplex_write_env
grep -qx "FORGE_DUPLEX_MAX_LANES=2" "$envf"; check "keys an operator added to the env file are kept" $?
# A blank key line is replaced by a real one (not treated as "the key is set").
printf '%s\n' "FORGE_DUPLEX_DAEMON_KEY=" >>"$envf"; OUT=""; duplex_write_env
[[ "$(grep -c '^FORGE_DUPLEX_DAEMON_KEY=.' "$envf")" -eq 1 && "$(grep -c '^FORGE_DUPLEX_DAEMON_KEY=' "$envf")" -eq 1 ]]
check "a blank key line is replaced by the minted key, exactly once" $?
# A failed mint writes nothing at all.
reset; rm -f "$ENGINE_ROOT/forge-duplex.env"; export STUB_FORGE_RC=1
if duplex_write_env; then r=0; else r=1; fi
[[ $r -eq 1 && ! -e "$ENGINE_ROOT/forge-duplex.env" ]]; check "a failed mint returns non-zero and writes no env file" $?

# ── the port is not shared with the aligner ──────────────────────────────────────────────────────
reset; DUPLEX_REGISTERED=1; : >"$FORGE_UNIT_DIR/forge-aligner.service"; export STUB_UNIT_ACTIVE=1
printf '#!/bin/sh\n' >"$ENGINE_ROOT/forge-duplex"; chmod 755 "$ENGINE_ROOT/forge-duplex"
duplex_setup
has "forge-aligner.service is still enabled" && has "systemctl disable --now forge-aligner.service" \
  && [[ ! -e "$ENGINE_ROOT/forge-duplex.env" ]] && ! grep -qE "systemctl (enable|restart)" "$STUB_SYSTEMCTL_LOG"
check "an enabled retired aligner stops the duplex service, with the command to clear it" $?
# A foreign listener on 8086 is the same refusal, without naming the aligner.
reset; DUPLEX_REGISTERED=1; export STUB_SS_OUT='LISTEN 0 4096 127.0.0.1:8086 0.0.0.0:*'
printf '#!/bin/sh\n' >"$ENGINE_ROOT/forge-duplex"; chmod 755 "$ENGINE_ROOT/forge-duplex"
duplex_setup
has "something else is listening on 8086" && [[ ! -e "$ENGINE_ROOT/forge-duplex.env" ]]
check "a foreign listener on 8086 stops the duplex service" $?
# forge-duplex itself holding 8086 is the upgrade path, not a conflict.
reset; DUPLEX_REGISTERED=1; export STUB_UNIT_ACTIVE=1 STUB_SS_OUT='LISTEN 0 4096 127.0.0.1:8086 0.0.0.0:*'
printf '#!/bin/sh\n' >"$ENGINE_ROOT/forge-duplex"; chmod 755 "$ENGINE_ROOT/forge-duplex"
duplex_setup
grep -q "systemctl restart forge-duplex.service" "$STUB_SYSTEMCTL_LOG"
check "our own running service on 8086 is restarted, not treated as a conflict" $?

# ── the reference host is not touched ────────────────────────────────────────────────────────────
reset; TARGET=dev; printf '#!/bin/sh\n' >"$ENGINE_ROOT/forge-duplex"; chmod 755 "$ENGINE_ROOT/forge-duplex"; duplex_setup
has "reference host" && [[ ! -e "$ENGINE_ROOT/forge-duplex.env" && ! -s "$STUB_SYSTEMCTL_LOG" ]]
check "the dev target leaves the service to its own procedure" $?

# ── public target: missing binary, dry run, real start ──────────────────────────────────────────
reset; duplex_setup
has "forge-duplex was not built"; check "no binary: skipped by name" $?
reset; printf '#!/bin/sh\n' >"$ENGINE_ROOT/forge-duplex"; chmod 755 "$ENGINE_ROOT/forge-duplex"
duplex_setup
has "nothing to serve" && [[ ! -e "$ENGINE_ROOT/forge-duplex.env" && ! -s "$STUB_SYSTEMCTL_LOG" ]]
check "no catalog entry, no service (it would have an empty pool)" $?
reset; printf '#!/bin/sh\n' >"$ENGINE_ROOT/forge-duplex"; chmod 755 "$ENGINE_ROOT/forge-duplex"; DRY_RUN=1; duplex_setup
has "would write" && has "then enable and start" && [[ ! -e "$ENGINE_ROOT/forge-duplex.env" ]] && ! grep -qE "systemctl (enable|restart)" "$STUB_SYSTEMCTL_LOG"; check "dry run prints the env file and the start, and writes neither" $?
reset; DUPLEX_REGISTERED=1; printf '#!/bin/sh\n' >"$ENGINE_ROOT/forge-duplex"; chmod 755 "$ENGINE_ROOT/forge-duplex"; duplex_setup
grep -q "systemctl enable forge-duplex.service" "$STUB_SYSTEMCTL_LOG" && grep -q "systemctl restart forge-duplex.service" "$STUB_SYSTEMCTL_LOG" \
  && [[ $DUPLEX_RUNNING -eq 1 ]]
check "the service is enabled, started and healthy" $?
reset; DUPLEX_REGISTERED=1; printf '#!/bin/sh\n' >"$ENGINE_ROOT/forge-duplex"; chmod 755 "$ENGINE_ROOT/forge-duplex"; STUB_WAIT_RC=1; duplex_setup
has "did not answer" && [[ $DUPLEX_RUNNING -eq 0 ]]; check "a service that never answers is skipped with the log command" $?

# ── the catalog rows and the occupant ────────────────────────────────────────────────────────────
reset; duplex_register
has "container is not at" && [[ ! -s "$STUB_FORGE_LOG" ]]; check "no container, no catalog row, and the command to run later" $?
reset; mkdir -p "$MODELS_DIR/Haru-4B"; : >"$MODELS_DIR/Haru-4B/haru-bf16.rad"
DRY_RUN=1; duplex_register
has "[dry-run] would run:" && has "duplex register -model" && [[ ! -s "$STUB_FORGE_LOG" && $DUPLEX_REGISTERED -eq 0 ]]
check "the register dry run prints the command and writes nothing" $?
reset; mkdir -p "$MODELS_DIR/Haru-4B"; : >"$MODELS_DIR/Haru-4B/haru-bf16.rad"
export STUB_FORGE_RC=1; duplex_register
has "later: sudo -u" && [[ $DUPLEX_REGISTERED -eq 0 ]]
check "a failed registration skips by name and leaves the service unstarted" $?
reset; mkdir -p "$MODELS_DIR/Haru-4B"; : >"$MODELS_DIR/Haru-4B/haru-bf16.rad"
duplex_register
grep -q "duplex register -model $MODELS_DIR/Haru-4B/haru-bf16.rad -models-root $MODELS_DIR -build radiance-unofficial/haru-hs1b-rocm-10.1 -name haru-4b" "$STUB_FORGE_LOG" \
  && [[ $DUPLEX_REGISTERED -eq 1 ]]
check "the catalog rows are registered against the pinned Haru build" $?
reset; HARU_REGISTERED=0; HARU_REUSED=1; duplex_register
has "its build is not in the catalog" && [[ ! -s "$STUB_FORGE_LOG" ]]
check "an adopted, unregistered build skips the rows and says so" $?
reset; HARU_REGISTERED=0; HARU_REUSED=0; duplex_register
has "its build is not in the catalog" && has "duplex register -model" && [[ ! -s "$STUB_FORGE_LOG" ]]
check "a build that failed to register names the command to finish it" $?

echo "duplex installer tests: ${PASS} passed, ${FAILN} failed"
[[ $FAILN -eq 0 ]]
