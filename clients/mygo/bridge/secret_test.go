package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/websocket"
	"google.golang.org/grpc"

	pb "koto-protocol/pb"
)

// prove sends the first frame and waits for the bridge's "ready".
func prove(ws *websocket.Conn, secret string) bool {
	_ = ws.SetDeadline(time.Now().Add(5 * time.Second))
	defer ws.SetDeadline(time.Time{})
	var f map[string]any
	return websocket.JSON.Send(ws, map[string]string{"t": "auth", "secret": secret}) == nil &&
		websocket.JSON.Receive(ws, &f) == nil && len(f) == 1 && f["t"] == "ready"
}

func freshTicket(s *server, cookie string, v videoRef) string {
	return s.ticket(sessKey(cookie), v, strconv.FormatInt(s.auth.now().Add(ticketTTL).Unix(), 10))
}

// countedFiles counts the ReadFile calls.
type countedFiles struct {
	api *fakeAPI
	fakeFiles
}

func (f *countedFiles) ReadFile(ctx context.Context, in *pb.ReadFileReq, o ...grpc.CallOption) (*pb.ReadFileResp, error) {
	f.api.call("ReadFile")
	return f.fakeFiles.ReadFile(ctx, in, o...)
}

// secretSite is an openSite whose fake daemon records every call.
func secretSite(t *testing.T) (o *openSite, calls func() []string) {
	t.Helper()
	o = newOpenSite(t, time.Hour)
	api, vid := &fakeAPI{}, &fakeVideo{data: videoBytes(1000), id: vidA}
	o.srv.ws = newWSHandlerOpts(api, nil, true, true)
	o.srv.videos = vid
	o.srv.files = &countedFiles{api, fakeFiles{resp: map[string]*pb.ReadFileResp{"a.png": {Mime: "image/png", Data: []byte("x")}}}}
	return o, func() []string {
		api.mu.Lock()
		defer api.mu.Unlock()
		out := append([]string(nil), api.calls...)
		for range vid.seen() {
			out = append(out, "ReadFileChunk")
		}
		return out
	}
}

// thief sends a request as any HTTP client can: what it has of a login, and
// the headers of koto-web's own page, forged.
func (o *openSite) thief(c cred, method, path, body string) (int, string) {
	o.t.Helper()
	r, _ := http.NewRequest(method, "http://"+o.host+path, strings.NewReader(body))
	r.Header.Set("Origin", "http://"+o.host)
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	if c.cookie != "" {
		r.Header.Set("Cookie", cookieName+"="+c.cookie)
	}
	if c.secret != "" {
		r.Header.Set(secretHeader, c.secret)
	}
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		o.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// thiefWS opens /ws the same way, sends frames, and returns all it gets until
// the bridge closes. ok is false when it was not closed within the time.
func (o *openSite) thiefWS(cookie string, frames ...string) (got string, ok bool) {
	o.t.Helper()
	cfg, _ := websocket.NewConfig("ws://"+o.host+"/ws", "http://"+o.host)
	cfg.Header = http.Header{"Sec-Fetch-Site": {"same-origin"}}
	if cookie != "" {
		cfg.Header.Set("Cookie", cookieName+"="+cookie)
	}
	ws, err := websocket.DialConfig(cfg)
	if err != nil {
		return "", true
	}
	defer ws.Close()
	for _, f := range frames {
		_ = websocket.Message.Send(ws, f)
	}
	_ = ws.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		var s string
		if err := websocket.Message.Receive(ws, &s); err != nil {
			return got, !os.IsTimeout(err)
		}
		got += s
	}
}

