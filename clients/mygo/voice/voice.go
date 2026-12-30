// Package voice prepares what a microphone hears for the speech engine behind
// koto-web: it steps the sound down to 16 kHz as it comes in, refuses a
// recording in which nobody speaks, and levels a quiet one. It is plain
// arithmetic, so it is tested without a microphone.
package voice

import (
	"encoding/binary"
	"errors"
	"math"
	"slices"
	"time"
)

const (
	// Rate is the engine's sample rate.
	Rate = 16000
	// Max is the longest recording.
	Max = 30 * time.Second

	maxSamples = int(Max/time.Second) * Rate
	minSamples = Rate * 3 / 10
	frame      = Rate / 50 // 20 ms

	// The sample rates a browser may really have.
	minRate, maxRate = 8000, 192000

	heard     = 0.0008 // RMS of a frame that is not silence, -62 dBFS
	minHeard  = 5      // frames: less is a click, not a word
	minSwing  = 1.4    // loud frames to calm ones, 3 dB: less is a steady hum
	loudness  = 0.1    // RMS that speech is raised to, -20 dBFS
	maxRaise  = 100    // 40 dB
	peakLimit = 0.97
)

// Why a recording is not worth sending.
var (
	ErrRate   = errors.New("voice: a sample rate no microphone has")
	ErrShort  = errors.New("voice: too short")
	ErrSilent = errors.New("voice: nobody speaks")
)

// Recording collects the sound of one voice message at Rate.
type Recording struct {
	up, down int         // Rate/rate, reduced
	half     int         // input samples the low pass looks at on either side
	taps     [][]float32 // the low pass per phase, made when first needed
	cut      float64     // its corner, in cycles per input sample

	in  []float32 // input the next samples still need
	pos int       // of the next sample in in, in 1/up input samples
	out []float32
}

// zeros is how many zero crossings the low pass has on either side: more is a
// sharper corner and more work.
const zeros = 16

// NewRecording takes sound of rate samples a second.
func NewRecording(rate int) (*Recording, error) {
	if rate < minRate || rate > maxRate {
		return nil, ErrRate
	}
	g := gcd(Rate, rate)
	r := &Recording{up: Rate / g, down: rate / g}
	if rate == Rate {
		return r, nil
	}
	// Everything above 8 kHz has to go before the step down, or it comes back
	// as a wrong tone below. The corner is at 90 % to leave room for the slope.
	r.cut = 0.45 * min(1, float64(Rate)/float64(rate))
	r.half = int(math.Ceil(zeros / (2 * r.cut)))
	r.taps = make([][]float32, r.up)
	r.in = make([]float32, r.half) // silence ahead of the first sample
	r.pos = r.half * r.up
	return r, nil
}

func gcd(a, b int) int {
	for b != 0 {
		a, b = b, a%b
	}
	return a
}

// Add takes the next piece of sound, one channel, -1 to 1. What is longer than
// Max is dropped.
func (r *Recording) Add(s []float32) {
	if r.half == 0 {
		for _, v := range s[:min(len(s), maxSamples-len(r.out))] {
			r.out = append(r.out, sane(v))
		}
		return
	}
	if r.Full() {
		return
	}
	for _, v := range s {
		r.in = append(r.in, sane(v))
	}
	for !r.Full() {
		i := r.pos / r.up
		if i+r.half >= len(r.in) {
			break
		}
		t := r.phase(r.pos % r.up)
		var sum float32
		for k, v := range r.in[i-r.half+1 : i+r.half+1] {
			sum += v * t[k]
		}
		r.out = append(r.out, sum)
		r.pos += r.down
	}
	if drop := min(r.pos/r.up-r.half, len(r.in)); drop > 0 {
		r.in = r.in[:copy(r.in, r.in[drop:])]
		r.pos -= drop * r.up
	}
}

// sane keeps a broken sample from spoiling all that follow.
func sane(v float32) float32 {
	if v != v {
		return 0
	}
	return max(-1, min(1, v))
}

// phase is a windowed sinc for a sample p/up behind an input sample.
func (r *Recording) phase(p int) []float32 {
	if t := r.taps[p]; t != nil {
		return t
	}
	t := make([]float32, 2*r.half)
	f := make([]float64, len(t))
	sum := 0.0
	for k := range f {
		x := float64(k-r.half+1) - float64(p)/float64(r.up)
		y := x / float64(r.half) // -1 to 1
		w := 0.42 + 0.5*math.Cos(math.Pi*y) + 0.08*math.Cos(2*math.Pi*y)
		s := 1.0
		if x != 0 {
			s = math.Sin(2*math.Pi*r.cut*x) / (2 * math.Pi * r.cut * x)
		}
		f[k] = s * w
		sum += f[k]
	}
	for k := range f {
		t[k] = float32(f[k] / sum)
	}
	r.taps[p] = t
	return t
}

// Len is how long the recording is.
func (r *Recording) Len() time.Duration {
	return time.Duration(len(r.out)) * time.Second / Rate
}

// Full reports whether it has reached Max.
func (r *Recording) Full() bool { return len(r.out) >= maxSamples }

// Samples returns the recording as the engine wants it, 16 bit little endian,
// levelled; or why it is not worth sending. The recording is not changed.
func (r *Recording) Samples() ([]byte, error) {
	if len(r.out) < minSamples {
		return nil, ErrShort
	}
	mean := 0.0 // a cheap microphone's zero is not zero
	for _, v := range r.out {
		mean += float64(v)
	}
	mean /= float64(len(r.out))

	var rms []float64
	loud := 0
	for i := 0; i+frame <= len(r.out); i += frame {
		e := 0.0
		for _, v := range r.out[i : i+frame] {
			d := float64(v) - mean
			e += d * d
		}
		e = math.Sqrt(e / frame)
		if e >= heard {
			loud++
		}
		rms = append(rms, e)
	}
	slices.Sort(rms)
	calm, speech := rms[len(rms)/10], rms[len(rms)*9/10]
	if n := len(rms) - minHeard; speech < rms[n] { // one word in a long silence
		speech = rms[n]
	}
	if loud < minHeard || speech < calm*minSwing {
		return nil, ErrSilent
	}

	// The loudest thousandth may be a knock on the phone: it is clipped rather
	// than keep the speech quiet. Loud recordings stay as they are.
	peaks := make([]float64, len(r.out))
	for i, v := range r.out {
		peaks[i] = math.Abs(float64(v) - mean)
	}
	slices.Sort(peaks)
	peak := peaks[len(peaks)-1-len(peaks)/1000]
	raise := max(1, min(loudness/speech, peakLimit/peak, maxRaise))
	pcm := make([]byte, 0, 2*len(r.out))
	for _, v := range r.out {
		x := max(-peakLimit, min(peakLimit, (float64(v)-mean)*raise))
		pcm = binary.LittleEndian.AppendUint16(pcm, uint16(int16(math.Round(x*32767))))
	}
	return pcm, nil
}

// Level is how loud a piece of sound is to the ear, 0 to 1, for the bars that
// are shown while recording: 0 is a quiet room, 1 is close to the microphone.
func Level(s []float32) float64 {
	if len(s) == 0 {
		return 0
	}
	e := 0.0
	for _, v := range s {
		v := float64(sane(v))
		e += v * v
	}
	const floor, top = -55.0, -12.0 // dBFS
	db := 10 * math.Log10(e/float64(len(s))+1e-12)
	return max(0, min(1, (db-floor)/(top-floor)))
}
