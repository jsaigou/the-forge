// The advisory shown when something else is generating on the same GPU as the speech-to-speech engine.
//
// Why it exists: the engine alone keeps real time (reply latency p50 77 ms, p95 90 ms, none of 450 frames over the 133 ms budget), but a model generating
// on the same GPU made it late: beside a generating ROCm mixture-of-experts model p50 97 ms with 1 frame late, beside a generating dense 8B on Vulkan p50
// 145 ms, p95 228 ms and 89% of frames late, which sounds like stuttering and hesitation (docs/duplex/haru-start-gap-investigation-2026-12-03.md).
//
// What it is not: it is advice, never a gate; it is shown only for level "generating". A model that is loaded but idle was NOT measured, so it says
// nothing for "loaded" or "idle". The block comes from /api/engine as `gpu` ({level, sources:[{kind, name, slot, generating}]}) and may be absent
// (an older Forge, or no collector yet): absent means say nothing.

const MAX_NAMES = 3;

// Names of the sources that are generating, in order, without repeats.
function generatingNames(sources, kind) {
  const seen = [];
  for (const s of sources) {
    if (s && s.generating && s.kind === kind && typeof s.name === 'string' && s.name && !seen.includes(s.name)) seen.push(s.name);
  }
  return seen;
}

function listNames(names) {
  if (names.length <= MAX_NAMES) return names.join(', ');
  return `${names.slice(0, MAX_NAMES).join(', ')} and ${names.length - MAX_NAMES} more`;
}

// The sentence for the page, or '' when there is nothing to say. `label` is the speech model's own name ("Haru 4B").
export function gpuNotice(gpu, label) {
  if (!gpu || gpu.level !== 'generating') return '';
  // `sources` comes from another service: anything that is not an array counts as no sources, so a malformed block never throws in the page.
  const sources = Array.isArray(gpu.sources) ? gpu.sources : [];
  const llm = generatingNames(sources, 'llm');
  const comfy = sources.some((s) => s && s.generating && s.kind === 'comfyui');
  const parts = [];
  if (llm.length === 1) parts.push(`A model (${llm[0]}) is generating on the GPU`);
  else if (llm.length > 1) parts.push(`Models (${listNames(llm)}) are generating on the GPU`);
  if (comfy) parts.push(llm.length ? 'ComfyUI is busy on the GPU too' : 'ComfyUI is busy on the GPU');
  if (!parts.length) parts.push('Something else is generating on the GPU');
  return `${parts.join('. ')}. ${label || 'The model'} may stutter until it finishes.`;
}
