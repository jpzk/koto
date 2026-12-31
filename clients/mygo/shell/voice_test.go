package shell

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/backend/mock"
)

// fakeMic is the platform's microphone: the test speaks.
type fakeMic struct {
	on    func(MicEvent) // of the last Open
	opens int
	open  int // not closed
}

func (m *fakeMic) Open(on func(MicEvent)) func() {
	m.on = on
	m.opens++
	m.open++
	return func() { m.open-- }
}

// voiceRig is the shell with a microphone and an engine.
type voiceRig struct {
	*harness
	mic    *fakeMic
	mobile bool
	sent   chan sent
	heard  chan []byte                           // what the engine got
	engine func(context.Context) (string, error) // its answer
	x, y   float32                               // the middle of the send button
}

const spoken = "run the tests"

func voiceRigWith(t *testing.T, mobile bool, opt mock.Options) *voiceRig {
	t.Helper()
	r := &voiceRig{mic: &fakeMic{}, mobile: mobile, sent: make(chan sent, 8), heard: make(chan []byte, 8)}
	r.engine = func(context.Context) (string, error) { return spoken, nil }
	opt.OnSend = func(_, _, text string, img *backend.Image) { r.sent <- sent{text, img} }
	opt.Voice = func(ctx context.Context, pcm []byte) (string, error) {
		r.heard <- pcm
		return r.engine(ctx)
	}
	r.harness = newHarnessWith(t, opt)
	r.app.SetMicrophone(r.mic)
	ch := enterLayout(t, r.harness, mobile)
	r.drainUntil("idle, with an engine", func() bool { return ch.turn == backend.TurnIdle && r.app.voice.on })
	r.app.MeasureLayout()
	r.tt.Frame()
	b := r.app.rects["composer/send"]
	r.x, r.y = b[0]+b[2]/2, b[1]+b[3]/2
	return r
}

func bothVoice(t *testing.T, f func(t *testing.T, r *voiceRig)) {
	for name, mobile := range map[string]bool{"desktop": false, "phone": true} {
		t.Run(name, func(t *testing.T) { f(t, voiceRigWith(t, mobile, mock.Options{})) })
	}
}

func (r *voiceRig) down() {
	if r.mobile {
		r.tt.FingerDown(r.x, r.y)
	} else {
		r.tt.Press(r.x, r.y)
	}
	r.tt.Frame()
}

func (r *voiceRig) move(dx, dy float32) {
	if r.mobile {
		r.tt.FingerMove(r.x+dx, r.y+dy)
	} else {
		r.tt.Move(r.x+dx, r.y+dy)
	}
	r.tt.Frame()
}

func (r *voiceRig) up(dx, dy float32) {
	if r.mobile {
		r.tt.FingerUp(r.x+dx, r.y+dy)
	} else {
		r.tt.Release(r.x+dx, r.y+dy)
	}
	r.tt.Frame()
}

// flush applies what was posted so far.
func (r *voiceRig) flush() {
	for {
		select {
		case fn := <-r.q:
			fn()
		default:
			r.tt.Frame()
			return
		}
	}
}

// hold presses the send button until it records.
func (r *voiceRig) hold() {
	r.t.Helper()
	n := r.mic.opens
	r.down()
	r.tt.Advance(holdTime + 50*time.Millisecond)
	r.tt.Frame()
	if r.mic.opens != n+1 || r.app.voice.rec == nil {
		r.t.Fatalf("holding the button opened the microphone %d times, want once", r.mic.opens-n)
	}
}

// speak has the microphone hear d of a voice that comes and goes, or of a
// quiet room.
func (r *voiceRig) speak(d time.Duration, loud float64) {
	if s := r.app.voice.rec; s != nil && s.sound == nil {
		r.mic.on(MicEvent{Kind: MicOpen, Rate: 16000})
	}
	const step = 800
	for i := range int(d.Seconds() * 16000 / step) {
		v := loud
		if i%8 > 4 {
			v /= 50
		}
		s := make([]float32, step)
		for k := range s {
			s[k] = float32(v * math.Sin(float64(k)*2*math.Pi*200/16000))
		}
		r.mic.on(MicEvent{Kind: MicSound, Sound: s})
		if i%8 == 7 {
			r.flush()
		}
	}
	r.flush()
}

