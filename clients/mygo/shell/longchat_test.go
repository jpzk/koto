package shell

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/backend/mock"
)

// longChat fills ch with n entries of mock.LongChat.
func longChat(a *App, ch *chat, n int) {
	for _, ev := range mock.LongChat(n) {
		a.apply(ch, ev)
	}
}

// BenchmarkLongChat is one frame of the window with a long conversation in
// it, at rest and while a reply streams (a delta before each frame). It says
// where the time goes: build-ms is the view (parse-ms of it is what parsing
// the whole chat once costs), layout-ms and paint-ms are the library's.
//
//	go test ./shell -run '^$' -bench LongChat -benchtime 3x
func BenchmarkLongChat(b *testing.B) {
	for _, size := range [][2]int{{1100, 720}, {390, 844}} {
		for _, stream := range []bool{false, true} {
			for _, n := range []int{100, 1000, 5000} {
				where, state := "desktop", "idle"
				if size[0] < MobileWidth {
					where = "phone"
				}
				if stream {
					state = "stream"
				}
				b.Run(fmt.Sprintf("%s/%s/n=%d", where, state, n), func(b *testing.B) { benchLongChat(b, size, stream, n) })
			}
		}
	}
}

func benchLongChat(b *testing.B, size [2]int, stream bool, n int) {
	app := New(nil, func(fn func()) { fn() })
	ref := Ref{"main", ""}
	app.groups = []*groupNode{{g: backend.Group{Name: "main"}, sessions: []*sessionNode{{ref: ref, s: backend.Session{}}}}}
	app.loaded, app.selected, app.hasSel, app.subRef, app.subCancel = true, ref, true, ref, func() {}
	ch := app.chatOf(ref)
	longChat(app, ch, n)
	app.apply(ch, backend.Event{T: backend.EvMsg, ID: "end", Role: backend.RoleAssistant, Text: "the end of the log", TS: 1797999999})
	if stream {
		app.apply(ch, backend.Event{T: backend.EvTurn, State: backend.TurnRunning})
	}
	// The tester draws on while something moves, as the live line's spinner
	// does: views counts the frames, and the times are of one.
	var start, built, painting time.Time
	var build, layout, paint time.Duration
	views := 0
	painted := func() {
		if !painting.IsZero() {
			paint += time.Since(painting)
			painting = time.Time{}
		}
	}
	tt := ui.NewTester(func(c *ui.Context) {
		painted()
		start = time.Now()
		c.Root().Draw(func(*ui.Painter, ui.Rect) {
			painting = time.Now()
			layout += painting.Sub(built)
		})
		app.View(c)
		built = time.Now()
		build += built.Sub(start)
		views++
	}, size[0], size[1])
	tt.Frame() // knows the layout by now, which opens on the list on a phone
	app.OpenChat()
	for range 3 { // sizes, images and the end of the log settle
		tt.Frame()
	}
	// The session list and the header must not count as the chat.
	log := app.chatLog().rect
	if r, ok := tt.Find("the end of the log"); !ok || r.H <= 0 || r.Y < log.Y || r.Y+r.H > log.Y+log.H || app.mobile != (size[0] < MobileWidth) {
		b.Fatalf("the chat is not on the screen (phone %v): %q", app.mobile, tt.Texts())
	}
	parsing := time.Now()
	for _, it := range ch.items {
		if it.Role == backend.RoleAssistant {
			ParseChat(it.Text)
		}
	}
	parse := time.Since(parsing)
	painted()
	build, layout, paint, views = 0, 0, 0, 0
	i := 0
	for b.Loop() {
		if stream {
			id := fmt.Sprintf("live%d", i/50)
			app.apply(ch, backend.Event{T: backend.EvDelta, ID: id, Text: "some more words "})
		}
		i++
		tt.Frame()
		painted()
	}
	if stream && !slices.ContainsFunc(tt.Texts(), func(s string) bool { return strings.Contains(s, "some more words") }) {
		b.Fatalf("the reply that streams is not on the screen: %q", tt.Texts())
	}
	ms := func(d time.Duration) float64 { return d.Seconds() * 1000 / float64(views) }
	b.ReportMetric(ms(b.Elapsed()), "frame-ms")
	b.ReportMetric(ms(build), "build-ms")
	b.ReportMetric(ms(layout), "layout-ms")
	b.ReportMetric(ms(paint), "paint-ms")
	b.ReportMetric(parse.Seconds()*1000, "parse-ms")
	b.ReportMetric(float64(views)/float64(b.N), "frames/op")
}
