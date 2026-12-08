#!/usr/bin/env bash
# installer/stt.sh — `install.sh --stt` (docs/installer-pool-stt-embedding-proposal.md). Sourced by install.sh, after embeddings.sh. Like embeddings it never
# fails the base install: whatever cannot be done is skipped by name, with the command that finishes it. The engine is Qwen3-ASR in a llama-server in the
# specialist pool, on the processor so it does not compete with the language models; `forge stt register` (run as the service user) creates it and makes
# it the default for transcription.

# Matches the entry in installer/assets.manifest.json.
STT_ASSET="qwen3-asr-0.6b"
STT_MODEL_REL="models/Qwen3-ASR-0.6B/Qwen3-ASR-0.6B-Q8_0.gguf"
STT_MMPROJ_REL="models/Qwen3-ASR-0.6B/mmproj-Qwen3-ASR-0.6B-Q8_0.gguf"

# Without --stt an interactive public install asks; --yes never downloads anything it was not told to.
stt_ask() {
    [[ "${STT_MODE}" == ask && "$TARGET" == "public" && $YES -ne 1 && -t 0 && $DRY_RUN -eq 0 ]] || return 0
    echo -e "\n    ${BOLD}Speech-to-text${NC}"
    info "Qwen3-ASR 0.6B: a 1 GB download that runs on the processor and stays loaded (about 3 GB of memory)."
    echo -en "\n  Install it? [y/N]: "
    local answer; read -r answer || answer="n"
    if [[ "${answer,,}" == "y" ]]; then STT_MODE=on; else STT_MODE=off; fi
    return 0
}

stt_wanted() { [[ "${STT_MODE}" == on ]]; }

# stt_setup runs once the daemon answers: the model and its audio encoder, then the pool engine.
stt_setup() {
    stt_wanted || return 0
    local forge="${FORGE_BIN:-/opt/forge/forge}" model="${ENGINE_ROOT}/${STT_MODEL_REL}" mmproj="${ENGINE_ROOT}/${STT_MMPROJ_REL}" server="" candidate
    local retry="sudo ./install.sh --stt"
    if [[ $DRY_RUN -eq 1 ]]; then
        info "[dry-run] Would download ${STT_ASSET} to $(dirname "$model") and run: forge stt register -binary ${LLAMA_VULKAN_BIN} -model ${model} -mmproj ${mmproj}"
        return 0
    fi
    for candidate in "${LLAMA_VULKAN_BIN}" "${LLAMA_ROCM_BIN}"; do
        if [[ -n "$candidate" && -x "$candidate" ]]; then server="$candidate"; break; fi
    done
    if [[ -z "$server" ]]; then
        skip "speech-to-text" "there is no llama-server on this machine; once one is built, run: ${retry}"
        return 0
    fi
    if [[ "$server" != "${ENGINE_ROOT}/"* ]]; then
        skip "speech-to-text" "the engine pool runs only programs under ${ENGINE_ROOT}, and the llama-server is ${server}"
        return 0
    fi
    if ! python3 "${SCRIPT_DIR}/installer/provision.py" --only "${STT_ASSET}" --root "${ENGINE_ROOT}"; then
        skip "speech-to-text" "the model could not be downloaded (see above); run again: ${retry}"
        return 0
    fi
    chown -R "${SERVICE_USER}:" "$(dirname "$model")" 2>/dev/null || warn "Could not give $(dirname "$model") to ${SERVICE_USER}"
    if run_as "${SERVICE_USER}" "$forge" stt register -binary "$server" -model "$model" -mmproj "$mmproj"; then
        ok "Speech-to-text is set up"
    else
        skip "speech-to-text" "the engine could not be registered (see above); later: sudo -u ${SERVICE_USER} forge stt register -binary ${server} -model ${model} -mmproj ${mmproj}"
    fi
    # The engine reads WAV, MP3 and FLAC itself; the router converts anything else (Ogg, WebM, MP4/M4A, AAC) with ffmpeg.
    if ! command -v ffmpeg &>/dev/null; then
        local hint=""; declare -F pkg_hint >/dev/null && hint=" $(pkg_hint ffmpeg-free ffmpeg)"
        warn "ffmpeg is not installed: only WAV, MP3 and FLAC recordings will be accepted for transcription (phone and browser recordings need it).${hint}"
    fi
}