// sentOnce waits for text and fails if more goes out.
func (r *voiceRig) sentOnce(text string) {
	r.t.Helper()
	var got *sent
	r.drainUntil("sent and in the chat", func() bool {
		select {
		case s := <-r.sent:
			if got != nil {
				r.t.Fatalf("sent twice: %q, %q", got.text, s.text)
			}
			got = &s
		default:
		}
		return got != nil && len(r.app.voice.notes) == 0
	})
	if got.text != text || got.img != nil {
		r.t.Errorf("sent %q, image %v; want %q alone", got.text, got.img != nil, text)
	}
	r.flush()
	nothingSent(r.t, r.sent)
}

func (r *voiceRig) closed() {
	r.t.Helper()
	if r.mic.open != 0 || r.app.voice.rec != nil {
		r.t.Errorf("the microphone is still open")
	}
}

// Holding records under live bars, letting go turns it into text and sends that
// once. What is typed stays, the button stays under the finger, and the
// keyboard stays as it was.
func TestVoiceHoldSendsOnce(t *testing.T) {
	bothVoice(t, func(t *testing.T, r *voiceRig) {
		answer := make(chan struct{})
		r.engine = func(context.Context) (string, error) { <-answer; return " " + spoken + "\n", nil }
		if r.mobile {
			r.typing("half a thought")
		} else {
			r.click("Message")
			r.tt.Type("half a thought")
			r.tt.Frame()
		}
		b := r.app.rects["composer/send"]
		r.x, r.y = b[0]+b[2]/2, b[1]+b[3]/2

		r.hold()
		r.speak(2*time.Second, 0.3)
		r.want("0:02 / 2:00")
		r.want("Slide left to cancel, up to lock")
		if got := r.app.rects["composer/send"]; got != b {
			t.Errorf("the button moved under the finger: %v, was %v", got, b)
		}
		if on, _ := r.tt.TextInputActive(); !on || !r.tt.Focused("Message") {
			t.Errorf("the hold closed the keyboard")
		}
		r.up(0, 0)
		r.closed()
		r.want("Turning into text")
		nothingSent(t, r.sent)
		close(answer)
		r.sentOnce(spoken)

		if r.app.draft != "half a thought" {
			t.Errorf("draft %q", r.app.draft)
		}
		if on, _ := r.tt.TextInputActive(); !on {
			t.Errorf("sending closed the keyboard")
		}
		if n := len(<-r.heard); n < 60000 || n > 64000 {
			t.Errorf("the engine got %d bytes for 2 s", n)
		}
		spokenItems := 0
		for _, it := range r.app.current().items {
			if it.voice != nil && it.Text == spoken {
				spokenItems++
			}
		}
		if spokenItems != 1 {
			t.Errorf("%d messages with the bars of the recording, want 1", spokenItems)
		}
	})
}

