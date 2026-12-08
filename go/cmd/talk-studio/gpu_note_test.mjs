// Tests for web/gpu-note.js (run by gpu_note_test.go; skipped there when Node is not installed). Kept outside web/ so it is not embedded in the binary.
import test from 'node:test';
import assert from 'node:assert/strict';
import { gpuNotice } from './web/gpu-note.js';

const llm = (name, generating = true, slot = 'a1') => ({ kind: 'llm', name, slot, generating });

test('says what is generating, by the model\'s own name, and that the voice model may stutter', () => {
  assert.equal(
    gpuNotice({ level: 'generating', busy: true, sources: [llm('qwen36-35b-a3b')] }, 'Haru 4B'),
    'A model (qwen36-35b-a3b) is generating on the GPU. Haru 4B may stutter until it finishes.',
  );
});

test('says nothing for idle, for loaded-but-quiet (untested), for no block and for garbage', () => {
  assert.equal(gpuNotice({ level: 'idle', busy: false, sources: [] }, 'Haru 4B'), '');
  assert.equal(gpuNotice({ level: 'loaded', busy: false, sources: [llm('gemma', false)] }, 'Haru 4B'), '');
  assert.equal(gpuNotice(undefined, 'Haru 4B'), '');
  assert.equal(gpuNotice(null, 'Haru 4B'), '');
  assert.equal(gpuNotice({}, 'Haru 4B'), '');
  assert.equal(gpuNotice({ level: 'melting', busy: true, sources: [llm('x')] }, 'Haru 4B'), '');
  assert.equal(gpuNotice('generating', 'Haru 4B'), '');
});

test('a loaded model next to a generating one is not named as generating', () => {
  const text = gpuNotice({ level: 'generating', busy: true, sources: [llm('gemma', false, 'a1'), llm('qwen3-swallow-8b', true, 'a3')] }, 'Haru 4B');
  assert.match(text, /A model \(qwen3-swallow-8b\) is generating/);
  assert.doesNotMatch(text, /gemma/);
});

test('several generating models are listed once each, and a long list is cut', () => {
  const two = gpuNotice({ level: 'generating', busy: true, sources: [llm('a'), llm('b', true, 'a2'), llm('a', true, 'a3')] }, 'Haru 4B');
  assert.match(two, /^Models \(a, b\) are generating on the GPU\./);
  const many = gpuNotice({ level: 'generating', busy: true, sources: ['a', 'b', 'c', 'd', 'e'].map((n) => llm(n)) }, 'Haru 4B');
  assert.match(many, /Models \(a, b, c and 2 more\)/);
});

test('comfyui, alone or beside a model', () => {
  const comfy = { kind: 'comfyui', name: 'ComfyUI', generating: true };
  assert.equal(gpuNotice({ level: 'generating', busy: true, sources: [comfy] }, 'Haru 4B'), 'ComfyUI is busy on the GPU. Haru 4B may stutter until it finishes.');
  assert.equal(
    gpuNotice({ level: 'generating', busy: true, sources: [llm('gemma'), comfy] }, 'Haru 4B'),
    'A model (gemma) is generating on the GPU. ComfyUI is busy on the GPU too. Haru 4B may stutter until it finishes.',
  );
  // an idle ComfyUI beside a generating model is not mentioned
  assert.doesNotMatch(gpuNotice({ level: 'generating', busy: true, sources: [llm('gemma'), { ...comfy, generating: false }] }, 'Haru 4B'), /ComfyUI/);
});

test('a generating level with no usable source still says something honest, and a missing label falls back', () => {
  assert.equal(gpuNotice({ level: 'generating', busy: true, sources: [] }, 'Haru 4B'), 'Something else is generating on the GPU. Haru 4B may stutter until it finishes.');
  assert.equal(gpuNotice({ level: 'generating', busy: true }, ''), 'Something else is generating on the GPU. The model may stutter until it finishes.');
  // a source with no name or a non-string name is ignored rather than printed
  assert.equal(
    gpuNotice({ level: 'generating', busy: true, sources: [{ kind: 'llm', name: 42, generating: true }, { kind: 'llm', name: '', generating: true }] }, 'Haru 4B'),
    'Something else is generating on the GPU. Haru 4B may stutter until it finishes.',
  );
});

test('a malformed sources value is tolerated and means no named sources, never a throw', () => {
  const fallback = 'Something else is generating on the GPU. Haru 4B may stutter until it finishes.';
  for (const sources of [5, 'a1', { 0: llm('x') }, true, null, undefined, [null, 7, 'x']]) {
    assert.equal(gpuNotice({ level: 'generating', busy: true, sources }, 'Haru 4B'), fallback);
  }
});
