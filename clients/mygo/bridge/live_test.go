package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/websocket"
	"google.golang.org/grpc"

	pb "koto-protocol/pb"
)

// openSite is the whole bridge on a real socket, real clock.
type openSite struct {
	t    *testing.T
	auth *authStore
	srv  *server
	host string
}

func newOpenSite(t *testing.T, ttl time.Duration) *openSite {
	t.Helper()
	a := newAuthStore(nil)
	a.ttl = ttl
	s := newServer(a, t.TempDir(), newWSHandler(&fakeAPI{}))
	s.videos = &fakeVideo{data: videoBytes(64 << 20), id: vidA}
	s.files = stuckFile{}
	ts := httptest.NewUnstartedServer(nil)
	var err error
	if s.hosts, err = newHostAllow(ts.Listener.Addr().String(), nil); err != nil {
		t.Fatal(err)
	}
	ts.Config.Handler = s.handler()
	ts.Start()
	t.Cleanup(ts.Close)
	return &openSite{t, a, s, ts.Listener.Addr().String()}
}

// stuckFile is a daemon that answers ReadFile only when the call is cancelled.
type stuckFile struct{}

func (stuckFile) ReadFile(ctx context.Context, _ *pb.ReadFileReq, _ ...grpc.CallOption) (*pb.ReadFileResp, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func (o *openSite) session() cred {
	o.t.Helper()
	v, ok := o.auth.redeem(o.auth.rotate())
	if !ok {
		o.t.Fatal("redeem")
	}
	return v
}

// get sends a GET on its own connection and returns it, a /video with a ticket.
// The answer is unread.
func (o *openSite) get(sess cred, path string) net.Conn {
	o.t.Helper()
	if path == videoPath {
		path += "&ticket=" + freshTicket(o.srv, sess.cookie, videoRef{Group: "g", Path: "a.mp4"})
	}
	c, err := net.Dial("tcp", o.host)
	if err != nil {
		o.t.Fatal(err)
	}
	o.t.Cleanup(func() { c.Close() })
	io.WriteString(c, "GET "+path+" HTTP/1.1\r\nHost: "+o.host+"\r\nCookie: "+cookieName+"="+sess.cookie+"\r\n"+secretHeader+": "+sess.secret+"\r\n\r\n")
	return c
}

// ws opens a socket and proves the secret.
func (o *openSite) ws(sess cred) *websocket.Conn {
	o.t.Helper()
	ws := o.rawWS(sess.cookie)
	if !prove(ws, sess.secret) {
		o.t.Fatal("the socket was refused")
	}
	return ws
}

// rawWS opens a socket with the cookie only.
func (o *openSite) rawWS(cookie string) *websocket.Conn {
	o.t.Helper()
	cfg, _ := websocket.NewConfig("ws://"+o.host+"/ws", "http://"+o.host)
	cfg.Header = http.Header{"Cookie": {cookieName + "=" + cookie}}
	ws, err := websocket.DialConfig(cfg)
	if err != nil {
		o.t.Fatal(err)
	}
	o.t.Cleanup(func() { ws.Close() })
	return ws
}

// alive: the socket answers a list. Its watch frames may come first.
func alive(ws *websocket.Conn) bool {
	_ = ws.SetDeadline(time.Now().Add(5 * time.Second))
	return websocket.Message.Send(ws, `{"t":"list"}`) == nil && websocket.Message.Receive(ws, new(string)) == nil
}

// ends: the connection is closed by the server within 3 s.
func ends(c net.Conn) (int64, bool) {
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	n, err := io.Copy(io.Discard, c)
	ne, timeout := err.(net.Error)
	return n, !(timeout && ne.Timeout())
}

func (a *authStore) openCount(sess cred) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.live[sessKey(sess.cookie)])
}

const (
	videoPath = "/video?group=g&path=a.mp4"
	filePath  = "/file?group=g&path=a.png"
)