func TestHalfALoginOpensNothing(t *testing.T) {
	defer func(d time.Duration) { authWait = d }(authWait)
	authWait = 300 * time.Millisecond
	o, calls := secretSite(t)
	a, b := o.session(), o.session()
	auth := func(s string) string { return `{"t":"auth","secret":"` + s + `"}` }
	const list, send = `{"t":"list"}`, `{"t":"send","group":"g","text":"x"}`
	ticketBody := `{"group":"g","path":"a.mp4"}`
	for name, c := range map[string]cred{
		"only the cookie":      {cookie: a.cookie},
		"only the secret":      {secret: a.secret},
		"of two sessions":      {a.cookie, b.secret},
		"of two sessions, too": {b.cookie, a.secret},
		"cookie twice":         {a.cookie, a.cookie},
		"stored hash":          {a.cookie, sessKey(a.secret)},
		"nothing":              {},
	} {
		t.Run(name, func(t *testing.T) {
			o := &openSite{t, o.auth, o.srv, o.host}
			for _, q := range []struct{ method, path, body string }{
				{"GET", filePath, ""}, {"HEAD", filePath, ""},
				{"GET", videoPath, ""}, {"GET", videoPath + "&ticket=" + c.secret, ""}, {"GET", videoPath + "&secret=" + c.secret, ""},
				{"POST", "/video/ticket", ticketBody},
				{"POST", "/logout", ""},
			} {
				if code, body := o.thief(c, q.method, q.path, q.body); code != 401 || (q.method != "HEAD" && body != "unauthorized\n") {
					t.Errorf("%s %s: %d %.60q, want 401", q.method, q.path, code, body)
				}
			}
			for _, frames := range [][]string{
				{}, {list}, {send, list}, {auth(c.secret), list}, {`{"t":"auth"}`, list}, {"x"},
				{`{"t":"auth","secret":"` + strings.Repeat("a", maxAuthFrame) + `"}`, list},
				{list, auth(a.secret), list}, // the right secret, but late
			} {
				if got, closed := o.thiefWS(c.cookie, frames...); got != "" || !closed {
					t.Errorf("/ws %.60q: got %q, closed %v", frames, got, closed)
				}
			}
		})
	}
	if c := calls(); len(c) != 0 {
		t.Errorf("the daemon was called: %v", c)
	}
	// Both logins live on, and a whole one opens all of it.
	if code, _ := o.thief(b, "POST", "/logout", ""); code != 204 {
		t.Errorf("whole login: /logout %d", code)
	}
	if code, _ := o.thief(a, "GET", filePath, ""); code != 200 {
		t.Errorf("whole login: /file %d", code)
	}
	code, body := o.thief(a, "POST", "/video/ticket", ticketBody)
	var tk struct{ Ticket string }
	if code != 200 || json.Unmarshal([]byte(body), &tk) != nil {
		t.Fatalf("whole login: ticket %d %q", code, body)
	}
	if code, body := o.thief(cred{cookie: a.cookie}, "GET", videoPath+"&ticket="+tk.Ticket, ""); code != 200 || len(body) != 1000 {
		t.Errorf("whole login: /video %d, %d bytes", code, len(body))
	}
	if !alive(o.ws(a)) || len(calls()) < 3 {
		t.Errorf("whole login: the socket does not answer, calls %v", calls())
	}
}

// Sockets without a proof are closed soon, and holding many does not keep the
// operator out.
func TestWaitingSockets(t *testing.T) {
	o, _ := secretSite(t)
	a := o.session()
	var held []*websocket.Conn
	for range maxWaiting + 3 {
		held = append(held, o.rawWS(a.cookie))
		// one after the other, so that the oldest is known
		for i := 0; i < 200 && o.waiting(a) < min(len(held), maxWaiting); i++ {
			time.Sleep(5 * time.Millisecond)
		}
	}
	for i, ws := range held[:3] {
		if _, ok := ends(ws); !ok {
			t.Errorf("waiting socket %d of %d is still open", i, len(held))
		}
	}
	if n := o.waiting(a); n != maxWaiting {
		t.Errorf("%d sockets wait, want %d", n, maxWaiting)
	}
	if ws := o.ws(a); !alive(ws) {
		t.Error("the operator's socket does not answer")
	}
	start := time.Now()
	_ = held[len(held)-1].SetReadDeadline(start.Add(authWait + 3*time.Second))
	if _, err := io.Copy(io.Discard, held[len(held)-1]); os.IsTimeout(err) {
		t.Error("a silent socket stays open")
	}
	for i := 0; i < 200 && o.waiting(a) > 0; i++ {
		time.Sleep(5 * time.Millisecond)
	}
	if n := o.waiting(a); n != 0 {
		t.Errorf("%d sockets still counted", n)
	}
}

