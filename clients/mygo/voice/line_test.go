package voice

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"koto/clients/mygo/backend"
)

// ---- a speaker and an engine that understands him ----

// wordHz is the pitch of word k: the engine below tells words by it.
func wordHz(k int) float64 { return 300 + 20*float64(k) }

// speech says one word a second, 600 ms long, for secs seconds. After every
// fifth word there is a longer pause.
func speech(secs int) []float32 {
	s := make([]float32, secs*Rate)
	for k := range secs {
		n := Rate * 7 / 10
		if k%5 == 4 {
			n = Rate * 5 / 10
		}
		for i := range n {
			s[k*Rate+i] = float32(0.3 * math.Sin(2*math.Pi*wordHz(k)*float64(i)/Rate))
		}
	}
	return s
}

// understand writes down the words in pcm, "w0 w1 w2". A word that was cut in
// two is there twice, so nothing that is lost or doubled goes unnoticed.
func understand(pcm []byte) string {
	var words []string
	s := decode(pcm)
	run, zero, crossings, first, last := 0, 0, 0, 0, 0
	end := func() {
		if run > Rate/100 {
			hz := float64(crossings-1) / 2 / (float64(last-first) / Rate)
			words = append(words, fmt.Sprintf("w%d", int(math.Round((hz-300)/20))))
		}
		run, crossings = 0, 0
	}
	for i := range s {
		if math.Abs(float64(s[i])) < 0.001 {
			if zero++; zero > Rate/50 {
				end()
			}
		} else {
			zero = 0
			run++
		}
		if i > 0 && (s[i-1] < 0) != (s[i] < 0) && run > 0 {
			if crossings == 0 {
				first = i
			}
			last = i
			crossings++
		}
	}
	end()
	return strings.Join(words, " ")
}

func wordsTo(n int) string {
	w := make([]string, n)
	for i := range w {
		w[i] = fmt.Sprintf("w%d", i)
	}
	return strings.Join(w, " ")
}

// ---- cutting ----

func pieces(t *testing.T, s []float32) (all [][]byte) {
	t.Helper()
	r, _ := NewRecording(Rate)
	for len(s) > 0 {
		n := min(2048, len(s))
		r.Add(s[:n])
		s = s[n:]
		for {
			p, ok := r.Cut()
			if !ok {
				break
			}
			all = append(all, p)
		}
	}
	p, err := r.Rest()
	if err != nil && !errors.Is(err, ErrSilent) {
		t.Fatal(err)
	}
	return append(all, p)
}

func secsOf(pcm []byte) float64 { return float64(len(pcm)) / 2 / Rate }

func TestCutAtAPause(t *testing.T) {
	if got := understand(pieces(t, speech(29))[0]); got != wordsTo(29) {
		t.Fatalf("the test's engine does not understand: %s", got)
	}
	for _, secs := range []int{1, 29, 31, 55, 61, 90, 120} {
		all := pieces(t, speech(secs))
		var text []string
		sum := 0.0
		for i, p := range all {
			text = append(text, understand(p))
			sum += secsOf(p)
			if d := secsOf(p); d > 30 || i < len(all)-1 && d < 20 {
				t.Errorf("%d s: piece %d of %d has %.1f s", secs, i+1, len(all), d)
			}
		}
		if got := strings.Join(text, " "); got != wordsTo(secs) {
			t.Errorf("%d s: heard %s", secs, got)
		}
		if math.Abs(sum-float64(secs)) > 0.001 {
			t.Errorf("%d s became %.3f s", secs, sum)
		}
		if secs < 30 && len(all) != 1 {
			t.Errorf("%d s became %d pieces", secs, len(all))
		}
	}
}

// The longest pause wins, also over a fan.
func TestCutPrefersTheLongestPause(t *testing.T) {
	rnd := rand.New(rand.NewPCG(3, 4))
	for _, fan := range []float64{0, 0.01} {
		s := syllables(Rate, 0.3, 30)
		clear(s[21*Rate : 21*Rate+Rate*4/10])
		clear(s[24*Rate : 25*Rate])
		clear(s[10*Rate : 13*Rate]) // too early
		for i := range s {
			s[i] += float32(fan * (2*rnd.Float64() - 1))
		}
		if at := float64(cutAt(s)) / Rate; at < 24.2 || at > 24.8 {
			t.Errorf("fan %v: cut at %.2f s, the pause is from 24 to 25", fan, at)
		}
	}
}

