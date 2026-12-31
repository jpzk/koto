/* The encoder of libopus for koto web, as WebAssembly (voice/encoder.sh): speech
 * mode, 16 kHz mono, 20 ms a packet, variable rate. One recording at a time.
 * web/opusenc.js writes 320 samples to in(), calls frame(), and reads as many
 * bytes from out() as that says. */
#include <opus.h>

static _Alignas(16) unsigned char state[65536];
static opus_int16 pcm[320];
static unsigned char pkt[1275];

#define EXPORT(n) __attribute__((export_name(n)))

EXPORT("in") opus_int16 *in(void) { return pcm; }
EXPORT("out") unsigned char *out(void) { return pkt; }

/* start begins a recording and returns how many samples the encoder is behind,
 * or a negative number. */
EXPORT("start") int start(int bitrate, int complexity) {
    OpusEncoder *e = (OpusEncoder *)state;
    int la = 0;
    if (opus_encoder_get_size(1) > (int)sizeof state) return -100;
    if (opus_encoder_init(e, 16000, 1, OPUS_APPLICATION_VOIP) != OPUS_OK) return -101;
    if (opus_encoder_ctl(e, OPUS_SET_BITRATE(bitrate)) != OPUS_OK || opus_encoder_ctl(e, OPUS_SET_COMPLEXITY(complexity)) != OPUS_OK) return -102;
    opus_encoder_ctl(e, OPUS_GET_LOOKAHEAD(&la));
    return la;
}

/* frame returns the size of the packet, or a negative number. */
EXPORT("frame") int frame(void) { return opus_encode((OpusEncoder *)state, pcm, 320, pkt, sizeof pkt); }
