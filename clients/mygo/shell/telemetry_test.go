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

// measured draws a frame that has nothing but the measuring in it.
func measured(app *App) (*ui.Tester, *int) {
	n := new(int)
	return ui.NewTester(func(c *ui.Context) {
		app.tel.frameBegin()
		*n++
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