func TestSessionEndCutsOpenRequests(t *testing.T) {
	for _, tc := range []struct {
		name  string
		ttl   time.Duration
		other bool // the other session lives on
		end   func(o *openSite, sess cred, ws ...*websocket.Conn)
	}{
		{"logout", time.Hour, true, func(o *openSite, sess cred, _ ...*websocket.Conn) {
			r, _ := http.NewRequest(http.MethodPost, "http://"+o.host+"/logout", nil)
			r.Header.Set("Origin", "http://"+o.host)
			loggedIn{&http.Cookie{Name: cookieName, Value: sess.cookie}, sess.secret}.on(r)
			resp, err := http.DefaultClient.Do(r)
			if err != nil || resp.StatusCode != http.StatusNoContent {
				o.t.Fatalf("logout: %v %v", resp, err)
			}
			resp.Body.Close()
		}},
		{"eviction", time.Hour, true, func(o *openSite, _ cred, _ ...*websocket.Conn) {
			o.auth.mu.Lock()
			o.auth.maxLive = 2
			o.auth.mu.Unlock()
			o.session()
		}},
		{"expiry", 1500 * time.Millisecond, false, func(_ *openSite, _ cred, ws ...*websocket.Conn) {
			for _, c := range ws { // an open socket is a use
				c.Close()
			}
			time.Sleep(2 * time.Second) // unread, the video waits in a write
		}},
		{"logout-all", time.Hour, false, func(o *openSite, _ cred, _ ...*websocket.Conn) {
			line := ""
			logoutAll(o.auth, func(l string) { line = l })
			if line != "koto-web sessions logged out: 2" {
				o.t.Errorf("answer %q", line)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := newOpenSite(t, tc.ttl)
			sess := o.session()
			time.Sleep(2 * time.Millisecond) // two times of use
			other := o.session()
			ws, ws2 := o.ws(sess), o.ws(other)
			video, file := o.get(sess, videoPath), o.get(sess, filePath)
			if !alive(ws) || !alive(ws2) {
				t.Fatal("sockets do not answer before the session ends")
			}
			for i := 0; o.auth.openCount(sess) < 3 && i < 200; i++ {
				time.Sleep(5 * time.Millisecond)
			}
			if n := o.auth.openCount(sess); n != 3 {
				t.Fatalf("%d open requests, want 3", n)
			}
			o.auth.valid(other) // the last use: eviction takes the other one
			tc.end(o, sess, ws, ws2)
			if _, ok := ends(ws); !ok {
				t.Error("the WebSocket is still open")
			}
			if n, ok := ends(video); !ok || n >= 64<<20 {
				t.Errorf("the video ran on: closed %v after %d bytes", ok, n)
			}
			if _, ok := ends(file); !ok {
				t.Error("the file request is still open")
			}
			if tc.other && !alive(ws2) {
				t.Error("the other session's socket was closed too")
			}
			// The client can see the end before the handler has returned.
			for i := 0; o.auth.openCount(sess) > 0 && i < 600; i++ {
				time.Sleep(5 * time.Millisecond)
			}
			if n := o.auth.openCount(sess); n != 0 {
				t.Errorf("%d requests still recorded", n)
			}
			if o.auth.valid(sess) {
				t.Error("the session is still valid")
			}
		})
	}
}

func TestLogoutAllFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "sessions.json")
	a := newAuthStore(nil)
	if err := a.loadSessions(p); err != nil {
		t.Fatal(err)
	}
	sess, _ := a.redeem(a.rotate())
	code := a.rotate()
	if n, err := a.revokeAll(); n != 1 || err != nil {
		t.Fatalf("revokeAll = %d, %v", n, err)
	}
	if _, ok := a.redeem(code); ok {
		t.Error("an unused code still logs in")
	}
	b := newAuthStore(nil)
	if err := b.loadSessions(p); err != nil || b.valid(sess) {
		t.Errorf("after a restart: valid=%v err=%v", b.valid(sess), err)
	}
	// The file cannot be written: no success line, or a restart brings them back.
	a.path = filepath.Join(dir, "gone", "sessions.json")
	logoutAll(a, func(l string) { t.Errorf("reported success: %q", l) })
}

