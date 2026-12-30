// koto-voice: speech to text for one recording (issue #275, docs/voice.md).
//
//   koto-voice [model]     model defaults to /model, its place in the jail
//
// stdin:  raw samples, 16 kHz mono, signed 16 bit little endian, until EOF,
//         at most 960000 bytes (30 s). Nothing else is parsed.
// stdout: the text, UTF-8. Empty = nothing heard.
// exit:   0 ok, 2 usage, 3 too long, 4 bad input, 5 this CPU cannot run it,
//         6 the model does not load, 7 the engine failed.
//
// It runs in the daemon's jail (daemon/voicejail.go) and needs nothing but the
// model: no environment, no other file, no network. Diagnostics are single
// fixed words on stderr, never audio or text.
#include "whisper.h"

#include <cmath>
#include <cstdint>
#include <cstdio>
#include <string>
#include <unistd.h>
#include <vector>

static const size_t kRate = 16000;
static const size_t kMaxBytes = 960000;
static const size_t kMaxText = 16384;
static const int kThreads = 2;

static int fail(int code, const char *why) {
    fprintf(stderr, "koto-voice: %s\n", why);
    return code;
}

// Loudest 30 ms of the recording. Below the limit there is no speech in it, and
// Whisper invents sentences when it is given silence.
static const float kSilence = 0.0015f; // about -56 dBFS

static float loudest(const std::vector<float> &s) {
    const size_t n = kRate * 30 / 1000;
    float best = 0;
    for (size_t i = 0; i < s.size(); i += n) {
        const size_t end = i + n < s.size() ? i + n : s.size();
        double mean = 0, sq = 0;
        for (size_t k = i; k < end; k++) mean += s[k];
        mean /= double(end - i); // a constant offset is not sound
        for (size_t k = i; k < end; k++) sq += (s[k] - mean) * (s[k] - mean);
        const float rms = float(std::sqrt(sq / double(end - i)));
        if (rms > best) best = rms;
    }
    return best;
}

int main(int argc, char **argv) {
    if (argc > 2) return fail(2, "usage");
    const char *model = argc == 2 ? argv[1] : "/model";
    // Built for these. Without them the first vector instruction kills the process.
    if (!__builtin_cpu_supports("avx2") || !__builtin_cpu_supports("fma") ||
        !__builtin_cpu_supports("bmi2") || !__builtin_cpu_supports("f16c"))
        return fail(5, "cpu");

    std::vector<uint8_t> raw(kMaxBytes + 1);
    size_t got = 0;
    while (got < raw.size()) {
        const ssize_t n = read(0, raw.data() + got, raw.size() - got);
        if (n < 0) return fail(4, "read");
        if (n == 0) break;
        got += size_t(n);
    }
    if (got > kMaxBytes) return fail(3, "too long");
    if (got % 2) return fail(4, "odd length");

    std::vector<float> pcm(got / 2);
    for (size_t i = 0; i < pcm.size(); i++)
        pcm[i] = float(int16_t(uint16_t(raw[2 * i]) | uint16_t(raw[2 * i + 1]) << 8)) / 32768.0f;
    if (pcm.empty() || loudest(pcm) < kSilence) return 0;
    // The engine refuses less than 100 ms, and does badly just above it.
    if (pcm.size() < kRate) pcm.resize(kRate, 0.0f);

    whisper_log_set([](ggml_log_level, const char *, void *) {}, nullptr);
    whisper_context_params cp = whisper_context_default_params();
    cp.use_gpu = false;
    whisper_context *ctx = whisper_init_from_file_with_params(model, cp);
    if (!ctx) return fail(6, "model");

    whisper_full_params p = whisper_full_default_params(WHISPER_SAMPLING_GREEDY);
    p.n_threads = kThreads;
    p.language = "en";
    p.translate = false;
    p.no_context = true;
    p.no_timestamps = true;
    p.suppress_blank = true;
    p.suppress_nst = true; // no "[MUSIC]", "(wind blowing)"
    p.print_special = p.print_progress = p.print_realtime = p.print_timestamps = false;
    if (whisper_full(ctx, p, pcm.data(), int(pcm.size())) != 0) return fail(7, "engine");

    std::string text;
    const int n = whisper_full_n_segments(ctx);
    for (int i = 0; i < n; i++) {
        if (whisper_full_get_segment_no_speech_prob(ctx, i) > p.no_speech_thold) continue;
        text += whisper_full_get_segment_text(ctx, i);
    }
    const size_t a = text.find_first_not_of(" \t\r\n");
    if (a == std::string::npos) return 0;
    text = text.substr(a, text.find_last_not_of(" \t\r\n") - a + 1);
    if (text.size() > kMaxText) { // cut before a character, not inside one
        size_t cut = kMaxText;
        while (cut > 0 && (uint8_t(text[cut]) & 0xC0) == 0x80) cut--;
        text.resize(cut);
    }
    for (size_t off = 0; off < text.size();) {
        const ssize_t w = write(1, text.data() + off, text.size() - off);
        if (w <= 0) return fail(7, "write");
        off += size_t(w);
    }
    return 0; // the kernel frees the model faster than whisper_free
}
