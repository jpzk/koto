// Worker that makes Opus of a piece of a voice message, on the device, with our
// own build of libopus (voice/encoder.sh): the same encoder in every browser.
//
//   in    {id, pcm}    ArrayBuffer: 16 kHz mono, 16 bit little endian
//   out   {id, opus}   ArrayBuffer: packets of 20 ms, each behind its size as
//                      16 bit little endian (voice/decode.h)
//         {id, error}  a text; the client then sends the samples
"use strict";

const RATE = 24000, COMPLEXITY = 10; // as measured, docs/voice.md
const FRAME = 320; // samples, 20 ms

// What libc wants of the page: random numbers when it first gives out memory.
// Files are only its asserts: an encoder that gets there has failed.
let memory;
const wasi = {
  fd_seek: () => { throw new Error("the encoder wants a file"); },
  fd_write: () => { throw new Error("the encoder gave up"); },
  random_get: (at, n) => { crypto.getRandomValues(new Uint8Array(memory.buffer, at, n)); return 0; },
};

// It loads as soon as the worker starts, while the user talks.
const loaded = (async () => {
  const r = await fetch("__OPUS_WASM__");
  if (!r.ok) throw new Error("HTTP " + r.status);
  const m = await WebAssembly.instantiate(await r.arrayBuffer(), { wasi_snapshot_preview1: wasi });
  memory = m.instance.exports.memory;
  return m.instance.exports;
})();
loaded.catch(() => {}); // each piece says it

function encode(x, pcm) {
  const behind = x.start(RATE, COMPLEXITY);
  if (behind < 0) throw new Error("start " + behind);
  const out = [];
  let size = 0;
  // As many packets more as the encoder is behind, or the last word stays in it.
  for (let at = 0; at < pcm.length + behind; at += FRAME) {
    const f = new Int16Array(x.memory.buffer, x.in(), FRAME);
    f.fill(0);
    f.set(pcm.subarray(at, at + FRAME));
    const n = x.frame();
    if (n < 1) throw new Error("frame " + n);
    const p = new Uint8Array(2 + n);
    p[0] = n & 255;
    p[1] = n >> 8;
    p.set(new Uint8Array(x.memory.buffer, x.out(), n), 2);
    out.push(p);
    size += p.length;
  }
  const all = new Uint8Array(size);
  let to = 0;
  for (const p of out) { all.set(p, to); to += p.length; }
  return all.buffer;
}

self.onmessage = async (e) => {
  const { id, pcm } = e.data;
  try {
    const opus = encode(await loaded, new Int16Array(pcm));
    self.postMessage({ id, opus }, [opus]);
  } catch (err) {
    self.postMessage({ id, error: String(err) });
  }
};
