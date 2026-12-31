// decode.h: a recording as it comes from the browser -> samples (issue #304).
//
//   byte 0      1 = samples, 2 = Opus
//   1 samples   16 kHz mono, signed 16 bit little endian
//   2 Opus      packets, each as a 16 bit little endian length and that many
//               bytes. No container, no header, no field that claims a size of
//               the whole. Every packet is mono and 20 ms, nothing else is taken.
//
// The input is not trusted. What bounds the output is the array it goes to:
// kMaxSamples, whatever the input says. Anything odd refuses the whole
// recording: a gap must not go unnoticed.
#pragma once
#include <cstddef>
#include <cstdint>
#include <memory>
#include <opus.h>
#include <vector>

namespace voice {

static const int kRate = 16000;
static const size_t kMaxSamples = 30 * 16000;
static const size_t kMaxBytes = 1 + 2 * kMaxSamples; // of the input, either format
static const int kFrame = kRate / 50;
static const int kSkip = 104;            // the encoder's lookahead: libopus, 6.5 ms at any rate
static const size_t kMaxPacket = 1275;   // RFC 6716, one frame
static const size_t kMaxPackets = kMaxSamples / kFrame + 1; // the lookahead pushes the end into one more

enum Result { kOK = 0, kTooLong = 3, kBad = 4, kEngine = 7 };

inline Result decode_samples(const uint8_t *p, size_t n, std::vector<float> &out) {
    if (n % 2) return kBad;
    if (n / 2 > kMaxSamples) return kTooLong;
    out.resize(n / 2);
    for (size_t i = 0; i < out.size(); i++)
        out[i] = float(int16_t(uint16_t(p[2 * i] | p[2 * i + 1] << 8))) / 32768.0f;
    return kOK;
}

inline Result decode_opus(const uint8_t *p, size_t n, std::vector<float> &out) {
    int err = 0;
    std::unique_ptr<OpusDecoder, void (*)(OpusDecoder *)> dec(opus_decoder_create(kRate, 1, &err), opus_decoder_destroy);
    if (!dec || err != OPUS_OK) return kEngine;
    out.clear();
    out.reserve(kMaxSamples);
    float pcm[kFrame];
    size_t packets = 0;
    int skip = kSkip;
    for (size_t at = 0; at < n;) {
        if (++packets > kMaxPackets) return kTooLong;
        if (n - at < 2) return kBad;
        const size_t len = size_t(p[at]) | size_t(p[at + 1]) << 8;
        at += 2;
        if (len == 0 || len > kMaxPacket || len > n - at) return kBad;
        const uint8_t *pkt = p + at;
        at += len;
        if (opus_packet_get_nb_channels(pkt) != 1 ||
            opus_packet_get_nb_samples(pkt, opus_int32(len), kRate) != kFrame)
            return kBad;
        if (opus_decode_float(dec.get(), pkt, opus_int32(len), pcm, kFrame, 0) != kFrame) return kBad;
        for (int i = skip; i < kFrame && out.size() < kMaxSamples; i++) {
            const float v = pcm[i];
            out.push_back(v >= -1.0f && v <= 1.0f ? v : v > 1.0f ? 1.0f : v < -1.0f ? -1.0f : 0.0f); // NaN is 0
        }
        skip = 0;
    }
    return kOK;
}

inline Result decode(const uint8_t *p, size_t n, std::vector<float> &out) {
    out.clear();
    if (n == 0) return kBad;
    if (n > kMaxBytes) return kTooLong;
    switch (p[0]) {
    case 1: return decode_samples(p + 1, n - 1, out);
    case 2: return decode_opus(p + 1, n - 1, out);
    }
    return kBad;
}

} // namespace voice
