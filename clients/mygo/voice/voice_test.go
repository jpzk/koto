package voice

import (
	"encoding/binary"
	"errors"
	"math"
	"math/rand/v2"
	"testing"
	"time"
)

func tone(rate int, hz, amp, secs float64) []float32 {
	s := make([]float32, int(float64(rate)*secs))
	for i := range s {
		s[i] = float32(amp * math.Sin(2*math.Pi*hz*float64(i)/float64(rate)))
	}
	return s
}

// syllables is a voice as far as levels go: a tone that swells four times a second.
func syllables(rate int, amp, secs float64) []float32 {
	s := tone(rate, 220, amp, secs)
	for i := range s {
		s[i] *= float32(math.Pow(math.Sin(4*math.Pi*float64(i)/float64(rate)), 2))
	}
	return s
}

func record(t *testing.T, rate int, s []float32) *Recording {
	t.Helper()
	r, err := NewRecording(rate)
	if err != nil {
		t.Fatal(err)
	}
	for len(s) > 0 { // an AudioWorklet hands out 128 samples at a time
		n := min(128, len(s))
		r.Add(s[:n])
		s = s[n:]
	}
	return r
}

func rmsOf(s []float32) float64 {
	e := 0.0
	for _, v := range s {
		e += float64(v) * float64(v)
	}
	return math.Sqrt(e / float64(len(s)))
}

func decode(b []byte) []float32 {
	s := make([]float32, len(b)/2)
	for i := range s {
		s[i] = float32(int16(binary.LittleEndian.Uint16(b[2*i:]))) / 32767
	}
	return s
}

// At every rate a browser has, speech keeps pitch and loudness, and what 16 kHz
// cannot hold is gone rather than folded back into it.
func TestStepDown(t *testing.T) {
	for _, rate := range []int{8000, 16000, 22050, 44100, 48000, 96000} {
		for _, hz := range []float64{100, 1000, 3000} {
			r := record(t, rate, tone(rate, hz, 0.5, 1))
			if d := r.Len(); d < 985*time.Millisecond || d > 1001*time.Millisecond {
				t.Errorf("%d Hz: one second became %v", rate, d)
			}
			mid := r.out[1600:14400]
			// what is left after taking the same tone at Rate away
			var a, b float64
			for i, v := range mid {
				x := 2 * math.Pi * hz * float64(i) / Rate
				a += float64(v) * math.Sin(x) * 2 / float64(len(mid))
				b += float64(v) * math.Cos(x) * 2 / float64(len(mid))
			}
			rest := make([]float32, len(mid))
			for i, v := range mid {
				x := 2 * math.Pi * hz * float64(i) / Rate
				rest[i] = v - float32(a*math.Sin(x)+b*math.Cos(x))
			}
			if amp := math.Hypot(a, b); math.Abs(amp-0.5) > 0.01 || rmsOf(rest) > 0.002 {
				t.Errorf("%d Hz, tone of %v: amplitude %.3f, other sound %.4f", rate, hz, amp, rmsOf(rest))
			}
		}
		for _, hz := range []float64{9000, 12000, 15000, 20000} {
			if hz >= float64(rate)/2 {
				continue
			}
			if got := rmsOf(record(t, rate, tone(rate, hz, 0.5, 1)).out[1600:14400]); got > 0.0005 {
				t.Errorf("%d Hz: a tone of %v is still there: %.5f", rate, hz, got)
			}
		}
	}
	for _, rate := range []int{-1, 0, 7999, 192001} {
		if _, err := NewRecording(rate); !errors.Is(err, ErrRate) {
			t.Errorf("rate %d: %v", rate, err)
		}
	}
}

func TestTwoMinutes(t *testing.T) {
	for _, rate := range []int{16000, 44100, 48000} {
		r := record(t, rate, syllables(rate, 0.3, 121))
		if !r.Full() || r.Len() != Max {
			t.Errorf("%d Hz: full %v, %v", rate, r.Full(), r.Len())
		}
	}
}