// Somebody who never stops is cut where he is quietest, never before 20 s or
// after 30.
func TestCutWithoutAPause(t *testing.T) {
	s := tone(Rate, 200, 0.3, 65)
	for i := 26 * Rate; i < 26*Rate+Rate/6; i++ {
		s[i] *= 0.5
	}
	if at := float64(cutAt(s[:maxPiece])) / Rate; at < 26 || at > 26.17 {
		t.Errorf("cut at %.2f s, it is quietest at 26.0 to 26.17", at)
	}
	n := 0
	r := record(t, Rate, s)
	for {
		if _, ok := r.Cut(); !ok {
			break
		}
		n++
	}
	if n < 2 || r.from < 40*Rate || len(r.out)-r.from >= maxPiece {
		t.Errorf("%d cuts, the last at %d", n, r.from)
	}
	for _, still := range [][]float32{make([]float32, maxPiece), tone(Rate, 200, 0.3, 30)} {
		if at := cutAt(still); at < minPiece || at > maxPiece {
			t.Errorf("cut at %d", at)
		}
	}
}

// A piece in which nobody speaks is nil, and a quiet room after loud speech is
// not raised to a voice.
func TestQuietPieces(t *testing.T) {
	s := append(append(speech(30), make([]float32, 70*Rate)...), speech(20)...)
	all := pieces(t, s)
	silent, text := 0, []string{}
	for _, p := range all {
		if p == nil {
			silent++
		} else {
			text = append(text, understand(p))
		}
	}
	// 70 s without a word are cut in their middle: some at the end of one piece
	// and the start of another, and two pieces of nothing else.
	if want := wordsTo(30) + " " + wordsTo(20); silent != 2 || strings.Join(text, " ") != want {
		t.Errorf("%d silent pieces, heard %q", silent, text)
	}
	room := syllables(Rate, 0.002, 20)
	r := record(t, Rate, append(speech(30), room...))
	r.Cut()
	b, err := r.Rest()
	if err != nil {
		t.Fatal(err)
	}
	if got := rmsOf(decode(b)[len(b)/2-15*Rate:]); got > 0.004 {
		t.Errorf("the room after the speech was raised to %.4f", got)
	}
}

// ---- the network and the host ----

// world is a network and a host with koto-web's limits, on a made-up clock.
type world struct {
	up       float64       // bits a second
	delay    time.Duration // there and back
	engine   time.Duration
	offline  [2]time.Duration // from, to
	dropAt   map[int]float64  // try (from 1): the connection drops after this share of the piece
	lose     map[int]bool     // try: the text is made, the answer is lost
	busyTill time.Duration    // somebody else's recordings
	fails    func(try int, text string) error
	bytes    func(raw int) int // what is sent of a piece; nil: the samples

	start time.Time
	tries int
	sent  int // bytes
	host  struct {
		busy bool
		at   []time.Time
		rate int // refusals
	}
}

var errNet = errors.New("fetch failed")

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

func (w *world) down() bool {
	d := time.Since(w.start)
	return d >= w.offline[0] && d < w.offline[1]
}

// turn is one POST /voice.
func (w *world) turn(ctx context.Context, pcm []byte) (string, error) {
	w.tries++
	try := w.tries
	if w.down() {
		return "", errNet
	}
	size := len(pcm)
	if w.bytes != nil {
		size = w.bytes(size)
	}
	upload := time.Duration(float64(size) * 8 / w.up * float64(time.Second))
	share, drops := w.dropAt[try]
	if drops {
		upload = time.Duration(float64(upload) * share)
	}
	// koto-web's checks come with the first bytes.
	h := &w.host
	if err := sleep(ctx, w.delay/2); err != nil {
		return "", err
	}
	if h.busy {
		return "", backend.VoiceBusy
	}
	for len(h.at) > 0 && time.Since(h.at[0]) >= time.Minute {
		h.at = h.at[1:]
	}
	if len(h.at) >= 12 {
		h.rate++
		return "", backend.VoiceRate
	}
	h.busy, h.at = true, append(h.at, time.Now())
	defer func() { h.busy = false }()
	for left := upload; left > 0; left -= 100 * time.Millisecond {
		if err := sleep(ctx, min(left, 100*time.Millisecond)); err != nil {
			return "", err
		}
		w.sent += int(w.up / 80)
		if w.down() {
			return "", errNet
		}
		if upload-left > time.Minute {
			return "", backend.VoiceTimeout
		}
	}
	if drops {
		return "", errNet
	}
	if time.Since(w.start) < w.busyTill {
		return "", backend.VoiceBusy
	}
	if err := sleep(ctx, w.engine); err != nil {
		return "", err
	}
	text := understand(pcm)
	if w.fails != nil {
		if err := w.fails(try, text); err != nil {
			return "", err
		}
	}
	if err := sleep(ctx, w.delay/2); err != nil {
		return "", err
	}
	if w.lose[try] || w.down() {
		return "", errNet
	}
	return text, nil
}

