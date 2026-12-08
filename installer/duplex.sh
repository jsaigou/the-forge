#!/usr/bin/env bash
# installer/duplex.sh — Haru 4B speech-to-speech beyond the engine and the container (ADR-0029). Sourced by install.sh.
#
# A downloaded .rad and a second Radiance build are not enough to talk to Haru: the catalog needs
# model/variant/artifact/config rows and an On-demand pool occupant (forge duplex register), and the
# forge-duplex service carries the audio session to that engine. This file does those two things.
# It never fails the install: whatever cannot be done is skipped by name, with the command that finishes it.
#
# Expects install.sh's helpers (ok/warn/info) and TARGET/DRY_RUN/SERVICE_USER/ENGINE_ROOT/MODELS_DIR, and
# installer/radiance.sh's rad_haru_catalog_name (the catalog build name) and HARU_* state.

DUPLEX_PORT=8086
DUPLEX_RUNNING=0       # 1: the service answered /healthz (install.sh's Tailscale offer and summary read it)
DUPLEX_REGISTERED=0    # 1: the catalog config and occupant exist (the service has something to serve)

# Is Haru actually being installed here? HARU_MODE becomes "on" when the question is answered yes, the
# engine has to exist, and a dry run counts when it planned one (nothing is built then).
duplex_wanted() {
    [[ "${HARU_MODE:-ask}" == "on" && -n "${HARU_BUILD_DIR:-}" ]] || return 1
    [[ "${HARU_BUILT:-0}" -eq 1 || "${DRY_RUN:-0}" -eq 1 ]]
}

duplex_env_file() { echo "${ENGINE_ROOT}/forge-duplex.env"; }

# The service's key: an existing one is kept (deleting the DAEMON_KEY line rotates it), otherwise a
# duplex-scoped key is minted. mint-key prints the token to stdout and its notice to stderr; the token
# goes straight into the 0600 env file and is never echoed. An existing file keeps every line it has:
# keys the operator added or changed stay as they are, and only the missing ones are appended. Key lines
# are normalised to exactly one (a blank or duplicated DAEMON_KEY= is replaced by the real key).
duplex_write_env() {
    local envf key="" existing="" existing_nokey="" line k
    envf="$(duplex_env_file)"
    [[ -f "$envf" ]] && existing="$(cat "$envf")"
    while IFS= read -r line; do
        case "$line" in
            FORGE_DUPLEX_DAEMON_KEY=*) key="${line#FORGE_DUPLEX_DAEMON_KEY=}" ;;
        esac
    done <<<"$existing"
    if [[ -z "$key" ]]; then
        key="$(run_as "${SERVICE_USER}" "${FORGE_BIN:-/opt/forge/forge}" mint-key \
            -db "${FORGE_DB:-/var/lib/forge/forge.db}" -kind forge -role operator -scope duplex \
            -bind-ip 127.0.0.1 -ttl 8760h -name forge-duplex 2>/dev/null)" || key=""
    fi
    if [[ -z "$key" ]]; then
        warn "Could not mint the duplex service's key. Later, as ${SERVICE_USER}:"
        warn "  ${FORGE_BIN:-/opt/forge/forge} mint-key -db ${FORGE_DB:-/var/lib/forge/forge.db} -kind forge -role operator -scope duplex -bind-ip 127.0.0.1 -ttl 8760h -name forge-duplex"
        warn "then put it in ${envf} as FORGE_DUPLEX_DAEMON_KEY=..."
        return 1
    fi
    local defaults=(
        "FORGE_DUPLEX_DRIVER=remote"
        "FORGE_DUPLEX_DAEMON_URL=http://127.0.0.1:5000"
        "FORGE_DUPLEX_CARD_RENDER=haru"
        "FORGE_DUPLEX_TENANTS=haru=haru-4b"
        "FORGE_DUPLEX_START_TIMEOUT_S=180"
        "FORGE_DUPLEX_DAEMON_KEY=${key}"
    )
    if [[ -n "$existing" ]]; then
        existing_nokey="$(printf '%s\n' "$existing" | grep -v '^FORGE_DUPLEX_DAEMON_KEY=' || true)"
    fi
    local tmp; tmp="$(mktemp)" || return 1
    (
        umask 077
        if [[ -z "$existing" ]]; then
            echo "# forge-duplex: the audio session transport (ADR-0029). Written by install.sh; a secret lives here, so the file is 0600."
        else
            printf '%s\n' "$existing_nokey"
        fi
        for line in "${defaults[@]}"; do
            k="${line%%=*}"
            # Pure shell matching: a printf|grep pipeline can die of SIGPIPE under `set -o pipefail`.
            case $'\n'"$existing_nokey" in
                *$'\n'"${k}="*) ;;
                *) echo "$line" ;;
            esac
        done
    ) >"$tmp" || { rm -f "$tmp"; return 1; }
    if install -m 0600 -o "${SERVICE_USER}" -g "${SERVICE_GROUP:-${SERVICE_USER}}" "$tmp" "$envf" 2>/dev/null \
       || { chown "${SERVICE_USER}:" "$tmp" && mv -f "$tmp" "$envf" && chmod 600 "$envf"; }; then
        rm -f "$tmp"
        ok "forge-duplex environment in ${envf} is up to date (0600, key not printed)"
        return 0
    fi
    rm -f "$tmp"
    warn "Could not write ${envf}"
    return 1
}

