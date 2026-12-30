package telemetry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

type mem map[string]string

func (m mem) Get(k string) (string, bool) { v, ok := m[k]; return v, ok }
func (m mem) Set(k, v string)             { m[k] = v }

// server is a koto-web of the test: what it got and what it says.
type server struct {
	got     []batch
	status  int
	metrics bool
	err     error
}

func (s *server) send(_ context.Context, body []byte) (int, bool, error) {
	var b batch
	if err := json.Unmarshal(body, &b); err != nil {
		panic(err)
	}
	s.got = append(s.got, b)
	return s.status, s.metrics, s.err
}

func collector(k Keep) (*Collector, *server) {
	s := &server{status: 200, metrics: true}
	return New(Options{App: true, Platform: Platform("android"), Version: "1.19.1", Send: s.send, Keep: k}), s
}

func TestFramesAreAHistogram(t *testing.T) {
	c, s := collector(nil)
	at := time.Now()
	for i, ms := range []float64{0.5, 8, 8.1, 16, 40, 300} {
		c.Frame(Scrolling, 5000, true, at.Add(time.Duration(i)*time.Second), time.Duration(ms*float64(time.Millisecond)))
	}
	c.Frame(Idle, 0, true, at, time.Millisecond)
	c.Flush(t.Context())
	if len(s.got) != 1 || len(s.got[0].Frames) != 2 {
		t.Fatalf("got %+v", s.got)
	}
	f := s.got[0].Frames[1]
	if f.Doing != "SCROLLING" || f.Chat != "FROM_5000" || fmt.Sprint(f.Count) != "[1 0 0 1 2 0 1 0 0 1]" || f.Worst != 300 {
		t.Errorf("frames = %+v", f)
	}
	if c := s.got[0].Client; c != (client{"APP", "ANDROID", "PHONE", "", "1.19.1"}) {
		t.Errorf("client = %+v", c)
	}
	c.Flush(t.Context())
	if len(s.got) != 1 {
		t.Error("a batch with nothing in it")
	}
}

func TestEventsWaitForAnAnswer(t *testing.T) {
	c, s := collector(nil)
	c.Event(SendFailed)
	c.Took(Send, time.Second)
	s.err = errors.New("offline")
	c.Flush(t.Context())
	c.Event(SendFailed)
	s.err = nil
	c.Flush(t.Context())
	if e := s.got[1].Events; len(e) != 1 || e[0].Kind != "SEND_FAILED" || e[0].Count != 2 {
		t.Errorf("events = %+v", e)
	}
	for _, v := range s.got[1].Timings {
		if v.What == "SEND" {
			t.Error("a number of a lost batch came again")
		}
	}
}

// metrics=false: errors only. An old koto-web: nothing at all.
func TestSwitchedOff(t *testing.T) {
	c, s := collector(nil)
	s.metrics = false
	c.Event(LinkLost)
	c.Flush(t.Context())
	if c.Counting() {
		t.Fatal("still counting")
	}
	c.Frame(Idle, 0, false, time.Now(), time.Millisecond)
	c.Took(Send, time.Second)
	c.Flush(t.Context())
	if len(s.got) != 1 {
		t.Fatalf("numbers sent: %+v", s.got[1:])
	}
	c.Event(LinkLost)
	c.Flush(t.Context())
	if len(s.got) != 2 || s.got[1].Frames != nil || s.got[1].Timings != nil || len(s.got[1].Events) != 1 {
		t.Fatalf("got %+v", s.got)
	}
	for _, old := range []int{404, 405} {
		c, s := collector(nil)
		s.status = old
		c.Event(LinkLost)
		c.Flush(t.Context())
		c.Event(LinkLost)
		c.Flush(t.Context())
		if len(s.got) != 1 {
			t.Errorf("%d: asked again", old)
		}
	}
}

type user struct{ secret *string }

// boom panics with a text of the user in the message.
func boom(what, secret string) {
	switch what {
	case "PANIC_NIL":
		_ = *user{}.secret
	case "PANIC_INDEX":
		_ = []int{}[len(secret)]
	case "PANIC_MAP":
		var m map[string]int
		m[secret] = 1
	case "PANIC_TYPE":
		_ = any(secret).(fmt.Stringer)
	default:
		panic(secret)
	}
}

