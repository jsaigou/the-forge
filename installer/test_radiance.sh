#!/usr/bin/env bash
# installer/test_radiance.sh — tests for installer/radiance.sh with stub tools (no root, no ROCm, no network).
#   bash installer/test_radiance.sh
# A fake git remote, and stub cmake/ninja/ctest/c++/nproc/forge on PATH, stand in for the real toolchain;
# the real git does the clone and the pin check.

# The harness sets globals for the sourced installer scripts and the stubs below, which shellcheck cannot see.
# shellcheck disable=SC2034
set -u
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PASS=0; FAILN=0
T="$(mktemp -d)"; trap 'rm -rf "$T"' EXIT

# install.sh's helpers, recording instead of printing
OUT=""
ok()   { OUT+="ok: $*"$'\n'; }
warn() { OUT+="warn: $*"$'\n'; }
info() { OUT+="info: $*"$'\n'; }
step() { OUT+="step: $*"$'\n'; }
BOLD=""; NC=""

check() { # name, condition-exit-status
    if [[ "$2" -eq 0 ]]; then PASS=$((PASS+1)); else FAILN=$((FAILN+1)); echo "FAIL: $1"; echo "--- output ---"; echo "$OUT"; echo "--------------"; fi
}
has()  { [[ "$OUT" == *"$1"* ]]; }

# ── a fake remote with the pinned tag, and stub tools ─────────────────────────────────────────────
REMOTE="$T/remote"; mkdir -p "$REMOTE"
( cd "$REMOTE" && git init -q && git config user.email fixture && git config user.name t \
  && echo hello > README && git add README && git commit -q -m init \
  && git tag -a strix-halo-2x-r1 -m 2x-r1 && git tag -a haru-hs1b -m hs1b )
GOOD_COMMIT="$(git -C "$REMOTE" rev-parse HEAD)"

BIN="$T/bin"; mkdir -p "$BIN"
for tool in c++ ninja; do printf '#!/bin/sh\nexit 0\n' >"$BIN/$tool"; done
printf '#!/bin/sh\necho 4\n' >"$BIN/nproc"
cat >"$BIN/cmake" <<'EOF'
#!/bin/sh
# cmake -S DIR -B BUILD ...   |   cmake --build BUILD ...
if [ "$1" = "--build" ]; then
  mkdir -p "$2/bin" "$2/radiance_home/kernels"; printf '#!/bin/sh\n' >"$2/bin/radiance"; chmod 755 "$2/bin/radiance"