func TestFetchSite(t *testing.T) {
	s, _, code := testServer(t)
	s.files = &fakeFiles{resp: map[string]*pb.ReadFileResp{"a.png": {Mime: "image/png", Data: []byte("x")}}}
	s.videos = &fakeVideo{data: videoBytes(100), id: vidA}
	h := s.handler()
	ck := login(t, h, code)
	get := func(path string, site ...string) *httptest.ResponseRecorder {
		if path == videoPath {
			path += "&ticket=" + freshTicket(s, ck.Value, videoRef{Group: "g", Path: "a.mp4"})
		}
		r := httptest.NewRequest(http.MethodGet, testOrigin+path, nil)
		ck.on(r)
		if path == "/ws" {
			r.Header.Set("Origin", testOrigin)
		}
		for _, v := range site {
			r.Header.Add("Sec-Fetch-Site", v)
		}
		return do(h, r)
	}
	for path, good := range map[string]int{filePath: 200, videoPath: 200, "/ws": http.StatusTeapot} {
		none := good
		if path == "/ws" {
			none = 403
		}
		for _, tc := range []struct {
			site []string
			want int
		}{
			{nil, good}, {[]string{"same-origin"}, good}, {[]string{"none"}, none},
			{[]string{"same-site"}, 403}, {[]string{"cross-site"}, 403}, {[]string{""}, 403},
			{[]string{"same-origin", "cross-site"}, 403},
		} {
			if w := get(path, tc.site...); w.Code != tc.want {
				t.Errorf("%s Sec-Fetch-Site %q: %d, want %d", path, tc.site, w.Code, tc.want)
			}
		}
	}
	// The page itself opens from anywhere: a link in a mail is cross-site.
	if w := get("/", "cross-site"); w.Code != 200 {
		t.Errorf("/ from another site: %d", w.Code)
	}
	for _, p := range []string{"/", filePath, videoPath} {
		if v := get(p).Header().Get("Cross-Origin-Resource-Policy"); v != "same-origin" {
			t.Errorf("%s: Cross-Origin-Resource-Policy %q", p, v)
		}
	}
}

func TestVideosPerSession(t *testing.T) {
	o := newOpenSite(t, time.Hour)
	sess, other := o.session(), o.session()
	status := func(sess cred) (net.Conn, string) {
		c := o.get(sess, videoPath)
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		b := make([]byte, 12)
		if _, err := io.ReadFull(c, b); err != nil {
			t.Fatal(err)
		}
		return c, strings.TrimPrefix(string(b), "HTTP/1.1 ")
	}
	var open []net.Conn
	for range maxSessionVideos {
		c, code := status(sess)
		if code != "200" {
			t.Fatalf("video %d: %s", len(open)+1, code)
		}
		open = append(open, c)
	}
	if _, code := status(sess); code != "429" {
		t.Errorf("one over the cap: %s, want 429", code)
	}
	if _, code := status(other); code != "200" {
		t.Errorf("another session: %s, want 200", code)
	}
	open[0].Close()
	for i := 0; ; i++ {
		c, code := status(sess)
		if code == "200" {
			break
		}
		c.Close()
		if i == 100 {
			t.Fatal("a closed video keeps its slot")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestSlowBodyIsCut(t *testing.T) {
	defer func(d time.Duration) { bodyTimeout = d }(bodyTimeout)
	bodyTimeout = 100 * time.Millisecond
	o := newOpenSite(t, time.Hour)
	for _, origin := range []string{"http://" + o.host, "http://evil.example"} {
		c, err := net.Dial("tcp", o.host)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		io.WriteString(c, "POST /auth HTTP/1.1\r\nHost: "+o.host+"\r\nOrigin: "+origin+"\r\nContent-Length: 50\r\n\r\n{")
		if _, ok := ends(c); !ok {
			t.Errorf("origin %s: an unfinished body holds the connection", origin)
		}
	}
}

// A send sets the write deadline anew. After the end of the login it must not:
// a long history would run on.
func TestNoSendAfterSessionEnd(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	sent := 0
	c := &conn{ws: &websocket.Conn{}, ctx: ctx, out: func(any) error { sent++; return nil }}
	if err := c.send("a"); err != nil || sent != 1 {
		t.Fatalf("live: %v, %d sent", err, sent)
	}
	cancel()
	if err := c.send("b"); err == nil || sent != 1 {
		t.Errorf("after the end: %v, %d sent", err, sent)
	}
}
