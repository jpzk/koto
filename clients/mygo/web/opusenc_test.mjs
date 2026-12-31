// The shipped worker and the shipped wasm, without a browser:
//
//   node clients/mygo/web/opusenc_test.mjs                 the test
//   node clients/mygo/web/opusenc_test.mjs IN.pcm OUT.opus  encode one piece,
//                                 for a run with the real helper (docs/voice.md)
import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { readFileSync, writeFileSync } from "node:fs";
import vm from "node:vm";

const here = new URL(".", import.meta.url);
const js = readFileSync(new URL("opusenc.js", here), "utf8").replace("__OPUS_WASM__", "opusenc.0.wasm");
const wasm = readFileSync(new URL("opusenc.wasm", here));

// worker runs opusenc.js as a browser's worker does. answer: what the network says.
function worker(answer) {
  let waiting;
  const self = { postMessage: (m, transfer) => { if (m.opus) assert.equal(transfer[0], m.opus); waiting(m); } };
  const asked = [];
  vm.runInNewContext(js, { self, fetch: async (u) => { asked.push(u); return answer(); },
    crypto, WebAssembly, Int16Array, Uint8Array, Error, String });
  return { asked, send: (id, pcm) => new Promise((ok) => {
    waiting = ok;
    self.onmessage({ data: { id, pcm: pcm.buffer.slice(pcm.byteOffset, pcm.byteOffset + pcm.byteLength) } });
  }) };
}
const good = () => new Response(wasm);

if (process.argv.length === 4) {
  const b = readFileSync(process.argv[2]);
  const m = await worker(good).send(0, new Int16Array(new Uint8Array(b).buffer));
  assert.equal(m.error, undefined);
  writeFileSync(process.argv[3], new Uint8Array(m.opus));
  process.exit(0);
}

// sound is a made-up voice: a tone with overtones that swells and pauses, and
// noise from a fixed seed. Integers only, so that it is the same everywhere.
function sound(samples) {
  const s = new Int16Array(samples);
  let r = 1;
  for (let i = 0; i < samples; i++) {
    r = (Math.imul(r, 1103515245) + 12345) >>> 0;
    const saw = ((i * 9) % 1440) - 720, on = i % 16000 < 9600 ? 1 : 0;
    s[i] = on * saw * (4 + ((i >> 9) & 7)) + ((r >>> 16) % 200) - 100;
  }
  return s;
}
function packets(buf) {
  const b = new Uint8Array(buf), all = [];
  for (let at = 0; at < b.length;) {
    const n = b[at] | (b[at + 1] << 8);
    assert.ok(n > 0 && n <= 1275 && at + 2 + n <= b.length, "packet " + all.length);
    assert.equal(b[at + 2] & 7, 0, "mono, one frame");
    all.push(b.subarray(at + 2, at + 2 + n));
    at += 2 + n;
  }
  return all;
}
const sha = (b) => createHash("sha256").update(new Uint8Array(b)).digest("hex");

const w = worker(good);
const long = sound(480000);
const a = await w.send(7, long);
assert.equal(a.error, undefined);
assert.equal(a.id, 7);
assert.equal(packets(a.opus).length, 1501, "30 s, and what the encoder is behind: the most the helper takes");
assert.ok(a.opus.byteLength > 40000 && a.opus.byteLength < 130000, "24 kbit/s: " + a.opus.byteLength);
for (const [n, want] of [[1, 1], [216, 1], [217, 2], [16000, 51]]) {
  assert.equal(packets((await w.send(n, sound(n))).opus).length, want, n + " samples");
}
assert.equal(sha(a.opus), "c195fdffdcf7589b5636dec8009f46daf56787082c68342be42613189fb23db9", "the encoder or its settings changed: measure again");
// Nothing of the pieces before is left in the encoder.
const again = await w.send(8, long);
assert.equal(sha(again.opus), sha(a.opus));
assert.deepEqual(w.asked, ["opusenc.0.wasm"], "it is loaded once, by its hashed name");

// Without the wasm file each piece gets an answer, and the client sends samples.
for (const [name, answer, want] of [
  ["not there", () => new Response("", { status: 404 }), /HTTP 404/],
  ["no network", () => { throw new TypeError("offline"); }, /offline/],
  ["another file", () => new Response("<html>"), /Compile/],
]) {
  const m = await worker(answer).send(1, sound(320));
  assert.match(m.error ?? "", want, name);
  assert.equal(m.opus, undefined);
}
console.log("opusenc: ok, " + a.opus.byteLength + " bytes for 30 s, sha256 " + sha(a.opus));
