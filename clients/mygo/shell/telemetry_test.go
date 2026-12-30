package shell

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/backend/mock"
	"koto/clients/mygo/telemetry"
)

// told has the batches of an app with a Collector.
type told struct{ all []string }

func (o *told) collector() *telemetry.Collector {
	return telemetry.New(telemetry.Options{Platform: "LINUX", Version: "1.0.0", Send: func(_ context.Context, body []byte) (int, bool, error) {
		o.all = append(o.all, string(body))
		return 200, true, nil
	}})
}

// What a user does shows as names and numbers, and what they typed, opened or
// were answered does not show.
func TestTelemetryOfTheApp(t *testing.T) {
	h := newHarness(t, 0)
	var o told
	c := o.collector()
	h.app.SetTelemetry(c, time.Now())
	refs := h.app.Sessions()
	wait := func(ref Ref) {
		h.drainUntil(ref.String(), func() bool { return h.app.tel.opened == nil && h.app.selected == ref })
	}
	h.app.Select(refs[1])
	wait(refs[1])
	h.app.Select(refs[0])
	wait(refs[0])
	const secret = "sekrit-prompt 10.1.2.3 /workspace/plan.md"
	h.app.draft = secret
	h.tt.Frame()
	h.tt.Frame()
	h.app.submit()
	h.drainUntil("the message", func() bool { return len(h.app.tel.sent) == 0 })
	h.app.SetLink(linkLost)
	h.app.SetLink(linkUp)
	h.app.apply(h.app.current(), backend.Event{T: backend.EvErr, Msg: secret})
	h.app.tel.fail(telemetry.ImageFailed, errors.New(secret))
	h.app.tel.fail(telemetry.FileFailed, context.Canceled) // the client gave up
	h.tt.Frame()
	h.tt.Frame()
	c.Flush(t.Context())
	if len(o.all) != 1 {
		t.Fatalf("batches: %q", o.all)
	}
	got := o.all[0]
	for _, want := range []string{`"START"`, `"SESSION_OPEN"`, `"SESSION_SWITCH"`, `"SEND"`, `"RECONNECT"`, `"HEAP"`, `"doing":"TYPING"`,
		`{"kind":"LINK_LOST","count":1}`, `{"kind":"DAEMON_ERROR","count":1}`, `{"kind":"IMAGE_FAILED","count":1}`} {
		if !strings.Contains(got, want) {
			t.Errorf("no %s in %s", want, got)
		}
	}
	bad := []string{"sekrit", "10.1.2.3", "plan.md", "FILE_FAILED"}
	for _, r := range refs {
		if r.Session != "" {
			bad = append(bad, `"`+r.Session+`"`)
		}
		bad = append(bad, `"`+r.Group+`"`)
	}
	for _, b := range bad {
		if strings.Contains(got, b) {
			t.Errorf("%q is in %s", b, got)
		}
	}
}

// frameApp is an app that shows a session, with and without a Collector.
func frameApp(tb testing.TB, c *telemetry.Collector) *App {
	tb.Helper()
	app := New(mock.New(mock.Options{}), func(fn func()) { fn() })
	ref := Ref{"main", ""}
	app.selected, app.hasSel = ref, true
	app.apply(app.chatOf(ref), backend.Event{T: backend.EvMsg, ID: "u-1", Role: backend.RoleUser, Text: "hi"})
	app.SetTelemetry(c, time.Time{})
	return app
}

// measured draws a frame of one box with a drawing, and the measuring.
func measured(app *App) (*ui.Tester, *int) {
	n := new(int)
	draw := func(*ui.Painter, ui.Rect) {}
	return ui.NewTester(func(c *ui.Context) {
		app.tel.frameBegin()
		*n++
		ui.Box(c.Key("rest")).Width(390).Height(800).Draw(draw)
		app.frameEnd(c)
	}, 390, 844), n
}