type outcome struct {
	text string
	err  error
	wait time.Duration // after End
}

// spoken is speech(secs) as the client cuts it: each piece and when it is there.
// It is made once, every network gets the same.
var spoken = map[int][]timedPiece{}

type timedPiece struct {
	at  time.Duration
	pcm []byte
}

func speak(secs int) []timedPiece {
	if got := spoken[secs]; got != nil {
		return got
	}
	var all []timedPiece
	r, _ := NewRecording(Rate)
	for s := speech(secs); len(s) > 0; s = s[min(1600, len(s)):] {
		r.Add(s[:min(1600, len(s))])
		if p, ok := r.Cut(); ok {
			all = append(all, timedPiece{r.Len(), p})
		}
	}
	p, _ := r.Rest()
	spoken[secs] = append(all, timedPiece{r.Len(), p})
	return spoken[secs]
}

// talk speaks for secs seconds in real time and ends.
func (w *world) talk(t *testing.T, l *Line, secs int) (*Talk, chan outcome) {
	t.Helper()
	w.start = time.Now()
	out := make(chan outcome, 8)
	ended := time.Time{}
	k := l.Start(context.Background(), w.turn, func(text string, err error) { out <- outcome{text, err, time.Since(ended)} })
	for _, p := range speak(secs) {
		time.Sleep(p.at - time.Since(w.start))
		k.Add(p.pcm)
	}
	ended = time.Now()
	k.End()
	return k, out
}

// once is the one outcome of a recording: later nothing more comes, whatever
// the clock says.
func once(t *testing.T, out chan outcome) (o outcome) {
	t.Helper()
	select {
	case o = <-out:
	case <-time.After(time.Hour):
		t.Fatal("an endless wait")
	}
	time.Sleep(time.Hour)
	select {
	case more := <-out:
		t.Fatalf("a second outcome: %+v after %+v", more, o)
	default:
	}
	return o
}

// networks are the cases of issue #304, two minutes of talk each. seed moves
// what goes wrong around.
func networks(rnd *rand.Rand) map[string]*world {
	at := func(from, to float64) time.Duration {
		return time.Duration((from + rnd.Float64()*(to-from)) * float64(time.Second))
	}
	off := at(5, 115)
	mobile := func(kbit float64) *world {
		return &world{up: kbit * 1000, delay: 300 * time.Millisecond, engine: at(8, 16)}
	}
	drop, lost, offline := mobile(1000), mobile(1000), mobile(1000)
	drop.dropAt = map[int]float64{1 + rnd.IntN(3): rnd.Float64(), 4 + rnd.IntN(2): rnd.Float64()}
	lost.lose = map[int]bool{1 + rnd.IntN(3): true, 4 + rnd.IntN(2): true}
	offline.offline = [2]time.Duration{off, off + 20*time.Second}
	slow := mobile(20000)
	slow.engine = at(35, 60)
	busy := mobile(20000)
	busy.busyTill = at(40, 170)
	return map[string]*world{
		"wifi":       {up: 20e6, delay: 20 * time.Millisecond, engine: at(8, 16)},
		"256 kbit/s": mobile(256), "drop": drop, "lost answer": lost, "offline 20 s": offline,
		"slow host": slow, "busy host": busy,
	}
}

func TestNetworks(t *testing.T) {
	want := wordsTo(120)
	for seed := range uint64(12) {
		for name, w := range networks(rand.New(rand.NewPCG(seed, 304))) {
			t.Run(fmt.Sprintf("%s/%d", name, seed), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					l := &Line{}
					_, out := w.talk(t, l, 120)
					o := once(t, out)
					if o.err != nil || o.text != want {
						t.Errorf("%v, text %q", o.err, o.text)
					}
					if w.host.rate > 0 {
						t.Errorf("the pieces used up the 12 a minute")
					}
					if len(l.talks) != 0 || l.busy {
						t.Errorf("the line still has %d recordings, busy %v", len(l.talks), l.busy)
					}
					t.Logf("%d tries, %d kB, %.1f s after Send", w.tries, w.sent/1000, o.wait.Seconds())
				})
			})
		}
	}
}

