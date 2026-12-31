// Bad input for voice/decode.h, built with AddressSanitizer and UndefinedBehaviorSanitizer: every read or
// write out of bounds stops the program. usage: decode_test <seed> <rounds>. voice/test.sh runs it.
// The input is always copied into an allocation of its exact size, so that one byte too far is seen.
#include "decode.h"
#include <cmath>
#include <cstdio>
#include <cstdlib>
#include <cstring>
#include <map>
#include <random>
#include <string>
typedef std::vector<uint8_t> B;
static size_t runs, longest;
static std::map<int, size_t> results;
static void die(const char *w) { printf("FAIL: %s\n", w); exit(1); }
static int run(const uint8_t *p, size_t n, size_t *samples = nullptr) {
    std::unique_ptr<uint8_t[]> in(new uint8_t[n ? n : 1]);
    if (n) memcpy(in.get(), p, n);
    std::vector<float> out;
    const int r = voice::decode(in.get(), n, out);
    if (out.size() > voice::kMaxSamples || out.capacity() > voice::kMaxSamples) die("more than 30 s");
    for (float v : out) if (!(v >= -1.0f && v <= 1.0f)) die("a sample out of range");
    if (r != 0 && r != 3 && r != 4) die("unknown result");
    if (out.size() > longest) longest = out.size();
    runs++; results[r]++;
    if (samples) *samples = out.size();
    return r;
}
static int run(const B &b, size_t *s = nullptr) { return run(b.data(), b.size(), s); }
static void want(const char *name, int got, int exp) { printf("%-58s %d\n", name, got); if (got != exp) die(name); }
static B stream(size_t packets, const B &pkt) { B b{2}; for (size_t i = 0; i < packets; i++) { b.push_back(uint8_t(pkt.size())); b.push_back(uint8_t(pkt.size() >> 8)); b.insert(b.end(), pkt.begin(), pkt.end()); } return b; }
// recording is something like speech, as an encoder makes it: a tone that swells, breath, pauses.
static B recording(int secs, int bitrate, std::mt19937_64 &rnd) {
    int err = 0;
    std::unique_ptr<OpusEncoder, void (*)(OpusEncoder *)> enc(opus_encoder_create(16000, 1, OPUS_APPLICATION_VOIP, &err), opus_encoder_destroy);
    if (!enc || opus_encoder_ctl(enc.get(), OPUS_SET_BITRATE(bitrate)) != OPUS_OK) die("no encoder");
    B b{2};
    float pcm[320];
    uint8_t pkt[1275];
    for (int at = 0; at < secs * 16000 + 104; at += 320) {
        for (int i = 0; i < 320; i++) {
            const double t = double(at + i) / 16000, swell = std::pow(std::sin(9 * t), 2);
            pcm[i] = std::fmod(t, 1) > 0.8 ? 0 : float(0.3 * swell * std::sin(1300 * t + 3 * std::sin(6 * t)) + 0.03 * (double(rnd() % 2001) / 1000 - 1));
        }
        const int n = opus_encode_float(enc.get(), pcm, 320, pkt, sizeof pkt);
        if (n < 1) die("the encoder");
        b.push_back(uint8_t(n)); b.push_back(uint8_t(n >> 8)); b.insert(b.end(), pkt, pkt + n);
    }
    return b;
}
int main(int argc, char **argv) {
    if (argc != 3) return 2;
    setvbuf(stdout, nullptr, _IOLBF, 0);
    std::mt19937_64 rnd(strtoull(argv[1], nullptr, 10));
    const size_t rounds = strtoull(argv[2], nullptr, 10);
    std::vector<B> good;
    for (int kbit : {16, 24, 32}) {
        good.push_back(recording(3, kbit * 1000, rnd));
        size_t s;
        if (run(good.back(), &s) != 0 || s != 3 * 16000 + 216) die("a valid recording");
    }
    // TOC bytes: SILK wide band is config 8..11 = 10, 20, 40, 60 ms; bit 2 stereo; low two bits the frame count code.
    const B dtx{uint8_t(9 << 3)}, ms60{uint8_t(11 << 3)}, ms10{uint8_t(8 << 3)}, stereo{uint8_t(9 << 3 | 4)};
    size_t s;
    want("nothing", run(B{}), 4);
    want("unknown format", run(B{7, 1, 2, 3}), 4);
    want("format byte alone, Opus: no sound", run(B{2}), 0);
    want("samples, odd length", run(B{1, 0}), 4);
    want("samples, exactly 30 s", run(B(1 + 960000, 1), &s), 0); if (s != 480000) die("length");
    want("samples, 30 s and one byte", run(B(1 + 960001, 1)), 3);
    want("half a length field", run(B{2, 5}), 4);
    want("length 0", run(B{2, 0, 0}), 4);
    want("length past the end", run(B{2, 9, 0, 72}), 4);
    want("length 65535", run(B{2, 255, 255, 72}), 4);
    want("length 1276, all there", run(stream(1, B(1276, 72))), 4);
    want("a packet of 60 ms", run(stream(1, ms60)), 4);
    want("a packet of 10 ms", run(stream(1, ms10)), 4);
    want("a packet of 120 ms: 6 frames", run(stream(1, B{9 << 3 | 3, 6})), 4);
    want("a packet that says 63 frames", run(stream(1, B{9 << 3 | 3, 63})), 4);
    want("stereo", run(stream(1, stereo)), 4);
    want("1501 packets (30 s and the lookahead)", run(stream(1501, dtx), &s), 0); if (s != 480000) die("length");
    want("1502 packets", run(stream(1502, dtx), &s), 3); if (s > 480000) die("length");
    want("300000 packets of one byte", run(stream(300000, dtx), &s), 3); if (s > 480000) die("length");
    // Cut at every byte of a recording. A cut between packets cannot be seen, all others are refused.
    size_t whole = 0, cut = 0, short_ = good[0].size();
    std::vector<bool> edge(short_ + 1);
    for (size_t at = 1; at <= short_;) { edge[at] = true; if (at + 2 > short_) break; at += 2 + (good[0][at] | size_t(good[0][at + 1]) << 8); }
    // Every byte of the first 3000, then 200 places up to the end: each run decodes all before the cut.
    const size_t step = short_ > 3200 ? (short_ - 3000) / 200 : 1;
    for (size_t n = 1; n <= short_; n += n < 3000 ? 1 : step) { const int r = run(good[0].data(), n); if (r != (edge[n] ? 0 : 4)) die("a cut recording"); r ? cut++ : whole++; }
    printf("cut at %zu places: %zu refused, %zu between two packets\n", cut + whole, cut, whole);
    for (size_t i = 0; i < rounds; i++) {
        B b;
        switch (rnd() % 5) {
        case 0: b.resize(rnd() % 4000); for (auto &c : b) c = uint8_t(rnd()); break;                      // noise
        case 1: b.resize(1 + rnd() % 4000); for (auto &c : b) c = uint8_t(rnd()); b[0] = 2; break;         // noise as Opus
        case 2: { b = B{2}; for (size_t k = rnd() % 60; k; k--) { size_t n = 1 + rnd() % 200; b.push_back(uint8_t(n)); b.push_back(0); // right frame, random content
                  static const int tocs[] = {1, 5, 9, 13, 15, 19, 23, 27, 31}; b.push_back(uint8_t(tocs[rnd() % 9] << 3)); while (--n) b.push_back(uint8_t(rnd())); } break; }
        case 3: { b = good[rnd() % good.size()]; if (b.size() > 6000) b.resize(6000); for (size_t k = 1 + rnd() % 20; k; k--) b[rnd() % b.size()] ^= uint8_t(1 << rnd() % 8); break; } // flipped bits
        default: { b = good[rnd() % good.size()]; if (b.size() > 6000) b.resize(6000); // content of the packets replaced, the framing kept
                  for (size_t at = 1; at + 2 <= b.size();) { size_t n = b[at] | size_t(b[at + 1]) << 8; at += 2; for (size_t k = 1; k < n && at + k < b.size(); k++) if (rnd() % 8 == 0) b[at + k] = uint8_t(rnd()); at += n; } }
        }
        run(b);
    }
    printf("%zu inputs, results:", runs);
    for (auto &r : results) printf(" %d: %zu", r.first, r.second);
    printf("\nlongest output %zu samples, limit %zu\nOK\n", longest, voice::kMaxSamples);
}