fi
exit "${STUB_CMAKE_RC:-0}"
EOF
cat >"$BIN/ctest" <<'EOF'
#!/bin/sh
echo "The following tests FAILED:"
n=1; for t in $STUB_CTEST_FAILS; do echo "	 $n - $t (Failed)"; n=$((n+1)); done
exit 1
EOF
cat >"$BIN/forge" <<'EOF'
#!/bin/sh
echo "forge $*" >>"$STUB_FORGE_LOG"; exit "${STUB_FORGE_RC:-0}"
EOF
chmod 755 "$BIN"/*
ROCM="$T/rocm"; mkdir -p "$ROCM/lib/llvm/bin"; printf '#!/bin/sh\n' >"$ROCM/lib/llvm/bin/clang++"; chmod 755 "$ROCM/lib/llvm/bin/clang++"

export PATH="$BIN:$PATH"
export FORGE_RADIANCE_REPO="$REMOTE" FORGE_RADIANCE_COMMIT="$GOOD_COMMIT" ROCM_ROOT="$ROCM"
export FORGE_HARU_COMMIT="$GOOD_COMMIT" FORGE_HARU_REF="haru-hs1b" FORGE_HARU_DIR="$T/haru"
export STUB_FORGE_LOG="$T/forge.log" RADIANCE_OWNER="$(id -un):$(id -gn)"
TARGET=public; DRY_RUN=0; SCRIPT_DIR="$HERE/.."; MODELS_DIR="$T/data/models"
export FORGE_BIN="$BIN/forge"
# shellcheck source=radiance.sh
source "$HERE/radiance.sh"
HARU_REF_DEFAULT="$HARU_REF"; HARU_COMMIT_DEFAULT="$HARU_COMMIT"; HARU_PRODUCTION_DEFAULT="$HARU_PRODUCTION_DIR"
HARU_LABEL_DEFAULT="$HARU_LABEL"
reset() { OUT=""; RADIANCE_BUILT=0; RADIANCE_BUILD_DIR=""; HARU_BUILT=0; HARU_BUILD_DIR=""; HARU_REUSED=0; HARU_REGISTERED=0; HARU_MODE=off; DRY_RUN=0; RADIANCE_MODE=auto; RAD_CWSR_NOTED=0; RAD_KGC_MATCH_CMD="echo strix-halo"; rm -rf "$T/dest" "$T/haru" "$T/prod" "$T/prod2"; export FORGE_RADIANCE_DIR="$T/dest"; : >"$STUB_FORGE_LOG"; STUB_CTEST_FAILS="mm_test avx_check"; export STUB_CTEST_FAILS; HARU_REF="$HARU_REF_DEFAULT"; HARU_COMMIT="$HARU_COMMIT_DEFAULT"; HARU_LABEL="$HARU_LABEL_DEFAULT"; HARU_PRODUCTION_DIR="$HARU_PRODUCTION_DEFAULT"; export FORGE_HARU_DIR="$T/haru"; unset FORGE_HARU_NAME; YES=0; TARGET=public; }

# ── pure helpers ──────────────────────────────────────────────────────────────────────────────────
reset
got="$(printf '  51 - mm_test (Failed)\n 111 - avx_check (Failed)\n  9 - foo_test (Timeout)\n 10 - ok_test (Passed)\n' | rad_failed_tests | tr '\n' ' ')"
[[ "$got" == "avx_check foo_test mm_test " ]]; check "failed tests are parsed from ctest output" $?
got="$(printf 'mm_test\nnew_test\nshipped_plugins_test\n' | rad_new_failures | tr '\n' ' ')"
[[ "$got" == "new_test " ]]; check "only failures outside the recorded baseline are new" $?

# ── the decision ──────────────────────────────────────────────────────────────────────────────────
reset; RADIANCE_MODE=off; rad_wanted; r=$?
[[ $r -ne 0 ]] && has "--no-radiance"; check "--no-radiance skips" $?
reset; RADIANCE_MODE=on; RAD_KGC_MATCH_CMD="false"; rad_wanted; check "--radiance builds on any hardware" $?
reset; RAD_KGC_MATCH_CMD="echo strix-halo"; rad_wanted; check "auto builds where the matcher recognises the hardware" $?
reset; RAD_KGC_MATCH_CMD="false"; rad_wanted; r=$?
[[ $r -ne 0 ]] && has "not one the fork supports"; check "auto skips unrecognised hardware, saying why" $?

# ── missing prerequisites never fail the install ──────────────────────────────────────────────────
reset; ( PATH="/usr/bin:/bin"; ROCM_ROOT="$T/nowhere"; rad_step ) >/dev/null 2>&1
reset; ( PATH="/usr/bin:/bin:$T/emptybin"; ROCM_ROOT="$T/nowhere"; OUT=""; rad_step; echo "$OUT" >"$T/out.missing" ) >/dev/null 2>&1
grep -q "not built: missing" "$T/out.missing"; check "missing tools or ROCm is a warning, not a failure" $?

# ── dry run changes nothing ───────────────────────────────────────────────────────────────────────
reset; DRY_RUN=1; rad_step
[[ ! -e "$T/dest" ]] && has "[dry-run] would run: git clone" && has "would verify HEAD is ${GOOD_COMMIT}" && has "ctest -L fast"; check "dry run prints the plan and creates nothing" $?
OUT=""; rad_register_build
has "register-build -path ${T}/dest/build"; check "dry run prints the registration command" $?
[[ ! -s "$STUB_FORGE_LOG" ]]; check "dry run does not call forge" $?

# ── the real run, against stubs ───────────────────────────────────────────────────────────────────
reset; rad_step
[[ -x "$T/dest/build/bin/radiance" && $RADIANCE_BUILT -eq 1 && "$RADIANCE_BUILD_DIR" == "$T/dest/build" ]]; check "a pinned fetch and build leaves a registered-able build" $?
has "matches the pin" && has "no failures beyond the recorded stock-upstream baseline"; check "baseline-only test failures are not a warning" $?
[[ "$(stat -c %a "$T/dest/build/radiance_home" 2>/dev/null || stat -f %Lp "$T/dest/build/radiance_home")" =~ ^7[0-5][0-5]$ ]]; check "the plugin directory is not group/other writable" $?

reset; STUB_CTEST_FAILS="mm_test brand_new_test"; export STUB_CTEST_FAILS; rad_step
has "brand_new_test" && [[ $RADIANCE_BUILT -eq 1 ]]; check "a new failing test warns but keeps the build" $?

reset; export FORGE_RADIANCE_COMMIT="0000000000000000000000000000000000000000"; RADIANCE_COMMIT="$FORGE_RADIANCE_COMMIT"; rad_step
has "not the pinned" && [[ $RADIANCE_BUILT -eq 0 && ! -x "$T/dest/build/bin/radiance" ]]; check "a ref that resolves to another commit is refused" $?
RADIANCE_COMMIT="$GOOD_COMMIT"; export FORGE_RADIANCE_COMMIT="$GOOD_COMMIT"

reset; export STUB_CMAKE_RC=1; rad_step; unset STUB_CMAKE_RC
has "build failed" && [[ $RADIANCE_BUILT -eq 0 ]]; check "a failed build is a warning with the log named" $?

reset; rad_step; OUT=""; RADIANCE_BUILT=0; rad_step
has "already built" && [[ $RADIANCE_BUILT -eq 1 ]]; check "a second run finds the existing pinned build and does not rebuild" $?

reset; mkdir -p "$T/dest"; rad_step
has "exists but is not a build" && [[ $RADIANCE_BUILT -eq 0 ]]; check "an unrelated existing directory is never overwritten" $?

# ── Haru 4B: a second pinned build, its own directory, its own baseline ──────────────────────────
reset; HARU_MODE=on; STUB_CTEST_FAILS=""; export STUB_CTEST_FAILS; rad_haru_step
[[ -x "$T/haru/build/bin/radiance" && $HARU_BUILT -eq 1 && "$HARU_BUILD_DIR" == "$T/haru/build" && -z "$RADIANCE_BUILD_DIR" ]]
check "Haru builds in its own directory and leaves the first build alone" $?
has "Haru Radiance engine built" && has "Fast tests: no failures"; check "a clean Haru fast suite is reported" $?

reset; HARU_MODE=on; rad_haru_step
has "failures not in the recorded baseline: avx_check mm_test" && [[ $HARU_BUILT -eq 1 ]]
check "with no recorded Haru baseline, stock failures are reported rather than exempted" $?

reset; HARU_MODE=off; rad_haru_step
has "not installed (not selected)" && [[ ! -e "$T/haru" ]]; check "--no-haru skips the Haru work" $?

reset; HARU_MODE=ask; rad_haru_step
has "not installed (not selected)" && [[ ! -e "$T/haru" ]]; check "no prompt and no install on a non-interactive run" $?

reset; HARU_MODE=ask; YES=1; rad_haru_step
has "not installed (not selected)" && [[ ! -e "$T/haru" ]]; check "--yes never installs Haru" $?

reset; HARU_MODE=on; DRY_RUN=1; rad_haru_step
has "git clone --branch haru-hs1b" && has "would verify HEAD is ${GOOD_COMMIT}" && has "--only haru-4b-bf16-rad" && [[ ! -e "$T/haru" ]]
check "the Haru dry run prints the plan and creates nothing" $?

reset; HARU_MODE=on; HARU_COMMIT="0000000000000000000000000000000000000000"; rad_haru_step
has "not the pinned" && [[ $HARU_BUILT -eq 0 ]]; check "a Haru tag that resolves to another commit is refused" $?
HARU_COMMIT="$GOOD_COMMIT"

# The default pin is the commit itself: no tag or branch has to exist on the fork.
reset; HARU_MODE=on; HARU_REF=""; STUB_CTEST_FAILS=""; export STUB_CTEST_FAILS; DRY_RUN=1; rad_haru_step
has "git fetch --depth 1 origin ${GOOD_COMMIT}" && has "would verify HEAD is ${GOOD_COMMIT}" && [[ ! -e "$T/haru" ]]
check "an empty ref fetches the pinned commit in the dry run, creating nothing" $?
reset; HARU_MODE=on; HARU_REF=""; STUB_CTEST_FAILS=""; export STUB_CTEST_FAILS; rad_haru_step
has "Fetched commit" && [[ -x "$T/haru/build/bin/radiance" && $HARU_BUILT -eq 1 ]]
check "an empty ref fetches and builds the pinned commit itself" $?
reset; HARU_MODE=on; HARU_REF=""; HARU_COMMIT="1111111111111111111111111111111111111111"; rad_haru_step
has "could not fetch commit" && [[ $HARU_BUILT -eq 0 && ! -e "$T/haru" ]]
check "a commit the remote does not have is refused, leaving no half tree" $?
HARU_REF="$HARU_REF_DEFAULT"; HARU_COMMIT="$GOOD_COMMIT"

# The reference host's own Haru tree (build 27) is adopted, not rebuilt or re-registered.
reset; git clone -q "$REMOTE" "$T/prod"
mkdir -p "$T/prod/build/bin" "$T/prod/build/radiance_home/kernels"
printf '#!/bin/sh\n' >"$T/prod/build/bin/radiance"; chmod 755 "$T/prod/build/bin/radiance"
TARGET=dev; FORGE_HARU_DIR=; HARU_PRODUCTION_DIR="$T/prod"; HARU_MODE=on; STUB_CTEST_FAILS=""
export STUB_CTEST_FAILS
rad_haru_step
has "Using the Haru build already on this host" && [[ $HARU_BUILT -eq 1 && "$HARU_BUILD_DIR" == "$T/prod/build" ]]
check "the reference host's existing Haru build is adopted instead of rebuilt" $?
OUT=""; rad_register_build
has "was adopted; set FORGE_HARU_NAME" && [[ ! -s "$STUB_FORGE_LOG" && $HARU_REGISTERED -eq 0 ]]
check "an adopted Haru build is not registered under a guessed name" $?
OUT=""; FORGE_HARU_NAME="radiance-unofficial/haru-production" rad_register_build
grep -q "register-build -path $T/prod/build -name radiance-unofficial/haru-production" "$STUB_FORGE_LOG" \
  && [[ $HARU_REGISTERED -eq 1 ]]
check "FORGE_HARU_NAME registers the adopted build under the name it already has" $?

# A build tree with no git metadata is not adopted behind the operator's back ...
reset
mkdir -p "$T/prod2/build/bin" "$T/prod2/build/radiance_home/kernels"
printf '#!/bin/sh\n' >"$T/prod2/build/bin/radiance"; chmod 755 "$T/prod2/build/bin/radiance"
( TARGET=dev; FORGE_HARU_DIR=; HARU_PRODUCTION_DIR="$T/prod2"; HARU_MODE=on; OUT=""
  rad_haru_dir() { echo "$T/nowhere"; }          # keeps the test out of /opt/radiance
  rad_build_pinned() { :; }                      # only the adoption decision is under test here
  rad_haru_step; printf '%s' "$OUT" >"$T/out.noadopt" ) >/dev/null 2>&1
grep -q "not adopted automatically" "$T/out.noadopt"; check "a build tree without git metadata is not adopted silently" $?
# ... but it is used when FORGE_HARU_DIR names it, with a warning that its commit is unverified.
reset; mkdir -p "$T/prod2/build/bin" "$T/prod2/build/radiance_home/kernels"
printf '#!/bin/sh\n' >"$T/prod2/build/bin/radiance"; chmod 755 "$T/prod2/build/bin/radiance"
TARGET=dev; FORGE_HARU_DIR="$T/prod2"; HARU_PRODUCTION_DIR="$T/prod2"; HARU_MODE=on; STUB_CTEST_FAILS=""
export STUB_CTEST_FAILS
rad_haru_step
has "cannot be checked" && [[ $HARU_BUILT -eq 1 && "$HARU_BUILD_DIR" == "$T/prod2/build" && $HARU_REUSED -eq 1 ]]
check "FORGE_HARU_DIR adopts an unverifiable tree only when named" $?

# The cwsr_enable note is printed once even though both engine steps ask for it.
reset; HARU_MODE=on; STUB_CTEST_FAILS=""; export STUB_CTEST_FAILS
rad_step; rad_haru_step
[[ "$(grep -c 'amdgpu cwsr_enable' <<<"$OUT")" -eq 1 ]]
check "the cwsr_enable note is printed once for both engine steps" $?

# ── registration and the model offer ──────────────────────────────────────────────────────────────
reset; rad_step; OUT=""; rad_register_build
grep -q "forge radiance register-build -path $T/dest/build -name radiance-strix/halo-2x-r1-rocm" "$STUB_FORGE_LOG" \
  && grep -q -- "-kind radiance2" "$STUB_FORGE_LOG"; check "registration calls forge radiance register-build with the 2.x pinned name and kind" $?
reset; rad_step; OUT=""; STUB_FORGE_RC=1 rad_register_build
has "Could not register the Radiance build" && has "register-build -path"; check "a failed registration warns and prints the command to retry" $?
reset; HARU_MODE=on; STUB_CTEST_FAILS=""; export STUB_CTEST_FAILS
rad_haru_step; OUT=""; STUB_FORGE_RC=0 rad_register_build
grep -q "register-build -path $T/haru/build -name radiance-unofficial/haru-hs1b-rocm" "$STUB_FORGE_LOG" \
  && [[ "$(grep -c . "$STUB_FORGE_LOG")" -eq 1 ]]
check "Haru registers under its own pinned name, and only when it was built" $?
reset; rad_step; OUT=""; rad_offer_models
has "--only qwen38-flash-next-ud-size-rad" && has "qwen36-35b-a3b-w4w5-rtn-rad" && [[ ! -e "$T/data" ]]; check "the offer lists the containers and downloads nothing" $?
reset; HARU_MODE=on; STUB_CTEST_FAILS=""; export STUB_CTEST_FAILS
rad_step; rad_haru_step; OUT=""; rad_offer_models
has "--only haru-4b-bf16-rad"; check "the offer lists Haru once its engine is installed" $?
reset; HARU_MODE=on; STUB_CTEST_FAILS=""; export STUB_CTEST_FAILS
mkdir -p "$T/data/models/Haru-4B"; : >"$T/data/models/Haru-4B/haru-bf16.rad"
rad_haru_step
has "Haru 4B container already present"; check "an existing Haru container is reported, not downloaded again" $?
rm -rf "$T/data"

# ── install.sh runs with set -euo pipefail: no path of the step may abort it ──────────────────────
strict() { # scenario setup commands (run after reset), under the installer's own shell options
    ( set -euo pipefail; reset; eval "$1"; rad_step >/dev/null 2>&1; rad_haru_step >/dev/null 2>&1; rad_register_build >/dev/null 2>&1; rad_offer_models >/dev/null 2>&1 ) ; }
strict 'RADIANCE_MODE=off';                       check "strict mode: --no-radiance" $?
strict 'DRY_RUN=1';                               check "strict mode: dry run" $?
strict ':';                                       check "strict mode: a full run" $?
strict 'RAD_KGC_MATCH_CMD=false';                 check "strict mode: unsupported hardware" $?
strict 'export STUB_CMAKE_RC=1';                  check "strict mode: a failed build" $?
strict 'HARU_MODE=on';                            check "strict mode: Haru installed beside the first build" $?
strict 'HARU_MODE=on; export STUB_CMAKE_RC=1';    check "strict mode: a failed Haru build" $?
unset STUB_CMAKE_RC
strict 'STUB_FORGE_RC=1';                         check "strict mode: a failed registration" $?

echo "radiance installer tests: ${PASS} passed, ${FAILN} failed"
[[ $FAILN -eq 0 ]]