// Whatever takes the press away, and sliding left, sends nothing.
func TestVoiceCancel(t *testing.T) {
	ways := map[string]func(r *voiceRig){
		"slide left":                    func(r *voiceRig) { r.move(-40, 0); r.move(-slideCancel-5, -5); r.closed(); r.up(-slideCancel-5, -5) },
		"slide left and let go at once": func(r *voiceRig) { r.up(-slideCancel-5, 0) },
		"pointercancel": func(r *voiceRig) {
			if r.mobile {
				r.tt.FingerCancel()
			} else {
				r.tt.CancelPress()
			}
		},
		"window lost":     func(r *voiceRig) { r.tt.SetFocused(false); r.tt.Frame(); r.up(0, 0) },
		"second finger":   func(r *voiceRig) { r.tt.TouchDown(2, 60, 300); r.tt.Frame(); r.closed(); r.up(0, 0) },
		"another session": func(r *voiceRig) { r.app.NextSession(); r.tt.Frame(); r.closed(); r.up(0, 0) },
		"the inbox":       func(r *voiceRig) { r.app.OpenInbox(); r.tt.Frame(); r.tt.Frame(); r.closed(); r.up(0, 0) },
		"escape":          func(r *voiceRig) { r.tt.Key(0, ui.KeyEscape); r.tt.Frame(); r.closed(); r.up(0, 0) },
	}
	for way, do := range ways {
		t.Run(way, func(t *testing.T) {
			bothVoice(t, func(t *testing.T, r *voiceRig) {
				r.app.draft = "typed"
				r.tt.Frame()
				r.hold()
				r.speak(time.Second, 0.3)
				do(r)
				r.tt.Frame()
				r.closed()
				r.flush()
				nothingSent(t, r.sent)
				if r.mic.opens != 1 {
					t.Errorf("one hold opened the microphone %d times", r.mic.opens)
				}
				if len(r.heard) != 0 || len(r.app.voice.notes) != 0 || r.app.draft != "typed" {
					t.Errorf("the engine was asked %d times, %d bubbles, draft %q", len(r.heard), len(r.app.voice.notes), r.app.draft)
				}
			})
		})
	}
}

// Sliding up goes on without the finger, until Send or Cancel.
func TestVoiceLock(t *testing.T) {
	bothVoice(t, func(t *testing.T, r *voiceRig) {
		lock := func() {
			r.hold()
			r.speak(time.Second, 0.3)
			r.move(-10, -slideLock-5)
			r.up(0, 0) // back on the button: no click
			r.speak(time.Second, 0.3)
			if r.app.voice.rec == nil || r.mic.open != 1 {
				t.Fatal("letting go ended a locked recording")
			}
			nothingSent(t, r.sent)
		}
		lock()
		r.click("Cancel recording")
		r.tt.Frame()
		r.closed()
		nothingSent(t, r.sent)
		lock()
		r.click("Send recording")
		r.closed()
		r.sentOnce(spoken)
		// The round button sends it too.
		r.drainUntil("idle", func() bool { return !r.app.running() })
		lock()
		r.down()
		r.up(0, 0)
		r.closed()
		r.sentOnce(spoken)
	})
}

// The keyboard and a screen reader cannot hold: with nothing typed, their
// click on the button records without a finger.
func TestVoiceWithoutHolding(t *testing.T) {
	r := voiceRigWith(t, false, mock.Options{})
	r.click("Message")
	for i := 0; !r.tt.Focused("Voice message"); i++ {
		if i > 60 {
			t.Fatal("Tab does not reach the button")
		}
		r.tt.Key(0, ui.KeyTab)
		r.tt.Frame()
	}
	r.tt.Key(0, ui.KeyEnter)
	r.tt.Frame()
	r.speak(time.Second, 0.3)
	r.tt.Key(0, ui.KeyEnter)
	r.tt.Frame()
	r.sentOnce(spoken)
}

// The send button is the one place for voice: the attach menu has none.
func TestVoiceNotInAttachMenu(t *testing.T) {
	bothVoice(t, func(t *testing.T, r *voiceRig) {
		r.app.SetLocator(func(func(Position, error)) {})
		r.app.draft = "typed" // else the send button itself is "Voice message"
		r.tt.Frame()
		r.click("Attach")
		r.tt.Frame()
		if _, ok := r.tt.Find("Location"); !ok {
			t.Fatal("no attach menu")
		}
		r.wantNoLabel("Voice message")
	})
}

// numbers has the engine answer each piece with its number: "p1", "p2".
func (r *voiceRig) numbers() {
	n := 0
	r.engine = func(context.Context) (string, error) { n++; return fmt.Sprint("p", n), nil }
}