func TestLevelling(t *testing.T) {
	loudest := func(b []byte) (peak float64) {
		for _, v := range decode(b) {
			peak = max(peak, math.Abs(float64(v)))
		}
		return peak
	}
	for _, amp := range []float64{0.01, 0.03, 0.1} {
		b, err := record(t, 48000, syllables(48000, amp, 2)).Rest()
		if err != nil {
			t.Fatalf("speech of %v: %v", amp, err)
		}
		if p := loudest(b); p < 0.12 || p > 0.2 {
			t.Errorf("speech of %v has a peak of %.3f", amp, p)
		}
	}
	b, err := record(t, 48000, syllables(48000, 0.9, 2)).Rest()
	if p := loudest(b); err != nil || p < 0.88 || p > 0.92 {
		t.Errorf("loud speech was changed: %.3f, %v", p, err)
	}
	// one knock and a microphone whose zero is off do not keep the speech quiet
	s := syllables(48000, 0.02, 2)
	for i := range s {
		s[i] += 0.1
	}
	for i := range 48 {
		s[30000+i] = 1
	}
	b, err = record(t, 48000, s).Rest()
	if err != nil {
		t.Fatal(err)
	}
	if got := rmsOf(decode(b)[16000:]); got < 0.04 {
		t.Errorf("speech after a knock: %.4f", got)
	}
}

func TestSilenceRefused(t *testing.T) {
	const rate = 48000
	noise := func(amp float64) []float32 {
		rnd := rand.New(rand.NewPCG(1, 2))
		s := make([]float32, 2*rate)
		for i := range s {
			s[i] = float32(amp * (2*rnd.Float64() - 1))
		}
		return s
	}
	click := make([]float32, 2*rate)
	for i := range 960 {
		click[rate+i] = 0.5
	}
	offset := make([]float32, 2*rate)
	for i := range offset {
		offset[i] = 0.2
	}
	// a room after the last word, and then the phone turns the noise off
	gated := noise(0.02)
	clear(gated[len(gated)*85/100:])
	for name, s := range map[string][]float32{
		"noise that stops": gated,
		"nothing":          make([]float32, 2*rate), "quiet noise": noise(0.0005), "a fan": noise(0.05),
		"hum": tone(rate, 100, 0.1, 2), "one click": click, "only an offset": offset[rate/10:],
	} {
		if b, err := record(t, rate, s).Rest(); !errors.Is(err, ErrSilent) || b != nil {
			t.Errorf("%s: %d bytes, %v", name, len(b), err)
		}
	}
	if _, err := record(t, rate, syllables(rate, 0.3, 0.2)).Rest(); !errors.Is(err, ErrShort) {
		t.Errorf("a tap: %v", err)
	}
	// one short word in a long silence, and a voice over a fan, are speech
	word := make([]float32, 20*rate)
	copy(word[9*rate:], syllables(rate, 0.05, 0.25))
	if _, err := record(t, rate, word).Rest(); err != nil {
		t.Errorf("one word: %v", err)
	}
	over := noise(0.02)
	for i, v := range syllables(rate, 0.2, 2) {
		over[i] += v
	}
	if _, err := record(t, rate, over).Rest(); err != nil {
		t.Errorf("speech over a fan: %v", err)
	}
}

func TestLevelBars(t *testing.T) {
	last := -1.0
	for _, amp := range []float64{0, 0.005, 0.02, 0.1, 0.5} {
		l := Level(tone(48000, 300, amp, 0.05))
		if l < 0 || l > 1 || l < last || (amp > 0 && l == last) {
			t.Errorf("amplitude %v: level %v after %v", amp, l, last)
		}
		last = l
	}
	if nan := float32(math.NaN()); Level([]float32{nan}) != 0 || Level(nil) != 0 {
		t.Error("a level without sound")
	}
}

func BenchmarkThirtySeconds(b *testing.B) {
	s := syllables(48000, 0.3, 30)
	for b.Loop() {
		r, _ := NewRecording(48000)
		r.Add(s)
		_, _ = r.Rest()
	}
}