// Samples are too much for 128 kbit/s: one clear error in the end, the sound is
// kept, and Retry on a better network sends all of it, once.
func TestTooSlowThenRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := &world{up: 100e3, delay: 300 * time.Millisecond, engine: 10 * time.Second}
		k, out := w.talk(t, &Line{}, 120)
		if o := once(t, out); !errors.Is(o.err, backend.VoiceTimeout) || o.text != "" || o.wait > 10*time.Minute {
			t.Fatalf("%+v", o)
		}
		w.up = 20e6
		k.Retry()
		k.Retry() // pressed twice
		if o := once(t, out); o.err != nil || o.text != wordsTo(120) {
			t.Fatalf("after Retry: %+v", o)
		}
	})
}

// The same network works when a piece is small, as a coded one is.
func TestCodedOnASlowNetwork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := &world{up: 64e3, delay: 300 * time.Millisecond, engine: 10 * time.Second, bytes: func(raw int) int { return raw / 10 }}
		_, out := w.talk(t, &Line{}, 120)
		if o := once(t, out); o.err != nil || o.text != wordsTo(120) {
			t.Fatalf("%+v", o)
		}
	})
}

// One piece on which the engine always fails: nothing of the rest is passed
// off as the message, and Retry does only what is missing.
func TestFailedPiece(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		broken := true
		seen := map[string]int{}
		w := &world{up: 20e6, engine: 5 * time.Second}
		w.fails = func(_ int, text string) error {
			seen[text]++
			if broken && strings.Contains(text, "w40 ") {
				return backend.VoiceFailed
			}
			return nil
		}
		k, out := w.talk(t, &Line{}, 120)
		if o := once(t, out); !errors.Is(o.err, backend.VoiceFailed) || o.text != "" {
			t.Fatalf("%+v", o)
		}
		if n := len(seen); n != 2 {
			t.Errorf("%d pieces were tried, want the first and the broken one", n)
		}
		broken = false
		k.Retry()
		if o := once(t, out); o.err != nil || o.text != wordsTo(120) {
			t.Fatalf("after Retry: %+v", o)
		}
		for text, n := range seen {
			if ok := strings.HasPrefix(text, "w0 "); ok && n != 1 {
				t.Errorf("the first piece was turned into text %d times", n)
			}
		}
	})
}

// Cancel in the middle stops the request and nothing is said, ever; the next
// recording is not held up.
func TestCancelInTheMiddle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stopped := false
		l := &Line{}
		k := l.Start(context.Background(), func(ctx context.Context, _ []byte) (string, error) {
			<-ctx.Done()
			stopped = true
			return "too late", nil
		}, func(text string, err error) { t.Errorf("canceled, and still told %q, %v", text, err) })
		k.Add([]byte{1, 2})
		k.Add([]byte{3, 4})
		k.End()
		time.Sleep(time.Second)
		k.Cancel()
		k.Add([]byte{5, 6})
		k.Retry()
		w := &world{up: 20e6, engine: time.Second}
		_, out := w.talk(t, l, 5)
		if o := once(t, out); !stopped || o.text != wordsTo(5) {
			t.Errorf("stopped %v, then %+v", stopped, o)
		}
	})
}

// Two recordings come out in the order they were spoken, also when the first
// takes long, and a failed one lets the next pass.
func TestTwoRecordings(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := &Line{}
		var got []string
		start := func(name string, turn Turner) *Talk {
			k := l.Start(context.Background(), turn, func(text string, err error) { got = append(got, fmt.Sprint(name, ":", text, err)) })
			k.Add([]byte{1, 2})
			k.End()
			return k
		}
		say := func(s string, d time.Duration) Turner {
			return func(ctx context.Context, _ []byte) (string, error) { return s, sleep(ctx, d) }
		}
		start("a", say("one", time.Minute))
		start("b", say("two", time.Second))
		time.Sleep(time.Hour)
		start("c", func(context.Context, []byte) (string, error) { return "", backend.VoiceNotInstalled })
		start("d", say(" ", time.Second)) // nothing heard
		time.Sleep(time.Hour)
		if s := strings.Join(got, "|"); s != "a:one<nil>|b:two<nil>|c:voice: not_installed|d:voice: nothing_heard" {
			t.Error(s)
		}
	})
}

// Kick ends a pause: the network is back.
func TestKick(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l, up, at := &Line{}, false, time.Time{}
		k := l.Start(context.Background(), func(context.Context, []byte) (string, error) {
			if !up {
				return "", errNet
			}
			return "x", nil
		}, func(string, error) { at = time.Now() })
		k.Add([]byte{binary.LittleEndian.AppendUint16(nil, 1)[0], 0})
		k.End()
		time.Sleep(32 * time.Second) // in the middle of a pause of 15 s
		up = true
		back := time.Now()
		l.Kick()
		time.Sleep(time.Hour)
		if at.Sub(back) != 0 {
			t.Errorf("%v after the network came back", at.Sub(back))
		}
	})
}