// pieces is how much sound the engine got, piece by piece.
func (r *voiceRig) pieces() (secs []float64) {
	for {
		select {
		case b := <-r.heard:
			secs = append(secs, float64(len(b))/32000)
		default:
			return secs
		}
	}
}

// At 2 minutes it stops, whatever the finger does, and is not sent. Send sends
// all of it as one message, and Cancel none.
func TestVoiceLimitDoesNotSend(t *testing.T) {
	for _, way := range []string{"Send", "Cancel"} {
		t.Run(way, func(t *testing.T) {
			bothVoice(t, func(t *testing.T, r *voiceRig) {
				r.numbers()
				r.hold()
				r.speak(112*time.Second, 0.3)
				r.want("1:52 / 2:00")
				r.want("8 s left, then it stops")
				r.speak(9*time.Second, 0.3)
				if r.mic.open != 0 {
					t.Error("the microphone is still open")
				}
				r.up(0, 0)
				for range 10 {
					r.tt.Advance(time.Minute)
					r.tt.Frame()
				}
				r.flush()
				r.want("2:00 / 2:00")
				r.want("That is the limit. It is not sent yet.")
				nothingSent(t, r.sent)
				if way == "Cancel" {
					r.click("Cancel recording")
					r.tt.Frame()
					r.closed()
					time.Sleep(50 * time.Millisecond)
					r.flush()
					nothingSent(t, r.sent)
					if len(r.app.voice.notes) != 0 {
						t.Error("a bubble is left")
					}
					return
				}
				r.click("Send recording")
				r.closed()
				if n := len(r.app.voice.notes); n != 1 {
					t.Errorf("%d bubbles, want one", n)
				}
				var got sent
				r.drainUntil("sent", func() bool {
					select {
					case got = <-r.sent:
						return true
					default:
						return false
					}
				})
				secs, sum, want := r.pieces(), 0.0, []string{}
				for i, d := range secs {
					sum += d
					want = append(want, fmt.Sprint("p", i+1))
					if d > 30 || d < 20 && i < len(secs)-1 {
						t.Errorf("pieces of %.1f s", secs)
					}
				}
				if math.Abs(sum-120) > 0.001 || len(secs) < 4 || got.text != strings.Join(want, " ") {
					t.Errorf("sent %q for pieces of %.1f s, %.1f in all", got.text, secs, sum)
				}
				r.flush()
				nothingSent(t, r.sent)
			})
		})
	}
}

// The first piece is turned into text while the user still talks, and nothing
// of that shows. Cancel stops it.
func TestVoicePiecesWhileTalking(t *testing.T) {
	bothVoice(t, func(t *testing.T, r *voiceRig) {
		r.numbers()
		r.hold()
		r.speak(29*time.Second, 0.3)
		if len(r.heard) != 0 {
			t.Error("the first 29 s are cut already")
		}
		r.speak(2*time.Second, 0.3)
		r.drainUntil("the first piece", func() bool { return len(r.heard) == 1 })
		nothingSent(t, r.sent)
		r.want("0:31 / 2:00")
		r.wantNot("p1")
		r.wantNot("Turning into text")
		r.up(0, 0)
		r.sentOnce("p1 p2")
		r.drainUntil("idle", func() bool { return !r.app.running() })
		r.pieces()

		stopped := make(chan struct{})
		r.engine = func(ctx context.Context) (string, error) { <-ctx.Done(); close(stopped); return "late", nil }
		r.hold()
		r.speak(31*time.Second, 0.3)
		r.drainUntil("the first piece", func() bool { return len(r.heard) == 1 })
		r.up(-slideCancel-5, 0)
		r.closed()
		<-stopped
		time.Sleep(20 * time.Millisecond)
		r.flush()
		nothingSent(t, r.sent)
	})
}

