//go:build !js

package ws

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/backend/dirtyimg"
)

// fakeBridge is a /ws endpoint that hands each accepted socket to the test.
type fakeBridge struct {
	srv   *httptest.Server
	conns chan *peer
}

// peer is the bridge side of one socket.
type peer struct {
	ws   *websocket.Conn
	in   chan map[string]any
	done chan struct{}
}

func newFakeBridge(t *testing.T) *fakeBridge {
	t.Helper()
	fb := &fakeBridge{conns: make(chan *peer, 8)}
	h := websocket.Server{
		Handshake: func(*websocket.Config, *http.Request) error { return nil },
		Handler: func(ws *websocket.Conn) {
			p := &peer{ws: ws, in: make(chan map[string]any, 64), done: make(chan struct{})}
			fb.conns <- p
			defer close(p.done)
			for {
				var s string
				if websocket.Message.Receive(ws, &s) != nil {
					return
				}
				var m map[string]any
				if json.Unmarshal([]byte(s), &m) == nil {
					p.in <- m
				}
			}
		},
	}
	mux := http.NewServeMux()
	mux.Handle("/ws", h)
	fb.srv = httptest.NewServer(mux)
	t.Cleanup(fb.srv.Close)
	return fb
}

func (fb *fakeBridge) client(t *testing.T) *Client {
	t.Helper()
	c := New(NativeDialer(WSURL(fb.srv.URL), fb.srv.URL, nil), Options{MinBackoff: 5 * time.Millisecond, MaxBackoff: 20 * time.Millisecond})
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func (fb *fakeBridge) accept(t *testing.T) *peer {
	t.Helper()
	select {
	case p := <-fb.conns:
		return p
	case <-time.After(5 * time.Second):
		t.Fatal("client did not connect")
	}
	return nil
}

// expect reads client frames until one has t == want, failing on timeout.
func (p *peer) expect(t *testing.T, want string) map[string]any {
	t.Helper()
	for {
		select {
		case m := <-p.in:
			if m["t"] == want {
				return m
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no %q frame from client", want)
		}
	}
}

func (p *peer) send(t *testing.T, raw string) {
	t.Helper()
	if err := websocket.Message.Send(p.ws, raw); err != nil {
		t.Fatalf("bridge send: %v", err)
	}
}

func next(t *testing.T, ch <-chan backend.Event) backend.Event {
	t.Helper()
	select {
	case ev, ok := <-ch:
		if !ok {
			t.Fatal("subscription closed")
		}
		return ev
	case <-time.After(5 * time.Second):
		t.Fatal("no event")
	}
	return backend.Event{}
}

const groupsFrame = `{"t":"groups","groups":[{"name":"demo","running":true,"model":"m","effort":"high","sessions":[{"name":"default","unread":0,"goals":[],"jobs":[]}]}]}`

func TestBackoff(t *testing.T) {
	ms := time.Millisecond
	for _, c := range []struct {
		n    int
		want time.Duration
	}{{0, 250 * ms}, {1, 500 * ms}, {2, time.Second}, {5, 8 * time.Second}, {6, 10 * time.Second}, {60, 10 * time.Second}} {
		if got := Backoff(c.n, 250*ms, 10*time.Second); got != c.want {
			t.Errorf("Backoff(%d) = %v, want %v", c.n, got, c.want)
		}
	}
}

func TestGroups(t *testing.T) {
	fb := newFakeBridge(t)
	c := fb.client(t)
	p := fb.accept(t)
	p.expect(t, "list")
	res := make(chan []backend.Group, 1)
	go func() {
		g, err := c.Groups(context.Background())
		if err != nil {
			t.Error(err)
		}
		res <- g
	}()
	p.expect(t, "list")
	p.send(t, groupsFrame)
	select {
	case g := <-res:
		if len(g) != 1 || g[0].Name != "demo" || g[0].Model != "m" || g[0].Effort != "high" || g[0].Sessions[0].Name != "default" {
			t.Fatalf("groups = %+v", g)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Groups did not return")
	}
}

// TestUnknownFrame: frames with an unknown "t", junk and other sessions'
// events are dropped; the stream continues after them.
func TestUnknownFrame(t *testing.T) {
	fb := newFakeBridge(t)
	c := fb.client(t)
	p := fb.accept(t)
	ch, err := c.Subscribe(context.Background(), "demo", "default")
	if err != nil {
		t.Fatal(err)
	}
	if m := p.expect(t, "sub"); m["group"] != "demo" || m["session"] != "default" {
		t.Fatalf("sub frame %v", m)
	}
	p.expect(t, "history")
	p.send(t, `{"t":"hologram","group":"demo","session":"default","id":"x"}`)
	p.send(t, `not json`)
	p.send(t, `{"t":"msg","group":"demo","session":"other","id":"o1","role":"user","text":"elsewhere"}`)
	p.send(t, `{"t":"msg","group":"demo","session":"default","id":"m1","role":"assistant","text":"hi","ts":1.5,"extra":true}`)
	p.send(t, `{"t":"delta","group":"demo","session":"default","id":"m1","text":" there"}`)
	ev := next(t, ch)
	if ev.T != backend.EvMsg || ev.ID != "m1" || ev.Text != "hi" || ev.TS != 1.5 {
		t.Fatalf("first event = %+v, want msg m1", ev)
	}
	if ev := next(t, ch); ev.T != backend.EvDelta || ev.Text != " there" {
		t.Fatalf("second event = %+v", ev)
	}
}

// TestReconnect: when the socket drops, the client re-dials, lists and
// re-sends the active sub + history; events flow again on the new socket.
func TestReconnect(t *testing.T) {
	fb := newFakeBridge(t)
	states := make(chan bool, 16)
	c := New(NativeDialer(WSURL(fb.srv.URL), fb.srv.URL, nil), Options{
		MinBackoff: 5 * time.Millisecond, MaxBackoff: 20 * time.Millisecond,
		OnState: func(up bool) { states <- up },
	})
	defer c.Close()
	p1 := fb.accept(t)
	ch, err := c.Subscribe(context.Background(), "demo", "default")
	if err != nil {
		t.Fatal(err)
	}
	p1.expect(t, "sub")
	p1.send(t, `{"t":"msg","group":"demo","session":"default","id":"m1","role":"user","text":"before"}`)
	if ev := next(t, ch); ev.ID != "m1" {
		t.Fatalf("got %+v", ev)
	}
	_ = p1.ws.Close() // bridge restart
	<-p1.done

	p2 := fb.accept(t)
	if m := p2.expect(t, "sub"); m["group"] != "demo" || m["session"] != "default" {
		t.Fatalf("resub frame %v", m)
	}
	p2.expect(t, "history")
	p2.expect(t, "list")
	p2.send(t, `{"t":"msg","group":"demo","session":"default","id":"m2","role":"assistant","text":"after"}`)
	if ev := next(t, ch); ev.ID != "m2" || ev.Text != "after" {
		t.Fatalf("after reconnect got %+v", ev)
	}
	var seq []bool
	for len(seq) < 3 {
		select {
		case s := <-states:
			seq = append(seq, s)
		case <-time.After(5 * time.Second):
			t.Fatalf("states %v", seq)
		}
	}
	if !(seq[0] && !seq[1] && seq[2]) {
		t.Fatalf("connection states = %v, want up, down, up", seq)
	}
}

// TestReconnectAfterDialFailures: the bridge is down at first; the client
// keeps re-dialling and connects when it comes up.
func TestReconnectAfterDialFailures(t *testing.T) {
	fb := newFakeBridge(t)
	var fails atomic.Int32
	fails.Store(3)
	inner := NativeDialer(WSURL(fb.srv.URL), fb.srv.URL, nil)
	c := New(func(ctx context.Context) (Conn, error) {
		if fails.Add(-1) >= 0 {
			return nil, errors.New("connection refused")
		}
		return inner(ctx)
	}, Options{MinBackoff: time.Millisecond, MaxBackoff: 4 * time.Millisecond})
	defer c.Close()
	if err := c.Send(context.Background(), "demo", "default", "x", nil); !errors.Is(err, ErrOffline) && !c.Connected() {
		t.Fatalf("offline send err = %v, want ErrOffline", err)
	}
	fb.accept(t).expect(t, "list")
	if fails.Load() >= 0 {
		t.Fatalf("fails left %d", fails.Load()+1)
	}
}

func TestSubscribeReplaces(t *testing.T) {
	fb := newFakeBridge(t)
	c := fb.client(t)
	p := fb.accept(t)
	a, _ := c.Subscribe(context.Background(), "demo", "default")
	p.expect(t, "sub")
	b, _ := c.Subscribe(context.Background(), "demo", "side")
	if m := p.expect(t, "sub"); m["session"] != "side" {
		t.Fatalf("second sub %v", m)
	}
	select {
	case _, ok := <-a:
		if ok {
			t.Fatal("old subscription got an event")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("old subscription not closed")
	}
	p.send(t, `{"t":"turn","group":"demo","session":"side","state":"running"}`)
	if ev := next(t, b); ev.T != backend.EvTurn || ev.State != backend.TurnRunning {
		t.Fatalf("got %+v", ev)
	}
}

func TestSubscribeCtxCloses(t *testing.T) {
	fb := newFakeBridge(t)
	c := fb.client(t)
	fb.accept(t)
	ctx, cancel := context.WithCancel(context.Background())
	ch, _ := c.Subscribe(ctx, "demo", "default")
	cancel()
	select {
	case _, ok := <-ch:
		if ok {
			t.Fatal("event after cancel")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("not closed after cancel")
	}
}

func TestSendSteerInterruptFrames(t *testing.T) {
	fb := newFakeBridge(t)
	c := fb.client(t)
	p := fb.accept(t)
	p.expect(t, "list")
	ctx := context.Background()
	photo := dirtyimg.JPEG(6)
	img, err := backend.NewImage(photo.Data, photo.Mime)
	if err != nil {
		t.Fatal(err)
	}
	// say runs a call that waits for its answer, and returns its frame.
	say := func(typ string, call func() error) map[string]any {
		t.Helper()
		res := make(chan error, 1)
		go func() { res <- call() }()
		m := p.expect(t, typ)
		p.send(t, fmt.Sprintf(`{"t":"sent","req":%v,"ok":true}`, m["req"]))
		if err := outcome(t, res); err != nil {
			t.Fatal(err)
		}
		return m
	}
	m := say("send", func() error { return c.Send(ctx, "demo", "default", "look", &img) })
	if m["text"] != "look" || m["image_mime"] != "image/jpeg" || m["image"] != base64.StdEncoding.EncodeToString(img.Data()) {
		t.Fatalf("send frame %v", m)
	}
	if m := say("send", func() error { return c.Send(ctx, "demo", "default", "plain", nil) }); m["image"] != nil || m["image_mime"] != nil {
		t.Fatalf("plain send carries image fields: %v", m)
	}
	if m := say("steer", func() error { return c.Steer(ctx, "demo", "default", "faster") }); m["text"] != "faster" {
		t.Fatalf("steer %v", m)
	}
	_ = c.Interrupt(ctx, "demo", "default")
	p.expect(t, "interrupt")
	_, _ = c.History(ctx, "demo", "default", 12.5)
	if m := p.expect(t, "history"); m["before"] != 12.5 {
		t.Fatalf("history %v", m)
	}
}

func TestErrFrameReachesSubscriber(t *testing.T) {
	fb := newFakeBridge(t)
	c := fb.client(t)
	p := fb.accept(t)
	ch, _ := c.Subscribe(context.Background(), "demo", "default")
	p.expect(t, "sub")
	p.send(t, `{"t":"err","msg":"send: group stopped"}`)
	if ev := next(t, ch); ev.T != backend.EvErr || ev.Msg != "send: group stopped" {
		t.Fatalf("got %+v", ev)
	}
}

func TestClosed(t *testing.T) {
	fb := newFakeBridge(t)
	c := New(NativeDialer(WSURL(fb.srv.URL), fb.srv.URL, nil), Options{})
	fb.accept(t)
	_ = c.Close()
	if err := c.Send(context.Background(), "g", "s", "x", nil); !errors.Is(err, ErrClosed) {
		t.Fatalf("send after close = %v", err)
	}
	if _, err := c.Groups(context.Background()); !errors.Is(err, ErrClosed) {
		t.Fatalf("groups after close = %v", err)
	}
}

func TestLogin(t *testing.T) {
	authed := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth":
			var b struct{ Code string }
			_ = json.NewDecoder(r.Body).Decode(&b)
			if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" || b.Code != "ABCD-1234" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			authed = true
			_, _ = w.Write([]byte(`{"secret":"s1"}`))
		case "/file":
			if !authed || r.Header.Get("X-Koto-Secret") != "s1" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			http.Error(w, "group and path are required", http.StatusBadRequest)
		case "/logout":
			if r.Method != http.MethodPost {
				http.Error(w, "method", http.StatusMethodNotAllowed)
				return
			}
			if !authed || r.Header.Get("X-Koto-Secret") != "s1" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			authed = false
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()
	ctx := context.Background()
	s := Site{Fetch: HTTPFetcher(srv.Client()), Base: srv.URL + "/", Secrets: NewSecrets(nil)}
	if ok, err := s.LoggedIn(ctx); err != nil || ok {
		t.Fatalf("LoggedIn before = %v %v", ok, err)
	}
	if err := s.Login(ctx, "  "); err == nil {
		t.Fatal("empty code accepted")
	}
	if err := s.Login(ctx, "WRONG"); !errors.Is(err, ErrBadCode) {
		t.Fatalf("wrong code err = %v", err)
	}
	if err := s.Login(ctx, " ABCD-1234\n"); err != nil {
		t.Fatalf("login: %v", err)
	}
	if ok, err := s.LoggedIn(ctx); err != nil || !ok {
		t.Fatalf("LoggedIn after = %v %v", ok, err)
	}
	if err := s.Logout(ctx); err != nil {
		t.Fatalf("logout: %v", err)
	}
	if ok, err := s.LoggedIn(ctx); err != nil || ok {
		t.Fatalf("LoggedIn after logout = %v %v", ok, err)
	}
	if err := s.Logout(ctx); err != nil {
		t.Fatalf("second logout (already gone) = %v", err)
	}
}

func TestWSURL(t *testing.T) {
	for in, want := range map[string]string{
		"http://127.0.0.1:7414":     "ws://127.0.0.1:7414/ws",
		"https://koto.tail.ts.net/": "wss://koto.tail.ts.net/ws",
	} {
		if got := WSURL(in); got != want || !strings.HasSuffix(got, "/ws") {
			t.Errorf("WSURL(%q) = %q, want %q", in, got, want)
		}
	}
}

// A "reload" frame reaches OnReload with its revision and no subscriber.
func TestReloadFrame(t *testing.T) {
	fb := newFakeBridge(t)
	got := make(chan string, 1)
	c := New(NativeDialer(WSURL(fb.srv.URL), fb.srv.URL, nil), Options{MinBackoff: 5 * time.Millisecond, MaxBackoff: 20 * time.Millisecond,
		OnReload: func(rev string) { got <- rev }})
	t.Cleanup(func() { _ = c.Close() })
	p := fb.accept(t)
	p.send(t, `{"t":"reload","rev":"abc123"}`)
	select {
	case r := <-got:
		if r != "abc123" {
			t.Fatalf("rev %q", r)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("OnReload not called")
	}
}

// What WatchStats asked for last is asked again on a new socket, its answers
// come on the subscription, and an empty one ends it.
func TestWatchStats(t *testing.T) {
	fb := newFakeBridge(t)
	c := fb.client(t)
	p := fb.accept(t)
	ch, err := c.Subscribe(context.Background(), "demo", "")
	if err != nil {
		t.Fatal(err)
	}
	c.WatchStats([]backend.SessionRef{{Group: "other"}})
	want := func(p *peer) {
		t.Helper()
		refs, _ := p.expect(t, "stats_watch")["refs"].([]any)
		if len(refs) != 1 || refs[0].(map[string]any)["group"] != "other" {
			t.Fatalf("asked for %v", refs)
		}
	}
	want(p)
	_ = p.ws.Close()
	p = fb.accept(t)
	want(p)
	p.send(t, `{"t":"fleet","tok_s":7,"sessions":[{"group":"other","session":"","stats":{"tok_s":3,"ctx":0.5}}]}`)
	if ev := next(t, ch); ev.T != backend.EvFleet || ev.TokS != 7 || len(ev.Cards) != 1 || ev.Cards[0].Group != "other" || ev.Cards[0].Stats.Ctx != 0.5 {
		t.Fatalf("event %+v", ev)
	}
	c.WatchStats(nil)
	if m := p.expect(t, "stats_watch"); m["refs"] != nil {
		t.Fatalf("the end asks for %v", m)
	}
}

// ShowStats tells the bridge only what changes, and tells a new socket that
// nothing is wanted before it subscribes there.
func TestShowStats(t *testing.T) {
	fb := newFakeBridge(t)
	c := fb.client(t)
	p := fb.accept(t)
	if _, err := c.Subscribe(context.Background(), "demo", ""); err != nil {
		t.Fatal(err)
	}
	p.expect(t, "sub")
	c.ShowStats(true) // it is so already
	c.ShowStats(false)
	p.expect(t, "stats_hold")
	_ = p.ws.Close()
	p = fb.accept(t)
	p.expect(t, "stats_hold")
	p.expect(t, "sub")
	c.ShowStats(true)
	p.expect(t, "stats_live")
}