func (o *openSite) waiting(c cred) int {
	o.auth.mu.Lock()
	defer o.auth.mu.Unlock()
	return len(o.auth.waiting[sessKey(c.cookie)])
}

func TestVideoTicket(t *testing.T) {
	s, clk, code := testServer(t)
	vid := &fakeVideo{data: videoBytes(100), id: vidA}
	s.videos = vid
	h := s.handler()
	a := login(t, h, code)
	b := login(t, h, s.auth.rotate())
	mint := func(l loggedIn) string {
		r := authReq("", testOrigin)
		r.URL.Path = "/video/ticket"
		r.Body = io.NopCloser(strings.NewReader(`{"group":"g","session":"s","path":"a.mp4"}`))
		l.on(r)
		w := do(h, r)
		var v struct{ Ticket string }
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &v) != nil || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("mint: %d %q", w.Code, w.Body)
		}
		if strings.Contains(v.Ticket, l.secret) || strings.Contains(v.Ticket, l.Value) {
			t.Fatal("the ticket holds the login")
		}
		return v.Ticket
	}
	get := func(l loggedIn, group, session, path string, ticket ...string) int {
		q := url.Values{"group": {group}, "session": {session}, "path": {path}, "ticket": ticket}
		r, _ := http.NewRequest("GET", testOrigin+"/video?"+q.Encode(), nil)
		r.Host = "127.0.0.1:7414"
		if l.Cookie != nil {
			r.AddCookie(l.Cookie)
		}
		return do(h, r).Code
	}
	tk := mint(a)
	expiry, mac, _ := strings.Cut(tk, ".")
	later := fmt.Sprint(clk.t.Add(time.Hour).Unix())
	for name, got := range map[string]int{
		"another path":    get(a, "g", "s", "b.mp4", tk),
		"another group":   get(a, "h", "s", "a.mp4", tk),
		"another chat":    get(a, "g", "t", "a.mp4", tk),
		"fields moved":    get(a, "gs", "", "a.mp4", tk),
		"another session": get(b, "g", "s", "a.mp4", tk),
		"no cookie":       get(loggedIn{}, "g", "s", "a.mp4", tk),
		"no ticket":       get(a, "g", "s", "a.mp4"),
		"empty ticket":    get(a, "g", "s", "a.mp4", ""),
		"later expiry":    get(a, "g", "s", "a.mp4", later+"."+mac),
		"cut":             get(a, "g", "s", "a.mp4", tk[:len(tk)-2]),
		"no MAC":          get(a, "g", "s", "a.mp4", expiry+"."),
		"the secret":      get(a, "g", "s", "a.mp4", a.secret),
	} {
		if got != 401 {
			t.Errorf("%s: %d, want 401", name, got)
		}
	}
	if n := len(vid.seen()); n != 0 {
		t.Errorf("%d daemon calls, want none", n)
	}
	clk.t = clk.t.Add(ticketTTL - time.Second)
	if got := get(a, "g", "s", "a.mp4", tk); got != 200 {
		t.Errorf("before its expiry: %d", got)
	}
	clk.t = clk.t.Add(time.Second)
	if got := get(a, "g", "s", "a.mp4", tk); got != 401 {
		t.Errorf("expired: %d, want 401", got)
	}
	fresh := mint(a)
	if got := get(a, "g", "s", "a.mp4", fresh); got != 200 {
		t.Errorf("a new ticket: %d", got)
	}
	other := newServer(s.auth, t.TempDir(), nil) // koto-web restarted: the sessions live on
	if other.ticketOK(fresh, sessKey(a.Value), videoRef{"g", "s", "a.mp4"}) {
		t.Error("a ticket outlives the process")
	}
	if w := do(h, logoutReq(a, testOrigin)); w.Code != 204 {
		t.Fatalf("logout: %d", w.Code)
	}
	if got := get(a, "g", "s", "a.mp4", fresh); got != 401 {
		t.Errorf("after logout: %d, want 401", got)
	}
}