// A piece that has no text makes the whole message fail, once and in one
// bubble. Retry does only what is missing.
func TestVoicePieceFails(t *testing.T) {
	bothVoice(t, func(t *testing.T, r *voiceRig) {
		r.app.voice.line.Pauses = []time.Duration{time.Millisecond}
		n, broken := 0, true
		r.engine = func(context.Context) (string, error) {
			if n == 1 && broken {
				return "", backend.VoiceFailed
			}
			n++
			return fmt.Sprint("p", n), nil
		}
		r.hold()
		r.speak(31*time.Second, 0.3)
		r.up(0, 0)
		r.want("Turning into text")
		r.drainUntil("the error", func() bool { return r.tt.HasText("That did not work.") })
		if len(r.app.voice.notes) != 1 {
			t.Errorf("%d bubbles", len(r.app.voice.notes))
		}
		r.wantNot("p1")
		nothingSent(t, r.sent)
		r.pieces()
		broken = false
		r.click("Retry voice message")
		r.sentOnce("p1 p2")
		if got := r.pieces(); len(got) != 1 {
			t.Errorf("Retry sent pieces of %.1f s, want only the one without a text", got)
		}
	})
}

// A tap sends what is typed, and says how to talk when nothing is.
func TestVoiceTap(t *testing.T) {
	bothVoice(t, func(t *testing.T, r *voiceRig) {
		r.down()
		r.up(0, 0)
		r.want("Hold to talk")
		r.tt.Advance(hintTime + time.Second)
		r.tt.Frame()
		r.wantNot("Hold to talk")
		nothingSent(t, r.sent)
		r.app.draft = "typed"
		r.tt.Frame()
		r.down()
		r.up(0, 0)
		if r.app.draft != "" {
			t.Errorf("draft %q after Send", r.app.draft)
		}
		r.sentOnce("typed")
		if r.mic.opens != 0 {
			t.Errorf("a tap opened the microphone")
		}
	})
}

// Without an engine, or without a microphone, the button is as it was.
func TestVoiceNotInstalled(t *testing.T) {
	for _, missing := range []string{"engine", "microphone"} {
		t.Run(missing, func(t *testing.T) {
			bothVoice(t, func(t *testing.T, r *voiceRig) {
				if missing == "engine" {
					r.app.voice.on = false
				} else {
					r.app.SetMicrophone(nil)
				}
				r.tt.Frame()
				r.wantNoLabel("Voice message")
				r.wantNoLabel("Hold to talk")
				r.down()
				r.tt.Advance(time.Second)
				r.up(0, 0)
				r.wantNot("Hold to talk")
				r.app.draft = "typed"
				r.tt.Frame()
				r.down()
				r.tt.Advance(time.Second)
				r.tt.Frame()
				r.up(0, 0)
				r.sentOnce("typed")
				if r.mic.opens != 0 {
					t.Errorf("the microphone was opened")
				}
			})
		})
	}
}

// Silence is not sent to the engine; an answer without a text sends nothing and
// says why, with Retry where that may help; Cancel is good until it is sent.
func TestVoiceNoText(t *testing.T) {
	bothVoice(t, func(t *testing.T, r *voiceRig) {
		r.hold()
		r.speak(2*time.Second, 0)
		r.up(0, 0)
		r.want("Nothing heard. Is the microphone muted?")
		r.wantNoLabel("Retry voice message")
		if len(r.heard) != 0 {
			t.Error("silence went to the engine")
		}
		r.click("Dismiss voice message")

		r.hold()
		r.speak(100*time.Millisecond, 0.3)
		r.up(0, 0)
		r.tt.Frame()
		r.want("Too short. Hold the button while you talk.")

		// Busy is tried again by itself, for a while.
		r.app.voice.line.Pauses, r.app.voice.line.Patience = []time.Duration{20 * time.Millisecond}, 30*time.Millisecond
		r.engine = func(context.Context) (string, error) { return "", backend.VoiceBusy }
		r.hold()
		r.speak(time.Second, 0.3)
		r.up(0, 0)
		r.drainUntil("busy", func() bool { return r.tt.HasText("Another recording is being turned into text.") })
		nothingSent(t, r.sent)
		r.engine = func(context.Context) (string, error) { return spoken, nil }
		r.click("Retry voice message")
		r.sentOnce(spoken)

		canceled := make(chan struct{})
		r.engine = func(ctx context.Context) (string, error) { <-ctx.Done(); close(canceled); return spoken, nil }
		r.hold()
		r.speak(time.Second, 0.3)
		r.up(0, 0)
		r.click("Cancel voice message")
		<-canceled
		r.flush()
		r.wantNot("Turning into text")
		nothingSent(t, r.sent)
	})
}

