// Package voice prepares what a microphone hears for the speech engine behind
// koto-web: it steps the sound down to 16 kHz as it comes in, cuts a long
// recording into pieces at its pauses, refuses one in which nobody speaks, and
// levels a quiet one. That is plain arithmetic, tested without a microphone.
// Line (line.go) has the pieces turned into text while the user still talks.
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
	Max = 2 * time.Minute
	// MinPiece and MaxPiece bound the pieces a long recording is cut into. The
	// engine takes MaxPiece at most, and the same time for less, so a piece is as
	// long as it can be (docs/voice.md, "Measured"). Only the last piece may be
	// shorter than MinPiece.
	MinPiece, MaxPiece = 25 * time.Second, 30 * time.Second

	maxSamples = int(Max/time.Second) * Rate
	minPiece   = int(MinPiece/time.Second) * Rate
	maxPiece   = int(MaxPiece/time.Second) * Rate
	minSamples = Rate * 3 / 10
	frame      = Rate / 50 // 20 ms

	// The sample rates a browser may really have.
	minRate, maxRate = 8000, 192000

	heard    = 0.0008 // RMS of a frame that is not silence, -62 dBFS
	minHeard = 5      // frames: less is a click, not a word
	minSwing = 1.4    // loud frames to calm ones, 3 dB: less is a steady hum
	// steady is the same without the silence before and after, 6 dB, for at least
	// a second. The noise of a room swings by 2 to 5 dB. A phone that turns it off
	// at the end makes it look like a voice, and the engine then hears a word. In
	// 50 clips of speech the least was 18 dB, and 10 dB in any 3 seconds of them.
	steady     = 2
	steadyFrom = 50  // frames
	loudness   = 0.1 // RMS that speech is raised to, -20 dBFS
	maxRaise   = 100 // 40 dB
	peakLimit  = 0.97
	// moreRaise is how much more than the loudest piece a quiet one is raised,
	// 12 dB: a room in which nobody talks any more must not become a voice.
	moreRaise = 4

	pause = 10 // frames, 200 ms: a shorter one may be inside a word
	spot  = 8  // frames: what the quietest spot is measured over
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

	from   int     // the first sample that is in no piece yet
	loudIn float64 // speech in the loudest piece so far, RMS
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

// Cut returns the next piece as the engine wants it, once there is more sound
// than fits into one: ok false means not yet. A piece in which nobody speaks is
// nil. The pieces and Rest are the whole recording, each sample once.
func (r *Recording) Cut() (pcm []byte, ok bool) {
	s := r.out[r.from:]
	if len(s) < maxPiece {
		return nil, false
	}
	n := cutAt(s[:maxPiece])
	r.from += n
	pcm, _ = r.level(s[:n])
	return pcm, true
}

// Rest returns what is left when the recording is over: all of it when it was
// never cut. ErrShort is said of the whole recording only. Call it once, when
// Cut has no more.
func (r *Recording) Rest() ([]byte, error) {
	s := r.out[r.from:]
	if len(r.out) < minSamples {
		return nil, ErrShort
	}
	r.from = len(r.out)
	return r.level(s)
}

// levels are the RMS of s per frame without its mean, which is returned too: a
// cheap microphone's zero is not zero.
func levels(s []float32) (rms []float64, mean float64) {
	for _, v := range s {
		mean += float64(v)
	}
	mean /= float64(max(len(s), 1))
	for i := 0; i+frame <= len(s); i += frame {
		e := 0.0
		for _, v := range s[i : i+frame] {
			d := float64(v) - mean
			e += d * d
		}
		rms = append(rms, math.Sqrt(e/frame))
	}
	return rms, mean
}

// cutAt is where a full piece ends: in the middle of the longest pause after
// MinPiece, or, when somebody talks on and on, at the quietest spot.
func cutAt(s []float32) int {
	rms, _ := levels(s)
	sorted := slices.Sorted(slices.Values(rms))
	calm, speech := sorted[len(sorted)/10], sorted[len(sorted)*9/10]
	// Half way between them, to the ear, but clearly less than the speech: a voice
	// that keeps its level has no pause.
	speech = max(speech, heard)
	quiet := min(math.Sqrt(max(calm, heard)*speech), speech/3)
	first := minPiece / frame

	best, at := 0, 0
	for i := first; i < len(rms); {
		n := 0
		for i+n < len(rms) && rms[i+n] <= quiet {
			n++
		}
		if n > best {
			best, at = n, i
		}
		i += n + 1
	}
	if best >= pause {
		return (at + best/2) * frame
	}
	least := math.Inf(1)
	for i := first; i+spot <= len(rms); i++ {
		e := 0.0
		for _, v := range rms[i : i+spot] {
			e += v
		}
		if e < least {
			least, at = e, i
		}
	}
	return (at + spot/2) * frame
}

// level makes 16 bit little endian of a piece and raises quiet speech, or says
// that there is none.
func (r *Recording) level(s []float32) ([]byte, error) {
	rms, mean := levels(s)
	if len(rms) < minHeard {
		return nil, ErrSilent
	}
	loud, first, last := 0, 0, 0
	for i, e := range rms {
		if e >= heard {
			if loud++; loud == 1 {
				first = i
			}
			last = i + 1
		}
	}
	inside := slices.Sorted(slices.Values(rms[first:last]))
	slices.Sort(rms)
	calm, speech := rms[len(rms)/10], rms[len(rms)*9/10]
	if n := len(rms) - minHeard; speech < rms[n] { // one word in a long silence
		speech = rms[n]
	}
	if loud < minHeard || speech < calm*minSwing {
		return nil, ErrSilent
	}
	if n := len(inside); n >= steadyFrom && inside[n*9/10] < inside[n/10]*steady {
		return nil, ErrSilent
	}

	// The loudest thousandth may be a knock on the phone: it is clipped rather
	// than keep the speech quiet. Loud recordings stay as they are.
	var peaks [1024]int // how many samples are that loud: sorting them all is slow
	for _, v := range s {
		peaks[min(len(peaks)-1, int(math.Abs(float64(v)-mean)*float64(len(peaks))))]++
	}
	top, over := len(peaks)-1, len(s)/1000
	for ; top > 0 && over >= peaks[top]; top-- {
		over -= peaks[top]
	}
	peak := float64(top+1) / float64(len(peaks))
	r.loudIn = max(r.loudIn, speech)
	raise := max(1, min(loudness/speech, peakLimit/peak, maxRaise, moreRaise*max(1, loudness/r.loudIn)))
	pcm := make([]byte, 0, 2*len(s))
	for _, v := range s {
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