# Why 8086 cannot be used, if it cannot. Our own running service is not a conflict: that is the upgrade
# path (restart into the new binary). An enabled retired forge-aligner, or any other listener, is.
duplex_port_blocker() {
    local unit="${FORGE_UNIT_DIR:-/etc/systemd/system}/forge-aligner.service"
    if [[ -f "$unit" ]] && systemctl is-enabled --quiet forge-aligner.service 2>/dev/null; then
        echo "the retired forge-aligner.service is still enabled on port ${DUPLEX_PORT}; disable it first: sudo systemctl disable --now forge-aligner.service"
        return 0
    fi
    systemctl is-active --quiet forge-duplex.service 2>/dev/null && return 1
    command -v ss >/dev/null 2>&1 || return 1
    local addrs
    addrs="$(ss -ltn 2>/dev/null | awk 'NR > 1 { print $4 }' || true)"   # read it all first: no SIGPIPE under pipefail
    if printf '%s\n' "$addrs" | grep -q ":${DUPLEX_PORT}$"; then
        echo "something else is listening on ${DUPLEX_PORT}; stop it or move it to another port"
        return 0
    fi
    return 1
}

# The catalog rows and the pool occupant, through the daemon's guarded API (forge duplex register).
duplex_register() {
    duplex_wanted || return 0
    local forge="${FORGE_BIN:-/opt/forge/forge}" model="${MODELS_DIR:-}/Haru-4B/haru-bf16.rad" build
    build="$(rad_haru_catalog_name)"
    if [[ "${HARU_REGISTERED:-0}" -ne 1 ]]; then
        skip "the Haru catalog entry" "its build is not in the catalog (see the Radiance step above); once it is, run: ${forge} duplex register -model ${model} -models-root ${MODELS_DIR} -build ${build}"
        return 0
    fi
    if [[ ! -f "$model" ]]; then
        skip "the Haru catalog entry" "the container is not at ${model}; download it (installer/provision.py --only haru-4b-bf16-rad), then run: ${forge} duplex register -model ${model} -models-root ${MODELS_DIR} -build ${build}"
        return 0
    fi
    local cmd=("$forge" duplex register -model "$model" -models-root "${MODELS_DIR}" -build "$build" -name haru-4b -db "${FORGE_DB:-/var/lib/forge/forge.db}")
    if [[ $DRY_RUN -eq 1 ]]; then
        info "[dry-run] would run: ${cmd[*]}"
        return 0
    fi
    if run_as "${SERVICE_USER}" "${cmd[@]}"; then
        ok "Haru 4B is a catalog config served by the on-demand duplex occupant 'haru-4b'"
        # shellcheck disable=SC2034  # read by duplex_setup below
        DUPLEX_REGISTERED=1
    else
        skip "the Haru catalog entry" "see the message above; later: sudo -u ${SERVICE_USER} ${cmd[*]}"
    fi
}

# The transport itself: enable and start forge-duplex, then wait until it answers. Only when the engine
# it would serve is in the catalog: a service with an empty pool is worse than no service.
duplex_setup() {
    duplex_wanted || return 0
    if [[ "$TARGET" != "public" ]]; then
        info "forge-duplex (port ${DUPLEX_PORT}) is deployed on the reference host by its own procedure"
        return 0
    fi
    local bin="${ENGINE_ROOT}/forge-duplex"
    if [[ ! -x "$bin" ]]; then
        skip "the duplex service" "forge-duplex was not built (${bin} is missing)"
        return 0
    fi
    if [[ "${DUPLEX_REGISTERED:-0}" -ne 1 && "${DRY_RUN:-0}" -eq 0 ]]; then
        skip "the duplex service" "the Haru engine is not in the catalog yet (see the skipped line above), so the service would have nothing to serve"
        return 0
    fi
    local blocker
    if blocker="$(duplex_port_blocker)"; then
        skip "the duplex service" "${blocker}"
        return 0
    fi
    if [[ $DRY_RUN -eq 1 ]]; then
        info "[dry-run] would write $(duplex_env_file) (0600, a duplex-scoped key), then enable and start forge-duplex.service and wait for http://127.0.0.1:${DUPLEX_PORT}/healthz"
        return 0
    fi
    if ! host_has_systemd; then
        skip "the duplex service" "systemd is not running; start forge-duplex.service when it is"
        return 0
    fi
    if ! duplex_write_env; then
        skip "the duplex service" "its environment file could not be written (see above)"
        return 0
    fi
    if systemctl enable forge-duplex.service &>/dev/null \
       && systemctl restart forge-duplex.service \
       && wait_for "http://127.0.0.1:${DUPLEX_PORT}/healthz" 30; then
        ok "forge-duplex is running on 127.0.0.1:${DUPLEX_PORT} (tenant haru → on-demand engine haru-4b)"
        # shellcheck disable=SC2034  # read by install.sh: the Tailscale offer and the summary only appear when it runs
        DUPLEX_RUNNING=1
    else
        skip "the duplex service" "it did not answer; check: journalctl -u forge-duplex -n 50"
    fi
}