// A crash goes on as a crash, and the next run of the client tells of it: its
// kind and its stack, not its message.
func TestCrashIsToldAfterTheNextStart(t *testing.T) {
	const secret = "sekrit prompt"
	for _, kind := range panics {
		k := mem{}
		c, _ := collector(k)
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: swallowed", kind)
				}
			}()
			defer c.Catch() // main's
			defer c.Catch() // View's
			boom(kind, secret)
		}()
		c, s := collector(k)
		s.status = 503
		c.Flush(t.Context())
		if k[keepKey] == "" {
			t.Errorf("%s: forgotten before it was sent", kind)
		}
		s.status = 200
		c.Flush(t.Context())
		if k[keepKey] != "" {
			t.Errorf("%s: kept after it was sent", kind)
		}
		e := s.got[len(s.got)-1].Events
		if len(e) != 1 || e[0].Kind != kind || e[0].Count != 1 {
			t.Fatalf("%s: events = %+v", kind, e)
		}
		if st := e[0].Stack; len(st) == 0 || !strings.HasPrefix(st[0], "koto/clients/mygo/telemetry.boom telemetry_test.go:") {
			t.Errorf("%s: stack = %q", kind, st)
		}
		if all := fmt.Sprint(s.got, k); strings.Contains(all, "sekrit") {
			t.Errorf("%s: the message of the panic got out: %s", kind, all)
		}
	}
}

// What another script put in the store is no way in.
func TestKeptEventsAreChecked(t *testing.T) {
	k := mem{keepKey: `[{"kind":"sekrit","count":1},{"kind":"PANIC_NIL","count":9,"stack":["sekrit /etc/passwd","main.main main.go:1"]}]`}
	c, s := collector(k)
	c.Flush(t.Context())
	e := s.got[0].Events
	if len(e) != 1 || !slices.Equal(e[0].Stack, []string{"other", "main.main main.go:1"}) || e[0].Count != 1 {
		t.Errorf("events = %+v", e)
	}
}

func TestBounded(t *testing.T) {
	c, s := collector(nil)
	for range maxFrames + 5 {
		c.Frame(Typing, 1, false, time.Now(), time.Millisecond)
		c.Took(Send, time.Hour)
		c.Event(ImageFailed)
	}
	for range maxCrashes + 2 {
		c.giveEvents([]event{{Kind: "PANIC_NIL", Count: 1}})
	}
	c.Flush(t.Context())
	b := s.got[0]
	n := uint32(0)
	for _, f := range b.Frames[0].Count {
		n += f
	}
	if n != maxFrames || len(b.Timings) > 64 || len(b.Events) != 1+maxCrashes || b.Dropped != 2 {
		t.Errorf("%d frames, %d timings, %d events, %d dropped", n, len(b.Timings), len(b.Events), b.Dropped)
	}
	for _, v := range b.Timings {
		if v.What == "SEND" && v.Value > maxMS {
			t.Errorf("time %v", v.Value)
		}
	}
}

func TestNilCollector(t *testing.T) {
	var c *Collector
	defer c.Catch()
	c.Frame(Idle, 0, false, time.Now(), 0)
	c.Took(Start, 0)
	c.Event(LinkLost)
	c.Save()
	c.Flush(t.Context())
	c.Run(t.Context())
	if c.Counting() {
		t.Error("counts")
	}
}

func BenchmarkFrame(b *testing.B) {
	c, _ := collector(nil)
	at := time.Now()
	b.ReportAllocs()
	for b.Loop() {
		c.drawn = 0
		c.Frame(Scrolling, 5000, true, at, 7*time.Millisecond)
	}
}

// A batch that is under way when the client crashes neither keeps the crash
// from being kept nor clears it away.
func TestCrashDuringABatch(t *testing.T) {
	k := mem{}
	c, _ := collector(k)
	c.io.Lock()
	time.AfterFunc(20*time.Millisecond, c.io.Unlock)
	c.crash("PANIC_NIL", nil)
	c.forget() // the end of that batch
	if !strings.Contains(k[keepKey], "PANIC_NIL") {
		t.Errorf("kept: %q", k[keepKey])
	}
}
