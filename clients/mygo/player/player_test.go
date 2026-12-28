package player

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend/ws"
	"koto/clients/mygo/shell"
)

// fakeBridge has the bridge's rules for tickets (bridge/ticket.go): given for
// the secret, good for one group and path until they end.
type fakeBridge struct {
	mu      sync.Mutex
	secret  string
	n       int
	tickets map[string]string // ticket -> group/path
	down    int               // so many requests get no answer
	useless bool              // every ticket is refused
	gone    bool              // the file is
	seen    []string
}

func (b *fakeBridge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.seen = append(b.seen, r.URL.String())
	if b.down > 0 {
		b.down--
		panic(http.ErrAbortHandler)
	}
	q := r.URL.Query()
	switch {
	case r.URL.Path == "/video/ticket":
		var v struct{ Group, Path string }
		if r.Method != "POST" || r.Header.Get("X-Koto-Secret") != b.secret {
			http.Error(w, "unauthorized", 401)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&v)
		b.n++
		t := fmt.Sprintf("ticket%d", b.n)
		b.tickets[t] = v.Group + "/" + v.Path
		fmt.Fprintf(w, `{"ticket":%q}`, t)
	case b.useless || b.tickets[q.Get("ticket")] != q.Get("group")+"/"+q.Get("path"):
		http.Error(w, "unauthorized", 401)
	case b.gone:
		http.Error(w, "no such file", 404)
	default:
		w.WriteHeader(206)
	}
}

// expire ends every ticket, as time or a restart does; the next down requests
// find nobody.
func (b *fakeBridge) expire(down int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.tickets, b.down = map[string]string{}, down
}

func (b *fakeBridge) minted() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.n
}

type fetcher struct{}

func (fetcher) Fetch(ctx context.Context, r ws.Request) (*ws.Response, error) {
	q, err := http.NewRequestWithContext(ctx, r.Method, r.URL, strings.NewReader(string(r.Body)))
	if err != nil {
		return nil, err
	}
	if r.Secret != "" {
		q.Header.Set("X-Koto-Secret", r.Secret)
	}
	if r.Range != "" {
		q.Header.Set("Range", r.Range)
	}
	resp, err := http.DefaultClient.Do(q)
	if err != nil {
		return nil, err
	}
	return &ws.Response{StatusCode: resp.StatusCode, Body: resp.Body}, nil
}

// element is a video element as browsers have it: a new source starts over and
// is paused, a refused request breaks it. It cannot send the secret.
type element struct {
	on      func(Event)
	src     string
	st      shell.VideoState
	loads   int
	forgets bool // a Seek before the source is known is lost
}

func (e *element) ask() bool {
	resp, err := http.Get(e.src)
	if err != nil {
		return false
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return resp.StatusCode == 206
}

func (e *element) Open(on func(Event)) { e.on, e.src, e.st = on, "", shell.VideoState{} }

func (e *element) Load(src string) {
	e.src, e.st = src, shell.VideoState{Muted: e.st.Muted}
	e.loads++
}

// arrive is the answer to Load.
func (e *element) arrive() {
	if !e.ask() {
		e.on(Broke)
		return
	}
	if e.forgets {
		e.st.Pos = 0
	}
	e.st.Ready, e.st.Dur = true, time.Hour
	e.on(Loaded)
}

func (e *element) Seek(to time.Duration) {
	e.st.Pos = to
	switch {
	case !e.st.Ready:
	case e.ask():
		e.on(Changed)
	default:
		e.on(Broke)
	}
}

func (e *element) State() shell.VideoState       { return e.st }
func (e *element) Play()                         { e.st.Playing = true }
func (e *element) Pause()                        { e.st.Playing = false }
func (e *element) Mute(on bool)                  { e.st.Muted = on; e.on(Changed) }
func (e *element) Place(_, _ ui.Rect, _ float32) {}
func (e *element) Hide()                         {}
func (e *element) Close()                        {}

// rig is a page with one player. The test is its UI thread.
type rig struct {
	t      *testing.T
	b      *fakeBridge
	el     *element
	p      *Player
	posted chan func()
	st     shell.VideoState // the last one told
	told   int
}

func newRig(t *testing.T) *rig {
	was := restartWaits
	restartWaits = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond, time.Millisecond}
	t.Cleanup(func() { restartWaits = was })
	r := &rig{t: t, b: &fakeBridge{secret: "SECRET", tickets: map[string]string{}}, el: &element{}, posted: make(chan func(), 16)}
	srv := httptest.NewUnstartedServer(r.b)
	srv.Config.SetKeepAlivesEnabled(false) // no silent second try of net/http
	srv.Start()
	t.Cleanup(srv.Close)
	secrets := ws.NewSecrets(nil)
	secrets.Save("SECRET")
	r.p = New(ws.Site{Fetch: fetcher{}, Base: srv.URL, Secrets: secrets}, r.el, func(fn func()) { r.posted <- fn })
	return r
}