// A session file from before the secret, or a damaged one: no crash, no
// login, one log line without values, and hashes only from then on.
func TestOldSessionFile(t *testing.T) {
	oldKey := sessKey("an old cookie")
	for name, body := range map[string]string{
		"old":           fmt.Sprintf(`{%q:%d}`, oldKey, time.Now().Unix()),
		"old and new":   fmt.Sprintf(`{%q:%d,%q:%d}`, oldKey, time.Now().Unix(), strings.Repeat("c", 128), time.Now().Unix()),
		"cut short":     `{"` + oldKey,
		"another shape": `{"` + oldKey + `":{"secret":"` + oldKey + `"}}`,
		"empty file":    "",
	} {
		t.Run(name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "sessions.json")
			if err := os.Chmod(filepath.Dir(p), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			logs := captureLog(t)
			a := newAuthStore(nil)
			if err := a.loadSessions(p); err != nil {
				t.Fatalf("koto-web does not start: %v", err)
			}
			if a.known("an old cookie") || a.valid(cred{cookie: "an old cookie"}) {
				t.Error("the old login still counts")
			}
			if got, want := len(a.sessions), strings.Count(name, "new"); got != want {
				t.Errorf("%d sessions, want %d", got, want)
			}
			if strings.Count(logs.String(), "\n") != 1 || strings.Contains(logs.String(), oldKey[:8]) {
				t.Errorf("log %q, want one line without values", logs)
			}
			logs.Reset()
			l, _ := a.redeem(a.rotate())
			b := newAuthStore(nil)
			if err := b.loadSessions(p); err != nil || !b.valid(l) || logs.Len() != 0 {
				t.Errorf("the next start: %v, valid %v, log %q", err, b.valid(l), logs)
			}
			raw, _ := os.ReadFile(p)
			if s := string(raw); strings.Contains(s, l.secret) || strings.Contains(s, l.cookie) || !strings.Contains(s, sessKey(l.secret)) {
				t.Errorf("the file has values, or no hash: %s", s)
			}
		})
	}
}

// Nothing the bridge logs or answers, past /auth itself, shows the secret.
func TestSecretStaysOutOfLogsAndAnswers(t *testing.T) {
	logs := captureLog(t)
	o, _ := secretSite(t)
	a := o.session()
	answers := ""
	for _, q := range [][3]string{{"GET", filePath}, {"GET", "/file?group=g&path=gone.png"}, {"POST", "/video/ticket", `{"group":"g","path":"a.mp4"}`}, {"POST", "/video/ticket", "x"}, {"GET", videoPath}} {
		_, body := o.thief(a, q[0], q[1], q[2])
		answers += body
	}
	if got, _ := o.thiefWS(a.cookie, `{"t":"auth","secret":"`+a.secret+`x"}`); got != "" {
		t.Errorf("got %q", got)
	}
	ws := o.ws(a)
	_ = websocket.Message.Send(ws, `{"t":"auth","secret":"`+a.secret+`"} broken`)
	var f string
	_ = ws.SetReadDeadline(time.Now().Add(5 * time.Second))
	_ = websocket.Message.Receive(ws, &f)
	answers += f
	_, body := o.thief(a, "POST", "/logout", "")
	answers += body
	if strings.Contains(answers, a.secret) {
		t.Errorf("an answer shows the secret: %s", answers)
	}
	if strings.Contains(logs.String(), a.secret) {
		t.Errorf("the log shows the secret: %s", logs.String())
	}
}

func TestNoAuthNeedsNoSecret(t *testing.T) {
	o, _ := secretSite(t)
	o.srv.noAuth = true
	if code, _ := o.thief(cred{}, "GET", filePath, ""); code != 200 {
		t.Errorf("/file %d", code)
	}
	if code, _ := o.thief(cred{}, "GET", videoPath, ""); code != 200 {
		t.Errorf("/video %d", code)
	}
	if code, _ := o.thief(cred{}, "POST", "/video/ticket", `{"group":"g","path":"a.mp4"}`); code != 200 {
		t.Errorf("/video/ticket %d", code)
	}
	ws := o.rawWS("")
	if !prove(ws, "") { // the app sends its first frame in any case
		t.Error("no ready")
	}
	if !alive(ws) || !alive(o.rawWS("")) {
		t.Error("a socket does not answer")
	}
}