// The measuring costs a frame no allocation: with a Collector a frame makes as
// many as without.
func TestTelemetryFrameAllocatesNothing(t *testing.T) {
	var o told
	c := o.collector()
	allocs := func(c *telemetry.Collector) float64 {
		tt, _ := measured(frameApp(t, c))
		for range 10 {
			tt.Frame()
		}
		return testing.AllocsPerRun(200, tt.Frame)
	}
	without, with := allocs(nil), allocs(c)
	if with > without {
		t.Errorf("%v allocations a frame with telemetry, %v without", with, without)
	}
	c.Flush(t.Context())
	var b struct{ Frames []struct{ Count []int } }
	if len(o.all) != 1 || json.Unmarshal([]byte(o.all[0]), &b) != nil || len(b.Frames) == 0 {
		t.Fatalf("no frames were counted: %q", o.all)
	}
}

// BenchmarkTelemetryFrame: the difference of on and off is the price of the
// measuring per frame, layout and painting of its element included.
func BenchmarkTelemetryFrame(b *testing.B) {
	for _, on := range []bool{false, true} {
		name := "off"
		var c *telemetry.Collector
		if on {
			name = "on"
			c = new(told).collector()
		}
		b.Run(name, func(b *testing.B) {
			tt, n := measured(frameApp(b, c))
			tt.Frame()
			*n = 0
			b.ReportAllocs()
			for b.Loop() {
				tt.Frame()
			}
			b.ReportMetric(float64(*n)/float64(b.N), "views/op")
		})
	}
}

// Waits that have no true end are not measured: an empty session, a start that
// was left for another session, and a message sent before the last one showed.
func TestTelemetryWaitsWithoutAnEnd(t *testing.T) {
	var o told
	c := o.collector()
	m := measure{to: c, began: time.Now()}
	empty, full := &chat{}, &chat{}
	m.opening(empty, false)
	m.event(empty, &backend.Event{T: backend.EvTurn}, false)
	m.event(empty, &backend.Event{T: backend.EvUsage}, false)
	if m.opened != empty {
		t.Error("an empty session counts as open")
	}
	m.opening(full, false)
	m.event(full, &backend.Event{T: backend.EvMsg}, true)
	m.sending(full)
	first := m.sent[0].at
	m.sending(full)
	if len(m.sent) != 1 || m.sent[0].at != first {
		t.Errorf("sent = %+v", m.sent)
	}
	m.event(full, &backend.Event{T: backend.EvMsg, Role: backend.RoleUser}, false)
	c.Flush(t.Context())
	for what, n := range map[string]int{`"START"`: 0, `"SESSION_OPEN"`: 1, `"SEND"`: 1} {
		if got := strings.Count(o.all[0], what); got != n {
			t.Errorf("%s: %d times, want %d", what, got, n)
		}
	}
}

// The upload of a video takes minutes, so it is no send to measure; one that
// fails is an error like that of any message.
func TestTelemetryOfAVideoUpload(t *testing.T) {
	answer := make(chan error)
	h, k := videoHarness(t, mock.Options{OnSendVideo: func(context.Context, string, string, string, backend.Video, func(int64)) error {
		return <-answer
	}})
	var o told
	c := o.collector()
	h.app.SetTelemetry(c, time.Now())
	h.pickVideo(k, "sekrit.webm", clip())
	h.app.submit()
	if h.app.uploading == nil || len(h.app.tel.sent) != 0 {
		t.Errorf("uploading %v, sent = %+v", h.app.uploading, h.app.tel.sent)
	}
	answer <- errors.New("sekrit")
	h.drainUntil("the refusal", func() bool { return h.app.uploading == nil })
	c.Flush(t.Context())
	if got := strings.Join(o.all, ""); !strings.Contains(got, `{"kind":"SEND_FAILED","count":1}`) || strings.Contains(got, "sekrit") {
		t.Errorf("batches: %s", got)
	}
}