// The first question for permission ends the hold. Its answer records nothing.
func TestVoicePermission(t *testing.T) {
	bothVoice(t, func(t *testing.T, r *voiceRig) {
		r.hold()
		r.mic.on(MicEvent{Kind: MicAsking})
		r.flush()
		r.want("Allow the microphone, then hold to talk")
		r.up(0, 0)
		r.mic.on(MicEvent{Kind: MicOpen, Rate: 48000})
		r.flush()
		r.closed()
		r.want("Hold to talk")

		r.hold()
		r.mic.on(MicEvent{Kind: MicFailed, Err: MicDenied})
		r.flush()
		r.tt.Advance(time.Second) // the finger is still down
		r.tt.Frame()
		r.closed()
		r.up(0, 0)
		r.want(MicDenied.Error())
		if r.mic.opens != 2 {
			t.Errorf("two holds opened the microphone %d times", r.mic.opens)
		}
		nothingSent(t, r.sent)
	})
}

// steerSpy counts what steers.
type steerSpy struct {
	backend.Backend
	backend.VoiceBackend
	steered chan string
}

func (s steerSpy) Steer(_ context.Context, _, _, text string) error { s.steered <- text; return nil }

// While a turn runs it steers, as typed text does. Two spoken one after the
// other go in that order, also when the first takes long.
func TestVoiceWhileRunning(t *testing.T) {
	bothVoice(t, func(t *testing.T, r *voiceRig) {
		first := make(chan struct{})
		n := 0
		r.engine = func(context.Context) (string, error) {
			if n++; n == 1 {
				<-first
				return "one", nil
			}
			return "two", nil
		}
		spy := steerSpy{r.app.be, r.app.be.(backend.VoiceBackend), make(chan string, 4)}
		r.app.be = spy
		r.app.current().turn = backend.TurnRunning
		for range 2 {
			r.hold()
			r.speak(time.Second, 0.3)
			r.up(0, 0)
		}
		close(first)
		var got []string
		r.drainUntil("both", func() bool {
			select {
			case s := <-spy.steered:
				got = append(got, s)
			default:
			}
			return len(got) == 2
		})
		if strings.Join(got, " ") != "one two" {
			t.Errorf("steered %q", got)
		}
		nothingSent(t, r.sent)
	})
}

type fakeCoder struct{}

func (fakeCoder) Code(context.Context, []byte) (backend.VoiceSound, error) {
	return backend.VoiceSound{Type: backend.VoiceOpus, Data: []byte("coded")}, nil
}

// The sound goes as Opus only to a host that says it takes that. An older one
// gets samples, whatever the browser can do.
func TestVoiceCoding(t *testing.T) {
	for _, opus := range []bool{false, true} {
		r := voiceRigWith(t, false, mock.Options{})
		r.app.SetVoiceCoder(fakeCoder{})
		if r.app.voice.opus {
			t.Fatal("the mock says nothing of Opus")
		}
		r.app.voice.opus = opus
		r.hold()
		r.speak(time.Second, 0.3)
		r.up(0, 0)
		var got []byte
		r.drainUntil("a recording", func() bool {
			select {
			case got = <-r.heard:
				return true
			default:
				return false
			}
		})
		if (string(got) == "coded") != opus {
			t.Errorf("host with Opus %v: %d bytes went out", opus, len(got))
		}
	}
}