func (r *rig) open() {
	r.t.Helper()
	r.p.Open("g", "out/a b.mp4", func(st shell.VideoState) { r.st, r.told = st, r.told+1 })
	if !r.el.st.Playing {
		r.t.Fatal("the element is not played inside the tap")
	}
}

// next runs what the player posts next.
func (r *rig) next() {
	r.t.Helper()
	select {
	case fn := <-r.posted:
		fn()
	case <-time.After(5 * time.Second):
		r.t.Fatal("nothing posted")
	}
}

// start has a video playing at 40 minutes.
func (r *rig) start() {
	r.t.Helper()
	r.open()
	r.next()
	r.el.arrive()
	r.p.Seek(40 * time.Minute)
	r.want(true, 40*time.Minute, "")
}

func (r *rig) want(playing bool, pos time.Duration, failed string) {
	r.t.Helper()
	if r.st.Playing != playing || r.st.Pos != pos || r.st.Failed != failed || !r.st.Ready || r.st.Dur != time.Hour {
		r.t.Fatalf("state %+v, want playing %v at %v, failed %q", r.st, playing, pos, failed)
	}
}

// A refused ticket is renewed and the video goes on at its position, playing or
// paused, whatever the user does meanwhile. The user sees no jump to the start.
func TestRenewsTicketAndResumes(t *testing.T) {
	for name, c := range map[string]struct {
		down    int
		forgets bool
		do      func(r *rig) // while there is no source
		playing bool
		pos     time.Duration
	}{
		"expired":        {playing: true, pos: 50 * time.Minute},
		"bridge restart": {down: 4, playing: true, pos: 50 * time.Minute},
		"early seek":     {forgets: true, playing: true, pos: 50 * time.Minute},
		"user pauses":    {do: func(r *rig) { r.p.Pause() }, pos: 50 * time.Minute},
		"user seeks":     {do: func(r *rig) { r.p.Seek(5 * time.Minute) }, playing: true, pos: 5 * time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.start()
			r.el.forgets = c.forgets
			r.b.expire(c.down)
			r.p.Seek(50 * time.Minute) // refused: the element breaks
			r.want(true, 50*time.Minute, "")
			if c.do != nil {
				c.do(r)
			}
			r.want(c.playing, c.pos, "")
			r.next()
			r.want(c.playing, c.pos, "")
			r.el.arrive()
			r.want(c.playing, c.pos, "")
			if got := r.el.st; got.Playing != c.playing || got.Pos != c.pos || r.el.loads != 2 || r.b.minted() != 2 {
				t.Errorf("element %+v after %d loads, %d tickets", got, r.el.loads, r.b.minted())
			}
			if s := strings.Join(r.b.seen, "\n"); strings.Contains(s, "SECRET") {
				t.Errorf("the secret is in a URL:\n%s", s)
			}
		})
	}
}

// A long pause: the paused video breaks by itself, comes back paused, and plays
// on from there.
func TestResumesPaused(t *testing.T) {
	r := newRig(t)
	r.start()
	r.p.Pause()
	r.el.on(Changed)
	r.b.expire(0)
	r.el.on(Broke)
	r.next()
	r.el.arrive()
	r.want(false, 40*time.Minute, "")
	r.p.Play()
	r.el.on(Changed)
	r.want(true, 40*time.Minute, "")
}

// What a new ticket cannot help ends, and says why.
func TestGivesUp(t *testing.T) {
	for name, c := range map[string]struct {
		set    func(b *fakeBridge)
		failed string
	}{
		"logged out":        {func(b *fakeBridge) { b.secret = "OTHER"; b.expire(0) }, "log in again"},
		"file gone":         {func(b *fakeBridge) { b.gone = true }, "file gone"},
		"bridge stays away": {func(b *fakeBridge) { b.expire(1000) }, "no connection"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.start()
			c.set(r.b)
			r.el.on(Broke)
			r.next()
			r.want(true, 40*time.Minute, c.failed)
			if r.b.minted() != 1 {
				t.Errorf("%d tickets", r.b.minted())
			}
		})
	}
	t.Run("always refused", func(t *testing.T) {
		r := newRig(t)
		r.b.useless = true
		r.open()
		for i := 0; r.st.Failed == "" && i < 20; i++ {
			r.next()
			if r.st.Failed == "" {
				r.el.arrive()
			}
		}
		if r.st.Failed != "log in again" || r.b.minted() != 1+maxRenewals {
			t.Errorf("failed %q after %d tickets", r.st.Failed, r.b.minted())
		}
	})
}

// A closed video gets no source and tells nothing, even with a ticket under way.
func TestCloseWhileAsking(t *testing.T) {
	r := newRig(t)
	r.open()
	r.p.Close()
	r.next()
	if r.el.loads != 0 || r.told != 0 {
		t.Errorf("%d loads, %d states after Close", r.el.loads, r.told)
	}
}
