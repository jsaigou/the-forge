#!/usr/bin/env bash
# installer/embeddings.sh — `install.sh --embeddings` (docs/installer-pool-stt-embedding-proposal.md, step 1). Sourced by install.sh, after
# host.sh. Embeddings never fail the base install: whatever cannot be done is skipped by name, with the command that finishes it. The engine
# is a llama-server in the specialist pool; `forge embeddings register` (run as the service user) creates it and makes it the default.

# Matches the entry in installer/assets.manifest.json.
EMBEDDINGS_ASSET="qwen3-embedding-0.6b"
EMBEDDINGS_MODEL_REL="models/Qwen3-Embedding-0.6B/Qwen3-Embedding-0.6B-Q8_0.gguf"

# Without --embeddings an interactive public install asks; --yes never downloads anything it was not told to.
embeddings_ask() {
    [[ "${EMBEDDINGS_MODE}" == ask && "$TARGET" == "public" && $YES -ne 1 && -t 0 && $DRY_RUN -eq 0 ]] || return 0
    echo -e "\n    ${BOLD}Embeddings${NC}"
    info "Qwen3-Embedding 0.6B: a 0.6 GB download that runs on the processor and stays loaded (about 1.4 GB of memory)."
    echo -en "\n  Install it? [y/N]: "
    local answer; read -r answer || answer="n"
    if [[ "${answer,,}" == "y" ]]; then EMBEDDINGS_MODE=on; else EMBEDDINGS_MODE=off; fi
    return 0
}

embeddings_wanted() { [[ "${EMBEDDINGS_MODE}" == on ]]; }

# The standalone units that used to serve these are retired. One left enabled by an earlier install is reported and not touched.
embeddings_report_retired_units() {
    local unit
    for unit in forge-embedding.service forge-stt.service; do
        if systemctl is-enabled --quiet "$unit" 2>/dev/null; then
            warn "${unit} is still enabled, and The Forge no longer uses it. To stop it: sudo systemctl disable --now ${unit}"
        fi
    done
}

# embeddings_setup runs once the daemon answers: the model, then the pool engine.
embeddings_setup() {
    embeddings_report_retired_units
    embeddings_wanted || return 0
    local forge="${FORGE_BIN:-/opt/forge/forge}" model="${ENGINE_ROOT}/${EMBEDDINGS_MODEL_REL}" server="" candidate
    local retry="sudo ./install.sh --embeddings"
    if [[ $DRY_RUN -eq 1 ]]; then
        info "[dry-run] Would download ${EMBEDDINGS_ASSET} to ${model} and run: forge embeddings register -binary ${LLAMA_VULKAN_BIN} -model ${model}"
        return 0
    fi
    for candidate in "${LLAMA_VULKAN_BIN}" "${LLAMA_ROCM_BIN}"; do
        if [[ -n "$candidate" && -x "$candidate" ]]; then server="$candidate"; break; fi
    done
    if [[ -z "$server" ]]; then
        skip "embeddings" "there is no llama-server on this machine; once one is built, run: ${retry}"
        return 0
    fi
    if [[ "$server" != "${ENGINE_ROOT}/"* ]]; then
        skip "embeddings" "the engine pool runs only programs under ${ENGINE_ROOT}, and the llama-server is ${server}"
        return 0
    fi
    if ! python3 "${SCRIPT_DIR}/installer/provision.py" --only "${EMBEDDINGS_ASSET}" --root "${ENGINE_ROOT}"; then
        skip "embeddings" "the model could not be downloaded (see above); run again: ${retry}"
        return 0
    fi
    chown -R "${SERVICE_USER}:" "$(dirname "$model")" 2>/dev/null || warn "Could not give $(dirname "$model") to ${SERVICE_USER}"
    if run_as "${SERVICE_USER}" "$forge" embeddings register -binary "$server" -model "$model"; then
        ok "Embeddings are set up"
    else
        skip "embeddings" "the engine could not be registered (see above); later: sudo -u ${SERVICE_USER} forge embeddings register -binary ${server} -model ${model}"
    fi
}
